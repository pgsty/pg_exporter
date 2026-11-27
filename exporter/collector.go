package exporter

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

type predicateCacheEntry struct {
	at   time.Time
	pass bool
}

type histogramMetricDescriptors struct {
	bucket *prometheus.Desc
	count  *prometheus.Desc
	sum    *prometheus.Desc
}

// histogramAccumulator holds one SQL result-set snapshot for one histogram
// column and one dynamic label tuple.
type histogramAccumulator struct {
	column *Column
	labels []string
	counts []uint64 // non-cumulative counts; last element is +Inf
	count  uint64
	sum    float64
}

type resolvedMetric struct {
	name   string
	index  int
	column *Column
}

var histogramHelpSuffix = map[string]string{
	"bucket": "cumulative bucket",
	"count":  "observation count",
	"sum":    "observation sum",
}

// Collector holds runtime state of a Query bound to a Server.
type Collector struct {
	*Query
	Server *Server

	lock          sync.RWMutex
	result        []prometheus.Metric
	descriptors   map[string]*prometheus.Desc
	histogramDesc map[string]histogramMetricDescriptors
	cacheHit      bool
	predicateSkip string
	err           error

	predicateCache []predicateCacheEntry

	lastScrape     time.Time     // server scrape start time for cache window alignment
	scrapeBegin    time.Time     // execution begin time
	scrapeDone     time.Time     // execution complete time
	scrapeDuration time.Duration // last real execution duration
}

// NewCollector binds a Query to a Server and prebuilds Prometheus descriptors.
func NewCollector(q *Query, s *Server) *Collector {
	c := &Collector{
		Query:  q,
		Server: s,
		result: make([]prometheus.Metric, 0),
	}
	if len(q.PredicateQueries) > 0 {
		c.predicateCache = make([]predicateCacheEntry, len(q.PredicateQueries))
	}
	c.makeDescMap()
	return c
}

// Describe implements prometheus.Collector.
func (q *Collector) Describe(ch chan<- *prometheus.Desc) {
	q.lock.Lock()
	defer q.lock.Unlock()
	for _, desc := range q.descriptors {
		ch <- desc
	}
	for _, desc := range q.histogramDesc {
		ch <- desc.bucket
		ch <- desc.count
		ch <- desc.sum
	}
}

// Collect implements prometheus.Collector.
func (q *Collector) Collect(ch chan<- prometheus.Metric) {
	q.collect(context.Background(), ch)
}

func (q *Collector) collect(ctx context.Context, ch chan<- prometheus.Metric) {
	q.lock.Lock()
	defer q.lock.Unlock()
	if ctx.Err() != nil {
		return
	}
	q.scrapeBegin = time.Now()
	if q.cacheExpired() || q.Server.DisableCache {
		q.executeContext(ctx)
		q.cacheHit = false
		q.scrapeDone = time.Now()
		q.scrapeDuration = q.scrapeDone.Sub(q.scrapeBegin)
		q.lastScrape = q.scrapeClock()
	} else {
		q.cacheHit = true
		q.scrapeDone = time.Now()
	}
	for _, metric := range q.result {
		select {
		case ch <- metric:
		case <-ctx.Done():
			return
		}
	}
}

func (q *Collector) ResultSize() int               { return len(q.result) }
func (q *Collector) Error() error                  { return q.err }
func (q *Collector) PredicateSkip() (bool, string) { return q.predicateSkip != "", q.predicateSkip }
func (q *Collector) Duration() float64             { return q.scrapeDone.Sub(q.scrapeBegin).Seconds() }
func (q *Collector) CacheHit() bool                { return q.cacheHit }

func (q *Collector) scrapeClock() time.Time {
	if !q.Server.scrapeBegin.IsZero() {
		return q.Server.scrapeBegin
	}
	return q.scrapeBegin
}

func (q *Collector) cacheExpired() bool {
	if q.TTL <= 0 || q.lastScrape.IsZero() {
		return true
	}
	return q.scrapeClock().Sub(q.lastScrape) > time.Duration(q.TTL*float64(time.Second))
}

func (q *Collector) cacheTTL() float64 {
	if q.TTL <= 0 || q.lastScrape.IsZero() {
		return 0
	}
	return q.TTL - q.scrapeClock().Sub(q.lastScrape).Seconds()
}

