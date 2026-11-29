package sources_test

import (
	"reflect"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/cybertec-postgresql/pgwatch/v7/pkg/metrics"
	"github.com/cybertec-postgresql/pgwatch/v7/pkg/sources"
)

func TestSource_MetricIntervals(t *testing.T) {
	presets := metrics.PresetDefs{
		"basic":   {Metrics: metrics.MetricIntervals{"db_size": 60}},
		"standby": {Metrics: metrics.MetricIntervals{"replication": 30}},
	}
	own := metrics.MetricIntervals{"wal": 10}
	ownStandby := metrics.MetricIntervals{"lag": 5}

	tests := []struct {
		name        string
		src         sources.Source
		main, stdby metrics.MetricIntervals
	}{
		{"known presets",
			sources.Source{PresetMetrics: "basic", PresetMetricsStandby: "standby", Metrics: own, MetricsStandby: ownStandby},
			presets["basic"].Metrics, presets["standby"].Metrics},
		{"unknown presets",
			sources.Source{PresetMetrics: "nope", PresetMetricsStandby: "nope", Metrics: own, MetricsStandby: ownStandby},
			nil, nil},
		{"no presets",
			sources.Source{Metrics: own, MetricsStandby: ownStandby},
			own, ownStandby},
		{"lists resolve independently",
			sources.Source{PresetMetrics: "basic", MetricsStandby: ownStandby},
			presets["basic"].Metrics, ownStandby},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			main, standby := tt.src.MetricIntervals(presets)
			assert.Equal(t, tt.main, main)
			assert.Equal(t, tt.stdby, standby)
		})
	}
}

func TestResolvedName(t *testing.T) {
	assert.Equal(t, "a_b", sources.ResolvedName("a", "b"))
	assert.Equal(t, "a_s_m_d", sources.ResolvedName("a", "s", "m", "d"))
	assert.Equal(t, "a", sources.ResolvedName("a"))
}

func TestDefaultRefresh(t *testing.T) {
	f, ok := reflect.TypeFor[sources.CmdOpts]().FieldByName("Refresh")
	assert.True(t, ok)
	secs, err := strconv.Atoi(f.Tag.Get("default"))
	assert.NoError(t, err)
	assert.Equal(t, time.Duration(secs)*time.Second, sources.DefaultRefresh)
}
