package sinks

import (
	"testing"

	"github.com/cybertec-postgresql/pgwatch/v7/internal/testutil"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"
)

// The PostgreSQL sink layout is a public contract, stable within a major version.
// A change to it must update the golden values below in the same pull request.

const layoutProbeMetric = "layout_probe"

var (
	layoutSchemas = []string{"admin", "public", "subpartitions"}

	layoutAdminColumns = map[string][]string{
		"storage_schema_type": {
			"schema_type text NOT NULL",
			"initialized_on timestamp with time zone NOT NULL",
		},
		"all_distinct_dbname_metrics": {
			"dbname text NOT NULL",
			"metric text NOT NULL",
			"created_on timestamp with time zone NOT NULL",
		},
		"config": {
			"key text NOT NULL",
			"value text NOT NULL",
			"created_on timestamp with time zone NOT NULL",
			"last_modified_on timestamp with time zone",
		},
		"metrics_template": layoutMetricColumns,
		"migration": {
			"id bigint NOT NULL",
			"version text NOT NULL",
		},
	}

	layoutAdminConstraints = map[string][]string{
		"storage_schema_type":         {"CHECK ((schema_type = ANY (ARRAY['postgres'::text, 'timescale'::text])))"},
		"all_distinct_dbname_metrics": {"PRIMARY KEY (dbname, metric)"},
		"config":                      {"PRIMARY KEY (key)"},
		"metrics_template":            {"CHECK (false)"},
		"migration":                   {"PRIMARY KEY (id)"},
	}

	layoutMetricColumns = []string{
		"time timestamp with time zone NOT NULL",
		"dbname text NOT NULL",
		"data jsonb NOT NULL",
		"tag_data jsonb",
	}
)

type sinkLayout struct {
	SchemaType       string
	Schemas          []string
	AdminColumns     map[string][]string
	AdminConstraints map[string][]string // primary keys and checks
	MetricColumn     []string
	MetricNote       string
	PartitionKey     string   // storage type postgres
	Dimensions       []string // storage type timescale
}

func goldenSinkLayout(schemaType string) sinkLayout {
	l := sinkLayout{
		SchemaType:       schemaType,
		Schemas:          layoutSchemas,
		AdminColumns:     layoutAdminColumns,
		AdminConstraints: layoutAdminConstraints,
		MetricColumn:     layoutMetricColumns,
		MetricNote:       "pgwatch-generated-metric-lvl",
	}
	if schemaType == "timescale" {
		l.Dimensions = []string{"time"}
	} else {
		l.PartitionKey = `RANGE ("time")`
	}
	return l
}

// readSinkLayout reads the contract objects only, so compatible changes do not fail the test.
func readSinkLayout(t *testing.T, conn *pgx.Conn) sinkLayout {
	t.Helper()
	r := require.New(t)
	var l sinkLayout

	r.NoError(conn.QueryRow(ctx, `SELECT schema_type FROM admin.storage_schema_type`).Scan(&l.SchemaType))

	r.NoError(conn.QueryRow(ctx,
		`SELECT array_agg(nspname::text ORDER BY nspname) FROM pg_namespace WHERE nspname = ANY($1)`,
		layoutSchemas).Scan(&l.Schemas))

	columns := func(schema, table string) (cols []string) {
		rows, err := conn.Query(ctx, `SELECT a.attname || ' ' || format_type(a.atttypid, a.atttypmod)
				|| CASE WHEN a.attnotnull THEN ' NOT NULL' ELSE '' END
			FROM pg_attribute a
			WHERE a.attrelid = format('%I.%I', $1::text, $2::text)::regclass AND a.attnum > 0 AND NOT a.attisdropped
			ORDER BY a.attnum`, schema, table)
		r.NoError(err)
		cols, err = pgx.CollectRows(rows, pgx.RowTo[string])
		r.NoError(err)
		return
	}

	l.AdminColumns = make(map[string][]string)
	tables := make([]string, 0, len(layoutAdminColumns))
	for table := range layoutAdminColumns {
		l.AdminColumns[table] = columns("admin", table)
		tables = append(tables, table)
	}
	l.MetricColumn = columns("public", layoutProbeMetric)

	l.AdminConstraints = make(map[string][]string)
	rows, err := conn.Query(ctx, `SELECT c.relname::text, pg_get_constraintdef(k.oid)
		FROM pg_constraint k JOIN pg_class c ON c.oid = k.conrelid
		WHERE k.contype IN ('p', 'c') AND c.relnamespace = 'admin'::regnamespace AND c.relname = ANY($1)
		ORDER BY 1, 2`, tables)
	r.NoError(err)
	for rows.Next() {
		var table, def string
		r.NoError(rows.Scan(&table, &def))
		l.AdminConstraints[table] = append(l.AdminConstraints[table], def)
	}
	r.NoError(rows.Err())

	r.NoError(conn.QueryRow(ctx,
		`SELECT obj_description(format('public.%I', $1::text)::regclass, 'pg_class'),
			coalesce(pg_get_partkeydef(format('public.%I', $1::text)::regclass), '')`,
		layoutProbeMetric).Scan(&l.MetricNote, &l.PartitionKey))

	if l.SchemaType == "timescale" {
		rows, err = conn.Query(ctx, `SELECT column_name::text FROM timescaledb_information.dimensions
			WHERE hypertable_schema = 'public' AND hypertable_name = $1`, layoutProbeMetric)
		r.NoError(err)
		l.Dimensions, err = pgx.CollectRows(rows, pgx.RowTo[string])
		r.NoError(err)
	}
	return l
}

