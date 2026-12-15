package mcp

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/cybertec-postgresql/pgwatch/v7/pkg/db"
	"github.com/cybertec-postgresql/pgwatch/v7/pkg/metrics"
	"github.com/cybertec-postgresql/pgwatch/v7/pkg/sources"
)

// SinkReader is the Reader over a PostgreSQL sink, the metric definitions and
// the sources configuration.
type SinkReader struct {
	pool      db.PgxPoolIface
	metrics   metrics.Reader
	sources   sources.Reader
	monitored func() []string
	conns     chan struct{} // caps the sink connections the reads hold
}

// MaxConns is the most sink connections the reads of one SinkReader hold.
const MaxConns = 4

var _ Reader = (*SinkReader)(nil)

// NewSinkReader returns a Reader over the sink behind pool. metrics gives the
// gauges lists, sources the configured sources and monitored the names of the
// sources gathered right now; any of them may be nil.
func NewSinkReader(pool db.PgxPoolIface, m metrics.Reader, s sources.Reader, monitored func() []string) *SinkReader {
	return &SinkReader{pool: pool, metrics: m, sources: s, monitored: monitored, conns: make(chan struct{}, MaxConns)}
}

const (
	sqlMetricTables = `SELECT c.relname FROM pg_class c
WHERE c.relnamespace = 'public'::regnamespace AND c.relkind IN ('r', 'p')
  AND pg_catalog.obj_description(c.oid, 'pg_class') = 'pgwatch-generated-metric-lvl'`

	sqlListing = `SELECT dbname, metric FROM admin.all_distinct_dbname_metrics ORDER BY 1, 2`

	// %s is a quoted metric table name in every query below. The two reads
	// over several sources take the newest row of each through the
	// (dbname, time) index, one probe per source.
	sqlNewestRecent = `SELECT s.dbname, m.time FROM unnest($1::text[]) AS s(dbname)
CROSS JOIN LATERAL (SELECT time FROM public.%s
  WHERE dbname = s.dbname AND time > now() - $2::interval ORDER BY time DESC LIMIT 1) m`

	sqlNewestSample = `SELECT s.dbname, m.time, m.data, m.tag_data FROM unnest($1::text[]) AS s(dbname)
LEFT JOIN LATERAL (SELECT time, data, tag_data FROM public.%s
  WHERE dbname = s.dbname AND time > now() - $2::interval ORDER BY time DESC LIMIT 1) m ON true`

	sqlNewest = `SELECT max(time) FROM public.%s WHERE dbname = $1`

	// $1 source, $2 from, $3 to, $4 bucket seconds, $5 buckets, $6 tags,
	// $7 columns, $8 whether the first column is a counter, $9 series limit,
	// $10 how far before from samples seed the first rate.
	sqlSeries = `WITH d AS (
  SELECT m.time, coalesce(m.tag_data, '{}'::jsonb) AS tags, c.ord, (m.data->>c.col)::float8 AS v
  FROM public.%s m, unnest($7::text[]) WITH ORDINALITY AS c(col, ord)
  WHERE m.dbname = $1 AND m.time >= $2::timestamptz - $10::interval AND m.time < $3
    AND coalesce(m.tag_data, '{}'::jsonb) @> $6::jsonb
    AND jsonb_typeof(m.data->c.col) = 'number'
), p AS (
  SELECT time, tags, ord, v, v - lag(v) OVER w AS dv, extract(epoch FROM time - lag(time) OVER w)::float8 AS dt
  FROM d WINDOW w AS (PARTITION BY tags, ord ORDER BY time)
), q AS (
  SELECT tags, ord, v,
    least(floor(extract(epoch FROM time - $2::timestamptz) / $4)::int, $5 - 1) AS b,
    CASE WHEN dv >= 0 AND dt > 0 THEN dv END AS dv,
    CASE WHEN dv >= 0 AND dt > 0 THEN dt END AS dt
  FROM p WHERE time >= $2
), r AS (
  SELECT tags, count(*) OVER () AS total,
    row_number() OVER (ORDER BY CASE WHEN $8
      THEN sum(dv) FILTER (WHERE ord = 1) / nullif(sum(dt) FILTER (WHERE ord = 1), 0)
      ELSE avg(v) FILTER (WHERE ord = 1) END DESC NULLS LAST, tags::text) AS rn
  FROM q GROUP BY tags
)
SELECT r.rn, r.total, r.tags, q.ord, q.b, sum(q.dv) / nullif(sum(q.dt), 0), avg(q.v), max(q.v)
FROM r JOIN q USING (tags)
WHERE r.rn <= $9
GROUP BY r.rn, r.total, r.tags, q.ord, q.b
ORDER BY r.rn, q.ord, q.b`

	// $1 source, $2 tag key, $3 value as shown, $4 window, $5 the part of a cut
	// value before the cut mark or null, $6 MaxTagRunes. A value matches when
	// it shows as $3: uncut and equal, or cut and starting with $5.
	sqlTagText = `SELECT v, time FROM (
  SELECT tag_data->>$2 AS v, regexp_replace(tag_data->>$2, '[\x01-\x1f\x7f-\x9f]', '', 'g') AS c, time
  FROM public.%s
  WHERE dbname = $1 AND time > now() - $4::interval AND tag_data ? $2) t
WHERE (char_length(c) <= $6 AND c = $3) OR (char_length(c) > $6 AND left(c, $6 - 1) = $5)
ORDER BY time DESC LIMIT 1`
)

