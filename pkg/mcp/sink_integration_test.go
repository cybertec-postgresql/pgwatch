package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cybertec-postgresql/pgwatch/v7/internal/testutil"
	"github.com/cybertec-postgresql/pgwatch/v7/pkg/db"
	"github.com/cybertec-postgresql/pgwatch/v7/pkg/log"
	"github.com/cybertec-postgresql/pgwatch/v7/pkg/metrics"
	"github.com/cybertec-postgresql/pgwatch/v7/pkg/sinks"
	"github.com/cybertec-postgresql/pgwatch/v7/pkg/sources"
)

const secretConnStr = "postgresql://pgwatch:hunter2@db1.internal:5432/app"

type defs metrics.MetricDefs

func (d defs) GetMetrics() (*metrics.Metrics, error) {
	return &metrics.Metrics{MetricDefs: metrics.MetricDefs(d)}, nil
}

type srcs sources.Sources

func (s srcs) GetSources() (sources.Sources, error) { return sources.Sources(s), nil }

type row struct {
	t    time.Time
	db   string
	data map[string]any
	tags map[string]string
}

// sinkFixture starts a sink and stores:
//   - ctr on db1..db3: counter n growing by 5 every 5 s from t0-1m to t0+10m,
//     reset to 0 at t0+5m
//   - tagged on db1..db3: gauge val for 25 query tag sets, one of them 200
//     characters long with a newline
//
// queryCounter counts the statements sent through the pool.
type queryCounter struct{ n atomic.Int64 }

func (c *queryCounter) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	c.n.Add(1)
	return ctx
}

func (*queryCounter) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func startSink(t *testing.T) (db.PgxPoolIface, *sinks.PostgresWriter, *queryCounter) {
	t.Helper()
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	ctx := testutil.TestContext
	pgContainer, tearDown, err := testutil.SetupPostgresContainer()
	require.NoError(t, err)
	t.Cleanup(tearDown)
	connStr, err := pgContainer.ConnectionString(ctx, "sslmode=disable")
	require.NoError(t, err)
	counter := &queryCounter{}
	pool, err := db.New(ctx, connStr, func(c *pgxpool.Config) error {
		c.ConnConfig.Tracer = counter
		return nil
	})
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	pgw, err := sinks.NewWriterFromPostgresConn(ctx, pool, &sinks.CmdOpts{
		BatchingDelay: time.Second, PartitionInterval: "1 day", RetentionInterval: "14 days", MaintenanceInterval: "0"})
	require.NoError(t, err)
	return pool, pgw, counter
}

func insert(t *testing.T, pool db.PgxPoolIface, table string, r row) {
	t.Helper()
	_, err := pool.Exec(testutil.TestContext, `INSERT INTO public.`+pgx.Identifier{table}.Sanitize()+
		` (time, dbname, data, tag_data) VALUES ($1, $2, $3, $4)`, r.t, r.db, r.data, r.tags)
	require.NoError(t, err)
}

func sinkFixture(t *testing.T) (*SinkReader, time.Time, string) {
	pool, pgw, _ := startSink(t)

	t0 := time.Now().UTC().Truncate(time.Minute).Add(-30 * time.Minute)
	long := "SELECT\n" + strings.Repeat("x", 193)
	var rows []row
	for _, src := range []string{"db1", "db2", "db3"} {
		for k := range 133 { // -60 s … +600 s
			at := t0.Add(time.Duration(k*5-60) * time.Second)
			v := 5 * k
			if at.Compare(t0.Add(5*time.Minute)) >= 0 {
				v = 5 * (k - 72) // 0 at t0+5m
			}
			rows = append(rows, row{at, src, map[string]any{"n": v, "s": "text"}, nil})
		}
		for q := range 25 {
			query := fmt.Sprintf("SELECT %02d", q)
			if q == 24 {
				query = long
			}
			for k := range 10 {
				rows = append(rows, row{t0.Add(time.Duration(k) * time.Minute), src,
					map[string]any{"val": q*10 + k}, map[string]string{"query": query}})
			}
		}
	}
	for _, m := range []string{"ctr", "tagged"} {
		require.NoError(t, pgw.EnsureMetricTimePartsExist(map[string]sinks.ExistingPartitionInfo{
			m: {StartTime: t0.Add(-2 * time.Hour), EndTime: time.Now().Add(time.Hour)}}))
		for _, src := range []string{"db1", "db2", "db3"} {
			require.NoError(t, pgw.AddDBUniqueMetricToListingTable(src, m))
		}
	}
	for _, r := range rows {
		table := "ctr"
		if r.tags != nil {
			table = "tagged"
		}
		insert(t, pool, table, r)
	}

	sr := NewSinkReader(pool,
		defs{"tagged": {Gauges: []string{"val"}}, "ctr": {}},
		srcs{{Name: "db1", ConnStr: secretConnStr}, {Name: "idle", ConnStr: secretConnStr}},
		func() []string { return []string{"db1"} })
	return sr, t0, long
}

