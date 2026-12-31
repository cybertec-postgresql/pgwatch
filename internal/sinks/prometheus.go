package sinks

import (
	"context"
	"fmt"
	"maps"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/cybertec-postgresql/pgwatch/v6/internal/log"
	"github.com/cybertec-postgresql/pgwatch/v6/internal/metrics"
	"github.com/cybertec-postgresql/pgwatch/v6/internal/sources"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/prometheus/common/model"
)

type PromMetricCache = map[string]map[string]metrics.MeasurementEnvelope // [dbUnique][metric]lastly_fetched_data

// PrometheusWriter is a Prometheus exporter that implements the prometheus.Collector
// interface using the "unchecked collector" pattern (empty Describe method).
//
// Design decisions based on Prometheus exporter guidelines
// (https://prometheus.io/docs/instrumenting/writing_exporters/#collectors):
//
//   - Metrics are collected periodically by reaper and cached in-memory.
//     On scrape, the collector reads a snapshot of the cache
//     and emits fresh NewConstMetric values. The cache is NOT consumed on
//     scrape, so parallel or back-to-back scrapes see the same data until the
//     next Write() updates arrive.
//
//   - This is an "unchecked collector": Describe() sends no descriptors, which
//     tells the Prometheus registry to skip consistency checks. This is necessary
//     because the set of metrics is dynamic (driven by monitored databases and
//     their query results). Safety is ensured by deduplicating metric identities
//     within each Collect() call.
//
//   - Label keys are always sorted lexicographically before building descriptors
//     and label value slices. This guarantees deterministic descriptor identity
//     regardless of Go map iteration order.
type PrometheusWriter struct {
	sync.RWMutex
	logger    log.Logger
	ctx       context.Context
	gauges    map[string]([]string) // map of metric names to their gauge column names
	Namespace string
	Cache     PromMetricCache // [dbUnique][metric]lastly_fetched_data

	// Self-instrumentation metrics
	lastScrapeErrors    prometheus.Gauge
	totalScrapes        prometheus.Counter
	totalScrapeFailures prometheus.Counter

	ownMetricNames map[string]struct{} // gathered once at startup
	clashWarned    sync.Map
}

type promDescMeta struct {
	fqName    string
	help      string
	valueType prometheus.ValueType
}

const promInstanceUpStateMetric = "instance_up"

const promSourceKind = string(sources.SourcePrometheus)

// timestamps older than that will be ignored on the Prom scraper side anyway, so better don't emit at all and just log a notice
const promCacheTTL = time.Minute * time.Duration(10)

func NewPrometheusWriter(ctx context.Context, connstr string) (promw *PrometheusWriter, err error) {
	addr, namespace, found := strings.Cut(connstr, "/")
	if !found || namespace == "" {
		namespace = "pgwatch"
	}
	l := log.GetLogger(ctx).WithField("sink", "prometheus").WithField("address", addr)
	ctx = log.WithLogger(ctx, l)

	promw = &PrometheusWriter{
		ctx:       ctx,
		logger:    l,
		Namespace: namespace,
		Cache:     make(PromMetricCache),
		lastScrapeErrors: prometheus.NewGauge(prometheus.GaugeOpts{
			Namespace: namespace,
			Name:      "exporter_last_scrape_errors",
			Help:      "Last scrape error count for all monitored hosts / metrics",
		}),
		totalScrapes: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: namespace,
			Name:      "exporter_total_scrapes",
			Help:      "Total scrape attempts.",
		}),
		totalScrapeFailures: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: namespace,
			Name:      "exporter_total_scrape_failures",
			Help:      "Number of errors while executing metric queries",
		}),
	}
	promw.ownMetricNames = promw.gatherOwnMetricNames(prometheus.DefaultGatherer)

	if err = prometheus.Register(promw); err != nil {
		return
	}

	promServer := &http.Server{
		Addr: addr,
		Handler: promhttp.HandlerFor(
			prometheus.DefaultGatherer,
			promhttp.HandlerOpts{
				ErrorLog:      promw,
				ErrorHandling: promhttp.ContinueOnError,
			},
		),
	}

	ln, err := net.Listen("tcp", promServer.Addr)
	if err != nil {
		return nil, err
	}

	go func() { log.GetLogger(ctx).Error(promServer.Serve(ln)) }()

	l.Info(`measurements sink is activated`)
	return
}

