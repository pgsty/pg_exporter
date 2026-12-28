package exporter

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
)

func gatherHistogramSamples(t *testing.T, collector *Collector) map[string]*dto.MetricFamily {
	t.Helper()
	collector.TTL = 3600
	collector.Server.scrapeBegin = time.Now()
	collector.lastScrape = collector.Server.scrapeBegin

	registry := prometheus.NewPedanticRegistry()
	if err := registry.Register(collector); err != nil {
		t.Fatalf("register collector: %v", err)
	}
	families, err := registry.Gather()
	if err != nil {
		t.Fatalf("gather collector: %v", err)
	}

	familyMap := make(map[string]*dto.MetricFamily, len(families))
	for _, family := range families {
		familyMap[family.GetName()] = family
		if family.GetType() != dto.MetricType_GAUGE {
			t.Fatalf("family %s type = %s, want GAUGE", family.GetName(), family.GetType())
		}
	}
	return familyMap
}

type histogramPoint struct {
	desc   *prometheus.Desc
	labels map[string]string
	value  float64
}

// Compare consecutive snapshots of the same collector in emission order.
// Label order within a sample has no meaning.
func metricSequence(t *testing.T, metrics []prometheus.Metric) []histogramPoint {
	t.Helper()
	result := make([]histogramPoint, len(metrics))
	for i, metric := range metrics {
		var m dto.Metric
		if err := metric.Write(&m); err != nil {
			t.Fatalf("write metric %d: %v", i, err)
		}
		result[i] = histogramPoint{metric.Desc(), metricLabels(&m), m.GetGauge().GetValue()}
	}
	return result
}

func TestHistogramCollectorSnapshotAggregation(t *testing.T) {
	query := makeTestQuery(
		"test_hist",
		[]string{"left", "right"},
		map[string]*Column{
			"duration": {
				Name:   "duration",
				Usage:  HISTOGRAM,
				Rename: "latency_seconds",
				Bucket: []float64{0.001, 1, 10},
				Scale:  "2",
				Desc:   "Current duration",
			},
		},
		[]string{"duration"},
	)
	values := [][]driver.Value{
		{"a", "bc", float64(0.0005)}, // scaled to 0.001 boundary
		{"a", "bc", float64(0.5)},    // scaled to 1 boundary
		{"a", "bc", float64(2)},
		{"a", "bc", float64(20)},
		{"a", "bc", nil},           // NULL without default is absent
		{"ab", "c", float64(0.25)}, // collision check versus ["a", "bc"]
	}
	collector := newStubCollector(t, query, func() driver.Rows {
		return &stubRows{columns: []string{"left", "right", "duration"}, values: values}
	}, nil)
	collector.scrapeBegin = time.Now()
	collector.executeContext(context.Background())
	if err := collector.Error(); err != nil {
		t.Fatalf("execute histogram query: %v", err)
	}
	if got := collector.ResultSize(); got != 12 {
		t.Fatalf("result size = %d, want 12", got)
	}

	samples := gatherHistogramSamples(t, collector)
	if _, found := samples["test_hist_latency_seconds"]; found {
		t.Fatal("histogram collector emitted an unwanted bare base metric")
	}
	if got := samples["test_hist_latency_seconds_bucket"].GetHelp(); got != "Current duration (cumulative bucket)" {
		t.Fatalf("bucket HELP = %q", got)
	}
	if got := samples["test_hist_latency_seconds_count"].GetHelp(); got != "Current duration (observation count)" {
		t.Fatalf("count HELP = %q", got)
	}
	if got := samples["test_hist_latency_seconds_sum"].GetHelp(); got != "Current duration (observation sum)" {
		t.Fatalf("sum HELP = %q", got)
	}

	base := map[string]string{"cluster": "c1", "left": "a", "right": "bc"}
	for le, want := range map[string]float64{"0.001": 1, "1": 2, "10": 3, "+Inf": 4} {
		requireSample(t, samples, "test_hist_latency_seconds_bucket",
			map[string]string{"cluster": "c1", "left": "a", "right": "bc", "le": le}, want)
	}
	requireSample(t, samples, "test_hist_latency_seconds_count", base, 4)
	requireSample(t, samples, "test_hist_latency_seconds_sum", base, 45.001)

	second := map[string]string{"cluster": "c1", "left": "ab", "right": "c"}
	requireSample(t, samples, "test_hist_latency_seconds_count", second, 1)
	requireSample(t, samples, "test_hist_latency_seconds_sum", second, 0.5)
}