// assertSinkLayout bootstraps an empty sink and compares it with the golden layout.
// With migrate, the probe table exists before the full migration chain runs, so
// migrations that rewrite metric tables are covered too.
func assertSinkLayout(t *testing.T, connStr, schemaType string, migrate bool) {
	t.Helper()
	r := require.New(t)

	mig, err := NewPostgresSinkMigrator(ctx, connStr)
	r.NoError(err)
	pgw := mig.(*PostgresWriter)
	defer pgw.sinkDb.Close()
	conn, err := pgx.Connect(ctx, connStr)
	r.NoError(err)
	defer conn.Close(ctx)

	if migrate {
		simulatePreV6Migration(t, conn)
		if schemaType == "timescale" {
			r.NoError(pgw.EnsureMetricDummy(layoutProbeMetric))
		} else {
			oldSchemaMetricTable(t, conn, layoutProbeMetric) // pre-01409 layout
		}
		r.NoError(mig.Migrate())
	}
	r.NoError(pgw.EnsureMetricDummy(layoutProbeMetric))

	r.Equal(goldenSinkLayout(schemaType), readSinkLayout(t, conn))
}

func postgresConnStr(t *testing.T) string {
	pgContainer, tearDown, err := testutil.SetupPostgresContainer()
	require.NoError(t, err)
	t.Cleanup(tearDown)
	connStr, err := pgContainer.ConnectionString(ctx, "sslmode=disable")
	require.NoError(t, err)
	return connStr
}

func timescaleConnStr(t *testing.T) string {
	tsContainer, tearDown, err := testutil.SetupTimescaleContainer()
	require.NoError(t, err)
	t.Cleanup(tearDown)
	connStr, err := tsContainer.ConnectionString(ctx, "sslmode=disable")
	require.NoError(t, err)
	conn, err := pgx.Connect(ctx, connStr)
	require.NoError(t, err)
	defer conn.Close(ctx)
	// the extension must exist before bootstrap so admin.storage_schema_type becomes 'timescale'
	_, err = conn.Exec(ctx, `CREATE EXTENSION IF NOT EXISTS timescaledb`)
	require.NoError(t, err)
	return connStr
}

func TestSinkLayout_Postgres(t *testing.T) {
	assertSinkLayout(t, postgresConnStr(t), "postgres", false)
}

func TestSinkLayout_Timescale(t *testing.T) {
	assertSinkLayout(t, timescaleConnStr(t), "timescale", false)
}

func TestSinkLayout_PostgresAfterMigrate(t *testing.T) {
	assertSinkLayout(t, postgresConnStr(t), "postgres", true)
}

func TestSinkLayout_TimescaleAfterMigrate(t *testing.T) {
	assertSinkLayout(t, timescaleConnStr(t), "timescale", true)
}
