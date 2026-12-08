package sources_test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cybertec-postgresql/pgwatch/v7/internal/testutil"
	"github.com/cybertec-postgresql/pgwatch/v7/pkg/metrics"
	"github.com/cybertec-postgresql/pgwatch/v7/pkg/sources"
)

// TestPostgresStoreRejectsInvalidSources checks that every constraint of
// pgwatch.source comes back as a ValidationError naming the field, and that a
// preset still used by a source cannot be deleted.
func TestPostgresStoreRejectsInvalidSources(t *testing.T) {
	ctx := context.Background()
	pgContainer, tearDown, err := testutil.SetupPostgresContainer()
	require.NoError(t, err)
	defer tearDown()
	connStr, err := pgContainer.ConnectionString(ctx, "sslmode=disable")
	require.NoError(t, err)

	mrw, err := metrics.NewPostgresMetricReaderWriter(ctx, connStr)
	require.NoError(t, err)
	srw, err := sources.NewPostgresSourcesReaderWriter(ctx, connStr)
	require.NoError(t, err)

	require.NoError(t, mrw.CreatePreset("p1", metrics.Preset{Description: "test", Metrics: metrics.MetricIntervals{"cpu": 60}}))

	valid := func(name string) sources.Source {
		return sources.Source{
			Name:          name,
			Group:         "default",
			Kind:          sources.SourcePostgres,
			ConnStr:       "postgresql://localhost/db",
			PresetMetrics: "p1",
			IsEnabled:     true,
		}
	}

	cases := []struct {
		name   string
		modify func(*sources.Source)
		field  string
		msg    string
	}{
		{"empty group", func(s *sources.Source) { s.Group = "" }, "Group", `group must match \w+`},
		{"unknown kind", func(s *sources.Source) { s.Kind = "oracle" }, "Kind",
			"kind must be one of postgres, postgres-continuous-discovery, pgbouncer, pgpool, patroni, prometheus"},
		{"preset and custom metrics", func(s *sources.Source) { s.Metrics = metrics.MetricIntervals{"cpu": 60} }, "PresetMetrics",
			"set exactly one of PresetMetrics or Metrics"},
		{"neither preset nor custom metrics", func(s *sources.Source) { s.PresetMetrics = "" }, "PresetMetrics",
			"set exactly one of PresetMetrics or Metrics"},
		{"standby preset and standby custom metrics", func(s *sources.Source) {
			s.PresetMetricsStandby = "p1"
			s.MetricsStandby = metrics.MetricIntervals{"cpu": 60}
		}, "PresetMetricsStandby", "set at most one of PresetMetricsStandby or MetricsStandby"},
		{"unknown preset", func(s *sources.Source) { s.PresetMetrics = "nope" }, "PresetMetrics", "unknown preset nope"},
		{"unknown standby preset", func(s *sources.Source) { s.PresetMetricsStandby = "nope" }, "PresetMetricsStandby", "unknown preset nope"},
	}

	writes := []struct {
		name  string
		write func(sources.Source) error
	}{
		{"create", srw.CreateSource},
		{"update", srw.UpdateSource},
	}

	for _, w := range writes {
		for _, c := range cases {
			t.Run(w.name+" "+c.name, func(t *testing.T) {
				src := valid("bad-" + w.name)
				c.modify(&src)

				err := w.write(src)

				vErr, ok := errors.AsType[*sources.ValidationError](err)
				require.True(t, ok, "want ValidationError, got %v", err)
				assert.Equal(t, c.field, vErr.Field)
				assert.Equal(t, c.msg, vErr.Error())
				assert.NotNil(t, vErr.Unwrap(), "the driver error stays available for the log")

				srcs, err := srw.GetSources()
				require.NoError(t, err)
				for _, s := range srcs {
					assert.NotEqual(t, src.Name, s.Name, "a refused source must not be stored")
				}
			})
		}
	}

	t.Run("preset used by a source cannot be deleted", func(t *testing.T) {
		require.NoError(t, srw.CreateSource(valid("uses-p1")))

		err := mrw.DeletePreset("p1")
		assert.ErrorIs(t, err, metrics.ErrPresetInUse)

		m, err := mrw.GetMetrics()
		require.NoError(t, err)
		assert.Contains(t, m.PresetDefs, "p1")
		srcs, err := srw.GetSources()
		require.NoError(t, err)
		assert.Len(t, srcs, 1)
	})
}