// executePredicateQueries evaluates all predicate queries in order and returns
// true only if every predicate yields a single boolean true row.
func (q *Collector) executePredicateQueries(ctx context.Context) bool {
	for i, pq := range q.PredicateQueries {
		name := pq.Name
		if name == "" {
			name = strconv.Itoa(i)
		}
		q.predicateSkip = name
		prefix := fmt.Sprintf("predicate query [%s] for query [%s] @ server [%s]", name, q.Name, q.Server.Database)

		if pq.TTL > 0 && len(q.predicateCache) == len(q.PredicateQueries) {
			entry := q.predicateCache[i]
			if !entry.at.IsZero() && q.scrapeBegin.Sub(entry.at) < time.Duration(pq.TTL*float64(time.Second)) {
				logDebugf("%s served from predicate cache (ttl=%vs, pass=%v)", prefix, pq.TTL, entry.pass)
				if entry.pass {
					continue
				}
				return false
			}
		}

		pass, err := q.evalPredicate(ctx, pq, prefix)
		if err != nil {
			q.err = err
			return false
		}
		if pq.TTL > 0 && len(q.predicateCache) == len(q.PredicateQueries) {
			q.predicateCache[i] = predicateCacheEntry{at: q.scrapeBegin, pass: pass}
		}
		if !pass {
			logDebugf("%s returned false, null or zero rows, skipping query", prefix)
			return false
		}
		logDebugf("%s returned true", prefix)
	}
	q.predicateSkip = ""
	return true
}

func (q *Collector) evalPredicate(ctx context.Context, pq PredicateQuery, prefix string) (bool, error) {
	logDebugf("%s executing predicate query", prefix)
	rows, err := q.Server.queryContext(ctx, pq.SQL)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return false, fmt.Errorf("%s timeout after %v: %w", prefix, time.Since(q.scrapeBegin), err)
		}
		return false, fmt.Errorf("%s failed: %w", prefix, err)
	}
	defer func() { _ = rows.Close() }()

	colTypes, err := rows.ColumnTypes()
	if err != nil {
		return false, fmt.Errorf("%s failed to get column types: %w", prefix, err)
	}
	if len(colTypes) != 1 {
		return false, fmt.Errorf("%s failed because it returned %d columns, expected 1", prefix, len(colTypes))
	}
	typeName := strings.ToUpper(colTypes[0].DatabaseTypeName())
	if typeName != "BOOL" && typeName != "BOOLEAN" {
		return false, fmt.Errorf("%s failed because it returned a column of type %s, expect bool. consider a cast(colname as boolean) or colname::boolean in the query", prefix, colTypes[0].DatabaseTypeName())
	}

	firstRow := true
	var predicatePass sql.NullBool
	for rows.Next() {
		if !firstRow {
			return false, fmt.Errorf("%s failed because it returned more than one row", prefix)
		}
		firstRow = false
		if err = rows.Scan(&predicatePass); err != nil {
			return false, fmt.Errorf("%s failed scanning in expected 1-row 1-column nullable boolean result: %w", prefix, err)
		}
	}
	if err = rows.Err(); err != nil {
		return false, fmt.Errorf("%s failed while iterating rows: %w", prefix, err)
	}
	if err = rows.Close(); err != nil {
		return false, fmt.Errorf("%s failed closing rows: %w", prefix, err)
	}
	return predicatePass.Valid && predicatePass.Bool, nil
}

func (q *Collector) executeContext(ctx context.Context) {
	// A failed refresh must never publish a partial result or retain a stale snapshot.
	pending := q.result[:0]
	q.result = nil
	q.err = nil
	q.predicateSkip = ""

	if q.Timeout != 0 {
		logDebugf("query [%s] @ server [%s] executing begin with time limit: %v", q.Name, q.Server.Database, q.TimeoutDuration())
		// A started bounded refresh finishes under its own deadline even if the client leaves,
		// preventing one departing scraper from caching a failure for every other scraper.
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.WithoutCancel(ctx), q.TimeoutDuration())
		defer cancel()
	} else {
		logDebugf("query [%s] @ server [%s] executing begin", q.Name, q.Server.Database)
	}

	if !q.executePredicateQueries(ctx) {
		return
	}

	rows, err := q.Server.queryContext(ctx, q.SQL)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			q.err = fmt.Errorf("query [%s] timeout after %v: %w", q.Name, time.Since(q.scrapeBegin), err)
		} else {
			q.err = fmt.Errorf("query [%s] failed: %w", q.Name, err)
		}
		return
	}
	defer func() { _ = rows.Close() }()

	columnNames, err := rows.Columns()
	if err != nil {
		q.err = fmt.Errorf("query [%s] fail retriving rows meta: %w", q.Name, err)
		return
	}

	labelIdxs, metrics, firstScalar, err := q.resolveColumns(columnNames)
	if err != nil {
		q.err = err
		return
	}

	pending, histograms, err := q.scanRows(ctx, rows, len(columnNames), labelIdxs, metrics, firstScalar, pending)
	if err != nil {
		q.err = err
		return
	}

	pending, err = q.emitHistograms(pending, histograms)
	if err != nil {
		q.err = err
		return
	}
	if q.err = ctx.Err(); q.err != nil {
		return
	}
	q.result = pending
	logDebugf("query [%s] executing complete in %v, metrics count: %d",
		q.Name, time.Since(q.scrapeBegin), len(q.result))
}