func TestSinkReader(t *testing.T) {
	sr, t0, long := sinkFixture(t)
	h, err := New(Config{Token: testToken, Tools: BaseTools(sr), Logger: log.NewNoopLogger()})
	require.NoError(t, err)
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)
	cs := connect(t, ts.URL)

	var answers []string
	call := func(name string, args any, out any) *Error {
		res, te := callTool(t, cs, name, args)
		answers = append(answers, res.Content[0].(*sdk.TextContent).Text)
		if te == nil && out != nil {
			b, _ := json.Marshal(res.StructuredContent)
			require.NoError(t, json.Unmarshal(b, out))
		}
		return te
	}
	from := t0.Format(time.RFC3339)
	to := t0.Add(10 * time.Minute).Format(time.RFC3339)

	t.Run("list_sources", func(t *testing.T) { // REQ-101
		var ans SourcesAnswer
		require.Nil(t, call("list_sources", nil, &ans))
		require.Len(t, ans.Sources, 4)
		assert.Equal(t, SourceInfo{Name: "db1", Configured: true, Monitored: true, HasData: true,
			Newest: new(t0.Add(10 * time.Minute))}, ans.Sources[0])
		assert.Equal(t, SourceInfo{Name: "db2", HasData: true, Newest: new(t0.Add(10 * time.Minute))}, ans.Sources[1])
		assert.Equal(t, SourceInfo{Name: "idle", Configured: true}, ans.Sources[3])
	})

	t.Run("list_metrics", func(t *testing.T) { // REQ-102
		var ans MetricsAnswer
		require.Nil(t, call("list_metrics", map[string]any{"sources": []string{"db2", "idle"}}, &ans))
		require.Len(t, ans.Sources, 2)
		assert.Equal(t, "db2", ans.Sources[0].Source)
		require.Len(t, ans.Sources[0].Metrics, 2)
		assert.Equal(t, MetricInfo{Name: "ctr", Newest: new(t0.Add(10 * time.Minute)),
			Columns: []ColumnInfo{{"n", KindCounter}}, TagKeys: []string{}}, ans.Sources[0].Metrics[0])
		assert.Equal(t, MetricInfo{Name: "tagged", Newest: new(t0.Add(9 * time.Minute)),
			Columns: []ColumnInfo{{"val", KindGauge}}, TagKeys: []string{"query"}}, ans.Sources[0].Metrics[1])
		assert.Empty(t, ans.Sources[1].Metrics)

		te := call("list_metrics", map[string]any{"sources": []string{"nope"}}, nil)
		require.NotNil(t, te)
		assert.Equal(t, CodeInvalidParameter, te.Code)
	})

	t.Run("counter rate and reset", func(t *testing.T) { // AC-004
		var ans SeriesAnswer
		require.Nil(t, call("series", map[string]any{"sources": []string{"db1"}, "from": from, "to": to,
			"metrics": []any{map[string]any{"metric": "ctr", "columns": []string{"n"}}}}, &ans))
		require.Len(t, ans.Blocks, 1)
		b := ans.Blocks[0]
		assert.Equal(t, 10, b.BucketSeconds)
		require.Len(t, b.Times, 60)
		require.Len(t, b.Series, 1)
		c := b.Series[0].Columns[0]
		assert.Equal(t, KindCounter, c.Kind)
		assert.Nil(t, c.Avg)
		require.Len(t, c.Rate, 60)
		for i, r := range c.Rate {
			require.NotNil(t, r, "bucket %d", i)
			assert.InDelta(t, 1.0, *r, 1e-9, "bucket %d", i)
		}
	})

	t.Run("blocks, order and caps", func(t *testing.T) { // AC-005, AC-008
		var ans SeriesAnswer
		require.Nil(t, call("series", map[string]any{"sources": []string{"db3", "db1", "db2"}, "from": from, "to": to,
			"metrics": []any{
				map[string]any{"metric": "tagged", "columns": []string{"val"}},
				map[string]any{"metric": "ctr", "columns": []string{"n"}},
			}}, &ans))
		require.Len(t, ans.Blocks, 6)
		type want struct {
			src, metric string
			series, tot int
			trunc       bool
		}
		for i, w := range []want{
			{"db3", "tagged", 20, 25, true}, {"db3", "ctr", 1, 1, false},
			{"db1", "tagged", 19, 25, true}, {"db1", "ctr", 0, 1, true},
			{"db2", "tagged", 0, 25, true}, {"db2", "ctr", 0, 1, true},
		} {
			b := ans.Blocks[i]
			assert.Equal(t, w.src, b.Source, i)
			assert.Equal(t, w.metric, b.Metric, i)
			assert.Len(t, b.Series, w.series, i)
			assert.Equal(t, w.tot, b.SeriesTotal, i)
			assert.Equal(t, w.trunc, b.Truncated, i)
			assert.NotNil(t, b.Newest, i)
		}
		top := ans.Blocks[0].Series[0]
		cut := CutTag(long)
		assert.Equal(t, cut, top.Tags["query"]) // highest val is the long query
		assert.Len(t, []rune(cut), MaxTagRunes)
		assert.True(t, strings.HasSuffix(cut, CutMark))
		assert.NotContains(t, cut, "\n")
		assert.Equal(t, KindGauge, top.Columns[0].Kind)
		assert.InDelta(t, 249.0, *top.Columns[0].Max[54], 1e-9) // t0+9m lands in bucket 54
		assert.Equal(t, "SELECT 23", ans.Blocks[0].Series[1].Tags["query"])

		var full TagTextAnswer
		require.Nil(t, call("tag_text", map[string]any{"source": "db3", "metric": "tagged", "tag": "query", "value": cut}, &full))
		assert.Equal(t, TagTextAnswer{Source: "db3", Metric: "tagged", Tag: "query", Text: long, Bytes: len(long),
			Time: t0.Add(9 * time.Minute), Newest: new(t0.Add(9 * time.Minute))}, full)

		require.Nil(t, call("tag_text", map[string]any{"source": "db3", "metric": "tagged", "tag": "query", "value": "SELECT 03"}, &full))
		assert.Equal(t, "SELECT 03", full.Text)
		te := call("tag_text", map[string]any{"source": "db3", "metric": "tagged", "tag": "query", "value": "SELECT 0…"}, nil)
		require.NotNil(t, te, "a short value that merely starts alike does not match")
		assert.Equal(t, CodeInvalidParameter, te.Code)
	})

	t.Run("exact tags and unknown metric", func(t *testing.T) { // REQ-103, REQ-105
		var ans SeriesAnswer
		require.Nil(t, call("series", map[string]any{"sources": []string{"db1", "ghost"}, "from": from, "to": to,
			"metrics": []any{
				map[string]any{"metric": "tagged", "columns": []string{"val"}, "tags": map[string]string{"query": "SELECT 03"}},
				map[string]any{"metric": "nope", "columns": []string{"x"}},
			}}, &ans))
		require.Len(t, ans.Blocks, 4)
		require.Len(t, ans.Blocks[0].Series, 1)
		assert.Equal(t, "SELECT 03", ans.Blocks[0].Series[0].Tags["query"])
		for _, b := range ans.Blocks[1:] {
			assert.Nil(t, b.Newest)
			assert.Empty(t, b.Series)
			assert.Len(t, b.Times, 60)
		}
	})

	t.Run("no connection string", func(t *testing.T) { // AC-006
		_ = call("list_metrics", nil, nil)
		for _, a := range answers {
			for _, part := range []string{"hunter2", "db1.internal", "postgresql://", "5432"} {
				assert.NotContains(t, a, part)
			}
		}
	})
}

