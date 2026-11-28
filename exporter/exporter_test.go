package exporter

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lib/pq"
	"github.com/prometheus/client_golang/prometheus"
)

func makeCachedCollectorForServer(s *Server, name string, val float64) *Collector {
	c := NewCollector(makeGaugeQuery(name, 1), s)
	c.TTL = 3600
	c.lastScrape = time.Now()
	c.result = []prometheus.Metric{prometheus.MustNewConstMetric(c.descriptors["value"], prometheus.GaugeValue, val, "db")}
	return c
}

func TestClearLibPQEnvironment(t *testing.T) {
	cleared := []string{"PGSYSCONFDIR", "PGLOCALEDIR", "PGREALM", "PGSERVICEFILE", "PGSERVICE"}
	for _, name := range cleared {
		t.Setenv(name, "test-value")
	}
	t.Setenv("PGHOST", "preserved-host")

	clearLibPQEnvironment()

	for _, name := range cleared {
		if value, exists := os.LookupEnv(name); exists {
			t.Errorf("%s remains set to %q", name, value)
		}
	}
	if value := os.Getenv("PGHOST"); value != "preserved-host" {
		t.Errorf("PGHOST = %q, want preserved-host", value)
	}
}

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

func TestExporterOptionHelpers(t *testing.T) {
	e := &Exporter{}
	WithConfig("/tmp/c.yml")(e)
	WithConstLabels("k=v,env=prod")(e)
	WithCacheDisabled(true)(e)
	WithIntroDisabled(true)(e)
	WithFailFast(true)(e)
	WithNamespace("custom")(e)
	WithTags("a,b")(e)
	WithAutoDiscovery(true)(e)
	WithExcludeDatabase("template0,template1")(e)
	WithIncludeDatabase("app,metrics")(e)
	WithConnectTimeout(500)(e)

	if e.configPath != "/tmp/c.yml" || e.constLabels["k"] != "v" || e.constLabels["env"] != "prod" ||
		!e.disableCache || !e.disableIntro || !e.failFast || !e.autoDiscovery ||
		e.namespace != "custom" || len(e.tags) != 2 ||
		!e.excludeDatabase["template0"] || !e.includeDatabase["app"] || e.connectTimeout != 500 {
		t.Fatalf("options not applied: %+v", e)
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
	}

	// ReloadFunc rejects non-GET/POST methods.
	wMethod := httptest.NewRecorder()
	(&Exporter{}).ReloadFunc(wMethod, httptest.NewRequest(http.MethodDelete, "/reload", nil))
	if wMethod.Code != http.StatusMethodNotAllowed {
		t.Fatalf("ReloadFunc DELETE = %d, want 405", wMethod.Code)
	}
}

func TestHealthHandlersPassiveAndAtomicSnapshot(t *testing.T) {
	var checkCount atomic.Int32
	s := &Server{Database: "postgres", Databases: map[string]bool{"postgres": true}}
	s.beforeScrape = func(_ context.Context, s *Server) error { checkCount.Add(1); return nil }

	e := &Exporter{server: s}
	e.updateHealthState(true, false)
	w := httptest.NewRecorder()
	e.UpCheckFunc(w, httptest.NewRequest(http.MethodGet, "/up", nil))
	if w.Code != http.StatusOK || checkCount.Load() != 0 {
		t.Fatalf("passive health check failed: code=%d probes=%d", w.Code, checkCount.Load())
	}

	// Concurrent state flips must never produce inconsistent HTTP status vs body.
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-done:
				return
			default:
			}
			e.updateHealthState(true, true)
			e.updateHealthState(false, false)
			e.updateHealthState(true, false)
			e.updateHealthStateWithStartup(false, false, true)
			runtime.Gosched()
		}
	}()
	defer func() { close(done); wg.Wait() }()

	for _, tc := range []struct {
		name    string
		handler http.HandlerFunc
	}{
		{"up", e.UpCheckFunc}, {"primary", e.PrimaryCheckFunc}, {"replica", e.ReplicaCheckFunc},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/"+tc.name, nil)
			for range 20000 {
				rec := httptest.NewRecorder()
				tc.handler(rec, req)
				status := rec.Body.String()
				want := http.StatusServiceUnavailable
				if status == "primary" || status == "replica" {
					want = http.StatusOK
					if tc.name != "up" && tc.name != status {
						want = http.StatusNotFound
					}
				}
				if rec.Code != want {
					t.Fatalf("HTTP %d with body %q; want %d", rec.Code, status, want)
				}
			}
		})
	}
}

