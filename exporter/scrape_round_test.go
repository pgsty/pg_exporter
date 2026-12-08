package exporter

import (
	"bytes"
	"compress/gzip"
	"context"
	"database/sql/driver"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
)

func startMetricsRequest(h http.Handler, r *http.Request) <-chan *httptest.ResponseRecorder {
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		done <- w
	}()
	return done
}

func TestMetricsShareGather(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		var queries, prechecks atomic.Int32
		s := contextTestServer(t, func(context.Context, string) (driver.Rows, error) {
			n := queries.Add(1)
			<-release
			return scalarRows(int64(n)), nil
		})
		s.beforeScrape = func(context.Context, *Server) error {
			prechecks.Add(1)
			s.UP = true
			return nil
		}
		contextTestCollector(t, s, strings.Replace(blockingCollector, "ttl: 60", "ttl: 0", 1))
		e := &Exporter{server: s}
		e.setupInternalMetrics()
		reg := prometheus.NewRegistry()
		h := newHTTPServer(e, "/custom", reg, reg).Handler
		var readers [7]<-chan *httptest.ResponseRecorder
		for i := range readers {
			r := httptest.NewRequest("GET", "/custom", nil)
			if i == 0 {
				r.URL.RawQuery = "name%5B%5D=slow_value"
				r.Header.Set("Accept-Encoding", "gzip")
			}
			readers[i] = startMetricsRequest(h, r)
		}
		synctest.Wait()
		close(release)
		for i, done := range readers {
			w := <-done
			body := w.Body.String()
			if i == 0 {
				if w.Header().Get("Content-Encoding") != "gzip" {
					t.Fatal("missing requested gzip encoding")
				}
				z, err := gzip.NewReader(w.Body)
				if err != nil {
					t.Fatal(err)
				}
				b, err := io.ReadAll(z)
				if err != nil {
					t.Fatal(err)
				}
				if err := z.Close(); err != nil {
					t.Fatal(err)
				}
				body = string(b)
				if strings.Contains(body, "pg_up") {
					t.Fatal("name filter ignored")
				}
			} else if !strings.Contains(body, "pg_exporter_scrape_total_count 1\n") {
				t.Fatalf("reader %d did not get the shared exporter snapshot", i)
			}
			if w.Code != 200 || !strings.Contains(body, "slow_value 1\n") {
				t.Fatalf("reader %d: HTTP %d, missing first SQL result", i, w.Code)
			}
		}
		w := <-startMetricsRequest(h, httptest.NewRequest("GET", "/custom", nil))
		for _, want := range []string{"slow_value 2\n", "pg_exporter_scrape_total_count 2\n", `promhttp_metric_handler_requests_total{code="200"} 7`} {
			if !strings.Contains(w.Body.String(), want) {
				t.Fatalf("next pass missing %q", want)
			}
		}
		if prechecks.Load() != 2 || queries.Load() != 2 {
			t.Fatalf("prechecks=%d SQL=%d", prechecks.Load(), queries.Load())
		}
	})
}

func TestMetricsCancellationAtCollectorBoundary(t *testing.T) {
	for _, tc := range []struct {
		name       string
		keepReader bool
	}{
		{"all readers leave", false}, {"one reader stays", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				release := make(chan struct{})
				var tail atomic.Int32
				s := contextTestServer(t, func(_ context.Context, query string) (driver.Rows, error) {
					if query == "SELECT first" {
						<-release
						cancel() // HTTP goroutines may still be asleep when SQL returns
					} else {
						tail.Add(1)
					}
					return scalarRows(int64(7)), nil
				})
				def := strings.Replace(blockingCollector, "timeout: -1", "timeout: 1", 1)
				first := contextTestCollector(t, s, strings.ReplaceAll(def, "slow", "first"))
				contextTestCollector(t, s, strings.ReplaceAll(def, "slow", "tail"))
				h := newMetricsHandler(&Exporter{server: s, disableIntro: true}, nil)
				r := httptest.NewRequest("GET", "/metrics", nil)
				leader := startMetricsRequest(h, r.WithContext(ctx))
				synctest.Wait()
				peer := r.Clone(ctx)
				if tc.keepReader {
					peer = r.Clone(context.Background())
				}
				follower := startMetricsRequest(h, peer)
				synctest.Wait()
				close(release)
				wantStatus, wantTail := 503, int32(0)
				if tc.keepReader {
					wantStatus, wantTail = 200, 1
				}
				a, b := <-leader, <-follower
				if a.Code != 503 || b.Code != wantStatus || tail.Load() != wantTail || first.ResultSize() != 1 {
					t.Fatalf("HTTP %d/%d, tail queries=%d, cached first results=%d", a.Code, b.Code, tail.Load(), first.ResultSize())
				}
			})
		})
	}
}

