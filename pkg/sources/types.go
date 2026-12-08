package sources

import (
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"

	"github.com/cybertec-postgresql/pgwatch/v7/pkg/metrics"
	"github.com/jackc/pgx/v5"
)

var ErrSourceNotFound = errors.New("source not found")
var ErrSourceExists = errors.New("source already exists")

// ValidationError reports a source the store refused because one of its fields
// breaks a rule of the store. Message is safe to show to the client; Err keeps
// the underlying store error for the log.
type ValidationError struct {
	Field   string
	Message string
	Err     error
}

func (e *ValidationError) Error() string {
	return e.Message
}

func (e *ValidationError) Unwrap() error {
	return e.Err
}

type Kind string

const (
	SourcePostgres          Kind = "postgres"
	SourcePostgresDiscovery Kind = "postgres-continuous-discovery"
	SourcePgBouncer         Kind = "pgbouncer"
	SourcePgPool            Kind = "pgpool"
	SourcePatroniDiscovery  Kind = "patroni"
	SourcePrometheus        Kind = "prometheus"
)

var Kinds = []Kind{
	SourcePostgres,
	SourcePostgresDiscovery,
	SourcePgBouncer,
	SourcePgPool,
	SourcePatroniDiscovery,
	SourcePrometheus,
}

func (k Kind) IsValid() bool {
	return slices.Contains(Kinds, k)
}

type (

	// Source represents a configuration how to get databases to monitor. It can be a single database,
	// a group of databases in postgres cluster, a group of databases in HA patroni cluster.
	// pgbouncer and pgpool kinds are purely to indicate that the monitored database connection is made
	// through a connection pooler, which supports its own additional metrics. If one is not interested in
	// those additional metrics, it is ok to specify the connection details as a regular postgres source.
	Source struct {
		Name                 string                  `yaml:"name" db:"name"`
		Group                string                  `yaml:"group" db:"group"`
		ConnStr              string                  `yaml:"conn_str" db:"connstr"`
		Metrics              metrics.MetricIntervals `yaml:"custom_metrics" db:"config"`
		MetricsStandby       metrics.MetricIntervals `yaml:"custom_metrics_standby" db:"config_standby"`
		Kind                 Kind                    `yaml:"kind" db:"dbtype"`
		IncludePattern       string                  `yaml:"include_pattern" db:"include_pattern"`
		ExcludePattern       string                  `yaml:"exclude_pattern" db:"exclude_pattern"`
		PresetMetrics        string                  `yaml:"preset_metrics" db:"preset_config"`
		PresetMetricsStandby string                  `yaml:"preset_metrics_standby" db:"preset_config_standby"`
		IsEnabled            bool                    `yaml:"is_enabled" db:"is_enabled"`
		CustomTags           map[string]string       `yaml:"custom_tags" db:"custom_tags"`
		OnlyIfMaster         bool                    `yaml:"only_if_master" db:"only_if_master"`
	}

	Sources []Source
)

func (srcs Sources) Validate() (Sources, error) {
	names := map[string]any{}
	for i := range srcs {
		if _, ok := names[srcs[i].Name]; ok {
			return nil, fmt.Errorf("duplicate source with name '%s' found", srcs[i].Name)
		}
		names[srcs[i].Name] = nil
		switch srcs[i].Kind {
		case "":
			srcs[i].Kind = SourcePostgres
		case "patroni-continuous-discovery", "patroni-namespace-discovery":
			// deprecated, use SourcePatroni
			srcs[i].Kind = SourcePatroniDiscovery
		}
	}
	return srcs, nil
}

func (s *Source) GetDatabaseName() string {
	if c, err := pgx.ParseConfig(s.ConnStr); err == nil {
		return c.Database
	}
	return ""
}

func (s Source) Equal(s2 Source) bool {
	var eq bool
	if s.PresetMetrics != "" || s2.PresetMetrics != "" {
		eq = (s.PresetMetrics == s2.PresetMetrics)
	} else {
		eq = reflect.DeepEqual(s.Metrics, s2.Metrics)
	}

	if s.PresetMetricsStandby != "" || s2.PresetMetricsStandby != "" {
		eq = eq && (s.PresetMetricsStandby == s2.PresetMetricsStandby)
	} else {
		eq = eq && reflect.DeepEqual(s.MetricsStandby, s2.MetricsStandby)
	}

	return eq &&
		s.Name == s2.Name &&
		s.Group == s2.Group &&
		s.ConnStr == s2.ConnStr &&
		s.Kind == s2.Kind &&
		s.IsEnabled == s2.IsEnabled &&
		s.IncludePattern == s2.IncludePattern &&
		s.ExcludePattern == s2.ExcludePattern &&
		s.OnlyIfMaster == s2.OnlyIfMaster &&
		reflect.DeepEqual(s.CustomTags, s2.CustomTags)
}

// MetricIntervals returns the intervals the reaper collects for the source: those of the named
// preset, nil when presets lacks it, or the source's own list when it names none.
func (s Source) MetricIntervals(presets metrics.PresetDefs) (main, standby metrics.MetricIntervals) {
	main, standby = s.Metrics, s.MetricsStandby
	if s.PresetMetrics > "" {
		main = presets[s.PresetMetrics].Metrics
	}
	if s.PresetMetricsStandby > "" {
		standby = presets[s.PresetMetricsStandby].Metrics
	}
	return
}

func (s *Source) Clone() *Source {
	c := new(Source)
	*c = *s
	c.Metrics = maps.Clone(s.Metrics)
	c.MetricsStandby = maps.Clone(s.MetricsStandby)
	c.CustomTags = maps.Clone(s.CustomTags)
	return c
}

type Reader interface {
	GetSources() (Sources, error)
}

type Writer interface {
	WriteSources(Sources) error
	DeleteSource(string) error
	UpdateSource(md Source) error
	CreateSource(md Source) error
}

type ReaderWriter interface {
	Reader
	Writer
}