func TestHealthStateHelpers(t *testing.T) {
	if !isPostgresStartupError(&pq.Error{Code: pgSQLStateCannotConnectNow}) ||
		!isPostgresStartupError(fmt.Errorf("wrapped: %w", &pq.Error{Code: pgSQLStateCannotConnectNow})) ||
		isPostgresStartupError(errors.New("plain")) ||
		isPostgresStartupError(&pq.Error{Code: "08006"}) {
		t.Fatal("isPostgresStartupError classification mismatch")
	}

	e := &Exporter{}
	e.updateHealthStateWithStartup(false, false, true)
	if e.Up() || e.Recovery() || e.Status() != "starting" {
		t.Fatalf("startup state: up=%v rec=%v status=%s", e.Up(), e.Recovery(), e.Status())
	}
	e.updateHealthStateWithStartup(false, false, false)
	if e.Status() != "down" {
		t.Fatalf("down status = %s", e.Status())
	}
	e.updateHealthStateWithStartup(true, true, false)
	if !e.Up() || !e.Recovery() || e.Status() != "replica" {
		t.Fatalf("replica state: status=%s", e.Status())
	}
	e.updateHealthStateWithStartup(true, false, false)
	if !e.Up() || e.Recovery() || e.Status() != "primary" {
		t.Fatalf("primary state: status=%s", e.Status())
	}
}

func TestReloadUpdatesQueriesInPlaceAndNoDeadlock(t *testing.T) {
	s := NewServer("postgresql://u:p@localhost:5432/postgres")
	s.beforeScrape = func(_ context.Context, _ *Server) error { return nil }
	s.Planned = true
	s.queries = map[string]*Query{"old": makeGaugeQuery("old", 1)}
	s.Collectors = []*Collector{NewCollector(makeGaugeQuery("old", 1), s)}
	s.ResetStats()

	cfgPath := filepath.Join(t.TempDir(), "pg_exporter.yml")
	cfg := "q_new:\n  query: SELECT 1 AS value, 'db' AS datname\n  metrics:\n    - datname: {usage: label, description: db}\n    - value: {usage: gauge, description: value}\n"
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}

	e := &Exporter{configPath: cfgPath, server: s, servers: map[string]*Server{}, queries: s.queries}
	e.updateHealthState(true, false)

	// HTTP /reload works end-to-end.
	w := httptest.NewRecorder()
	e.ReloadFunc(w, httptest.NewRequest(http.MethodPost, "/reload", nil))
	if w.Code != http.StatusOK || e.queries["q_new"] == nil || s.queries["q_new"] == nil || s.Planned || s.Collectors != nil {
		t.Fatalf("reload failed: code=%d body=%q planned=%v", w.Code, w.Body.String(), s.Planned)
	}

	// Concurrent reloads alongside health and stat probes must never deadlock.
	probes := []struct {
		path    string
		handler http.HandlerFunc
		want    int
	}{
		{"/up", e.UpCheckFunc, http.StatusOK},
		{"/primary", e.PrimaryCheckFunc, http.StatusOK},
		{"/replica", e.ReplicaCheckFunc, http.StatusNotFound},
		{"/stat", e.StatFunc, http.StatusOK},
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for range 400 {
			if err := e.Reload(); err != nil {
				t.Errorf("concurrent reload: %v", err)
				return
			}
		}
	}()
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 200 {
				for _, probe := range probes {
					rec := httptest.NewRecorder()
					probe.handler(rec, httptest.NewRequest(http.MethodGet, probe.path, nil))
					if rec.Code != probe.want {
						t.Errorf("%s during reload: HTTP %d, want %d", probe.path, rec.Code, probe.want)
						return
					}
				}
			}
		}()
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("concurrent reload and health requests timed out")
	}
}

