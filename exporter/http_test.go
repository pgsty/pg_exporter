package exporter

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
)

func TestValidateTelemetryPath(t *testing.T) {
	// Detect the active mux independently of the validator and GODEBUG text.
	probe := http.NewServeMux()
	probe.Handle("/{path}", http.NotFoundHandler())
	_, pattern := probe.Handler(httptest.NewRequest(http.MethodGet, "/probe", nil))
	modernMux := pattern == "/{path}"

	for _, tt := range []struct {
		path   string
		wantOK bool
	}{
		{"/metrics", true},
		{"/custom/metrics", true},
		{"/custom/metrics/", true},
		{"/%6detrics", modernMux},
		{"/custom%2Fmetrics", modernMux},
		{"/%2e/metrics", modernMux},
		{"/^/%2f", false},
		{"/%5E/%2f", modernMux},
	} {
		t.Run("reach/"+tt.path, func(t *testing.T) {
			err := validateTelemetryPath(tt.path)
			if (err == nil) != tt.wantOK {
				t.Fatalf("validateTelemetryPath(%q) err=%v, wantOK=%v (modern=%v)", tt.path, err, tt.wantOK, modernMux)
			}
			if err != nil {
				return
			}
			mux := http.NewServeMux()
			registerHTTPRoutes(mux, &Exporter{}, tt.path, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte("metrics handler"))
			}))
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, tt.path, nil))
			if w.Code != http.StatusOK || w.Body.String() != "metrics handler" {
				t.Fatalf("accepted path reaches HTTP %d, body %q", w.Code, w.Body.String())
			}
		})
	}

	errCases := []struct{ name, path, wantErr string }{
		{"redirect instead of metrics", "/^/%2f", "cannot reach the metrics handler"},
		{"empty", "", "must not be empty"},
		{"missing leading slash", "metrics", "must start with '/'"},
		{"reserved endpoint", "/up", "invalid or conflicting"},
		{"escaped reserved endpoint", "/%75p", "invalid or conflicting"},
		{"root endpoint", "/", "invalid or conflicting"},
		{"wildcard", "/{x...}", "literal URL path"},
		{"end wildcard", "/{$}", "literal URL path"},
		{"nested wildcard", "/metrics/{id}", "literal URL path"},
		{"malformed escape", "/metrics/%zz", "valid URL path"},
		{"query", "/metrics?format=text", "valid URL path"},
		{"fragment", "/metrics#internal", "valid URL path"},
	}
	for _, tt := range errCases {
		t.Run(tt.name, func(t *testing.T) {
			if err := validateTelemetryPath(tt.path); err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("validateTelemetryPath(%q) = %v, want %q", tt.path, err, tt.wantErr)
			}
		})
	}
}

func TestHTTPHandlersAndUnavailableGuards(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)

	wTitle := httptest.NewRecorder()
	titleHandler("/custom/metrics")(wTitle, req)
	if wTitle.Code != http.StatusOK || !strings.Contains(wTitle.Body.String(), "/custom/metrics") {
		t.Fatalf("titleHandler = %d %s", wTitle.Code, wTitle.Body.String())
	}

	wVer := httptest.NewRecorder()
	VersionFunc(wVer, req)
	if wVer.Code != http.StatusOK || !strings.Contains(wVer.Body.String(), "pg_exporter version") {
		t.Fatalf("VersionFunc = %d %s", wVer.Code, wVer.Body.String())
	}

	// Nil and server-less exporter must respond with 503 rather than panic.
	for _, target := range []*Exporter{nil, {}} {
		wExplain := httptest.NewRecorder()
		target.ExplainFunc(wExplain, req)
		if wExplain.Code != http.StatusServiceUnavailable {
			t.Fatalf("ExplainFunc status = %d, want 503", wExplain.Code)
		}
		wStat := httptest.NewRecorder()
		target.StatFunc(wStat, req)
		if wStat.Code != http.StatusServiceUnavailable {
			t.Fatalf("StatFunc status = %d, want 503", wStat.Code)
		}
		wUp := httptest.NewRecorder()
		target.UpCheckFunc(wUp, req)
		if wUp.Code != http.StatusServiceUnavailable || wUp.Body.String() != "unknown" {
			t.Fatalf("UpCheckFunc = %d %q, want 503 unknown", wUp.Code, wUp.Body.String())
		}
	}

	// Nil exporter ReloadFunc returns 500 rather than panic.
	var nilExp *Exporter
	wNilReload := httptest.NewRecorder()
	nilExp.ReloadFunc(wNilReload, httptest.NewRequest(http.MethodPost, "/reload", nil))
	if wNilReload.Code != http.StatusInternalServerError {
		t.Fatalf("nil ReloadFunc = %d, want 500", wNilReload.Code)
	}

	// ReloadFunc rejects non-GET/POST methods.
	wMethod := httptest.NewRecorder()
	(&Exporter{}).ReloadFunc(wMethod, httptest.NewRequest(http.MethodDelete, "/reload", nil))
	if wMethod.Code != http.StatusMethodNotAllowed {
		t.Fatalf("ReloadFunc DELETE = %d, want 405", wMethod.Code)
	}
}