func (promw *PrometheusWriter) gatherOwnMetricNames(g prometheus.Gatherer) map[string]struct{} {
	self := prometheus.NewRegistry()
	self.MustRegister(promw.lastScrapeErrors, promw.totalScrapes, promw.totalScrapeFailures)
	mfs, err := prometheus.Gatherers{g, self}.Gather()
	if err != nil {
		promw.logger.WithError(err).Warning("own metric names may be incomplete")
	}
	names := make(map[string]struct{}, len(mfs))
	for _, mf := range mfs {
		names[mf.GetName()] = struct{}{}
	}
	return names
}

// Println implements promhttp.Logger
func (promw *PrometheusWriter) Println(v ...any) {
	promw.logger.Errorln(v...)
}

// DefineMetrics is called by reaper on startup and whenever metric definitions change
func (promw *PrometheusWriter) DefineMetrics(metrics *metrics.Metrics) (err error) {
	promw.Lock()
	defer promw.Unlock()
	promw.gauges = make(map[string]([]string))
	for name, m := range metrics.MetricDefs {
		promw.gauges[name] = m.Gauges
	}
	return nil
}

// Write is called by reaper whenever new measurement data arrives
func (promw *PrometheusWriter) Write(msg metrics.MeasurementEnvelope) error {
	if len(msg.Data) == 0 {
		return nil
	}
	if msg.SourceKind == promSourceKind && promw.isOwnMetric(msg.MetricName) {
		if _, warned := promw.clashWarned.LoadOrStore(msg.DBName, struct{}{}); !warned { // once per source
			promw.logger.WithField("source", msg.DBName).WithField("metric", msg.MetricName).
				Warning("dropping scraped families that pgwatch already exposes under the same name")
		}
		promw.InitCacheEntry(msg.DBName) // Collect must not report "no dbs configured"
		return nil
	}
	promw.AddCacheEntry(msg.DBName, msg.MetricName, msg)
	return nil
}

func (promw *PrometheusWriter) isOwnMetric(name string) bool {
	_, ok := promw.ownMetricNames[name]
	return ok
}

// SyncMetric is called by reaper when a metric or monitored source is removed or added,
// allowing the writer to purge or initialize cache entries as needed
func (promw *PrometheusWriter) SyncMetric(sourceName, metricName string, op SyncOp) error {
	switch op {
	case DeleteOp:
		promw.PurgeCacheEntry(sourceName, metricName)
		if metricName == "" { // source removed or reconfigured: warn again
			promw.clashWarned.Delete(sourceName)
		}
	case AddOp:
		promw.InitCacheEntry(sourceName)
	}
	return nil
}

var notSupportedMetrics = map[string]struct{}{
	"change_events":     {}, // fully consist of text columns
	"pgbouncer_stats":   {}, // this and below metrics column names cannot be renamed with tag_ prefix
	"pgbouncer_clients": {},
	"pgpool_processes":  {},
	"pgpool_stats":      {},
}

func (promw *PrometheusWriter) AddCacheEntry(dbUnique, metric string, msgArr metrics.MeasurementEnvelope) { // cache structure: [dbUnique][metric]lastly_fetched_data
	if _, ok := notSupportedMetrics[metric]; ok && msgArr.SourceKind != promSourceKind {
		return // not supported for DB-sourced metrics
	}
	promw.Lock()
	defer promw.Unlock()
	if _, ok := promw.Cache[dbUnique]; !ok {
		promw.Cache[dbUnique] = make(map[string]metrics.MeasurementEnvelope)
	}
	promw.Cache[dbUnique][metric] = msgArr
}

func (promw *PrometheusWriter) InitCacheEntry(dbUnique string) {
	promw.Lock()
	defer promw.Unlock()
	if _, ok := promw.Cache[dbUnique]; !ok {
		promw.Cache[dbUnique] = make(map[string]metrics.MeasurementEnvelope)
	}
}

func (promw *PrometheusWriter) PurgeCacheEntry(dbUnique, metric string) {
	promw.Lock()
	defer promw.Unlock()
	if metric == "" {
		delete(promw.Cache, dbUnique) // whole host removed from config
		return
	}
	delete(promw.Cache[dbUnique], metric)
}

// Describe is intentionally empty to make PrometheusWriter an "unchecked
// collector" per the prometheus.Collector contract
func (promw *PrometheusWriter) Describe(_ chan<- *prometheus.Desc) {
}

