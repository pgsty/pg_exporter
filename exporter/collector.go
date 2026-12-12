package exporter

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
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

type resolvedMetric struct {
	name   string
	index  int
	column *Column
}

// collectOutcome captures an atomic value snapshot of one Collector.collect pass.
type collectOutcome struct {
	executed         bool
	cacheTTL         float64
	execDuration     float64
	metricCount      int
	cacheHit         bool
	predicateSkipped bool
	err              error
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

	retryAt        time.Time     // set only during a long-TTL failure episode
	retryDelay     time.Duration // zero gives the next pass one immediate retry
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

// Describe implements prometheus.Collector in deterministic declared metric order.
func (q *Collector) Describe(ch chan<- *prometheus.Desc) {
	q.lock.RLock()
	defer q.lock.RUnlock()
	for _, name := range q.MetricNames {
		if desc, ok := q.descriptors[name]; ok {
			ch <- desc
		}
		if desc, ok := q.histogramDesc[name]; ok {
			ch <- desc.bucket
			ch <- desc.count
			ch <- desc.sum
		}
	}
}

// Collect implements prometheus.Collector.
func (q *Collector) Collect(ch chan<- prometheus.Metric) {
	_ = q.collect(context.Background(), ch)
}

func (q *Collector) collect(ctx context.Context, ch chan<- prometheus.Metric) collectOutcome {
	var serverScrapeBegin time.Time
	var disableCache bool
	var datname string
	if q.Server != nil {
		serverScrapeBegin, disableCache, datname = q.Server.collectorScrapeParams()
	}
	return q.collectWithParams(ctx, ch, serverScrapeBegin, disableCache, datname)
}

func (q *Collector) collectWithParams(ctx context.Context, ch chan<- prometheus.Metric, serverScrapeBegin time.Time, disableCache bool, datname string) collectOutcome {
	q.lock.Lock()
	defer q.lock.Unlock()
	if err := ctx.Err(); err != nil {
		return collectOutcome{executed: false, err: err}
	}
	q.scrapeBegin = time.Now()
	clock := q.scrapeClock(serverScrapeBegin)
	if disableCache || q.cacheRemaining(clock, q.scrapeBegin) == 0 {
		q.executeContextWithDatname(ctx, datname)
		q.cacheHit = false
		q.scrapeDone = time.Now()
		q.scrapeDuration = q.scrapeDone.Sub(q.scrapeBegin)
		q.lastScrape = clock
		q.updateFailureRetry(ctx, disableCache)
	} else {
		q.cacheHit = true
		q.scrapeDone = time.Now()
	}
	outcome := q.outcomeLocked(clock, disableCache)
	for _, metric := range q.result {
		select {
		case ch <- metric:
		case <-ctx.Done():
			return outcome
		}
	}
	return outcome
}

func (q *Collector) outcomeLocked(clock time.Time, disableCache bool) collectOutcome {
	var ttl float64
	if !disableCache {
		ttl = q.cacheRemaining(clock, q.scrapeDone).Seconds()
	}
	return collectOutcome{
		executed:         true,
		cacheTTL:         ttl,
		execDuration:     q.scrapeDuration.Seconds(),
		metricCount:      len(q.result),
		cacheHit:         q.cacheHit,
		predicateSkipped: q.predicateSkip != "",
		err:              q.err,
	}
}

func (q *Collector) ResultSize() int {
	q.lock.RLock()
	defer q.lock.RUnlock()
	return len(q.result)
}

func (q *Collector) Error() error {
	q.lock.RLock()
	defer q.lock.RUnlock()
	return q.err
}

func (q *Collector) PredicateSkip() (bool, string) {
	q.lock.RLock()
	defer q.lock.RUnlock()
	return q.predicateSkip != "", q.predicateSkip
}

func (q *Collector) Duration() float64 {
	q.lock.RLock()
	defer q.lock.RUnlock()
	return q.scrapeDone.Sub(q.scrapeBegin).Seconds()
}

func (q *Collector) CacheHit() bool {
	q.lock.RLock()
	defer q.lock.RUnlock()
	return q.cacheHit
}

func (q *Collector) scrapeClock(serverScrapeBegin time.Time) time.Time {
	if !serverScrapeBegin.IsZero() {
		return serverScrapeBegin
	}
	return q.scrapeBegin
}

// Called once per real refresh under q.lock. An interrupted unbounded query
// retains its normal TTL so a departing reader cannot expedite another attempt.
func (q *Collector) updateFailureRetry(ctx context.Context, disableCache bool) {
	ttl := time.Duration(q.TTL * float64(time.Second))
	switch {
	case q.err == nil, disableCache, ttl <= 10*time.Second, q.Timeout == 0 && ctx.Err() != nil:
		q.retryAt = time.Time{}
		q.retryDelay = 0
		return
	case q.retryAt.IsZero():
		// First failure: the next pass may retry as soon as this one finishes.
		q.retryDelay = 0
	case q.retryDelay == 0:
		q.retryDelay = 5 * time.Second
	case q.retryDelay >= ttl-q.retryDelay:
		q.retryDelay = ttl // cap before doubling to avoid duration overflow
	default:
		q.retryDelay *= 2
	}
	q.retryAt = q.scrapeDone.Add(q.retryDelay)
}

// Normal TTLs align to the database pass. Failure cooldowns start when the
// attempt finishes and are checked when the next pass reaches this collector.
func (q *Collector) cacheRemaining(passStart, now time.Time) time.Duration {
	if !q.retryAt.IsZero() {
		return max(0, q.retryAt.Sub(now))
	}
	if q.TTL <= 0 || q.lastScrape.IsZero() {
		return 0
	}
	expires := q.lastScrape.Add(time.Duration(q.TTL * float64(time.Second)))
	return max(0, expires.Sub(passStart))
}

// executePredicateQueriesWithDatname evaluates all predicate queries in order
// and returns true only if every predicate yields a single boolean true row.
func (q *Collector) executePredicateQueriesWithDatname(ctx context.Context, datname string) bool {
	q.predicateSkip = ""
	for i, pq := range q.PredicateQueries {
		name := pq.Name
		if name == "" {
			name = strconv.Itoa(i)
		}
		prefix := fmt.Sprintf("predicate query [%s] for query [%s] @ server [%s]", name, q.Name, datname)

		if pq.TTL > 0 && len(q.predicateCache) == len(q.PredicateQueries) {
			entry := q.predicateCache[i]
			if !entry.at.IsZero() && q.scrapeBegin.Sub(entry.at) < time.Duration(pq.TTL*float64(time.Second)) {
				logDebugf("%s served from predicate cache (ttl=%vs, pass=%v)", prefix, pq.TTL, entry.pass)
				if entry.pass {
					continue
				}
				q.predicateSkip = name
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
			q.predicateSkip = name
			logDebugf("%s returned false, null or zero rows, skipping query", prefix)
			return false
		}
		logDebugf("%s returned true", prefix)
	}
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

func (q *Collector) executeContextWithDatname(ctx context.Context, datname string) {
	// A failed refresh must never publish a partial result or retain a stale snapshot.
	q.result = nil
	q.err = nil
	q.predicateSkip = ""
	var pending []prometheus.Metric

	if q.Timeout != 0 {
		logDebugf("query [%s] @ server [%s] executing begin with time limit: %v", q.Name, datname, q.TimeoutDuration())
		// A started bounded refresh finishes under its own deadline even if the client leaves,
		// preventing one departing scraper from caching a failure for every other scraper.
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.WithoutCancel(ctx), q.TimeoutDuration())
		defer cancel()
	} else {
		logDebugf("query [%s] @ server [%s] executing begin", q.Name, datname)
	}

	if !q.executePredicateQueriesWithDatname(ctx, datname) {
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
		q.err = fmt.Errorf("query [%s] fail retrieving rows meta: %w", q.Name, err)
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
	// Only the first result set supplies samples. Draining the rest can
	// still report an error from a later statement in the same query.
	if err := rows.Close(); err != nil {
		q.err = fmt.Errorf("query [%s] failed closing rows: %w", q.Name, err)
		return
	}

	pending, err = histograms.emit(q.Query, q.histogramDesc, pending)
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
) ([]prometheus.Metric, *histogramSnapshots, error) {
	colData := make([]any, nColumn)
	colArgs := make([]any, nColumn)
	for i := range colData {
		colArgs[i] = &colData[i]
	}

	histograms := newHistogramSnapshots()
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
				if err := histograms.observe(q.Name, m, colData[m.index], labelKey, labels); err != nil {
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

func (q *Collector) makeDescMap() {
	descriptors := make(map[string]*prometheus.Desc)
	histDesc := make(map[string]histogramMetricDescriptors)
	labelNames := q.LabelList()

	for _, metricName := range q.MetricNames {
		col := q.Columns[metricName]
		promName := q.MetricFullName(col)
		if col.IsHistogram() {
			histDesc[metricName] = buildHistogramDescriptors(promName, col.Desc, labelNames, q.Server.labels)
			continue
		}
		descriptors[col.Name] = prometheus.NewDesc(promName, col.Desc, labelNames, q.Server.labels)
	}
	q.descriptors = descriptors
	q.histogramDesc = histDesc
}
