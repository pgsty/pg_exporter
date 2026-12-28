package exporter

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"net"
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

// Inject the failure after the replacement becomes visible, regardless
// of the wording or formatting of the installation log.
type panicOnInstallLog struct {
	exporter *Exporter
	old      *Server
}

func (w panicOnInstallLog) Write(p []byte) (int, error) {
	if servers := w.exporter.IterateServer(); len(servers) == 1 && servers[0] != w.old {
		panic("install log")
	}
	return len(p), nil
}

func TestCreateServerClosesReplacedPoolOnLogPanic(t *testing.T) {
	var closed atomic.Bool
	old := NewServer("postgresql://monitor@localhost/app")
	old.db = openStubDB(t, stubDBOpts{onClose: func() { closed.Store(true) }})
	if err := old.db.PingContext(t.Context()); err != nil {
		t.Fatal(err)
	}
	e := &Exporter{dsn: "postgresql://monitor@localhost/postgres", servers: map[string]*Server{"app": old}}

	func() {
		defer SetLogger(pkgLogger.Load())
		SetLogger(configureLogger("info", "logfmt", panicOnInstallLog{exporter: e, old: old}))
		defer func() {
			if r := recover(); r != "install log" {
				t.Fatalf("CreateServer panic = %v, want install log", r)
			}
		}()
		e.CreateServer("app")
	}()
	if servers := e.IterateServer(); len(servers) != 1 || servers[0] == old {
		t.Fatal("replacement was not installed")
	}

	done := make(chan struct{})
	go func() { e.Close(); close(done) }()
	awaitTest(t, done)
	if !closed.Load() {
		t.Fatal("Close returned with the replaced connection still open")
	}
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

func TestHealthHandlersPassiveAndAtomicSnapshot(t *testing.T) {
	var checkCount atomic.Int32
	s := &Server{Database: "postgres", Databases: map[string]bool{"postgres": true}}
	s.beforeScrape = func(_ context.Context, s *Server) error { checkCount.Add(1); return nil }

	e := &Exporter{server: s}
	e.health.set(true, false, false)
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
			e.health.set(true, true, false)
			e.health.set(false, false, false)
			e.health.set(true, false, false)
			e.health.set(false, false, true)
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
	e.health.set(false, false, true)
	if e.Up() || e.Recovery() || e.Status() != "starting" {
		t.Fatalf("startup state: up=%v rec=%v status=%s", e.Up(), e.Recovery(), e.Status())
	}
	e.health.set(false, false, false)
	if e.Status() != "down" {
		t.Fatalf("down status = %s", e.Status())
	}
	e.health.set(true, true, false)
	if !e.Up() || !e.Recovery() || e.Status() != "replica" {
		t.Fatalf("replica state: status=%s", e.Status())
	}
	e.health.set(true, false, false)
	if !e.Up() || e.Recovery() || e.Status() != "primary" {
		t.Fatalf("primary state: status=%s", e.Status())
	}
}

func TestBuiltInMetricConflicts(t *testing.T) {
	const collision = "custom:\n  name: pg\n  query: SELECT 1 AS v\n  metrics: [{v: {usage: GAUGE, rename: up}}]\n"
	factory := func(dsn string, opts ...ServerOpt) *Server {
		s := NewServer(dsn, opts...)
		s.beforeScrape = func(context.Context, *Server) error { return nil }
		return s
	}
	for _, tc := range []struct {
		name, database, yaml, want string
		opts                       []ExporterOpt
	}{
		{"renamed", "postgres", collision, "pg_up", nil},
		{"disabled", "postgres", collision, "", []ExporterOpt{WithIntroDisabled(true)}},
		{"skipped", "postgres", collision + "  skip: true\n", "", nil},
		{"other mode", "postgres", collision + "  tags: [pgbouncer]\n", "", nil},
		{"other namespace", "postgres", collision, "", []ExporterOpt{WithNamespace("custom")}},
		{"custom namespace", "postgres", strings.Replace(collision, "name: pg", "name: custom", 1), "custom_up", []ExporterOpt{WithNamespace("custom")}},
		{"pooler", "pgbouncer", strings.Replace(collision, "name: pg", "name: pgbouncer", 1) + "  tags: [pgbouncer]\n", "pgbouncer_up", nil},
		{"build", "postgres", strings.Replace(collision, "rename: up", "rename: exporter_build_info", 1), "pg_exporter_build_info", nil},
		{"dynamic", "postgres", strings.Replace(collision, "rename: up", "rename: exporter_query_cache_ttl", 1), "pg_exporter_query_cache_ttl", nil},
		{"histogram", "postgres", strings.Replace(collision, "GAUGE, rename: up", "HISTOGRAM, rename: exporter_scrape_total, bucket: [1]", 1), "pg_exporter_scrape_total_count", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := append(tc.opts, WithConfigReader(strings.NewReader(tc.yaml)))
			e, err := newExporterWithServerFactory("postgres://localhost/"+tc.database, factory, opts...)
			if e != nil {
				defer e.Close()
			}
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("startup error = %v, want %q", err, tc.want)
			}
		})
	}

	path := filepath.Join(t.TempDir(), "config.yml")
	if err := os.WriteFile(path, []byte(blockingCollector), 0o600); err != nil {
		t.Fatal(err)
	}
	e, err := newExporterWithServerFactory("postgres://localhost/postgres", factory, WithConfig(path))
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	e.server.Plan()
	old := e.server.Collectors[0]
	if err := os.WriteFile(path, []byte(collision), 0o600); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	e.ReloadFunc(rec, httptest.NewRequest(http.MethodPost, "/reload", nil))
	if rec.Code != 500 || !strings.Contains(rec.Body.String(), "pg_up") || e.queries["slow"] != old.Query ||
		!e.server.Planned || len(e.server.Collectors) != 1 || e.server.Collectors[0] != old {
		t.Fatalf("conflicting reload changed the plan or returned %d %q", rec.Code, rec.Body.String())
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
	e.health.set(true, false, false)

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

		extra := NewServer("postgresql://u:p@localhost:5432/otherdb", withForked(true))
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
		if len(snap) != 2 || snap[0].Database != "alpha" || snap[1].Database != "zeta" || !snap[0].Forked || !snap[1].Forked || snap[0].MaxConn != 1 || snap[1].MaxConn != 1 {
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

	t.Run("Close blocks post-close scrapes and discovery without WaitGroup race", func(t *testing.T) {
		cfgPath := filepath.Join(t.TempDir(), "pg_exporter.yml")
		if err := os.WriteFile(cfgPath, []byte("q:\n  query: SELECT 1 AS value\n  metrics:\n    - value: {usage: GAUGE}\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		var scrapeCalls, spawned atomic.Int32
		primary := NewServer("postgresql://u:p@localhost:5432/postgres?sslmode=disable")
		primary.beforeScrape = func(_ context.Context, srv *Server) error {
			scrapeCalls.Add(1)
			srv.UP, srv.Version = true, 160000
			return nil
		}
		primary.Planned = true
		primary.ResetStats()

		e := &Exporter{
			dsn:        "postgresql://u:p@localhost:5432/postgres?sslmode=disable",
			configPath: cfgPath,
			server:     primary,
			servers:    map[string]*Server{},
			queries:    map[string]*Query{"q": makeGaugeQuery("q", 1)},
			// Stub discovered servers so the test never dials a real database.
			serverFactory: func(dsn string, opts ...ServerOpt) *Server {
				spawned.Add(1)
				s := NewServer(dsn, opts...)
				s.beforeScrape = func(_ context.Context, srv *Server) error {
					srv.UP, srv.Version = true, 160000
					return nil
				}
				s.Planned = true
				return s
			},
		}
		e.setupInternalMetrics()

		collect := func() {
			ch := make(chan prometheus.Metric)
			done := make(chan struct{})
			go func() {
				defer close(done)
				for range ch {
				}
			}()
			e.Collect(ch)
			close(ch)
			<-done
		}

		// Every worker finishes one full create/collect/replace/remove round
		// before Close starts, then keeps going so Close overlaps live
		// discovery, async teardown (closingWG.Add) and scrapes.
		const workers = 4
		var ready, wg sync.WaitGroup
		ready.Add(workers)
		for w := range workers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				name := fmt.Sprintf("app%d", w)
				for i := range 50 {
					e.CreateServer(name)
					collect()
					e.CreateServer(name) // replace: async close of the old server
					e.RemoveServer(name) // remove: async close of the new server
					if i == 0 {
						ready.Done()
					}
				}
			}()
		}
		ready.Wait()
		if scrapeCalls.Load() == 0 || spawned.Load() < 2*workers {
			t.Fatalf("workers did not exercise scrape/discovery before Close: scrapes=%d spawned=%d", scrapeCalls.Load(), spawned.Load())
		}
		e.Close()
		wg.Wait()

		before := scrapeCalls.Load()
		spawnedBefore := spawned.Load()
		collect()
		if scrapeCalls.Load() != before {
			t.Fatalf("Collect ran after Close(): before=%d after=%d", before, scrapeCalls.Load())
		}
		if err := e.Reload(); err == nil || !strings.Contains(err.Error(), "closed") {
			t.Fatalf("Reload after Close() = %v, want exporter closed", err)
		}
		e.CreateServer("after_close")
		e.RemoveServer("after_close")
		if len(e.IterateServer()) != 0 || spawned.Load() != spawnedBefore {
			t.Fatalf("CreateServer installed server after Close(): servers=%d spawned %d->%d", len(e.IterateServer()), spawnedBefore, spawned.Load())
		}
	})

	t.Run("RemoveServer during collect does not reopen or leak closed child pool", func(t *testing.T) {
		primary := NewServer("postgresql://u:p@127.0.0.1:1/postgres?sslmode=disable")
		primary.beforeScrape = func(_ context.Context, srv *Server) error {
			srv.UP, srv.Version = true, 180000
			return nil
		}
		primary.Planned = true

		// Occupy every peripheral worker slot so zzz remains queued until after
		// RemoveServer has closed it, then verify zzz does not reopen a pool.
		entered := make(chan struct{}, peripheralScrapeConcurrency)
		release := make(chan struct{})
		servers := make(map[string]*Server, peripheralScrapeConcurrency+1)
		for i := range peripheralScrapeConcurrency {
			name := fmt.Sprintf("aaa%d", i)
			srv := NewServer(fmt.Sprintf("postgresql://u:p@127.0.0.1:1/%s?sslmode=disable", name), withForked(true))
			srv.beforeScrape = func(_ context.Context, s *Server) error {
				s.UP = true
				entered <- struct{}{}
				<-release
				return nil
			}
			srv.Planned = true
			servers[name] = srv
		}

		// Uses real postgresPrecheck so collecting after async Close exercises initDB().
		zzz := NewServer("postgresql://u:p@127.0.0.1:1/zzz?sslmode=disable", WithServerConnectTimeout(10), withForked(true))
		servers["zzz"] = zzz

		e := &Exporter{
			dsn:          "postgresql://u:p@127.0.0.1:1/postgres?sslmode=disable",
			server:       primary,
			servers:      servers,
			disableIntro: true,
		}

		collectDone := make(chan struct{})
		go func() {
			defer close(collectDone)
			e.Collect(make(chan prometheus.Metric, 64))
		}()

		for range peripheralScrapeConcurrency {
			awaitTest(t, entered)
		}
		e.RemoveServer("zzz")
		// Wait deterministically until closeServerAsync has run zzz.Close().
		deadline := time.Now().Add(2 * time.Second)
		for {
			zzz.dbMu.RLock()
			isClosed := zzz.closed
			zzz.dbMu.RUnlock()
			if isClosed {
				break
			}
			if time.Now().After(deadline) {
				close(release)
				t.Fatal("closeServerAsync did not mark zzz closed")
			}
			runtime.Gosched()
		}

		close(release)
		awaitTest(t, collectDone)
		e.Close()

		if db := zzz.currentDB(); db != nil {
			_ = db.Close()
			t.Fatal("removed child server reopened and leaked sql.DB after Close")
		}
		if err := zzz.Error(); err == nil || !strings.Contains(err.Error(), "closed") {
			t.Fatalf("expected closed error on removed child, got %v", err)
		}
	})

	t.Run("CreateServer unlocks sLock if serverFactory panics", func(t *testing.T) {
		e := &Exporter{
			dsn:     "postgresql://u:p@localhost:5432/postgres?sslmode=disable",
			servers: map[string]*Server{},
			serverFactory: func(string, ...ServerOpt) *Server {
				panic("factory boom")
			},
		}
		var recovered any
		func() {
			defer func() { recovered = recover() }()
			e.CreateServer("app")
		}()
		if recovered != "factory boom" {
			t.Fatalf("recovered = %v, want factory boom", recovered)
		}
		// Must not deadlock acquiring sLock.
		done := make(chan []*Server, 1)
		go func() { done <- e.IterateServer() }()
		select {
		case got := <-done:
			if len(got) != 0 {
				t.Fatalf("IterateServer after panicking CreateServer = %v, want empty", got)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("e.sLock remained locked after serverFactory panic")
		}
	})
}

func TestPrimaryFailureScope(t *testing.T) {
	t.Run("retain the last discovered database across failed prechecks", func(t *testing.T) {
		const dsn = "postgresql://monitor@localhost/postgres?sslmode=disable"
		var precheckErr error
		primary := NewServer(dsn)
		primary.db = openStubDB(t, stubDBOpts{query: func(context.Context, string) (driver.Rows, error) {
			if precheckErr != nil {
				return nil, precheckErr
			}
			return &stubRows{
				columns: []string{"version", "database", "username", "recovery", "database_oid", "databases", "namespaces", "extensions"},
				values:  [][]driver.Value{{int64(180007), "postgres", "monitor", false, int64(5), "{postgres,app}", "{public}", "{plpgsql}"}},
			}, nil
		}})
		e := &Exporter{dsn: dsn, server: primary, serverFactory: func(dsn string, opts ...ServerOpt) *Server {
			child := NewServer(dsn, opts...)
			child.beforeScrape = func(context.Context, *Server) error { return nil }
			child.Planned = true
			child.Collectors = []*Collector{makeCachedCollectorForServer(child, "child_sample", 7)}
			return child
		}}
		primary.onDatabaseChange = e.OnDatabaseChange
		e.setupInternalMetrics()
		t.Cleanup(e.Close)
		reg := prometheus.NewRegistry()
		reg.MustRegister(e)

		dial := &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}
		denied := &pq.Error{Code: "42501"}
		starting := &pq.Error{Code: "57P03"}
		for _, tc := range []struct {
			name      string
			err       error
			wantChild bool
		}{
			{"discover", nil, true},
			{"catalog access denied", denied, true},
			{"database missing", &pq.Error{Code: "3D000"}, true},
			{"metadata deadline", context.DeadlineExceeded, true},
			{"connection lost during read", &net.OpError{Op: "read", Err: io.EOF}, true},
			{"dial failed", dial, false},
			{"instance starting", starting, false},
			{"all hosts unavailable", errors.Join(dial, starting), false},
			{"one host answered", errors.Join(dial, denied), true},
			{"recovered", nil, true},
		} {
			precheckErr = tc.err
			prevErrors := readCounter(t, e.metrics.scrapeErrorCount)
			families, err := reg.Gather()
			if err != nil {
				t.Fatal(err)
			}
			var gotChild bool
			for _, f := range families {
				if f.GetName() == "child_sample_value" {
					gotChild = len(f.Metric) == 1 && f.Metric[0].GetGauge().GetValue() == 7
				}
			}
			if gotChild != tc.wantChild {
				t.Errorf("%s: got child sample = %v, want %v", tc.name, gotChild, tc.wantChild)
			}
			wantUp, wantErrors := 1.0, prevErrors
			if tc.err != nil {
				wantUp, wantErrors = 0, prevErrors+1
			}
			if got := readGauge(t, e.metrics.up); got != wantUp {
				t.Errorf("%s: pg_up = %v, want %v", tc.name, got, wantUp)
			}
			if got := readCounter(t, e.metrics.scrapeErrorCount); got != wantErrors {
				t.Errorf("%s: scrape_error_count = %v, want %v", tc.name, got, wantErrors)
			}
		}
	})

	t.Run("fatal query failure on reachable primary still collects peripheral databases", func(t *testing.T) {
		db := openStubDB(t, stubDBOpts{
			query: func(context.Context, string) (driver.Rows, error) {
				return nil, errors.New("fatal SQL error")
			},
		})
		fatalQ := makeGaugeQuery("fatal_q", 1)
		fatalQ.Fatal = true
		fatalQ.SQL = "SELECT 1/0 AS value"

		primary := NewServer("postgresql://u:p@localhost:5432/postgres?sslmode=disable", WithQueries(map[string]*Query{"fatal_q": fatalQ}))
		primary.db = db
		primary.beforeScrape = func(_ context.Context, s *Server) error {
			s.UP, s.Version = true, 180000
			return nil
		}
		primary.Plan()

		var childCalls atomic.Int32
		child := NewServer("postgresql://u:p@localhost:5432/app?sslmode=disable", withForked(true))
		child.beforeScrape = func(_ context.Context, s *Server) error {
			childCalls.Add(1)
			s.UP, s.Version = true, 180000
			return nil
		}
		child.Planned = true

		e := &Exporter{server: primary, servers: map[string]*Server{"app": child}}
		e.setupInternalMetrics()
		e.Collect(make(chan prometheus.Metric, 64))

		if childCalls.Load() != 1 {
			t.Fatalf("peripheral database calls = %d, want 1 when primary is reachable", childCalls.Load())
		}
		if got := readGauge(t, e.metrics.up); got != 0 {
			t.Fatalf("pg_up = %v, want 0 after primary fatal error", got)
		}
	})
}

func TestPeripheralServersBoundedConcurrencyAndCancellation(t *testing.T) {
	t.Run("caps concurrency at peripheralScrapeConcurrency and collects all databases", func(t *testing.T) {
		primary := NewServer("postgresql://u:p@localhost:5432/postgres?sslmode=disable")
		primary.beforeScrape = func(_ context.Context, s *Server) error {
			s.UP, s.Version = true, 180000
			return nil
		}
		primary.Planned = true

		const total = peripheralScrapeConcurrency + 3
		var active, maxActive, completed atomic.Int32
		firstWave := make(chan struct{}, peripheralScrapeConcurrency)
		releaseFirstWave := make(chan struct{})
		servers := make(map[string]*Server, total)
		for i := range total {
			name := fmt.Sprintf("db_%02d", i)
			idx := i
			srv := NewServer(fmt.Sprintf("postgresql://u:p@localhost:5432/%s?sslmode=disable", name), withForked(true))
			srv.beforeScrape = func(_ context.Context, s *Server) error {
				cur := active.Add(1)
				defer active.Add(-1)
				for {
					prev := maxActive.Load()
					if cur <= prev || maxActive.CompareAndSwap(prev, cur) {
						break
					}
				}
				if idx < peripheralScrapeConcurrency {
					firstWave <- struct{}{}
					<-releaseFirstWave
				}
				completed.Add(1)
				s.UP, s.Version = true, 180000
				return nil
			}
			srv.Planned = true
			servers[name] = srv
		}

		e := &Exporter{server: primary, servers: servers, disableIntro: true}
		done := make(chan struct{})
		go func() {
			defer close(done)
			e.Collect(make(chan prometheus.Metric, 64))
		}()

		for range peripheralScrapeConcurrency {
			awaitTest(t, firstWave)
		}
		if got := active.Load(); got != peripheralScrapeConcurrency {
			close(releaseFirstWave)
			t.Fatalf("active workers = %d, want %d", got, peripheralScrapeConcurrency)
		}
		close(releaseFirstWave)
		awaitTest(t, done)

		if got := completed.Load(); got != total {
			t.Fatalf("completed peripheral scrapes = %d, want %d", got, total)
		}
		if got := maxActive.Load(); got != peripheralScrapeConcurrency {
			t.Fatalf("max concurrent peripheral scrapes = %d, want %d", got, peripheralScrapeConcurrency)
		}
	})

	t.Run("cancellation stops queued peripheral databases from starting", func(t *testing.T) {
		primary := NewServer("postgresql://u:p@localhost:5432/postgres?sslmode=disable")
		primary.beforeScrape = func(_ context.Context, s *Server) error {
			s.UP, s.Version = true, 180000
			return nil
		}
		primary.Planned = true

		entered := make(chan struct{}, peripheralScrapeConcurrency)
		release := make(chan struct{})
		var queuedCalls atomic.Int32
		servers := make(map[string]*Server, peripheralScrapeConcurrency+2)
		for i := range peripheralScrapeConcurrency {
			name := fmt.Sprintf("aaa%d", i)
			srv := NewServer(fmt.Sprintf("postgresql://u:p@localhost:5432/%s?sslmode=disable", name), withForked(true))
			srv.beforeScrape = func(_ context.Context, s *Server) error {
				s.UP = true
				entered <- struct{}{}
				<-release
				return nil
			}
			srv.Planned = true
			servers[name] = srv
		}
		for i := range 2 {
			name := fmt.Sprintf("zzz%d", i)
			srv := NewServer(fmt.Sprintf("postgresql://u:p@localhost:5432/%s?sslmode=disable", name), withForked(true))
			srv.beforeScrape = func(_ context.Context, s *Server) error {
				queuedCalls.Add(1)
				s.UP = true
				return nil
			}
			srv.Planned = true
			servers[name] = srv
		}

		e := &Exporter{server: primary, servers: servers, disableIntro: true}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			e.collect(ctx, make(chan prometheus.Metric, 64))
		}()

		for range peripheralScrapeConcurrency {
			awaitTest(t, entered)
		}
		cancel()
		close(release)
		awaitTest(t, done)

		if got := queuedCalls.Load(); got != 0 {
			t.Fatalf("queued peripheral databases ran %d times after cancel, want 0", got)
		}
	})
}
