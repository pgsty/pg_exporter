package exporter

import (
	"context"
	"database/sql/driver"
	"errors"
	"net/http/httptest"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

func TestLongTTLFailureBackoff(t *testing.T) {
	for _, tc := range []struct {
		name   string
		ttl    float64
		delays []int
	}{
		{"minute", 60, []int{0, 5, 10, 20, 40, 60, 60}},
		{"five minutes", 300, []int{0, 5, 10, 20, 40, 80, 160, 300, 300}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				calls := 0
				s := contextTestServer(t, func(context.Context, string) (driver.Rows, error) {
					calls++
					time.Sleep(2 * time.Second)
					return nil, errors.New("refresh failed")
				})
				c := contextTestCollector(t, s, blockingCollector)
				c.TTL = tc.ttl
				pass := func() collectOutcome {
					// The database pass began before this collector was reached.
					return c.collectWithParams(context.Background(), make(chan prometheus.Metric, 1), time.Now().Add(-30*time.Second), false, "postgres")
				}
				for i, seconds := range tc.delays {
					out := pass()
					if calls != i+1 || out.err == nil || out.cacheHit || out.cacheTTL != float64(seconds) {
						t.Fatalf("attempt %d: SQL calls=%d outcome=%+v", i+1, calls, out)
					}
					if seconds > 0 {
						time.Sleep(time.Duration(seconds)*time.Second - time.Nanosecond)
						out = pass()
						if calls != i+1 || out.err == nil || !out.cacheHit || out.cacheTTL != time.Nanosecond.Seconds() {
							t.Fatalf("before deadline %d: SQL calls=%d outcome=%+v", i+1, calls, out)
						}
						time.Sleep(time.Nanosecond)
					}
				}
			})
		})
	}
}

func TestPredicateSkipEndsFailureBackoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		calls := 0
		s := contextTestServer(t, func(_ context.Context, sql string) (driver.Rows, error) {
			if sql != "SELECT gate" {
				t.Fatalf("unexpected main query %q", sql)
			}
			calls++
			if calls != 3 {
				return nil, errors.New("predicate failed")
			}
			return &stubRows{columns: []string{"pass"}, colTypes: []string{"BOOL"}, values: [][]driver.Value{{false}}}, nil
		})
		c := contextTestCollector(t, s, "probe:\n  query: SELECT value\n  ttl: 300\n  predicate_queries:\n    - predicate_query: SELECT gate\n  metrics:\n    - value: {usage: GAUGE}\n")
		pass := func() collectOutcome {
			return c.collectWithParams(context.Background(), make(chan prometheus.Metric, 1), time.Now(), false, "postgres")
		}
		for _, want := range []float64{0, 5} {
			if out := pass(); out.err == nil || out.cacheHit || out.cacheTTL != want {
				t.Fatal(out)
			}
		}
		time.Sleep(5 * time.Second)
		if out := pass(); out.err != nil || !out.predicateSkipped || out.cacheTTL != 300 {
			t.Fatal(out)
		}
		time.Sleep(10 * time.Second)
		if out := pass(); !out.cacheHit || !out.predicateSkipped || out.cacheTTL != 290 || calls != 3 {
			t.Fatal(out, calls)
		}
		time.Sleep(290 * time.Second)
		if out := pass(); out.err == nil || out.cacheHit || out.cacheTTL != 0 || calls != 4 {
			t.Fatal(out, calls)
		}
	})
}

func TestLongTTLRetryWithAScrapeEverySecond(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		var attempts []int
		s := contextTestServer(t, func(context.Context, string) (driver.Rows, error) {
			second := int(time.Since(start) / time.Second)
			attempts = append(attempts, second)
			if second == 616 {
				return scalarRows(int64(1)), nil
			}
			return nil, errors.New("refresh failed")
		})
		c := contextTestCollector(t, s, blockingCollector)
		c.TTL = 300
		for second := 0; second <= 917; second++ {
			out := c.collectWithParams(context.Background(), make(chan prometheus.Metric, 1), time.Now(), false, "postgres")
			wantMetric := second >= 616 && second < 916
			if (out.metricCount == 1) != wantMetric || (out.err == nil) != wantMetric {
				t.Fatalf("at %ds: %+v", second, out)
			}
			time.Sleep(time.Second)
		}
		// Recovery at 616s starts a full success TTL. At 916s, the next
		// failure gets its own immediate retry after 300 cacheable seconds.
		if want := []int{0, 1, 6, 16, 36, 76, 156, 316, 616, 916, 917}; !slices.Equal(attempts, want) {
			t.Fatalf("SQL attempts at %v, want %v", attempts, want)
		}
	})
}

