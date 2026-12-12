package exporter

import (
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// internalMetrics owns the exporter's built-in self-monitoring metrics and
// dynamic per-server / per-query descriptors.
type internalMetrics struct {
	families         map[string]bool
	up               prometheus.Gauge
	version          prometheus.Gauge
	recovery         prometheus.Gauge
	buildInfo        prometheus.Gauge
	exporterUp       prometheus.Gauge
	exporterUptime   prometheus.Gauge
	lastScrapeTime   prometheus.Gauge
	scrapeDuration   prometheus.Gauge
	scrapeTotalCount prometheus.Counter
	scrapeErrorCount prometheus.Counter

	// Dynamic series are emitted as const metrics on each scrape to avoid
	// GaugeVec Reset() overhead and stale series across discovery/reloads.
	serverScrapeDurationDesc     *prometheus.Desc
	serverScrapeTotalSecondsDesc *prometheus.Desc
	serverScrapeTotalCountDesc   *prometheus.Desc
	serverScrapeErrorCountDesc   *prometheus.Desc

	queryCacheTTLDesc                 *prometheus.Desc
	queryScrapeTotalCountDesc         *prometheus.Desc
	queryScrapeErrorCountDesc         *prometheus.Desc
	queryScrapePredicateSkipCountDesc *prometheus.Desc
	queryScrapeDurationDesc           *prometheus.Desc
	queryScrapeMetricCountDesc        *prometheus.Desc
	queryScrapeHitCountDesc           *prometheus.Desc
}

func newInternalMetrics(namespace string, constLabels prometheus.Labels) *internalMetrics {
	m := &internalMetrics{families: make(map[string]bool)}
	// Derive the reserved names from the same descriptors we publish.
	family := func(subsystem, name string) string {
		full := prometheus.BuildFQName(namespace, subsystem, name)
		m.families[full] = true
		return full
	}
	gauge := func(subsystem, name, help string) prometheus.Gauge {
		return prometheus.NewGauge(prometheus.GaugeOpts{
			Name: family(subsystem, name), Help: help, ConstLabels: constLabels,
		})
	}
	counter := func(subsystem, name, help string) prometheus.Counter {
		return prometheus.NewCounter(prometheus.CounterOpts{
			Name: family(subsystem, name), Help: help, ConstLabels: constLabels,
		})
	}
	desc := func(subsystem, name, help string, labels ...string) *prometheus.Desc {
		return prometheus.NewDesc(family(subsystem, name), help, labels, constLabels)
	}

	m.up = gauge("", "up", "last scrape was able to connect to the server: 1 for yes, 0 for no")
	m.version = gauge("", "version", "server version number")
	m.recovery = gauge("", "in_recovery", "server is in recovery mode? 1 for yes 0 for no")

	buildInfoLabels := prometheus.Labels{
		"version":   Version,
		"revision":  Revision,
		"branch":    Branch,
		"builddate": BuildDate,
		"goversion": GoVersion,
		"goos":      GOOS,
		"goarch":    GOARCH,
	}
	for k, v := range constLabels {
		if _, reserved := buildInfoLabels[k]; !reserved {
			buildInfoLabels[k] = v
		}
	}
	m.buildInfo = prometheus.NewGauge(prometheus.GaugeOpts{
		Name:        family("exporter", "build_info"),
		Help:        "A metric with a constant '1' value labeled with version, revision, branch, goversion, builddate, goos, and goarch from which pg_exporter was built.",
		ConstLabels: buildInfoLabels,
	})
	m.buildInfo.Set(1)

	m.exporterUp = gauge("exporter", "up", "always be 1 if your could retrieve metrics")
	m.exporterUp.Set(1)
	m.exporterUptime = gauge("exporter", "uptime", "seconds since exporter primary server inited")
	m.scrapeTotalCount = counter("exporter", "scrape_total_count", "times exporter was scraped for metrics")
	m.scrapeErrorCount = counter("exporter", "scrape_error_count", "times exporter was scraped for metrics and failed")
	m.scrapeDuration = gauge("exporter", "scrape_duration", "seconds exporter spending on scraping")
	m.lastScrapeTime = gauge("exporter", "last_scrape_time", "last scrape timestamp")

	m.serverScrapeDurationDesc = desc("exporter_server", "scrape_duration", "seconds exporter server spending on scraping last scrape", "datname")
	m.serverScrapeTotalSecondsDesc = desc("exporter_server", "scrape_total_seconds", "cumulative total seconds exporter server spending on scraping", "datname")
	m.serverScrapeTotalCountDesc = desc("exporter_server", "scrape_total_count", "times exporter server was scraped for metrics", "datname")
	m.serverScrapeErrorCountDesc = desc("exporter_server", "scrape_error_count", "cumulative times exporter server scrape failed (fatal scrape failures only)", "datname")

	m.queryCacheTTLDesc = desc("exporter_query", "cache_ttl", "times to live of query cache", "datname", "query")
	m.queryScrapeTotalCountDesc = desc("exporter_query", "scrape_total_count", "times exporter server was scraped for metrics", "datname", "query")
	m.queryScrapeErrorCountDesc = desc("exporter_query", "scrape_error_count", "times the query failed", "datname", "query")
	m.queryScrapePredicateSkipCountDesc = desc("exporter_query", "scrape_predicate_skip_count", "times the query was skipped due to a predicate returning false", "datname", "query")
	m.queryScrapeDurationDesc = desc("exporter_query", "scrape_duration", "seconds query spending on scraping", "datname", "query")
	m.queryScrapeMetricCountDesc = desc("exporter_query", "scrape_metric_count", "numbers of metrics been scraped from this query", "datname", "query")
	m.queryScrapeHitCountDesc = desc("exporter_query", "scrape_hit_count", "numbers been scraped from this query", "datname", "query")

	return m
}

func (m *internalMetrics) recordScrape(begin, done time.Time, version int, up, recovery, interrupted bool, uptime float64) {
	m.lastScrapeTime.Set(float64(done.Unix()))
	m.scrapeDuration.Set(done.Sub(begin).Seconds())
	m.version.Set(float64(version))
	if up {
		m.up.Set(1)
		if recovery {
			m.recovery.Set(1)
		} else {
			m.recovery.Set(0)
		}
	} else {
		m.up.Set(0)
		if !interrupted {
			m.scrapeErrorCount.Add(1)
		}
	}
	m.exporterUptime.Set(uptime)
}

func (m *internalMetrics) collect(ch chan<- prometheus.Metric, servers []*Server) {
	for _, s := range servers {
		if s == nil {
			continue
		}
		snap := s.snapshotStats()
		emitConstMetric(ch, m.serverScrapeDurationDesc, prometheus.GaugeValue, snap.scrapeDur, snap.datname)
		emitConstMetric(ch, m.serverScrapeTotalSecondsDesc, prometheus.GaugeValue, snap.totalSeconds, snap.datname)
		emitConstMetric(ch, m.serverScrapeTotalCountDesc, prometheus.GaugeValue, snap.totalCount, snap.datname)
		emitConstMetric(ch, m.serverScrapeErrorCountDesc, prometheus.GaugeValue, snap.errorCount, snap.datname)

		for _, q := range snap.queries {
			emitConstMetric(ch, m.queryCacheTTLDesc, prometheus.GaugeValue, q.cacheTTL, snap.datname, q.name)
			emitConstMetric(ch, m.queryScrapeTotalCountDesc, prometheus.GaugeValue, q.totalCount, snap.datname, q.name)
			emitConstMetric(ch, m.queryScrapeHitCountDesc, prometheus.GaugeValue, q.hitCount, snap.datname, q.name)
			emitConstMetric(ch, m.queryScrapeErrorCountDesc, prometheus.GaugeValue, q.errorCount, snap.datname, q.name)
			if q.hasPredicate {
				emitConstMetric(ch, m.queryScrapePredicateSkipCountDesc, prometheus.GaugeValue, q.predicateSkipCount, snap.datname, q.name)
			}
			emitConstMetric(ch, m.queryScrapeMetricCountDesc, prometheus.GaugeValue, q.metricCount, snap.datname, q.name)
			emitConstMetric(ch, m.queryScrapeDurationDesc, prometheus.GaugeValue, q.duration, snap.datname, q.name)
		}
	}

	ch <- m.up
	ch <- m.version
	ch <- m.recovery
	ch <- m.buildInfo
	ch <- m.exporterUp
	ch <- m.exporterUptime
	ch <- m.lastScrapeTime
	ch <- m.scrapeTotalCount
	ch <- m.scrapeErrorCount
	ch <- m.scrapeDuration
}

func emitConstMetric(ch chan<- prometheus.Metric, desc *prometheus.Desc, valueType prometheus.ValueType, value float64, labelValues ...string) {
	metric, err := prometheus.NewConstMetric(desc, valueType, value, labelValues...)
	if err != nil {
		logWarnf("skip invalid internal metric %s: %v", desc.String(), err)
		return
	}
	ch <- metric
}