// resolvePromFamilies independently selects the first non-empty HELP and first
// concrete TYPE for each fresh family in alphabetical source order.
func resolvePromFamilies(snapshot PromMetricCache, sortedSources []string, cutoff time.Time) map[string]promDescMeta {
	families := make(map[string]promDescMeta)

	for _, db := range sortedSources {
		for _, msg := range snapshot[db] {
			if msg.SourceKind != promSourceKind || len(msg.Data) == 0 {
				continue
			}

			if time.Unix(0, msg.Data.GetEpoch()).Before(cutoff) {
				continue
			}

			meta, found := families[msg.MetricName]
			if !found {
				meta = promDescMeta{
					fqName:    msg.MetricName,
					valueType: prometheus.UntypedValue,
				}
			}

			if meta.help == "" && msg.PromHelp != "" {
				meta.help = msg.PromHelp
			}

			incomingType := promValueType(msg.PromType)
			if meta.valueType == prometheus.UntypedValue &&
				incomingType != prometheus.UntypedValue {
				meta.valueType = incomingType
			}

			families[msg.MetricName] = meta
		}
	}

	for name, meta := range families {
		if meta.help == "" {
			meta.help = name
			families[name] = meta
		}
	}

	return families
}

// Collect implements prometheus.Collector using a snapshot of the metric cache.
func (promw *PrometheusWriter) Collect(ch chan<- prometheus.Metric) {
	promw.totalScrapes.Add(1)
	ch <- promw.totalScrapes

	promw.RLock()
	if len(promw.Cache) == 0 {
		promw.RUnlock()
		promw.logger.Warning("No dbs configured for monitoring. Check config")
		ch <- promw.totalScrapeFailures
		promw.lastScrapeErrors.Set(0)
		ch <- promw.lastScrapeErrors
		return
	}
	snapshot := promw.snapshotCache()
	promw.RUnlock()

	var rows int
	var lastScrapeErrors float64
	t1 := time.Now()

	sortedSources := slices.Sorted(maps.Keys(snapshot))
	cutoff := t1.Add(-promCacheTTL)
	promFamilies := resolvePromFamilies(snapshot, sortedSources, cutoff)

	for _, db := range sortedSources {
		for _, envelope := range snapshot[db] {
			written, errors := promw.WritePromMetrics(envelope, ch, promFamilies)
			lastScrapeErrors += float64(errors)
			rows += written
		}
	}
	promw.logger.WithField("count", rows).WithField("elapsed", time.Since(t1)).Info("measurements written")
	ch <- promw.totalScrapeFailures
	promw.lastScrapeErrors.Set(lastScrapeErrors)
	ch <- promw.lastScrapeErrors
}

// snapshotCache creates a shallow copy of the cache map hierarchy.
// Must be called under at least promw.RLock().
// The MeasurementEnvelope values are not deep-copied because writers always
// replace entire envelopes (never mutate them in place).
func (promw *PrometheusWriter) snapshotCache() PromMetricCache {
	snapshot := make(PromMetricCache, len(promw.Cache))
	for db, metricMap := range promw.Cache {
		snapshot[db] = maps.Clone(metricMap)
	}
	return snapshot
}

