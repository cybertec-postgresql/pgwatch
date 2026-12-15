package mcp

import (
	"context"
	"strings"
	"time"
	"unicode"
)

// Reader answers the base tools. The arguments it gets have passed the checks
// of the tools; it reports an unknown source or metric with an *Error.
//
// Experimental: the interface may still change.
type Reader interface {
	ListSources(ctx context.Context) (*SourcesAnswer, error)
	ListMetrics(ctx context.Context, sources []string) (*MetricsAnswer, error)
	Series(ctx context.Context, q SeriesQuery) (*SeriesAnswer, error)
	TagText(ctx context.Context, q TagTextQuery) (*TagTextAnswer, error)
}

type (
	SourcesAnswer struct {
		Sources []SourceInfo `json:"sources"`
	}

	SourceInfo struct {
		Name       string     `json:"name"`
		Configured bool       `json:"configured"`
		Monitored  bool       `json:"monitored"`
		HasData    bool       `json:"has_data"`
		Newest     *time.Time `json:"newest"`
	}

	MetricsAnswer struct {
		Sources []SourceMetrics `json:"sources"`
	}

	SourceMetrics struct {
		Source  string       `json:"source"`
		Metrics []MetricInfo `json:"metrics"`
	}

	MetricInfo struct {
		Name    string       `json:"name"`
		Newest  *time.Time   `json:"newest"`
		Columns []ColumnInfo `json:"columns"`
		TagKeys []string     `json:"tag_keys"`
	}

	ColumnInfo struct {
		Name string `json:"name"`
		Kind string `json:"kind"` // KindCounter or KindGauge
	}

	SeriesQuery struct {
		Sources []string      `json:"sources"`
		Metrics []MetricQuery `json:"metrics"`
		From    time.Time     `json:"from"`
		To      time.Time     `json:"to"`
	}

	MetricQuery struct {
		Metric  string            `json:"metric"`
		Columns []string          `json:"columns"`
		Tags    map[string]string `json:"tags,omitempty"`
	}

	SeriesAnswer struct {
		From   time.Time `json:"from"`
		To     time.Time `json:"to"`
		Blocks []Block   `json:"blocks"`
	}

	Block struct {
		Source        string      `json:"source"`
		Metric        string      `json:"metric"`
		BucketSeconds int         `json:"bucket_seconds"`
		Times         []time.Time `json:"times"`
		Series        []Series    `json:"series"`
		SeriesTotal   int         `json:"series_total"`
		Truncated     bool        `json:"truncated"`
		Newest        *time.Time  `json:"newest"`
	}

	Series struct {
		Tags    map[string]string `json:"tags"`
		Columns []ColumnValues    `json:"columns"`
	}

	// ColumnValues holds one value per bucket, null where the bucket is empty:
	// Rate for a counter, Avg and Max for a gauge.
	ColumnValues struct {
		Name string     `json:"name"`
		Kind string     `json:"kind"`
		Rate []*float64 `json:"rate,omitempty"`
		Avg  []*float64 `json:"avg,omitempty"`
		Max  []*float64 `json:"max,omitempty"`
	}

	TagTextQuery struct {
		Source string `json:"source"`
		Metric string `json:"metric"`
		Tag    string `json:"tag"`
		Value  string `json:"value"`
	}

	TagTextAnswer struct {
		Source    string     `json:"source"`
		Metric    string     `json:"metric"`
		Tag       string     `json:"tag"`
		Text      string     `json:"text"`
		Bytes     int        `json:"bytes"`     // length of the stored value
		Truncated bool       `json:"truncated"` // Text holds the first MaxTagTextBytes
		Time      time.Time  `json:"time"`      // of the measurement Text was read from
		Newest    *time.Time `json:"newest"`
	}
)

const (
	KindCounter = "counter"
	KindGauge   = "gauge"
)

// Limits of the answers.
const (
	MaxBuckets         = 60
	MaxSeriesPerBlock  = 20
	MaxSeriesPerCall   = 40
	MaxTagRunes        = 64
	MaxTagTextBytes    = 4 << 10
	MaxSources         = 10
	MaxMetrics         = 4
	MaxColumns         = 6
	MinRange           = time.Minute
	MaxRange           = 16 * 24 * time.Hour
	RecentWindow       = 24 * time.Hour
	seedWindow         = time.Hour // samples before from that seed the first rate
	statementTimeoutMs = 8000
)

// CutMark ends a tag value that CutTag has cut.
const CutMark = "…"

// CutTag removes control characters from v and, when it is longer than
// MaxTagRunes, cuts it to MaxTagRunes characters ending in CutMark.
func CutTag(v string) string {
	v = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, v)
	if r := []rune(v); len(r) > MaxTagRunes {
		return string(r[:MaxTagRunes-1]) + CutMark
	}
	return v
}

// Grid returns the bucket width in whole seconds and the number of buckets for
// the range, at most MaxBuckets.
func Grid(from, to time.Time) (bucketSeconds, n int) {
	secs := int(to.Sub(from).Seconds())
	bucketSeconds = max(1, (secs+MaxBuckets-1)/MaxBuckets)
	n = (secs + bucketSeconds - 1) / bucketSeconds
	return
}

// IsGauge reports whether column is a gauge under the gauges list of a metric
// definition.
func IsGauge(gauges []string, column string) bool {
	for _, g := range gauges {
		if g == "*" || g == column {
			return true
		}
	}
	return false
}