func TestHistogramCollectorDefaultThenScale(t *testing.T) {
	query := makeTestQuery(
		"test_default",
		[]string{"datname"},
		map[string]*Column{
			"duration": {Name: "duration", Usage: HISTOGRAM, Bucket: []float64{2, 6}, Scale: "2", Default: "3"},
		},
		[]string{"duration"},
	)
	collector := newStubCollector(t, query, func() driver.Rows {
		return &stubRows{columns: []string{"datname", "duration"}, values: [][]driver.Value{{"db", nil}, {"db", "1"}}}
	}, nil)
	collector.scrapeBegin = time.Now()
	collector.executeContext(context.Background())
	if err := collector.Error(); err != nil {
		t.Fatalf("execute histogram query: %v", err)
	}
	samples := gatherHistogramSamples(t, collector)
	base := map[string]string{"cluster": "c1", "datname": "db"}
	requireSample(t, samples, "test_default_duration_bucket", map[string]string{"cluster": "c1", "datname": "db", "le": "2"}, 1)
	requireSample(t, samples, "test_default_duration_bucket", map[string]string{"cluster": "c1", "datname": "db", "le": "6"}, 2)
	requireSample(t, samples, "test_default_duration_count", base, 2)
	requireSample(t, samples, "test_default_duration_sum", base, 8)
}

func TestHistogramCollectorInvalidObservationIsAtomic(t *testing.T) {
	cases := []struct {
		name  string
		value driver.Value
	}{
		{"invalid_string", "bad"},
		{"nan", math.NaN()},
		{"pos_inf", math.Inf(1)},
		{"neg_inf", math.Inf(-1)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			query := makeTestQuery(
				"test_atomic",
				[]string{"datname"},
				map[string]*Column{
					"current":  {Name: "current", Usage: GAUGE},
					"duration": {Name: "duration", Usage: HISTOGRAM, Bucket: []float64{1}},
				},
				[]string{"current", "duration"},
			)
			collector := newStubCollector(t, query, func() driver.Rows {
				return &stubRows{
					columns: []string{"datname", "current", "duration"},
					values:  [][]driver.Value{{"db", int64(1), float64(0.5)}, {"db", int64(2), tc.value}},
				}
			}, nil)
			collector.result = []prometheus.Metric{
				prometheus.MustNewConstMetric(collector.descriptors["current"], prometheus.GaugeValue, 99, "db"),
			}
			collector.scrapeBegin = time.Now()
			collector.executeContext(context.Background())
			if collector.Error() == nil || collector.ResultSize() != 0 {
				t.Fatalf("invalid observation %v: err=%v results=%d", tc.value, collector.Error(), collector.ResultSize())
			}
		})
	}
}

func TestHistogramCollectorMissingColumnIsError(t *testing.T) {
	query := makeTestQuery("test_missing", []string{"datname"}, map[string]*Column{"duration": {Name: "duration", Usage: HISTOGRAM, Bucket: []float64{1}}}, []string{"duration"})
	collector := newStubCollector(t, query, func() driver.Rows {
		return &stubRows{columns: []string{"datname"}, values: [][]driver.Value{{"db"}}}
	}, nil)
	collector.scrapeBegin = time.Now()
	collector.executeContext(context.Background())
	if err := collector.Error(); err == nil || !strings.Contains(err.Error(), "missing histogram column") || collector.ResultSize() != 0 {
		t.Fatalf("missing histogram column: err=%v results=%d", err, collector.ResultSize())
	}
}