// WritePromMetrics converts a MeasurementEnvelope into Prometheus const metrics
// and sends them directly to ch. Returns the count of metrics written and errors encountered.
//
// For prom-sourced envelopes (SourceKind == "prometheus") the original family
// name is used as the fully-qualified metric name with no pgwatch namespace
// prefix, and each measurement's own epoch_ns is used as the timestamp.
// Collect supplies preselected metadata in promFamilies. Callers may pass nil.
// For all other sources the existing namespace+family+field naming and a
// single envelope-level timestamp are applied.
func (promw *PrometheusWriter) WritePromMetrics(msg metrics.MeasurementEnvelope, ch chan<- prometheus.Metric, promFamilies map[string]promDescMeta) (written int, errorCount int) {
	if len(msg.Data) == 0 {
		return
	}

	isPromSource := msg.SourceKind == promSourceKind

	promw.RLock()
	gauges := promw.gauges[msg.MetricName]
	promw.RUnlock()

	// baseEpochTime is used for staleness check and as the per-row timestamp
	// for non-prom sources (all rows in one envelope share the same instant).
	baseEpochTime := time.Unix(0, msg.Data.GetEpoch())
	if baseEpochTime.Before(time.Now().Add(-promCacheTTL)) {
		promw.logger.Debugf("Dropping metric %s:%s cache set due to staleness (>%v)...", msg.DBName, msg.MetricName, promCacheTTL)
		promw.PurgeCacheEntry(msg.DBName, msg.MetricName)
		return
	}

	seen := make(map[string]any)

	// fqName, help and the value type depend only on the field name, and a Desc
	// only on (fqName, help, label keys); both are therefore memoized per
	// envelope instead of being rebuilt for every row.
	metaByField := make(map[string]promDescMeta)
	type descKey struct {
		fqName    string
		labelKeys string
	}
	descs := make(map[descKey]*prometheus.Desc)
	fqNamePrefix := promw.Namespace + "_" + msg.MetricName + "_"

	for _, measurement := range msg.Data {
		var labels map[string]string
		if msg.CustomTags != nil {
			labels = maps.Clone(msg.CustomTags)
		} else {
			labels = make(map[string]string)
		}
		labels["dbname"] = msg.DBName
		fields := make(map[string]float64)

		// Prom-sourced measurements each carry their own timestamp.
		rowEpochTime := baseEpochTime
		for k, v := range measurement {
			if k == metrics.EpochColumnName {
				if isPromSource {
					if ns, ok := v.(int64); ok && ns != 0 {
						rowEpochTime = time.Unix(0, ns)
					}
				}
				continue
			}
			if v == nil || v == "" {
				continue
			}

			if tag, found := strings.CutPrefix(k, metrics.TagPrefix); found {
				labels[tag] = fmt.Sprintf("%v", v)
				continue
			}
			switch t := v.(type) {
			case int:
				fields[k] = float64(t)
			case int32:
				fields[k] = float64(t)
			case int64:
				fields[k] = float64(t)
			case float32:
				fields[k] = float64(t)
			case float64:
				fields[k] = t
			case bool:
				if t {
					fields[k] = 1
				} else {
					fields[k] = 0
				}
			default:
				promw.logger.Debugf("skipping scraping column %s of [%s:%s], unsupported datatype: %v", k, msg.DBName, msg.MetricName, t)
			}
		}

		// Sort label keys for deterministic descriptor identity.
		labelKeys := slices.Sorted(maps.Keys(labels))
		labelValues := make([]string, len(labelKeys))
		for i, k := range labelKeys {
			labelValues[i] = labels[k]
		}
		joinedLabelValues := strings.Join(labelValues, "_")
		// model.SeparatorByte cannot occur in label names.
		joinedLabelKeys := strings.Join(labelKeys, string(model.SeparatorByte))

		for field, value := range fields {
			meta, ok := metaByField[field]
			if !ok {
				if isPromSource {
					// Prom→prom proxy path: ScrapeAll stores exactly one value
					// column per family, named after the family itself. Skip any
					// other numeric column that may appear unexpectedly.
					if field != msg.MetricName {
						continue
					}
					if first, found := promFamilies[field]; found {
						meta = first
					} else {
						meta = promDescMeta{fqName: field, help: msg.PromHelp, valueType: promValueType(msg.PromType)}
						if meta.help == "" {
							meta.help = msg.MetricName
						}
						if promFamilies != nil {
							promFamilies[field] = meta
						}
					}
				} else {
					meta.help = msg.MetricName
					meta.valueType = prometheus.CounterValue
					if msg.MetricName == promInstanceUpStateMetric ||
						len(gauges) > 0 && (gauges[0] == "*" || slices.Contains(gauges, field)) {
						meta.valueType = prometheus.GaugeValue
					}
					if msg.MetricName == promInstanceUpStateMetric {
						meta.fqName = promw.Namespace + "_" + msg.MetricName
					} else {
						meta.fqName = fqNamePrefix + field
					}
				}
				metaByField[field] = meta
			}

			// skip if this exact identity was already emitted in this scrape
			identity := meta.fqName + "_" + joinedLabelValues
			if _, dup := seen[identity]; dup {
				promw.logger.
					WithField("metric", msg.MetricName).
					Warning("duplicate metric identity dropped, prefix differentiating string columns with tag_")
				errorCount++
				continue
			}
			seen[identity] = struct{}{}

			dk := descKey{meta.fqName, joinedLabelKeys}
			desc, ok := descs[dk]
			if !ok {
				desc = prometheus.NewDesc(meta.fqName, meta.help, labelKeys, nil)
				descs[dk] = desc
			}
			m, err := prometheus.NewConstMetric(desc, meta.valueType, value, labelValues...)
			if err != nil {
				promw.logger.Warningf("skipping metric %s of [%s:%s]: %v", meta.fqName, msg.DBName, msg.MetricName, err)
				errorCount++
				continue
			}
			ch <- prometheus.NewMetricWithTimestamp(rowEpochTime, m)
			written++
		}
	}
	return
}

func promValueType(t string) prometheus.ValueType {
	switch model.MetricType(t) {
	case model.MetricTypeGauge:
		return prometheus.GaugeValue
	case model.MetricTypeCounter:
		return prometheus.CounterValue
	default:
		return prometheus.UntypedValue
	}
}
