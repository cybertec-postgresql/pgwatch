package reaper

import (
	"bytes"
	"regexp"
	"strconv"
	"time"

	"github.com/cybertec-postgresql/pgwatch/v7/pkg/metrics"
	"github.com/pashagolub/pglogwatch"
)

// server_log_checkpoints: one row per completed checkpoint or restartpoint,
// from the English message of log_checkpoints. Numbers only, no log text.

const checkpointRowsHeld = 100 // rows held between sends; later records are dropped

var (
	checkpointPrefix   = []byte("checkpoint complete: ")
	restartpointPrefix = []byte("restartpoint complete: ")

	// PostgreSQL 14 to 18: lsn= (15+) and the SLRU buffers (18+) are optional or ignored.
	checkpointRe = regexp.MustCompile(`^(checkpoint|restartpoint) complete: wrote (\d+) buffers \((\d+\.\d)%\)` +
		`(?:, wrote (\d+) SLRU buffers)?; (\d+) WAL file\(s\) added, (\d+) removed, (\d+) recycled; ` +
		`write=(\d+)\.(\d{3}) s, sync=(\d+)\.(\d{3}) s, total=(\d+)\.(\d{3}) s; ` +
		`sync files=(\d+), longest=(\d+)\.(\d{3}) s, average=(\d+)\.(\d{3}) s; ` +
		`distance=(\d+) kB, estimate=(\d+) kB`)
)

// parseCheckpoint turns a completion message into a row; false when it is not one.
func parseCheckpoint(msg []byte, epoch int64) (metrics.Measurement, bool) {
	g := checkpointRe.FindSubmatch(msg)
	if g == nil {
		return nil, false
	}
	// every group is digits by construction, so the conversions cannot fail
	num := func(i int) int64 { n, _ := strconv.ParseInt(string(g[i]), 10, 64); return n }
	ms := func(i int) float64 { return float64(num(i)*1000 + num(i+1)) }

	m := metrics.NewMeasurement(epoch)
	m["tag_kind"] = string(g[1])
	m["buffers_written"] = num(2)
	m["buffers_pct"], _ = strconv.ParseFloat(string(g[3]), 64)
	m["slru_buffers_written"] = nil
	if len(g[4]) > 0 {
		m["slru_buffers_written"] = num(4)
	}
	m["wal_added"], m["wal_removed"], m["wal_recycled"] = num(5), num(6), num(7)
	m["write_ms"], m["sync_ms"], m["total_ms"] = ms(8), ms(10), ms(12)
	m["sync_files"] = num(14)
	m["sync_longest_ms"], m["sync_average_ms"] = ms(15), ms(17)
	m["distance_kb"], m["estimate_kb"] = num(19), num(20)
	return m, true
}

// checkpointOf is parseCheckpoint for a record, cheap for any other message.
func checkpointOf(rec *pglogwatch.Record) metrics.Measurement {
	if len(rec.Database) > 0 { // the checkpointer has no database; a client's RAISE LOG does
		return nil
	}
	if !bytes.HasPrefix(rec.Message, checkpointPrefix) && !bytes.HasPrefix(rec.Message, restartpointPrefix) {
		return nil
	}
	epoch := time.Now().UnixNano()
	if !rec.Time.IsZero() {
		epoch = rec.Time.UnixNano()
	}
	m, _ := parseCheckpoint(rec.Message, epoch)
	return m
}

// checkpointTally is guarded by logParser.countsMu.
type checkpointTally struct {
	interval time.Duration
	lastSend time.Time
	rows     metrics.Measurements
}

func newCheckpointTally(interval time.Duration) *checkpointTally {
	return &checkpointTally{interval: interval}
}

func (t *checkpointTally) due() bool {
	return t.lastSend.IsZero() || t.lastSend.Before(time.Now().Add(-t.interval))
}

func (t *checkpointTally) addLocked(row metrics.Measurement) {
	if len(t.rows) < checkpointRowsHeld {
		t.rows = append(t.rows, row)
	}
}

// sendCheckpoints emits the rows and empties the tally, reading and resetting
// under one lock as sendCounts does. An empty interval sends nothing.
func (lp *logParser) sendCheckpoints() {
	lp.countsMu.Lock()
	data := lp.checkpoints.rows
	lp.checkpoints.rows = nil
	lp.checkpoints.lastSend = time.Now()
	lp.countsMu.Unlock()

	if len(data) == 0 {
		return
	}
	select {
	case <-lp.ctx.Done():
	case lp.StoreCh <- metrics.MeasurementEnvelope{
		DBName:     lp.SourceConn.Name,
		MetricName: specialMetricServerLogCheckpoints,
		Data:       data,
		CustomTags: lp.SourceConn.CustomTags,
	}:
	}
}