func TestHistogramCollectorDoesNotAccumulateAcrossExecutionsOrCacheHits(t *testing.T) {
	query := makeTestQuery("test_refresh", []string{"datname"}, map[string]*Column{"duration": {Name: "duration", Usage: HISTOGRAM, Bucket: []float64{1}}}, []string{"duration"})
	queryCount := 0
	collector := newStubCollector(t, query, func() driver.Rows {
		var values [][]driver.Value
		switch queryCount {
		case 1:
			values = [][]driver.Value{{"db1", float64(0.5)}, {"db1", float64(2)}, {"db2", float64(0.5)}}
		case 2:
			values = [][]driver.Value{{"db1", float64(2)}}
		}
		return &stubRows{columns: []string{"datname", "duration"}, values: values}
	}, &queryCount)
	collector.Server.DisableCache = true

	firstScrape := time.Now()
	collector.Server.scrapeBegin = firstScrape
	first := make(chan prometheus.Metric, 8)
	collector.Collect(first)
	if queryCount != 1 || len(first) != 8 {
		t.Fatalf("first collect queries=%d metrics=%d, want 1 and 8", queryCount, len(first))
	}

	collector.Server.scrapeBegin = firstScrape.Add(time.Second)
	second := make(chan prometheus.Metric, 8)
	collector.Collect(second)
	if queryCount != 2 || len(second) != 4 {
		t.Fatalf("second collect queries=%d metrics=%d, want 2 and 4", queryCount, len(second))
	}
	secondMetrics := make([]prometheus.Metric, 0, len(second))
	for len(second) > 0 {
		secondMetrics = append(secondMetrics, <-second)
	}
	secondSeq := metricSequence(t, secondMetrics)
	foundFinite := false
	for _, sample := range secondSeq {
		if sample.labels["datname"] != "db1" {
			t.Fatalf("unexpected label tuple after refresh: %v", sample.labels)
		}
		if sample.labels["le"] == "1" {
			foundFinite = true
			if sample.value != 0 {
				t.Fatalf("refreshed finite bucket = %v, want 0", sample.value)
			}
		}
	}
	if !foundFinite {
		t.Fatal("missing finite bucket after refresh")
	}

	collector.Server.DisableCache = false
	collector.TTL = 3600
	collector.Server.scrapeBegin = collector.lastScrape.Add(time.Second)
	cached := make(chan prometheus.Metric, 8)
	collector.Collect(cached)
	if queryCount != 2 || len(cached) != 4 {
		t.Fatalf("cache hit queries=%d metrics=%d", queryCount, len(cached))
	}
	cachedMetrics := make([]prometheus.Metric, 0, len(cached))
	for len(cached) > 0 {
		cachedMetrics = append(cachedMetrics, <-cached)
	}
	if !reflect.DeepEqual(metricSequence(t, cachedMetrics), secondSeq) {
		t.Fatal("cache hit changed snapshot")
	}

	collector.Server.DisableCache = true
	collector.Server.scrapeBegin = collector.lastScrape.Add(2 * time.Second)
	empty := make(chan prometheus.Metric, 8)
	collector.Collect(empty)
	if queryCount != 3 || len(empty) != 0 || collector.ResultSize() != 0 {
		t.Fatalf("empty refresh queries=%d metrics=%d result=%d", queryCount, len(empty), collector.ResultSize())
	}
}

func TestHistogramAcceptanceMultipleColumnsAggregateIndependently(t *testing.T) {
	query := makeTestQuery(
		"test_multi_hist",
		[]string{"datname"},
		map[string]*Column{
			"query_time": {Name: "query_time", Usage: HISTOGRAM, Bucket: []float64{1, 10}},
			"xid_age":    {Name: "xid_age", Usage: HISTOGRAM, Bucket: []float64{100, 1000}},
		},
		[]string{"query_time", "xid_age"},
	)
	collector := newStubCollector(t, query, func() driver.Rows {
		return &stubRows{
			columns: []string{"datname", "query_time", "xid_age"},
			values: [][]driver.Value{
				{"db1", float64(0.5), float64(50)},
				{"db1", float64(5), float64(500)},
				{"db1", nil, float64(5000)},
				{"db2", float64(20), nil},
			},
		}
	}, nil)
	collector.scrapeBegin = time.Now()
	collector.executeContext(context.Background())
	if err := collector.Error(); err != nil || collector.ResultSize() != 15 {
		t.Fatalf("err=%v results=%d, want nil and 15", err, collector.ResultSize())
	}

	samples := gatherHistogramSamples(t, collector)
	db1 := map[string]string{"cluster": "c1", "datname": "db1"}
	requireSample(t, samples, "test_multi_hist_query_time_bucket", map[string]string{"cluster": "c1", "datname": "db1", "le": "1"}, 1)
	requireSample(t, samples, "test_multi_hist_query_time_bucket", map[string]string{"cluster": "c1", "datname": "db1", "le": "10"}, 2)
	requireSample(t, samples, "test_multi_hist_query_time_count", db1, 2)
	requireSample(t, samples, "test_multi_hist_query_time_sum", db1, 5.5)
	requireSample(t, samples, "test_multi_hist_xid_age_bucket", map[string]string{"cluster": "c1", "datname": "db1", "le": "100"}, 1)
	requireSample(t, samples, "test_multi_hist_xid_age_bucket", map[string]string{"cluster": "c1", "datname": "db1", "le": "1000"}, 2)
	requireSample(t, samples, "test_multi_hist_xid_age_count", db1, 3)
	requireSample(t, samples, "test_multi_hist_xid_age_sum", db1, 5550)
	requireSample(t, samples, "test_multi_hist_query_time_count", map[string]string{"cluster": "c1", "datname": "db2"}, 1)
}

