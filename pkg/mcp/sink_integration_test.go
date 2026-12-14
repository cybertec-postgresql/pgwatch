package mcp

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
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
func sinkFixture(t *testing.T) (*SinkReader, time.Time, string) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	ctx := testutil.TestContext
	pgContainer, tearDown, err := testutil.SetupPostgresContainer()
	require.NoError(t, err)
	t.Cleanup(tearDown)
	connStr, err := pgContainer.ConnectionString(ctx, "sslmode=disable")
	require.NoError(t, err)
	pool, err := db.New(ctx, connStr)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	pgw, err := sinks.NewWriterFromPostgresConn(ctx, pool, &sinks.CmdOpts{
		BatchingDelay: time.Second, PartitionInterval: "1 day", RetentionInterval: "14 days", MaintenanceInterval: "0"})
	require.NoError(t, err)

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
		_, err := pool.Exec(ctx, `INSERT INTO public.`+pgx.Identifier{table}.Sanitize()+
			` (time, dbname, data, tag_data) VALUES ($1, $2, $3, $4)`, r.t, r.db, r.data, r.tags)
		require.NoError(t, err)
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
		assert.NotContains(t, cut, "\n")
		assert.Equal(t, KindGauge, top.Columns[0].Kind)
		assert.InDelta(t, 249.0, *top.Columns[0].Max[54], 1e-9) // t0+9m lands in bucket 54
		assert.Equal(t, "SELECT 23", ans.Blocks[0].Series[1].Tags["query"])

		var full TagTextAnswer
		require.Nil(t, call("tag_text", map[string]any{"source": "db3", "metric": "tagged", "tag": "query", "value": cut}, &full))
		assert.Equal(t, long, full.Text)
		assert.Equal(t, new(t0.Add(9*time.Minute)), full.Newest)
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