func ident(table string) string { return pgx.Identifier{table}.Sanitize() }

func interval(d time.Duration) string { return fmt.Sprintf("%d seconds", int(d.Seconds())) }

// read runs fn in a read-only transaction with a statement timeout.
func (sr *SinkReader) read(ctx context.Context, fn func(tx pgx.Tx) error) error {
	select {
	case sr.conns <- struct{}{}:
		defer func() { <-sr.conns }()
	case <-ctx.Done():
		return ctx.Err()
	}
	tx, err := sr.pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err = tx.Exec(ctx, fmt.Sprintf("SET LOCAL statement_timeout = %d", statementTimeoutMs)); err != nil {
		return err
	}
	err = fn(tx)
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && pgErr.Code == "57014" {
		return &Error{Code: CodeTimeout, Message: "the read ran over 8 seconds; narrow the time range or ask for fewer sources, metrics or columns"}
	}
	return err
}

type sinkState struct {
	tables     map[string]bool
	byDB       map[string][]string // metrics with an existing table, per source
	configured map[string]bool
	monitored  map[string]bool
}

func (s *sinkState) names() []string {
	all := map[string]bool{}
	for _, m := range []map[string]bool{s.configured, s.monitored} {
		maps.Copy(all, m)
	}
	for n := range s.byDB {
		all[n] = true
	}
	return slices.Sorted(maps.Keys(all))
}

// byMetric inverts byDB: the sources stored per metric.
func (s *sinkState) byMetric() map[string][]string {
	m := map[string][]string{}
	for db, metrics := range s.byDB {
		for _, metric := range metrics {
			m[metric] = append(m[metric], db)
		}
	}
	return m
}

func (sr *SinkReader) state(ctx context.Context, tx pgx.Tx) (*sinkState, error) {
	s := &sinkState{tables: map[string]bool{}, byDB: map[string][]string{},
		configured: map[string]bool{}, monitored: map[string]bool{}}
	tables, err := collect[string](ctx, tx, sqlMetricTables)
	if err != nil {
		return nil, err
	}
	for _, t := range tables {
		s.tables[t] = true
	}
	rows, err := tx.Query(ctx, sqlListing)
	if err != nil {
		return nil, err
	}
	var dbname, metric string
	if _, err = pgx.ForEachRow(rows, []any{&dbname, &metric}, func() error {
		if s.tables[metric] {
			s.byDB[dbname] = append(s.byDB[dbname], metric)
		}
		return nil
	}); err != nil {
		return nil, err
	}
	if sr.sources != nil {
		srcs, err := sr.sources.GetSources()
		if err != nil {
			return nil, err
		}
		for _, src := range srcs {
			s.configured[src.Name] = true
		}
	}
	if sr.monitored != nil {
		for _, n := range sr.monitored() {
			s.monitored[n] = true
		}
	}
	return s, nil
}

func collect[T any](ctx context.Context, tx pgx.Tx, sql string, args ...any) ([]T, error) {
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[T])
}

// gauges maps a metric table to the gauges list of its definition, found by
// name first, then by storage name.
func (sr *SinkReader) gauges() (map[string][]string, error) {
	g := map[string][]string{}
	if sr.metrics == nil {
		return g, nil
	}
	defs, err := sr.metrics.GetMetrics()
	if err != nil || defs == nil {
		return g, err
	}
	for name, m := range defs.MetricDefs {
		if m.StorageName != "" && m.StorageName != name {
			g[m.StorageName] = m.Gauges
		}
	}
	for name, m := range defs.MetricDefs {
		g[name] = m.Gauges
	}
	return g, nil
}