func TestHistogramAcceptanceEdgeCasesAndFormatting(t *testing.T) {
	t.Run("below first bucket and all-null tuple", func(t *testing.T) {
		query := makeTestQuery("test_absent_hist", []string{"datname"}, map[string]*Column{"value": {Name: "value", Usage: HISTOGRAM, Bucket: []float64{0, 1}}}, []string{"value"})
		collector := newStubCollector(t, query, func() driver.Rows {
			return &stubRows{columns: []string{"datname", "value"}, values: [][]driver.Value{{"below", float64(-5)}, {"all_null", nil}, {"all_null", nil}}}
		}, nil)
		collector.scrapeBegin = time.Now()
		collector.executeContext(context.Background())
		if err := collector.Error(); err != nil || collector.ResultSize() != 5 {
			t.Fatalf("err=%v results=%d", err, collector.ResultSize())
		}
		samples := gatherHistogramSamples(t, collector)
		requireSample(t, samples, "test_absent_hist_value_bucket", map[string]string{"cluster": "c1", "datname": "below", "le": "0"}, 1)
		requireSample(t, samples, "test_absent_hist_value_bucket", map[string]string{"cluster": "c1", "datname": "below", "le": "1"}, 1)
		requireSample(t, samples, "test_absent_hist_value_count", map[string]string{"cluster": "c1", "datname": "below"}, 1)
		for name, family := range samples {
			for _, m := range family.Metric {
				if metricLabels(m)["datname"] == "all_null" {
					t.Fatalf("all-NULL tuple emitted %s", name)
				}
			}
		}
	})

	t.Run("scientific notation le stability", func(t *testing.T) {
		query := makeTestQuery("test_large_boundary", []string{"datname"}, map[string]*Column{"age": {Name: "age", Usage: HISTOGRAM, Bucket: []float64{3000000}}}, []string{"age"})
		collector := newStubCollector(t, query, func() driver.Rows {
			return &stubRows{columns: []string{"datname", "age"}, values: [][]driver.Value{{"db", float64(1)}}}
		}, nil)
		collector.scrapeBegin = time.Now()
		collector.executeContext(context.Background())
		if err := collector.Error(); err != nil {
			t.Fatal(err)
		}
		samples := gatherHistogramSamples(t, collector)
		requireSample(t, samples, "test_large_boundary_age_bucket", map[string]string{"cluster": "c1", "datname": "db", "le": "3e+06"}, 1)
	})

	t.Run("renamed labels bind to the correct values", func(t *testing.T) {
		query := makeTestQuery("test_label_order", []string{"first_source", "second_source"}, map[string]*Column{"duration": {Name: "duration", Usage: HISTOGRAM, Bucket: []float64{1}}}, []string{"duration"})
		query.Columns["first_source"].Rename = "zeta"
		query.Columns["second_source"].Rename = "alpha"
		collector := newStubCollector(t, query, func() driver.Rows {
			return &stubRows{columns: []string{"first_source", "second_source", "duration"}, values: [][]driver.Value{{"Z", "A", float64(0.5)}}}
		}, nil)

		collector.scrapeBegin = time.Now()
		collector.executeContext(context.Background())
		samples := gatherHistogramSamples(t, collector)
		requireSample(t, samples, "test_label_order_duration_bucket", map[string]string{"cluster": "c1", "zeta": "Z", "alpha": "A", "le": "1"}, 1)
		labels := map[string]string{"cluster": "c1", "zeta": "Z", "alpha": "A"}
		requireSample(t, samples, "test_label_order_duration_count", labels, 1)
		requireSample(t, samples, "test_label_order_duration_sum", labels, 0.5)
	})
}

