package exporter

import (
	"context"
	"fmt"
	"html"
	"math"
	"net/http"
	"net/url"
	pathpkg "path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	dto "github.com/prometheus/client_model/go"
)

const httpWriteTimeout = 30 * time.Second

// collectionLock is a zero-value-ready mutex with cancelable acquisition for
// HTTP callers. Collection, reload, and close serialize through the same lock.
type collectionLock struct {
	once  sync.Once
	token chan struct{}
}

func (l *collectionLock) Lock() {
	_ = l.LockContext(context.Background())
}

func (l *collectionLock) LockContext(ctx context.Context) error {
	l.once.Do(func() { l.token = make(chan struct{}, 1) })
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case l.token <- struct{}{}:
		if err := ctx.Err(); err != nil {
			l.Unlock()
			return err
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (l *collectionLock) Unlock() { <-l.token }

type requestCollector struct {
	*Exporter
	ctx context.Context
}

func (c requestCollector) Collect(ch chan<- prometheus.Metric) {
	c.collect(c.ctx, ch)
}

func scrapeBudget(r *http.Request) time.Duration {
	seconds, err := strconv.ParseFloat(r.Header.Get("X-Prometheus-Scrape-Timeout-Seconds"), 64)
	if err == nil && !math.IsNaN(seconds) && seconds > 0 && seconds < httpWriteTimeout.Seconds() {
		return time.Duration(seconds * float64(time.Second))
	}
	return httpWriteTimeout
}

// newMetricsHandler admits at most two requests (including waiters and slow
// responses). SQL collection remains serial, while a second scraper waits
// within its budget and reuses valid caches.
func newMetricsHandler(e *Exporter, extra prometheus.Gatherer) http.Handler {
	inFlight := make(chan struct{}, 2)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), scrapeBudget(r))
		defer cancel()
		select {
		case inFlight <- struct{}{}:
			defer func() { <-inFlight }()
		default:
			http.Error(w, "exporter busy; retry later", http.StatusServiceUnavailable)
			return
		}
		families, err := gatherMetrics(ctx, e, extra)
		if ctx.Err() != nil {
			http.Error(w, "scrape canceled or timed out", http.StatusServiceUnavailable)
			return
		}
		promhttp.HandlerFor(prometheus.GathererFunc(func() ([]*dto.MetricFamily, error) {
			return families, err
		}), promhttp.HandlerOpts{}).ServeHTTP(w, r)
	})
}

func gatherMetrics(ctx context.Context, e *Exporter, extra prometheus.Gatherer) ([]*dto.MetricFamily, error) {
	if err := e.lock.LockContext(ctx); err != nil {
		return nil, err
	}
	defer e.lock.Unlock() // release before encoding or network writes
	registry := prometheus.NewRegistry()
	registry.MustRegister(requestCollector{Exporter: e, ctx: ctx})
	return (prometheus.Gatherers{extra, registry}).Gather()
}

// validateTelemetryPath verifies that path can register cleanly alongside all
// fixed endpoints and that a GET request actually resolves to the metrics handler
// under both modern Go ServeMux and go1.21 ServeMux (GODEBUG=httpmuxgo121=1).
func validateTelemetryPath(path string) (err error) {
	if path == "" {
		return fmt.Errorf("web.telemetry-path must not be empty")
	}
	if path[0] != '/' {
		return fmt.Errorf("web.telemetry-path %q must start with '/'", path)
	}
	uri, parseErr := url.ParseRequestURI(path)
	if parseErr != nil || strings.ContainsAny(path, "?#") || uri.RawQuery != "" || uri.Fragment != "" {
		return fmt.Errorf("web.telemetry-path %q must be a valid URL path without query or fragment", path)
	}
	decoded := uri.Path
	if strings.ContainsAny(decoded, "{}") {
		return fmt.Errorf("web.telemetry-path %q must be a literal URL path without ServeMux wildcards", path)
	}
	if cleaned := pathpkg.Clean(path); path != cleaned && path != cleaned+"/" {
		return fmt.Errorf("web.telemetry-path %q must be a canonical URL path (did you mean %q?)", path, cleaned)
	}

	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("invalid or conflicting web.telemetry-path %q: %v", path, recovered)
		}
	}()
	// Check decoded form so percent-encoded conflicts like "/%75p" fail even on go1.21 ServeMux.
	registerHTTPRoutes(http.NewServeMux(), &Exporter{}, decoded, http.NotFoundHandler())

	// Verify the active mux actually dispatches requests for path to the metrics handler itself.
	mux := http.NewServeMux()
	probe := http.HandlerFunc(http.NotFound)
	registerHTTPRoutes(mux, &Exporter{}, path, &probe)
	if handler, _ := mux.Handler(&http.Request{Method: http.MethodGet, URL: uri}); handler != &probe {
		return fmt.Errorf("web.telemetry-path %q cannot reach the metrics handler; use a literal unescaped path", path)
	}
	return nil
}