func (sr *SinkReader) ListSources(ctx context.Context) (ans *SourcesAnswer, err error) {
	err = sr.read(ctx, func(tx pgx.Tx) error {
		s, err := sr.state(ctx, tx)
		if err != nil {
			return err
		}
		ans = &SourcesAnswer{Sources: []SourceInfo{}}
		for _, name := range s.names() {
			ans.Sources = append(ans.Sources, SourceInfo{Name: name, Configured: s.configured[name],
				Monitored: s.monitored[name], HasData: len(s.byDB[name]) > 0})
		}
		for m, dbs := range s.byMetric() {
			rows, err := tx.Query(ctx, fmt.Sprintf(sqlNewestRecent, ident(m)), dbs, interval(RecentWindow))
			if err != nil {
				return err
			}
			var (
				dbname string
				t      time.Time
			)
			if _, err = pgx.ForEachRow(rows, []any{&dbname, &t}, func() error {
				i := slices.IndexFunc(ans.Sources, func(si SourceInfo) bool { return si.Name == dbname })
				if n := ans.Sources[i].Newest; n == nil || t.After(*n) {
					ans.Sources[i].Newest = utc(&t)
				}
				return nil
			}); err != nil {
				return err
			}
		}
		return nil
	})
	return
}

func (sr *SinkReader) ListMetrics(ctx context.Context, names []string) (ans *MetricsAnswer, err error) {
	gauges, err := sr.gauges()
	if err != nil {
		return nil, err
	}
	err = sr.read(ctx, func(tx pgx.Tx) error {
		s, err := sr.state(ctx, tx)
		if err != nil {
			return err
		}
		all := s.names()
		if len(names) == 0 {
			names = all
		}
		for _, n := range names {
			if !slices.Contains(all, n) {
				return InvalidParameter("unknown source %q; list_sources gives the known ones", n)
			}
		}
		ans = &MetricsAnswer{Sources: make([]SourceMetrics, len(names))}
		at := make(map[string]int, len(names))
		asked := map[string][]string{} // sources asked, per metric
		for i, n := range names {
			ans.Sources[i] = SourceMetrics{Source: n, Metrics: []MetricInfo{}}
			at[n] = i
			for _, m := range s.byDB[n] {
				asked[m] = append(asked[m], n)
			}
		}
		for _, m := range slices.Sorted(maps.Keys(asked)) {
			rows, err := tx.Query(ctx, fmt.Sprintf(sqlNewestSample, ident(m)), asked[m], interval(RecentWindow))
			if err != nil {
				return err
			}
			var (
				dbname     string
				t          *time.Time
				data, tags map[string]any
			)
			if _, err = pgx.ForEachRow(rows, []any{&dbname, &t, &data, &tags}, func() error {
				mi := MetricInfo{Name: m, Newest: utc(t), Columns: []ColumnInfo{}, TagKeys: slices.Sorted(maps.Keys(tags))}
				if mi.TagKeys == nil {
					mi.TagKeys = []string{}
				}
				for _, col := range slices.Sorted(maps.Keys(data)) {
					if _, ok := data[col].(float64); ok {
						mi.Columns = append(mi.Columns, ColumnInfo{Name: col, Kind: kind(gauges[m], col)})
					}
				}
				sm := &ans.Sources[at[dbname]]
				sm.Metrics = append(sm.Metrics, mi)
				return nil
			}); err != nil {
				return err
			}
		}
		return nil
	})
	return
}

func kind(gauges []string, col string) string {
	if IsGauge(gauges, col) {
		return KindGauge
	}
	return KindCounter
}

func (sr *SinkReader) Series(ctx context.Context, q SeriesQuery) (ans *SeriesAnswer, err error) {
	gauges, err := sr.gauges()
	if err != nil {
		return nil, err
	}
	bucket, n := Grid(q.From, q.To)
	times := make([]time.Time, n)
	for i := range times {
		times[i] = q.From.Add(time.Duration(i*bucket) * time.Second)
	}
	err = sr.read(ctx, func(tx pgx.Tx) error {
		tables, err := collect[string](ctx, tx, sqlMetricTables)
		if err != nil {
			return err
		}
		ans = &SeriesAnswer{From: q.From, To: q.To, Blocks: []Block{}}
		left := MaxSeriesPerCall
		for _, src := range q.Sources {
			for _, mq := range q.Metrics {
				b := Block{Source: src, Metric: mq.Metric, BucketSeconds: bucket, Times: times, Series: []Series{}}
				if slices.Contains(tables, mq.Metric) {
					if err = sr.block(ctx, tx, &b, q, mq, gauges[mq.Metric], n, min(MaxSeriesPerBlock, left)); err != nil {
						return err
					}
					left -= len(b.Series)
				}
				ans.Blocks = append(ans.Blocks, b)
			}
		}
		return nil
	})
	return
}