func TestFailureRetryCacheBoundaries(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		calls := 0
		s := contextTestServer(t, func(context.Context, string) (driver.Rows, error) {
			calls++
			return nil, errors.New("refresh failed")
		})
		c := contextTestCollector(t, s, blockingCollector)
		pass := func(disabled bool) collectOutcome {
			return c.collectWithParams(context.Background(), make(chan prometheus.Metric, 1), time.Now(), disabled, "postgres")
		}
		c.TTL = 10
		if out := pass(false); out.err == nil || out.cacheTTL != 10 {
			t.Fatal(out)
		}
		time.Sleep(9 * time.Second)
		if out := pass(false); !out.cacheHit || out.cacheTTL != 1 || calls != 1 {
			t.Fatal(out, calls)
		}
		time.Sleep(time.Second)
		if out := pass(false); out.cacheHit || calls != 2 {
			t.Fatal(out, calls)
		}
		c.TTL = 300
		for range 3 {
			if out := pass(true); out.cacheHit || out.cacheTTL != 0 || out.err == nil {
				t.Fatal(out)
			}
		}
		c.TTL = 0
		for range 3 {
			if out := pass(false); out.cacheHit || out.cacheTTL != 0 || out.err == nil {
				t.Fatal(out)
			}
		}
		if calls != 8 {
			t.Fatal(calls)
		}
	})
}

func TestInterruptedUnboundedRetryKeepsNormalTTL(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		calls := 0
		s := contextTestServer(t, func(sqlCtx context.Context, _ string) (driver.Rows, error) {
			calls++
			if calls == 2 {
				cancel()
				return nil, sqlCtx.Err()
			}
			return nil, errors.New("refresh failed")
		})
		c := contextTestCollector(t, s, blockingCollector) // negative YAML timeout
		c.TTL = 60
		pass := func(parent context.Context) collectOutcome {
			return c.collectWithParams(parent, make(chan prometheus.Metric, 1), time.Now(), false, "postgres")
		}
		if out := pass(context.Background()); out.err == nil || out.cacheTTL != 0 {
			t.Fatal(out)
		}
		if out := pass(ctx); !errors.Is(out.err, context.Canceled) || out.cacheTTL != 60 {
			t.Fatal(out)
		}
		time.Sleep(59 * time.Second)
		if out := pass(context.Background()); !out.cacheHit || out.cacheTTL != 1 || calls != 2 {
			t.Fatal(out, calls)
		}
		time.Sleep(time.Second)
		if out := pass(ctx); out.executed || calls != 2 {
			t.Fatal(out, calls)
		}
		if out := pass(context.Background()); out.cacheHit || out.cacheTTL != 0 || calls != 3 {
			t.Fatal(out, calls)
		}
	})
}

func TestRetryDelayCapsBeforeDurationOverflow(t *testing.T) {
	c := &Collector{
		Query:      &Query{TTL: 9e9},
		err:        errors.New("refresh failed"),
		scrapeDone: time.Now(),
		retryAt:    time.Now(),
		retryDelay: 5_000_000_000 * time.Second,
	}
	c.updateFailureRetry(context.Background(), false)
	if c.retryDelay != 9_000_000_000*time.Second || c.retryAt.Sub(c.scrapeDone) != c.retryDelay {
		t.Fatal(c.retryDelay, c.retryAt)
	}
}

func TestMetricsReadersShareFatalRetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var release chan struct{}
		calls := 0
		s := contextTestServer(t, func(context.Context, string) (driver.Rows, error) {
			calls++
			if calls <= 2 {
				return nil, errors.New("refresh failed")
			}
			return scalarRows(int64(9)), nil
		})
		s.beforeScrape = func(context.Context, *Server) error {
			<-release
			s.UP = true
			return nil
		}
		c := contextTestCollector(t, s, blockingCollector)
		c.Fatal = true
		e := &Exporter{server: s}
		e.setupInternalMetrics()
		h := newMetricsHandler(e, nil)
		for i, wantCalls := range []int{1, 2, 2, 3, 3} {
			if i == 3 {
				time.Sleep(5 * time.Second)
			}
			release = make(chan struct{})
			var readers [7]<-chan *httptest.ResponseRecorder
			for j := range readers {
				readers[j] = startMetricsRequest(h, httptest.NewRequest("GET", "/metrics", nil))
			}
			synctest.Wait()
			close(release)
			for _, done := range readers {
				metrics := readMetrics(t, <-done)
				if i >= 3 {
					requireSample(t, metrics, "pg_up", nil, 1)
					requireSample(t, metrics, "slow_value", nil, 9)
				} else {
					requireSample(t, metrics, "pg_up", nil, 0)
					if metrics["slow_value"] != nil {
						t.Fatalf("wave %d: failed query published a sample", i)
					}
				}
			}
			if calls != wantCalls {
				t.Fatalf("wave %d: SQL calls=%d, want %d", i, calls, wantCalls)
			}
		}
	})
}