func TestHistogramAcceptanceFailureAtomicityAndTTL(t *testing.T) {
	t.Run("successful retry replaces the empty snapshot for a full TTL", func(t *testing.T) {
		query := makeTestQuery("test_failed_ttl", []string{"datname"}, map[string]*Column{"duration": {Name: "duration", Usage: HISTOGRAM, Bucket: []float64{1}}}, []string{"duration"})
		query.TTL = 60
		queryCount := 0
		collector := newStubCollector(t, query, func() driver.Rows {
			val := driver.Value("invalid")
			if queryCount > 1 {
				val = float64(0.5)
			}
			return &stubRows{columns: []string{"datname", "duration"}, values: [][]driver.Value{{"db", val}}}
		}, &queryCount)

		firstScrape := time.Now()
		collector.Server.scrapeBegin = firstScrape
		first := make(chan prometheus.Metric, 4)
		collector.Collect(first)
		if queryCount != 1 || len(first) != 0 || collector.Error() == nil {
			t.Fatalf("first: queries=%d metrics=%d err=%v", queryCount, len(first), collector.Error())
		}

		second := make(chan prometheus.Metric, 4)
		collector.Collect(second)
		if queryCount != 2 || len(second) != 4 || collector.CacheHit() || collector.Error() != nil {
			t.Fatalf("retry: queries=%d metrics=%d hit=%v err=%v", queryCount, len(second), collector.CacheHit(), collector.Error())
		}

		collector.Server.scrapeBegin = firstScrape.Add(60*time.Second - time.Nanosecond)
		third := make(chan prometheus.Metric, 4)
		collector.Collect(third)
		if queryCount != 2 || len(third) != 4 || !collector.CacheHit() || collector.Error() != nil {
			t.Fatalf("cached success: queries=%d metrics=%d hit=%v err=%v", queryCount, len(third), collector.CacheHit(), collector.Error())
		}
	})

	t.Run("query start errors are atomic", func(t *testing.T) {
		for _, tt := range []struct {
			name string
			err  error
			want string
		}{
			{"driver error", errors.New("query start failed"), "query start failed"},
			{"deadline", context.DeadlineExceeded, "timeout"},
		} {
			t.Run(tt.name, func(t *testing.T) {
				query := makeTestQuery("test_query_error", []string{"datname"}, map[string]*Column{
					"current":  {Name: "current", Usage: GAUGE},
					"duration": {Name: "duration", Usage: HISTOGRAM, Bucket: []float64{1}},
				}, []string{"current", "duration"})
				query.Timeout = 1
				collector := newStubErrorCollector(t, query, tt.err)
				collector.result = []prometheus.Metric{
					prometheus.MustNewConstMetric(collector.descriptors["current"], prometheus.GaugeValue, 99, "db"),
					prometheus.MustNewConstMetric(collector.histogramDesc["duration"].count, prometheus.GaugeValue, 1, "db"),
				}
				collector.scrapeBegin = time.Now()
				collector.executeContext(context.Background())
				if err := collector.Error(); err == nil || !strings.Contains(err.Error(), tt.want) || collector.ResultSize() != 0 {
					t.Fatalf("err=%v results=%d", err, collector.ResultSize())
				}
			})
		}
	})

	t.Run("rows.Err is atomic", func(t *testing.T) {
		query := makeTestQuery("test_rows_error", []string{"datname"}, map[string]*Column{
			"current":  {Name: "current", Usage: GAUGE},
			"duration": {Name: "duration", Usage: HISTOGRAM, Bucket: []float64{1}},
		}, []string{"current", "duration"})
		iterErr := errors.New("driver rows failed")
		collector := newStubCollector(t, query, func() driver.Rows {
			return &stubRows{
				columns: []string{"datname", "current", "duration"},
				values:  [][]driver.Value{{"db", int64(1), float64(0.5)}},
				err:     iterErr,
			}
		}, nil)
		collector.result = []prometheus.Metric{
			prometheus.MustNewConstMetric(collector.descriptors["current"], prometheus.GaugeValue, 99, "db"),
		}
		collector.scrapeBegin = time.Now()
		collector.executeContext(context.Background())
		if err := collector.Error(); !errors.Is(err, iterErr) || collector.ResultSize() != 0 {
			t.Fatalf("err=%v results=%d", err, collector.ResultSize())
		}
	})
}