func registerHTTPRoutes(mux *http.ServeMux, e *Exporter, telemetryPath string, telemetryHandler http.Handler) {
	mux.HandleFunc("/", titleHandler(telemetryPath))
	mux.HandleFunc("/version", VersionFunc)
	mux.HandleFunc("/reload", e.ReloadFunc)
	mux.HandleFunc("/stat", e.StatFunc)
	mux.HandleFunc("/explain", e.ExplainFunc)

	for _, path := range []string{"/up", "/read", "/health", "/liveness", "/readiness"} {
		mux.HandleFunc(path, e.UpCheckFunc)
	}
	for _, path := range []string{"/primary", "/leader", "/master", "/read-write", "/rw"} {
		mux.HandleFunc(path, e.PrimaryCheckFunc)
	}
	for _, path := range []string{"/replica", "/standby", "/slave", "/read-only", "/ro"} {
		mux.HandleFunc(path, e.ReplicaCheckFunc)
	}

	mux.Handle(telemetryPath, telemetryHandler)
}

/* ================ HTTP Handlers ================ */

func (e *Exporter) ExplainFunc(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	if e == nil || e.server == nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte("exporter unavailable"))
		return
	}
	_, _ = w.Write([]byte(e.Explain()))
}

func (e *Exporter) StatFunc(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	if e == nil || e.server == nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte("exporter unavailable"))
		return
	}
	_, _ = w.Write([]byte(e.Stat()))
}

// writeHealth reads the atomic health snapshot once and derives both HTTP
// status code and body from that single value.
func (e *Exporter) writeHealth(w http.ResponseWriter, requireState int32) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	if e == nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte("unknown"))
		return
	}
	state := e.healthStatus.Load()
	status := healthStatusText(state)
	code := http.StatusServiceUnavailable
	if state == healthStatusPrimary || state == healthStatusReplica {
		if requireState == 0 || state == requireState {
			code = http.StatusOK
		} else {
			code = http.StatusNotFound
		}
	}
	w.WriteHeader(code)
	_, _ = w.Write([]byte(status))
}

func (e *Exporter) UpCheckFunc(w http.ResponseWriter, _ *http.Request) {
	e.writeHealth(w, 0)
}

func (e *Exporter) PrimaryCheckFunc(w http.ResponseWriter, _ *http.Request) {
	e.writeHealth(w, healthStatusPrimary)
}

func (e *Exporter) ReplicaCheckFunc(w http.ResponseWriter, _ *http.Request) {
	e.writeHealth(w, healthStatusReplica)
}

func (e *Exporter) ReloadFunc(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	if r.Method != http.MethodPost && r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET, POST")
		w.WriteHeader(http.StatusMethodNotAllowed)
		_, _ = w.Write([]byte("method not allowed"))
		return
	}
	if e == nil {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("fail to reload: exporter unavailable"))
		return
	}
	if err := e.Reload(); err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = fmt.Fprintf(w, "fail to reload: %s", err.Error())
		return
	}
	_, _ = w.Write([]byte("server reloaded"))
}

func VersionFunc(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = fmt.Fprintf(w, "pg_exporter version %s\nrevision: %s\nbranch: %s\ngo version: %s\nbuild date: %s\ngoos: %s\ngoarch: %s",
		Version, Revision, Branch, GoVersion, BuildDate, GOOS, GOARCH)
}

func titleHandler(telemetryPath string) http.HandlerFunc {
	body := []byte(`<html><head><title>PG Exporter</title></head><body><h1>PG Exporter</h1><p><a href='` + html.EscapeString(telemetryPath) + `'>Metrics</a></p></body></html>`)
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=UTF-8")
		_, _ = w.Write(body)
	}
}
