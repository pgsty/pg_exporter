package exporter

import (
	"fmt"
	"math"
	"sort"
	"strconv"

	"github.com/prometheus/client_golang/prometheus"
)

const histogramBucketLabel = "le"

var histogramHelpSuffix = map[string]string{
	"bucket": "cumulative bucket",
	"count":  "observation count",
	"sum":    "observation sum",
}

// histogramMetricDescriptors holds the three Gauge descriptors emitted for one
// SQL snapshot HISTOGRAM column.
type histogramMetricDescriptors struct {
	bucket *prometheus.Desc
	count  *prometheus.Desc
	sum    *prometheus.Desc
}

// histogramFamilyNames returns the Prometheus family names emitted for one
// snapshot histogram base metric name.
func histogramFamilyNames(baseName string) []string {
	return []string{
		baseName + "_bucket",
		baseName + "_count",
		baseName + "_sum",
	}
}

// validateHistogramBuckets validates finite, strictly increasing inclusive upper bounds.
// The +Inf bucket is generated at collection time and must not appear in configuration.
func validateHistogramBuckets(buckets []float64) error {
	if len(buckets) == 0 {
		return fmt.Errorf("HISTOGRAM requires at least one bucket")
	}
	for i, bucket := range buckets {
		if math.IsNaN(bucket) || math.IsInf(bucket, 0) {
			return fmt.Errorf("HISTOGRAM bucket[%d] must be finite, got %v", i, bucket)
		}
		if i > 0 && bucket <= buckets[i-1] {
			return fmt.Errorf("HISTOGRAM buckets must be strictly increasing: bucket[%d]=%v follows %v", i, bucket, buckets[i-1])
		}
	}
	return nil
}

func buildHistogramDescriptors(promName, description string, labelNames []string, constLabels prometheus.Labels) histogramMetricDescriptors {
	bucketLabels := append(append([]string(nil), labelNames...), histogramBucketLabel)
	return histogramMetricDescriptors{
		bucket: prometheus.NewDesc(promName+"_bucket", histogramHelp(description, "bucket"), bucketLabels, constLabels),
		count:  prometheus.NewDesc(promName+"_count", histogramHelp(description, "count"), labelNames, constLabels),
		sum:    prometheus.NewDesc(promName+"_sum", histogramHelp(description, "sum"), labelNames, constLabels),
	}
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

// castHistogramFloat64 converts one raw SQL histogram observation. A NULL is absent
// unless the column defines a default; non-finite observations fail the whole snapshot.
func castHistogramFloat64(raw any, c *Column) (float64, bool, error) {
	val, present, err := parseFloat64(raw, c)
	if err != nil || !present {
		return 0, false, err
	}
	if math.IsNaN(val) || math.IsInf(val, 0) {
		return 0, false, fmt.Errorf("non-finite observation %v", val)
	}
	return val, true, nil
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

func (a *histogramAccumulator) observe(value float64) error {
	a.counts[sort.SearchFloat64s(a.column.Bucket, value)]++
	a.count++
	a.sum += value
	if math.IsNaN(a.sum) || math.IsInf(a.sum, 0) {
		return fmt.Errorf("non-finite observation sum")
	}
	return nil
}

// emit materializes a snapshot histogram as Gauge series because SQL refreshes
// describe a current population whose bucket/count/sum values may decrease.
func (a *histogramAccumulator) emit(desc histogramMetricDescriptors) ([]prometheus.Metric, error) {
	result := make([]prometheus.Metric, 0, len(a.column.Bucket)+3)
	bucketLabels := make([]string, len(a.labels)+1)
	copy(bucketLabels, a.labels)

	var cumulative uint64
	for i, bound := range a.column.Bucket {
		cumulative += a.counts[i]
		bucketLabels[len(bucketLabels)-1] = strconv.FormatFloat(bound, 'g', -1, 64)
		m, err := prometheus.NewConstMetric(desc.bucket, prometheus.GaugeValue, float64(cumulative), bucketLabels...)
		if err != nil {
			return nil, err
		}
		result = append(result, m)
	}

	cumulative += a.counts[len(a.column.Bucket)]
	bucketLabels[len(bucketLabels)-1] = "+Inf"
	m, err := prometheus.NewConstMetric(desc.bucket, prometheus.GaugeValue, float64(cumulative), bucketLabels...)
	if err != nil {
		return nil, err
	}
	result = append(result, m)

	m, err = prometheus.NewConstMetric(desc.count, prometheus.GaugeValue, float64(a.count), a.labels...)
	if err != nil {
		return nil, err
	}
	result = append(result, m)

	m, err = prometheus.NewConstMetric(desc.sum, prometheus.GaugeValue, a.sum, a.labels...)
	if err != nil {
		return nil, err
	}
	result = append(result, m)
	return result, nil
}

// histogramSnapshots groups per-column, per-label-tuple accumulators for one SQL execution.
type histogramSnapshots struct {
	byMetric map[string]map[string]*histogramAccumulator
}

func newHistogramSnapshots() *histogramSnapshots {
	return &histogramSnapshots{
		byMetric: make(map[string]map[string]*histogramAccumulator),
	}
}

func (h *histogramSnapshots) observe(queryName string, m resolvedMetric, raw any, labelKey string, labels []string) error {
	value, present, err := castHistogramFloat64(raw, m.column)
	if err != nil {
		return fmt.Errorf("query [%s] histogram column %s.%s: %w", queryName, queryName, m.name, err)
	}
	if !present {
		return nil
	}
	groups := h.byMetric[m.name]
	if groups == nil {
		groups = make(map[string]*histogramAccumulator)
		h.byMetric[m.name] = groups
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
	if err := acc.observe(value); err != nil {
		return fmt.Errorf("query [%s] histogram column %s.%s: %w", queryName, queryName, m.name, err)
	}
	return nil
}

// emit appends snapshot histogram groups in config metric order and
// collision-safe label-key order: finite buckets, +Inf, count, then sum.
func (h *histogramSnapshots) emit(q *Query, descs map[string]histogramMetricDescriptors, dst []prometheus.Metric) ([]prometheus.Metric, error) {
	for _, metricName := range q.MetricNames {
		col := q.Columns[metricName]
		if col == nil || !col.IsHistogram() {
			continue
		}
		groups := h.byMetric[metricName]
		if len(groups) == 0 {
			continue
		}
		desc, found := descs[metricName]
		if !found {
			return nil, fmt.Errorf("query [%s] failed building histogram %s.%s: missing descriptors", q.Name, q.Name, metricName)
		}
		keys := make([]string, 0, len(groups))
		for k := range groups {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			metrics, err := groups[k].emit(desc)
			if err != nil {
				return nil, fmt.Errorf("query [%s] failed building histogram %s.%s: %w", q.Name, q.Name, metricName, err)
			}
			dst = append(dst, metrics...)
		}
	}
	return dst, nil
}