func (sr *SinkReader) block(ctx context.Context, tx pgx.Tx, b *Block, q SeriesQuery, mq MetricQuery,
	gauges []string, n, limit int) error {
	var t *time.Time
	if err := tx.QueryRow(ctx, fmt.Sprintf(sqlNewest, ident(mq.Metric)), b.Source).Scan(&t); err != nil {
		return err
	}
	b.Newest = utc(t)
	if t == nil {
		return nil
	}
	tags := mq.Tags
	if tags == nil {
		tags = map[string]string{}
	}
	kinds := make([]string, len(mq.Columns))
	for i, c := range mq.Columns {
		kinds[i] = kind(gauges, c)
	}
	rows, err := tx.Query(ctx, fmt.Sprintf(sqlSeries, ident(mq.Metric)), b.Source, q.From, q.To,
		b.BucketSeconds, n, tags, mq.Columns, kinds[0] == KindCounter, max(limit, 1), interval(seedWindow))
	if err != nil {
		return err
	}
	var (
		rn, total, ord, bucket int
		tagData                map[string]any
		rate, avg, mx          *float64
	)
	_, err = pgx.ForEachRow(rows, []any{&rn, &total, &tagData, &ord, &bucket, &rate, &avg, &mx}, func() error {
		b.SeriesTotal = total
		if rn > limit {
			return nil
		}
		if rn > len(b.Series) {
			b.Series = append(b.Series, newSeries(tagData, mq.Columns, kinds, n))
		}
		c := &b.Series[rn-1].Columns[ord-1]
		if c.Kind == KindCounter {
			c.Rate[bucket] = rate
		} else {
			c.Avg[bucket], c.Max[bucket] = avg, mx
		}
		return nil
	})
	b.Truncated = b.SeriesTotal > len(b.Series)
	return err
}

func newSeries(tagData map[string]any, cols, kinds []string, n int) Series {
	s := Series{Tags: make(map[string]string, len(tagData)), Columns: make([]ColumnValues, len(cols))}
	for k, v := range tagData {
		str, ok := v.(string)
		if !ok {
			str = fmt.Sprint(v)
		}
		s.Tags[k] = CutTag(str)
	}
	for i, c := range cols {
		cv := ColumnValues{Name: c, Kind: kinds[i]}
		if cv.Kind == KindCounter {
			cv.Rate = make([]*float64, n)
		} else {
			cv.Avg, cv.Max = make([]*float64, n), make([]*float64, n)
		}
		s.Columns[i] = cv
	}
	return s
}

func (sr *SinkReader) TagText(ctx context.Context, q TagTextQuery) (ans *TagTextAnswer, err error) {
	err = sr.read(ctx, func(tx pgx.Tx) error {
		tables, err := collect[string](ctx, tx, sqlMetricTables)
		if err != nil {
			return err
		}
		if !slices.Contains(tables, q.Metric) {
			return InvalidParameter("unknown metric %q", q.Metric)
		}
		var prefix *string
		if p, ok := strings.CutSuffix(q.Value, CutMark); ok {
			prefix = &p
		}
		ans = &TagTextAnswer{Source: q.Source, Metric: q.Metric, Tag: q.Tag}
		err = tx.QueryRow(ctx, fmt.Sprintf(sqlTagText, ident(q.Metric)), q.Source, q.Tag, q.Value,
			interval(RecentWindow), prefix, MaxTagRunes).Scan(&ans.Text, &ans.Time)
		if errors.Is(err, pgx.ErrNoRows) {
			return InvalidParameter("no value of tag %q in the last 24 hours matches", q.Tag)
		}
		if err != nil {
			return err
		}
		var newest *time.Time
		if err = tx.QueryRow(ctx, fmt.Sprintf(sqlNewest, ident(q.Metric)), q.Source).Scan(&newest); err != nil {
			return err
		}
		ans.Bytes = len(ans.Text)
		ans.Text = capBytes(ans.Text, MaxTagTextBytes)
		ans.Truncated = len(ans.Text) < ans.Bytes
		ans.Time, ans.Newest = ans.Time.UTC(), utc(newest)
		return nil
	})
	return
}

// capBytes cuts s at n bytes, on a rune boundary.
func capBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

func utc(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	u := t.UTC()
	return &u
}