func TestHistogramAcceptanceDeterminismConcurrencyAndReload(t *testing.T) {
	t.Run("deterministic result order", func(t *testing.T) {
		query := makeTestQuery("test_order", []string{"left", "right"}, map[string]*Column{
			"second": {Name: "second", Usage: HISTOGRAM, Bucket: []float64{10}},
			"first":  {Name: "first", Usage: HISTOGRAM, Bucket: []float64{1}},
		}, []string{"second", "first"})
		queryCount := 0
		collector := newStubCollector(t, query, func() driver.Rows {
			rows := [][]driver.Value{{"a", "bc", float64(5), float64(0.5)}, {"ab", "c", float64(20), float64(2)}}
			if queryCount == 1 {
				rows[0], rows[1] = rows[1], rows[0]
			}
			return &stubRows{columns: []string{"left", "right", "second", "first"}, values: rows}
		}, &queryCount)

		scrape := func() []histogramPoint {
			t.Helper()
			collector.scrapeBegin = time.Now()
			collector.executeContext(context.Background())
			if err := collector.Error(); err != nil || collector.ResultSize() != 16 {
				t.Fatalf("err=%v results=%d, want nil and 16", err, collector.ResultSize())
			}
			return metricSequence(t, collector.result)
		}
		first, second := scrape(), scrape()
		if !reflect.DeepEqual(first, second) {
			t.Fatalf("order changed:\nfirst:  %v\nsecond: %v", first, second)
		}
	})

	t.Run("concurrent collect is race-safe", func(t *testing.T) {
		query := makeTestQuery("test_concurrent", []string{"datname"}, map[string]*Column{"duration": {Name: "duration", Usage: HISTOGRAM, Bucket: []float64{1, 10}}}, []string{"duration"})
		collector := newStubCollector(t, query, func() driver.Rows {
			return &stubRows{columns: []string{"datname", "duration"}, values: [][]driver.Value{{"db", float64(0.5)}, {"db", float64(5)}}}
		}, nil)
		collector.Server.DisableCache = true
		collector.Server.scrapeBegin = time.Now()

		const workers = 12
		errCh := make(chan error, workers)
		var wg sync.WaitGroup
		for range workers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				ch := make(chan prometheus.Metric, 5)
				collector.Collect(ch)
				if len(ch) != 5 {
					errCh <- fmt.Errorf("got %d metrics, want 5", len(ch))
				}
			}()
		}
		wg.Wait()
		close(errCh)
		for err := range errCh {
			t.Error(err)
		}
	})

	t.Run("reload discards cached collector", func(t *testing.T) {
		oldQuery := makeTestQuery("reload_hist", []string{"datname"}, map[string]*Column{"duration": {Name: "duration", Usage: HISTOGRAM, Bucket: []float64{1}}}, []string{"duration"})
		server := NewServer("postgresql://u:p@localhost:5432/postgres")
		oldCollector := NewCollector(oldQuery, server)
		oldCollector.result = []prometheus.Metric{
			prometheus.MustNewConstMetric(oldCollector.histogramDesc["duration"].count, prometheus.GaugeValue, 1, "db"),
		}
		server.queries = map[string]*Query{"reload_hist": oldQuery}
		server.Collectors = []*Collector{oldCollector}
		server.Planned = true
		server.ResetStats()

		path := filepath.Join(t.TempDir(), "pg_exporter.yml")
		content := []byte("reload_hist:\n  query: SELECT 'db' AS datname, 0.5 AS duration\n  metrics:\n    - datname: {usage: LABEL}\n    - duration:\n        usage: HISTOGRAM\n        bucket: [2, 4]\n")
		if err := os.WriteFile(path, content, 0o644); err != nil {
			t.Fatal(err)
		}
		exp := &Exporter{configPath: path, server: server, servers: map[string]*Server{}, queries: server.queries}
		if err := exp.Reload(); err != nil {
			t.Fatalf("reload failed: %v", err)
		}
		if server.Planned || server.Collectors != nil {
			t.Fatal("reload retained planned state or old collectors")
		}
		server.Plan()
		if len(server.Collectors) != 1 || server.Collectors[0] == oldCollector || server.Collectors[0].ResultSize() != 0 {
			t.Fatalf("unexpected replanned collectors: %+v", server.Collectors)
		}
		if got := server.Collectors[0].Columns["duration"].Bucket; !reflect.DeepEqual(got, []float64{2, 4}) {
			t.Fatalf("reloaded buckets = %v, want [2 4]", got)
		}
	})
}
