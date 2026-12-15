package reaper

import (
	"bytes"
	"testing"
	"time"

	"github.com/cybertec-postgresql/pgwatch/v7/internal/testutil"
	"github.com/cybertec-postgresql/pgwatch/v7/pkg/metrics"
	"github.com/cybertec-postgresql/pgwatch/v7/pkg/sources"
	"github.com/pashagolub/pglogwatch"
	"github.com/pashagolub/pgxmock/v6"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	checkpointPG14 = "checkpoint complete: wrote 3 buffers (0.0%); 0 WAL file(s) added, 0 removed, 1 recycled; " +
		"write=0.103 s, sync=0.002 s, total=0.131 s; sync files=2, longest=0.001 s, average=0.001 s; " +
		"distance=16384 kB, estimate=16384 kB"
	checkpointPG15 = checkpointPG14 + "; lsn=0/1A2B3C8, redo lsn=0/1A2B380"
	checkpointPG18 = "checkpoint complete: wrote 3 buffers (12.5%), wrote 1 SLRU buffers; 2 WAL file(s) added, 3 removed, 4 recycled; " +
		"write=12.345 s, sync=0.250 s, total=65.000 s; sync files=7, longest=0.125 s, average=0.036 s; " +
		"distance=1048576 kB, estimate=2048 kB; lsn=0/1A2B3C8, redo lsn=0/1A2B380"
	restartpointPG18 = "restartpoint complete: wrote 9 buffers (0.1%), wrote 0 SLRU buffers; 0 WAL file(s) added, 0 removed, 0 recycled; " +
		"write=0.900 s, sync=0.000 s, total=0.901 s; sync files=0, longest=0.000 s, average=0.000 s; " +
		"distance=0 kB, estimate=0 kB; lsn=0/1A2B3C8, redo lsn=0/1A2B380"
)

func TestParseCheckpoint(t *testing.T) {
	tests := []struct {
		name string
		msg  string
		want map[string]any
	}{
		{"checkpoint, PG 14", checkpointPG14, map[string]any{
			"tag_kind": "checkpoint", "buffers_written": int64(3), "buffers_pct": 0.0, "slru_buffers_written": nil,
			"wal_added": int64(0), "wal_removed": int64(0), "wal_recycled": int64(1),
			"write_ms": 103.0, "sync_ms": 2.0, "total_ms": 131.0,
			"sync_files": int64(2), "sync_longest_ms": 1.0, "sync_average_ms": 1.0,
			"distance_kb": int64(16384), "estimate_kb": int64(16384),
		}},
		{"checkpoint, PG 15", checkpointPG15, map[string]any{
			"tag_kind": "checkpoint", "buffers_written": int64(3), "slru_buffers_written": nil, "distance_kb": int64(16384),
		}},
		{"checkpoint, PG 18", checkpointPG18, map[string]any{
			"tag_kind": "checkpoint", "buffers_written": int64(3), "buffers_pct": 12.5, "slru_buffers_written": int64(1),
			"wal_added": int64(2), "wal_removed": int64(3), "wal_recycled": int64(4),
			"write_ms": 12345.0, "sync_ms": 250.0, "total_ms": 65000.0,
			"sync_files": int64(7), "sync_longest_ms": 125.0, "sync_average_ms": 36.0,
			"distance_kb": int64(1048576), "estimate_kb": int64(2048),
		}},
		{"restartpoint, PG 18", restartpointPG18, map[string]any{
			"tag_kind": "restartpoint", "buffers_written": int64(9), "slru_buffers_written": int64(0), "total_ms": 901.0,
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m, ok := parseCheckpoint([]byte(tt.msg), 42)
			require.True(t, ok)
			assert.Equal(t, int64(42), m.GetEpoch())
			for k, v := range tt.want {
				assert.Equal(t, v, m[k], k)
			}
		})
	}
}

func TestParseCheckpointIgnoresOtherMessages(t *testing.T) {
	for _, msg := range []string{
		"checkpoint starting: time",
		"checkpoint complete: wrote 3 buffers (0.0%)", // cut short
		"Checkpoint abgeschlossen: 3 Puffer geschrieben (0,0%); 0 WAL-Datei(en) hinzugefügt", // translated
		"duration: 1.000 ms  statement: select 'checkpoint complete: wrote 1 buffers'",
		"",
	} {
		_, ok := parseCheckpoint([]byte(msg), 1)
		assert.False(t, ok, msg)
	}
}

// consumeCheckpoints returns the server_log_checkpoints rows and the
// envelope names that consume and a final send produced.
func consumeCheckpoints(t *testing.T, cfg logConfig, input []byte) (rows metrics.Measurements, names []string) {
	t.Helper()
	lp, ch := newStreamParser(t, cfg)
	lp.countsOff = true
	lp.checkpoints = newCheckpointTally(time.Minute)
	require.NoError(t, lp.consume(bytes.NewReader(input)))
	lp.sendDue(true)
	close(ch)
	for env := range ch {
		names = append(names, env.MetricName)
		if env.MetricName == specialMetricServerLogCheckpoints {
			rows = env.Data
		}
	}
	return
}