func (q *Collector) resolveColumns(columnNames []string) (labelIdxs []int, metrics []resolvedMetric, firstScalar string, err error) {
	colIndex := make(map[string]int, len(columnNames))
	for i, n := range columnNames {
		colIndex[n] = i
	}
	if len(columnNames) != len(q.Columns) {
		logWarnf("query [%s] column count not match, result %d ≠ config %d", q.Name, len(columnNames), len(q.Columns))
	}

	// Missing labels invalidate every series identity.
	labelIdxs = make([]int, len(q.LabelNames))
	for i, name := range q.LabelNames {
		idx, found := colIndex[name]
		if !found {
			return nil, nil, "", fmt.Errorf("query [%s] missing label column %s.%s in result", q.Name, q.Name, name)
		}
		labelIdxs[i] = idx
	}

	// Missing histogram columns fail atomically; missing scalar columns warn once and skip.
	metrics = make([]resolvedMetric, 0, len(q.MetricNames))
	for _, name := range q.MetricNames {
		col := q.Columns[name]
		if col == nil {
			continue
		}
		idx, found := colIndex[name]
		if !found {
			if col.IsHistogram() {
				return nil, nil, "", fmt.Errorf("query [%s] missing histogram column %s.%s in result", q.Name, q.Name, name)
			}
			logWarnf("missing metric column %s.%s in result", q.Name, name)
			continue
		}
		if !col.IsHistogram() && firstScalar == "" {
			firstScalar = name
		}
		metrics = append(metrics, resolvedMetric{name: name, index: idx, column: col})
	}
	return labelIdxs, metrics, firstScalar, nil
}