func TestSinkReaderLargeFleet(t *testing.T) { // list_metrics and list_sources cost one query per metric
	pool, pgw, counter := startSink(t)
	now := time.Now().UTC().Truncate(time.Second)
	metricNames := []string{"m1", "m2", "m3", "m4", "m5", "m6"}
	sourceNames := make([]string, 60)
	for i := range sourceNames {
		sourceNames[i] = fmt.Sprintf("db%02d", i)
	}
	for _, m := range metricNames {
		require.NoError(t, pgw.EnsureMetricTimePartsExist(map[string]sinks.ExistingPartitionInfo{
			m: {StartTime: now.Add(-48 * time.Hour), EndTime: now.Add(time.Hour)}}))
		for _, src := range sourceNames {
			require.NoError(t, pgw.AddDBUniqueMetricToListingTable(src, m))
			insert(t, pool, m, row{now.Add(-time.Minute), src, map[string]any{"v": 1}, map[string]string{"k": "x"}})
		}
	}
	// silent for two days: outside the 24-hour window
	insert(t, pool, "m1", row{now.Add(-47 * time.Hour), "old", map[string]any{"v": 1}, nil})
	require.NoError(t, pgw.AddDBUniqueMetricToListingTable("old", "m1"))
	big := strings.Repeat("é", 3000) // 6000 bytes
	insert(t, pool, "m2", row{now.Add(-2 * time.Minute), "db00", map[string]any{"v": 1}, map[string]string{"k": big}})
	sr := NewSinkReader(pool, nil, nil, nil)
	ctx := testutil.TestContext

	tt, err := sr.TagText(ctx, TagTextQuery{Source: "db00", Metric: "m2", Tag: "k", Value: CutTag(big)})
	require.NoError(t, err)
	assert.True(t, tt.Truncated)
	assert.Equal(t, 6000, tt.Bytes)
	assert.Equal(t, strings.Repeat("é", MaxTagTextBytes/2), tt.Text)
	assert.Equal(t, now.Add(-2*time.Minute), tt.Time)
	assert.Equal(t, new(now.Add(-time.Minute)), tt.Newest)

	queries := func(f func() error) int64 {
		before := counter.n.Load()
		require.NoError(t, f())
		return counter.n.Load() - before
	}
	few := queries(func() error { _, err := sr.ListMetrics(ctx, sourceNames[:2]); return err })
	all := queries(func() error {
		ans, err := sr.ListMetrics(ctx, nil)
		if err == nil {
			assert.Len(t, ans.Sources, len(sourceNames)+1)
			assert.Len(t, ans.Sources[0].Metrics, len(metricNames))
			assert.Equal(t, []MetricInfo{{Name: "m1", Columns: []ColumnInfo{}, TagKeys: []string{}}},
				ans.Sources[len(ans.Sources)-1].Metrics, "silent for longer than 24 hours")
		}
		return err
	})
	assert.Equal(t, few, all)
	assert.Equal(t, int64(len(metricNames)+5), all) // + begin, statement_timeout, tables, listing, rollback

	srcQueries := queries(func() error {
		ans, err := sr.ListSources(ctx)
		if err == nil {
			last := ans.Sources[len(ans.Sources)-1]
			assert.Equal(t, "old", last.Name)
			assert.True(t, last.HasData)
			assert.Nil(t, last.Newest)
			assert.Equal(t, new(now.Add(-time.Minute)), ans.Sources[0].Newest)
		}
		return err
	})
	assert.Equal(t, int64(len(metricNames)+5), srcQueries)
}

func TestSinkReaderConnCap(t *testing.T) { // reads hold at most MaxConns sink connections
	pool, _, _ := startSink(t)
	sr := NewSinkReader(pool, nil, nil, nil)
	release := make(chan struct{})
	held := make(chan struct{}, MaxConns)
	done := make(chan struct{})
	for range MaxConns {
		go func() {
			_ = sr.read(testutil.TestContext, func(pgx.Tx) error {
				held <- struct{}{}
				<-release
				return nil
			})
			done <- struct{}{}
		}()
	}
	for range MaxConns {
		<-held
	}
	ctx, cancel := context.WithTimeout(testutil.TestContext, 200*time.Millisecond)
	defer cancel()
	err := sr.read(ctx, func(pgx.Tx) error { t.Error("a fifth read ran"); return nil })
	assert.ErrorIs(t, err, context.DeadlineExceeded)
	assert.LessOrEqual(t, pool.Stat().AcquiredConns(), int32(MaxConns))
	close(release)
	for range MaxConns {
		<-done
	}
}