func TestExporterCollectMetricsAndLifecycle(t *testing.T) {
	t.Run("collect primary and peripheral servers", func(t *testing.T) {
		primary := NewServer("postgresql://u:p@localhost:5432/postgres")
		primary.beforeScrape = func(_ context.Context, s *Server) error { s.UP, s.Version = true, 160000; return nil }
		primary.Planned = true
		primary.Collectors = []*Collector{makeCachedCollectorForServer(primary, "q_primary", 1)}
		primary.ResetStats()

		extra := NewServer("postgresql://u:p@localhost:5432/otherdb")
		extra.Forked = true
		extra.beforeScrape = func(_ context.Context, s *Server) error { s.UP, s.Version = true, 160000; return nil }
		extra.Planned = true
		extra.Collectors = []*Collector{makeCachedCollectorForServer(extra, "q_extra", 2)}
		extra.ResetStats()

		e := &Exporter{server: primary, servers: map[string]*Server{"otherdb": extra}}
		e.setupInternalMetrics()
		e.Collect(make(chan prometheus.Metric, 256))

		if got := readGauge(t, e.metrics.up); got != 1 {
			t.Fatalf("pg_up = %v, want 1", got)
		}
		if e.Status() != "unknown" {
			t.Fatalf("scrape changed health without a probe: %s", e.Status())
		}
		descCh := make(chan *prometheus.Desc, 8)
		e.Describe(descCh)
		if len(descCh) != 0 {
			t.Fatalf("Describe emitted %d descriptors for unchecked exporter", len(descCh))
		}
		e.Close()
	})

	t.Run("recovery retains last known role when down", func(t *testing.T) {
		primary := NewServer("postgresql://u:p@localhost:5432/postgres")
		scrape := 0
		primary.beforeScrape = func(_ context.Context, s *Server) error {
			scrape++
			switch scrape {
			case 1:
				s.UP, s.Version, s.Recovery = true, 160000, true
				return nil
			case 2:
				return errors.New("database unavailable")
			default:
				s.UP, s.Version, s.Recovery = true, 160000, false
				return nil
			}
		}
		primary.Planned = true
		primary.ResetStats()

		e := &Exporter{server: primary, servers: map[string]*Server{}}
		e.setupInternalMetrics()

		e.Collect(make(chan prometheus.Metric, 64))
		if got := readGauge(t, e.metrics.recovery); got != 1 {
			t.Fatalf("after replica scrape = %v, want 1", got)
		}
		e.Collect(make(chan prometheus.Metric, 64))
		if got := readGauge(t, e.metrics.recovery); got != 1 {
			t.Fatalf("after failed scrape = %v, want last known 1", got)
		}
		e.Collect(make(chan prometheus.Metric, 64))
		if got := readGauge(t, e.metrics.recovery); got != 0 {
			t.Fatalf("after reconnect as primary = %v, want 0", got)
		}
	})

	t.Run("disable-intro suppresses internal metrics", func(t *testing.T) {
		s := NewServer("postgresql://u:p@localhost:5432/postgres")
		s.beforeScrape = func(_ context.Context, s *Server) error { s.UP, s.Version = true, 160000; return nil }
		s.Planned = true
		s.Collectors = []*Collector{makeCachedCollectorForServer(s, "q", 1)}
		s.ResetStats()

		e := &Exporter{server: s, servers: map[string]*Server{}, disableIntro: true}
		e.setupInternalMetrics()

		r := prometheus.NewRegistry()
		r.MustRegister(e)
		mfs, err := r.Gather()
		if err != nil {
			t.Fatal(err)
		}
		if len(mfs) != 1 || mfs[0].GetName() != "q_value" {
			t.Fatalf("expected only q_value with disable-intro, got %v", mfs)
		}
	})

	t.Run("fail-fast closes primary pool and non-fail-fast keeps it open", func(t *testing.T) {
		checkErr := errors.New("connectivity check failed")
		for _, failFast := range []bool{true, false} {
			var closed atomic.Bool
			db := openStubDB(t, stubDBOpts{onClose: func() { closed.Store(true) }})
			if err := db.PingContext(context.Background()); err != nil {
				t.Fatal(err)
			}
			srv := NewServer("postgresql://u:p@localhost:5432/postgres")
			srv.db = db
			srv.beforeScrape = func(context.Context, *Server) error { return checkErr }

			exp, err := newExporterWithServerFactory(
				"postgresql://u:p@localhost:5432/postgres",
				func(string, ...ServerOpt) *Server { return srv },
				WithFailFast(failFast),
			)
			if failFast {
				if exp != nil || !errors.Is(err, checkErr) || !closed.Load() {
					t.Fatalf("failFast=true: exp=%v err=%v closed=%v", exp, err, closed.Load())
				}
			} else {
				if err != nil || exp == nil || closed.Load() {
					t.Fatalf("failFast=false: exp=%v err=%v closed=%v", exp, err, closed.Load())
				}
				exp.Close()
				if !closed.Load() {
					t.Fatal("Close did not close primary pool")
				}
			}
		}
	})

	t.Run("validates namespace and preserves build_info", func(t *testing.T) {
		if _, err := NewExporter("postgresql://u:p@localhost:5432/postgres?sslmode=disable", WithNamespace("bad-ns!")); err == nil {
			t.Fatal("expected invalid namespace to fail")
		}

		s := NewServer("postgresql://u:p@localhost:5432/postgres")
		s.Database = "postgres\xff" // invalid UTF-8 datname must not panic metrics emission
		s.beforeScrape = func(_ context.Context, srv *Server) error { srv.UP, srv.Version = true, 160000; return nil }
		s.Planned = true
		s.ResetStats()

		e, err := newExporterWithServerFactory(
			"postgresql://u:p@localhost:5432/postgres?sslmode=disable",
			func(string, ...ServerOpt) *Server { return s },
			WithConstLabels("version=user-override,env=prod"),
		)
		if err != nil {
			t.Fatal(err)
		}
		defer e.Close()

		reg := prometheus.NewRegistry()
		reg.MustRegister(e)
		mfs, err := reg.Gather()
		if err != nil {
			t.Fatal(err)
		}
		var found bool
		for _, mf := range mfs {
			if mf.GetName() == "pg_exporter_build_info" && len(mf.Metric) == 1 {
				found = true
				labels := map[string]string{}
				for _, lp := range mf.Metric[0].Label {
					labels[lp.GetName()] = lp.GetValue()
				}
				if labels["version"] != Version || labels["env"] != "prod" {
					t.Fatalf("unexpected build_info labels: %v", labels)
				}
			}
		}
		if !found {
			t.Fatal("pg_exporter_build_info missing")
		}
	})

	t.Run("server discovery lifecycle helpers", func(t *testing.T) {
		var replacedClosed, removedClosed atomic.Bool
		e := &Exporter{
			dsn:             "postgresql://user:pass@localhost:5432/postgres?sslmode=disable",
			server:          &Server{Database: "postgres"},
			servers:         map[string]*Server{},
			queries:         map[string]*Query{"q": makeGaugeQuery("q", 1)},
			excludeDatabase: map[string]bool{"excluded_db": true},
			includeDatabase: map[string]bool{"alpha": true, "zeta": true},
		}

		// OnDatabaseChange honors primary skip, exclude list, and include list.
		e.OnDatabaseChange(map[string]bool{
			"postgres":    true,
			"excluded_db": true,
			"ignored_db":  true,
			"zeta":        true,
			"alpha":       true,
		})
		snap := e.IterateServer()
		if len(snap) != 2 || snap[0].Database != "alpha" || snap[1].Database != "zeta" || !snap[0].Forked || !snap[1].Forked {
			t.Fatalf("unexpected IterateServer order/state: %+v", snap)
		}

		// Attach stub DBs so replacement and removal exercise tracked async closes.
		alphaDB := openStubDB(t, stubDBOpts{onClose: func() { replacedClosed.Store(true) }})
		if err := alphaDB.PingContext(context.Background()); err != nil {
			t.Fatal(err)
		}
		snap[0].db = alphaDB

		zetaDB := openStubDB(t, stubDBOpts{onClose: func() { removedClosed.Store(true) }})
		if err := zetaDB.PingContext(context.Background()); err != nil {
			t.Fatal(err)
		}
		snap[1].db = zetaDB

		// Replacing alpha and removing zeta closes old pools asynchronously, waited by Close().
		e.CreateServer("alpha")
		e.OnDatabaseChange(map[string]bool{"zeta": false})
		if len(e.IterateServer()) != 1 {
			t.Fatalf("expected 1 peripheral server after removal, got %d", len(e.IterateServer()))
		}
		e.Close()
		if !replacedClosed.Load() || !removedClosed.Load() {
			t.Fatalf("Close did not await async teardowns: replaced=%v removed=%v", replacedClosed.Load(), removedClosed.Load())
		}

		// Invalid base DSN must not register a broken server.
		bad := &Exporter{dsn: "not-a-valid-dsn"}
		bad.CreateServer("app")
		if len(bad.IterateServer()) != 0 {
			t.Fatalf("invalid base DSN unexpectedly installed server")
		}
		if bad.Explain() != "" || bad.Stat() != "" {
			t.Fatalf("nil-server Explain/Stat should return empty string")
		}
	})
}