func (q *Collector) scanRows(
	ctx context.Context,
	rows *sql.Rows,
	nColumn int,
	labelIdxs []int,
	metrics []resolvedMetric,
	firstScalar string,
	pending []prometheus.Metric,
) ([]prometheus.Metric, map[string]map[string]*histogramAccumulator, error) {
	colData := make([]any, nColumn)
	colArgs := make([]any, nColumn)
	for i := range colData {
		colArgs[i] = &colData[i]
	}

	histograms := make(map[string]map[string]*histogramAccumulator)
	var seenScalarLabels map[string]struct{}
	if firstScalar != "" {
		seenScalarLabels = make(map[string]struct{})
	}

	for rows.Next() {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		if err := rows.Scan(colArgs...); err != nil {
			return nil, nil, fmt.Errorf("fail scanning rows: %w", err)
		}

		labels := make([]string, len(labelIdxs))
		for i, idx := range labelIdxs {
			labels[i] = castString(colData[idx])
		}
		labelKey := encodeLabelTuple(labels)
		if seenScalarLabels != nil {
			if _, dup := seenScalarLabels[labelKey]; dup {
				return nil, nil, fmt.Errorf("query [%s] duplicate label set %v for metric %s.%s", q.Name, labels, q.Name, firstScalar)
			}
			seenScalarLabels[labelKey] = struct{}{}
		}

		for _, m := range metrics {
			if m.column.IsHistogram() {
				if err := q.observeHistogram(histograms, m, colData[m.index], labelKey, labels); err != nil {
					return nil, nil, err
				}
				continue
			}
			metric, err := prometheus.NewConstMetric(
				q.descriptors[m.name],
				m.column.PrometheusValueType(),
				castFloat64(colData[m.index], m.column),
				labels...,
			)
			if err != nil {
				return nil, nil, fmt.Errorf("query [%s] failed building metric %s.%s: %w", q.Name, q.Name, m.name, err)
			}
			pending = append(pending, metric)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("query [%s] failed while iterating rows: %w", q.Name, err)
	}
	return pending, histograms, nil
}

func (q *Collector) observeHistogram(
	histograms map[string]map[string]*histogramAccumulator,
	m resolvedMetric,
	raw any,
	labelKey string,
	labels []string,
) error {
	value, present, err := castHistogramFloat64(raw, m.column)
	if err != nil {
		return fmt.Errorf("query [%s] histogram column %s.%s: %w", q.Name, q.Name, m.name, err)
	}
	if !present {
		return nil
	}
	groups := histograms[m.name]
	if groups == nil {
		groups = make(map[string]*histogramAccumulator)
		histograms[m.name] = groups
	}
	acc := groups[labelKey]
	if acc == nil {
		acc = &histogramAccumulator{
			column: m.column,
			labels: append([]string(nil), labels...),
			counts: make([]uint64, len(m.column.Bucket)+1),
		}
		groups[labelKey] = acc
	}
	acc.counts[sort.SearchFloat64s(m.column.Bucket, value)]++
	acc.count++
	acc.sum += value
	if math.IsNaN(acc.sum) || math.IsInf(acc.sum, 0) {
		return fmt.Errorf("query [%s] histogram column %s.%s: non-finite observation sum", q.Name, q.Name, m.name)
	}
	return nil
}

// emitHistograms appends snapshot histogram groups in config metric order and
// collision-safe label-key order: finite buckets, +Inf, count, then sum.
func (q *Collector) emitHistograms(pending []prometheus.Metric, histograms map[string]map[string]*histogramAccumulator) ([]prometheus.Metric, error) {
	for _, metricName := range q.MetricNames {
		col := q.Columns[metricName]
		if col == nil || !col.IsHistogram() {
			continue
		}
		groups := histograms[metricName]
		keys := make([]string, 0, len(groups))
		for k := range groups {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			metrics, err := q.histogramMetrics(metricName, groups[k])
			if err != nil {
				return nil, fmt.Errorf("query [%s] failed building histogram %s.%s: %w", q.Name, q.Name, metricName, err)
			}
			pending = append(pending, metrics...)
		}
	}
	return pending, nil
}

// histogramMetrics materializes a snapshot histogram as Gauge series because SQL
// refreshes describe a current population whose bucket/count/sum values may decrease.
func (q *Collector) histogramMetrics(metricName string, acc *histogramAccumulator) ([]prometheus.Metric, error) {
	desc, found := q.histogramDesc[metricName]
	if !found {
		return nil, fmt.Errorf("missing descriptors")
	}

	result := make([]prometheus.Metric, 0, len(acc.column.Bucket)+3)
	bucketLabels := make([]string, len(acc.labels)+1)
	copy(bucketLabels, acc.labels)

	var cumulative uint64
	for i, bound := range acc.column.Bucket {
		cumulative += acc.counts[i]
		bucketLabels[len(bucketLabels)-1] = strconv.FormatFloat(bound, 'g', -1, 64)
		m, err := prometheus.NewConstMetric(desc.bucket, prometheus.GaugeValue, float64(cumulative), bucketLabels...)
		if err != nil {
			return nil, err
		}
		result = append(result, m)
	}

	cumulative += acc.counts[len(acc.column.Bucket)]
	bucketLabels[len(bucketLabels)-1] = "+Inf"
	m, err := prometheus.NewConstMetric(desc.bucket, prometheus.GaugeValue, float64(cumulative), bucketLabels...)
	if err != nil {
		return nil, err
	}
	result = append(result, m)

	m, err = prometheus.NewConstMetric(desc.count, prometheus.GaugeValue, float64(acc.count), acc.labels...)
	if err != nil {
		return nil, err
	}
	result = append(result, m)

	m, err = prometheus.NewConstMetric(desc.sum, prometheus.GaugeValue, acc.sum, acc.labels...)
	if err != nil {
		return nil, err
	}
	result = append(result, m)
	return result, nil
}

func (q *Collector) makeDescMap() {
	descriptors := make(map[string]*prometheus.Desc)
	histDesc := make(map[string]histogramMetricDescriptors)
	labelNames := q.LabelList()

	for _, metricName := range q.MetricNames {
		col := q.Columns[metricName]
		promName := fmt.Sprintf("%s_%s", q.Name, col.EffectiveName())
		if col.IsHistogram() {
			bucketLabels := append(append([]string(nil), labelNames...), "le")
			histDesc[metricName] = histogramMetricDescriptors{
				bucket: prometheus.NewDesc(promName+"_bucket", histogramHelp(col.Desc, "bucket"), bucketLabels, q.Server.labels),
				count:  prometheus.NewDesc(promName+"_count", histogramHelp(col.Desc, "count"), labelNames, q.Server.labels),
				sum:    prometheus.NewDesc(promName+"_sum", histogramHelp(col.Desc, "sum"), labelNames, q.Server.labels),
			}
			continue
		}
		descriptors[col.Name] = prometheus.NewDesc(promName, col.Desc, labelNames, q.Server.labels)
	}
	q.descriptors = descriptors
	q.histogramDesc = histDesc
}

func histogramHelp(description, component string) string {
	suffix := histogramHelpSuffix[component]
	if suffix == "" {
		suffix = component
	}
	if description == "" {
		return suffix
	}
	return fmt.Sprintf("%s (%s)", description, suffix)
}