func TestNewHTTPServerRoutesAndTimeouts(t *testing.T) {
	s := NewServer("postgresql://u:p@localhost:5432/postgres")
	s.beforeScrape = func(_ context.Context, srv *Server) error { srv.UP, srv.Version = true, 160000; return nil }
	s.Planned = true
	s.Collectors = []*Collector{makeCachedCollectorForServer(s, "q_http", 42)}
	s.ResetStats()

	e := &Exporter{server: s, servers: map[string]*Server{}}
	e.setupInternalMetrics()
	e.health.set(true, false, false)

	reg := prometheus.NewRegistry()
	srv := newHTTPServer(e, "/metrics", reg, reg)
	if srv.ReadHeaderTimeout != httpReadHeaderTimeout ||
		srv.ReadTimeout != httpReadTimeout ||
		srv.WriteTimeout != httpWriteTimeout ||
		srv.IdleTimeout != httpIdleTimeout {
		t.Fatalf("unexpected HTTP timeouts: %+v", srv)
	}

	for _, tc := range []struct {
		path       string
		wantStatus int
		wantBody   string
	}{
		{"/", http.StatusOK, "/metrics"},
		{"/version", http.StatusOK, "pg_exporter version"},
		{"/explain", http.StatusOK, "q_http"},
		{"/stat", http.StatusOK, "q_http"},
		{"/up", http.StatusOK, "primary"},
		{"/health", http.StatusOK, "primary"},
		{"/read", http.StatusOK, "primary"},
		{"/liveness", http.StatusOK, "primary"},
		{"/readiness", http.StatusOK, "primary"},
		{"/primary", http.StatusOK, "primary"},
		{"/leader", http.StatusOK, "primary"},
		{"/master", http.StatusOK, "primary"},
		{"/read-write", http.StatusOK, "primary"},
		{"/rw", http.StatusOK, "primary"},
		{"/replica", http.StatusNotFound, "primary"},
		{"/standby", http.StatusNotFound, "primary"},
		{"/slave", http.StatusNotFound, "primary"},
		{"/read-only", http.StatusNotFound, "primary"},
		{"/ro", http.StatusNotFound, "primary"},
	} {
		t.Run(tc.path, func(t *testing.T) {
			w := httptest.NewRecorder()
			srv.Handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, tc.path, nil))
			if w.Code != tc.wantStatus || !strings.Contains(w.Body.String(), tc.wantBody) {
				t.Fatalf("GET %s = %d %q, want %d containing %q", tc.path, w.Code, w.Body.String(), tc.wantStatus, tc.wantBody)
			}
		})
	}

	t.Run("/metrics", func(t *testing.T) {
		w := httptest.NewRecorder()
		srv.Handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		requireSample(t, readMetrics(t, w), "q_http_value", map[string]string{"datname": "db"}, 42)
	})
}