// AC-002, with AC-003 for the other two metrics.
func TestCheckpointsInEveryFormat(t *testing.T) {
	events := []logEvent{
		{"LOG", "", "", checkpointPG14},
		{"LOG", "", "", checkpointPG18},
		{"LOG", "", "", restartpointPG18},
		{"LOG", "", "shop", "checkpoint starting: time"},
		{"ERROR", "42P01", "shop", `relation "x" does not exist`},
	}
	for _, f := range fixtureFormats {
		t.Run(f.name, func(t *testing.T) {
			rows, names := consumeCheckpoints(t, f.cfg, f.render(t, events))
			require.Len(t, rows, 3)
			assert.Equal(t, []string{specialMetricServerLogCheckpoints}, names)
			assert.Equal(t, "checkpoint", rows[0]["tag_kind"])
			assert.Equal(t, int64(16384), rows[0]["distance_kb"])
			assert.Equal(t, float64(65000), rows[1]["total_ms"])
			assert.Equal(t, "restartpoint", rows[2]["tag_kind"])
			assert.Equal(t, time.Date(2023, 12, 1, 10, 0, 0, 0, time.UTC).UnixNano(), metrics.Measurement(rows[0]).GetEpoch())
		})
	}
}

func TestCheckpointsOffAddNoRows(t *testing.T) {
	lp, ch := newStreamParser(t, logConfig{JSONDestination: true})
	require.NoError(t, lp.consume(bytes.NewReader(renderJSON(t, []logEvent{{"LOG", "", "", checkpointPG18}}))))
	lp.sendDue(true)
	close(ch)
	for env := range ch {
		assert.NotEqual(t, specialMetricServerLogCheckpoints, env.MetricName)
	}
}

// AC-005
func TestCheckpointsAreCapped(t *testing.T) {
	rows, _ := consumeCheckpoints(t, logConfig{JSONDestination: true},
		renderJSON(t, repeatEvent(logEvent{"LOG", "", "", checkpointPG18}, checkpointRowsHeld+25)))
	assert.Len(t, rows, checkpointRowsHeld)
}

// AC-006
func TestCheckpointsSendNothingWhenQuiet(t *testing.T) {
	rows, names := consumeCheckpoints(t, logConfig{JSONDestination: true},
		renderJSON(t, []logEvent{{"LOG", "", "shop", "connection authorized"}}))
	assert.Empty(t, rows)
	assert.Empty(t, names)
}

func TestCheckpointsResetOnSend(t *testing.T) {
	lp, ch := newStreamParser(t, logConfig{JSONDestination: true})
	lp.countsOff = true
	lp.checkpoints = newCheckpointTally(time.Minute)
	require.NoError(t, lp.consume(bytes.NewReader(renderJSON(t, []logEvent{{"LOG", "", "", checkpointPG14}}))))
	lp.sendDue(true)
	lp.sendDue(true)
	close(ch)
	var n int
	for range ch {
		n++
	}
	assert.Equal(t, 1, n)
}

// AC-003
func TestCheckpointsOnlyDoNotNeedTheOtherMetrics(t *testing.T) {
	lp := &logParser{countsOff: true, checkpoints: newCheckpointTally(45 * time.Second)}
	assert.Equal(t, 45*time.Second, lp.sendInterval())
	lp.Interval = time.Minute
	lp.countsOff = false
	assert.Equal(t, 45*time.Second, lp.sendInterval())
	lp.checkpoints.interval = 2 * time.Minute
	assert.Equal(t, time.Minute, lp.sendInterval())
}

func TestCheckpointRowsCarryNoLogText(t *testing.T) {
	m, ok := parseCheckpoint([]byte(checkpointPG18), 1)
	require.True(t, ok)
	for k, v := range m {
		if s, isString := v.(string); isString {
			assert.Equal(t, "tag_kind", k)
			assert.Contains(t, []string{"checkpoint", "restartpoint"}, s)
		}
	}
}

// A record of another message costs a prefix check and nothing else.
func TestCountOfOtherRecordsDoesNotAllocateWithCheckpoints(t *testing.T) {
	lp, _ := newStreamParser(t, logConfig{CSVDestination: true})
	lp.checkpoints = newCheckpointTally(time.Minute)
	rec := &pglogwatch.Record{Severity: pglogwatch.SeverityLog, Database: []byte("shop"),
		Message: []byte("connection authorized: user=u")}
	lp.count(rec)
	assert.Zero(t, testing.AllocsPerRun(1000, func() { lp.count(rec) }))
}

func TestCheckpointFromClientSessionIsIgnored(t *testing.T) {
	assert.Nil(t, checkpointOf(&pglogwatch.Record{Database: []byte("shop"), Message: []byte(checkpointPG18)}))
	assert.NotNil(t, checkpointOf(&pglogwatch.Record{Message: []byte(checkpointPG18)}))
}

func TestNewLogParserWithCheckpointsOnly(t *testing.T) {
	mock, err := pgxmock.NewPool()
	require.NoError(t, err)
	defer mock.Close()
	mock.ExpectQuery(expectedSettingsQuery).
		WillReturnRows(pgxmock.NewRows([]string{"is_enabled", "csvlog_dest", "jsonlog_dest", "log_trunc", "log_dir", "lc_messages", "line_prefix"}).
			AddRow(true, true, false, false, t.TempDir(), "en", defaultLinePrefix))
	src := &sources.DbConn{
		Source: sources.Source{Name: "test-source", Metrics: metrics.MetricIntervals{specialMetricServerLogCheckpoints: 30}},
		Conn:   mock,
	}

	lp, err := newLogParser(testutil.TestContext, src, make(chan metrics.MeasurementEnvelope, 1))
	require.NoError(t, err)
	assert.True(t, lp.countsOff)
	assert.Nil(t, lp.patterns)
	require.NotNil(t, lp.checkpoints)
	assert.Equal(t, 30*time.Second, lp.sendInterval())
}