func TestMetricsReaderBudgetsAndDraining(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		var queries atomic.Int32
		s := contextTestServer(t, func(context.Context, string) (driver.Rows, error) {
			queries.Add(1)
			<-release
			return scalarRows(int64(7)), nil
		})
		contextTestCollector(t, s, strings.Replace(blockingCollector, "timeout: -1", "timeout: 2", 1))
		h := newMetricsHandler(&Exporter{server: s, disableIntro: true}, nil)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		r := httptest.NewRequest("GET", "/metrics", nil)
		first := startMetricsRequest(h, r.WithContext(ctx))
		synctest.Wait()
		short := func() <-chan *httptest.ResponseRecorder {
			req := r.Clone(context.Background())
			req.Header.Set("X-Prometheus-Scrape-Timeout-Seconds", "0.1")
			return startMetricsRequest(h, req)
		}
		if w := <-short(); w.Code != 503 {
			t.Fatalf("short reader got %d", w.Code)
		}
		cancel()
		synctest.Wait()
		select {
		case <-first:
			t.Fatal("last reader returned before bounded SQL finished")
		default:
		}
		if w := <-short(); w.Code != 503 {
			t.Fatalf("reader waiting for cleanup got %d", w.Code)
		}
		next := startMetricsRequest(h, r)
		synctest.Wait()
		close(release)
		a, b := <-first, <-next
		if a.Code != 503 || b.Code != 200 || !strings.Contains(b.Body.String(), "slow_value 7") || queries.Load() != 1 {
			t.Fatalf("HTTP %d/%d, SQL=%d", a.Code, b.Code, queries.Load())
		}
	})
}

func TestMetricsLateReaderCannotExtendPass(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var queries atomic.Int32
		s := contextTestServer(t, func(ctx context.Context, _ string) (driver.Rows, error) {
			queries.Add(1)
			<-ctx.Done()
			return nil, ctx.Err()
		})
		contextTestCollector(t, s, blockingCollector)
		h := newMetricsHandler(&Exporter{server: s, disableIntro: true}, nil)
		start := time.Now()
		first := startMetricsRequest(h, httptest.NewRequest("GET", "/metrics", nil))
		time.Sleep(20 * time.Second)
		late := startMetricsRequest(h, httptest.NewRequest("GET", "/metrics", nil))
		a, b := <-first, <-late
		if a.Code != 503 || b.Code != 503 || time.Since(start) != 30*time.Second || queries.Load() != 1 {
			t.Fatalf("HTTP %d/%d after %s, SQL calls=%d", a.Code, b.Code, time.Since(start), queries.Load())
		}
	})
}

func TestMetricsAdmissionIncludesSlowWriters(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := contextTestServer(t, func(context.Context, string) (driver.Rows, error) { return scalarRows(int64(7)), nil })
		contextTestCollector(t, s, blockingCollector)
		h := newMetricsHandler(&Exporter{server: s, disableIntro: true}, nil)
		release := make(chan struct{})
		for range 32 {
			w := &blockedMetricsWriter{httptest.NewRecorder(), make(chan struct{}, 1), release}
			go h.ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
			<-w.entered
		}
		w := <-startMetricsRequest(h, httptest.NewRequest("GET", "/metrics", nil))
		close(release)
		synctest.Wait()
		if w.Code != 503 || !strings.Contains(w.Body.String(), "exporter busy") {
			t.Fatalf("full admission: %d %s", w.Code, w.Body)
		}
		if next := <-startMetricsRequest(h, httptest.NewRequest("GET", "/metrics", nil)); next.Code != 200 {
			t.Fatalf("after cleanup: %d", next.Code)
		}
	})
}

func TestMetricsGatherFailureLoggedOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var logs bytes.Buffer
		defer SetLogger(currentLogger())
		SetLogger(configureLogger("error", "logfmt", &logs))
		release := make(chan struct{})
		extra := prometheus.GathererFunc(func() ([]*dto.MetricFamily, error) {
			<-release
			return nil, context.DeadlineExceeded // from the gatherer; each HTTP budget is still live
		})
		h := newMetricsHandler(&Exporter{disableIntro: true}, extra)
		var readers [7]<-chan *httptest.ResponseRecorder
		for i := range readers {
			readers[i] = startMetricsRequest(h, httptest.NewRequest("GET", "/metrics", nil))
		}
		synctest.Wait()
		close(release)
		for _, done := range readers {
			if w := <-done; w.Code != 500 {
				t.Fatalf("gather error HTTP %d", w.Code)
			}
		}
		if n := strings.Count(logs.String(), "error gathering metrics"); n != 1 {
			t.Fatalf("gather logs=%d: %s", n, &logs)
		}
	})
}
