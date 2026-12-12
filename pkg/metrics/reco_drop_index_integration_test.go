package metrics_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/cybertec-postgresql/pgwatch/v7/internal/testutil"
	"github.com/cybertec-postgresql/pgwatch/v7/pkg/metrics"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"
)

type dropIndexRow struct {
	issue, object, table, state, leftover, kind string
	affected                                    int
}

func TestRecoDropIndexAgainstPostgres(t *testing.T) {
	ctx := context.Background()
	pgContainer, tearDown, err := testutil.SetupPostgresContainer()
	require.NoError(t, err)
	defer tearDown()

	connStr, err := pgContainer.ConnectionString(ctx, "sslmode=disable")
	require.NoError(t, err)
	connect := func() *pgx.Conn {
		c, err := pgx.Connect(ctx, connStr)
		require.NoError(t, err)
		t.Cleanup(func() { _ = c.Close(ctx) })
		return c
	}
	conn, holder, builder := connect(), connect(), connect()
	exec := func(c *pgx.Conn, sql string) {
		_, err := c.Exec(ctx, sql)
		require.NoError(t, err, sql)
	}

	sql := metrics.GetDefaultMetrics().MetricDefs["reco_drop_index"].SQLs[14]
	require.NotEmpty(t, sql)
	sql = strings.TrimSuffix(strings.TrimSpace(sql), ";")

	collect := func() map[string]dropIndexRow {
		rows, err := conn.Query(ctx, `select tag_issue_type, coalesce(tag_object_name, ''), tag_table_full_name,
			tag_index_state, tag_reindex_leftover, tag_constraint_kind, affected_count from (`+sql+`) x`)
		require.NoError(t, err)
		defer rows.Close()
		out := map[string]dropIndexRow{}
		for rows.Next() {
			var r dropIndexRow
			require.NoError(t, rows.Scan(&r.issue, &r.object, &r.table, &r.state, &r.leftover, &r.kind, &r.affected))
			if r.issue != "invalid" { // AC-009
				require.Empty(t, r.state+r.leftover+r.kind, r)
			}
			key := r.object
			if r.issue == "duplicate" {
				key = "duplicate " + r.table
			}
			out[key] = r
		}
		require.NoError(t, rows.Err())
		return out
	}
	waitFor := func(query string) {
		for range 100 {
			var ok bool
			require.NoError(t, conn.QueryRow(ctx, query).Scan(&ok))
			if ok {
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for: %s", query)
	}
	// startBuild runs ddl in the builder session; it blocks behind the holder until cancelBuild
	startBuild := func(ddl string) (cancelBuild func()) {
		done := make(chan error, 1)
		go func() {
			_, err := builder.Exec(ctx, ddl)
			done <- err
		}()
		return func() {
			_, err := conn.Exec(ctx, "select pg_cancel_backend($1)", builder.PgConn().PID())
			require.NoError(t, err)
			require.Error(t, <-done)
		}
	}
	const buildListed = `select exists (select from pg_stat_progress_create_index where datname = current_database())`

	exec(conn, `create table t (id int, x int, y int);
		insert into t select g, g, g from generate_series(1, 1000) g;
		create table u (a int, b int);
		create index u_a on u (a);
		create index u_b on u (b);
		insert into u select g, g from generate_series(1, 1000) g;`)
	exec(holder, "begin")
	exec(holder, "insert into t values (0, 0, 0); insert into u values (0, 0)")

	// AC-001
	cancel := startBuild("create index concurrently t_x on t (x)")
	waitFor(buildListed)
	got := collect()
	require.NotContains(t, got, "public.t_x")
	require.NotContains(t, got, "duplicate public.t")

	// AC-003
	cancel()
	require.Equal(t, dropIndexRow{"invalid", "public.t_x", "public.t", "not_ready", "", "", 1}, collect()["public.t_x"])

	// AC-002
	cancel = startBuild("reindex table concurrently u")
	waitFor(buildListed + ` and (select count(*) = 2 from pg_class where relname like 'u\__\_ccnew')`)
	got = collect()
	require.NotContains(t, got, "public.u_a_ccnew")
	require.NotContains(t, got, "public.u_b_ccnew")

	// AC-005: the copies are leftovers, the originals stay valid
	cancel()
	got = collect()
	for _, idx := range []string{"u_a", "u_b"} {
		require.Equal(t, "ccnew", got["public."+idx+"_ccnew"].leftover)
		require.NotContains(t, got, "public."+idx)
	}

	// AC-007
	exec(builder, "set track_activities = off")
	cancel = startBuild("create index concurrently t_z on t (y)")
	waitFor(`select exists (select from pg_class where relname = 't_z')`)
	require.Equal(t, "invalid", collect()["public.t_z"].issue)
	cancel()
	exec(builder, "reset track_activities")
	exec(holder, "rollback")

	// AC-004
	exec(conn, "create table w (id int); insert into w values (1), (1)")
	_, err = conn.Exec(ctx, "create unique index concurrently t_id_ccnew2 on w (id)")
	require.Error(t, err)
	r := collect()["public.t_id_ccnew2"]
	require.Equal(t, "ccnew", r.leftover)
	require.Equal(t, "unique", r.kind)

	// AC-006
	exec(conn, `create table v (a int); create index v_a on v (a);
		update pg_index set indisvalid = false where indexrelid = 'v_a'::regclass`)
	require.Equal(t, "not_valid", collect()["public.v_a"].state)
	exec(conn, "update pg_index set indisready = false, indislive = false where indexrelid = 'v_a'::regclass")
	require.Equal(t, "not_live", collect()["public.v_a"].state)

	// AC-008
	exec(conn, `create table d (a int); create index d_a on d (a); create index d_b on d (a);
		update pg_index set indisvalid = false where indexrelid = 'd_b'::regclass`)
	got = collect()
	require.Equal(t, "invalid", got["public.d_b"].issue)
	require.NotContains(t, got, "duplicate public.d")

	// AC-009: collect checks the new tags are empty on every non-invalid row
	exec(conn, "create table e (a int); create index e_a on e (a); create index e_b on e (a)")
	require.Equal(t, 2, collect()["duplicate public.e"].affected)

	// the table name of a duplicate group does not depend on search_path
	exec(conn, `create schema app; create table app."E t" (a int);
		create index on app."E t" (a); create index on app."E t" (a)`)
	require.Equal(t, 2, collect()[`duplicate app."E t"`].affected)
}
