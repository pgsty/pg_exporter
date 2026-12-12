package exporter

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"os"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/lib/pq"
	"github.com/prometheus/client_golang/prometheus"
)

func TestParseSemver(t *testing.T) {
	for input, want := range map[string]int{
		"1.2.3":                   10203,
		"PgBouncer 1.22.1":        12201,
		"pgbouncer version 1.8":   10800,
		"pgbouncer version 1.8.x": 0,
		"invalid":                 0,
	} {
		if got := ParseSemver(input); got != want {
			t.Errorf("ParseSemver(%q) = %d, want %d", input, got, want)
		}
	}
}

func TestNewServerAndBasics(t *testing.T) {
	labels := prometheus.Labels{"k": "v"}
	q := map[string]*Query{"q": makeGaugeQuery("q", 1)}

	s := NewServer(
		"postgresql://user:pass@localhost:5432/postgres?sslmode=disable",
		WithConstLabel(labels),
		WithCachePolicy(true),
		WithQueries(q),
		WithServerTags([]string{"tag1"}),
		WithServerConnectTimeout(250),
	)

	if s.PgbouncerMode || !s.DisableCache || s.ConnectTimeout != 250 || !s.HasTag("tag1") {
		t.Fatalf("options not applied: %+v", s)
	}
	if got := s.GetConnectTimeout(); got != 250*time.Millisecond {
		t.Fatalf("GetConnectTimeout = %v, want 250ms", got)
	}
	if got := s.Name(); got != "postgres" {
		t.Fatalf("Name = %s, want postgres", got)
	}

	s.Database = ""
	if got := s.Name(); !strings.Contains(got, "postgresql://") {
		t.Fatalf("Name with empty database should return redacted dsn, got: %s", got)
	}

	if s2 := NewServer("postgresql://user:pass@localhost:5432/pgbouncer"); !s2.PgbouncerMode {
		t.Fatal("pgbouncer database should trigger pgbouncer mode")
	}
	e := &Exporter{dsn: "postgres://monitor@localhost/postgres", server: s}
	e.CreateServer("pgbouncer")
	child := e.servers["pgbouncer"]
	if !child.Forked || child.PgbouncerMode || child.Database != "pgbouncer" {
		t.Fatalf("unexpected discovered database: %+v", child)
	}
}

func TestServerPoolCapacityAtFirstUse(t *testing.T) {
	for _, tc := range []struct {
		name, database string
		forked         bool
		want           int
	}{
		{"postgres", "postgres", false, 3},
		{"pgbouncer", "pgbouncer", false, 2},
		{"forked postgres", "app", true, 1},
		{"forked pgbouncer", "pgbouncer", true, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := NewServer("postgresql://monitor@localhost/" + tc.database)
			s.Forked = tc.forked // Go callers can configure a child before its first check.
			if err := s.initDB(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = s.Close() })
			if limit := s.currentDB().Stats().MaxOpenConnections; limit != tc.want || s.MaxConn != limit {
				t.Errorf("MaxConn=%d, pool limit=%d, want %d", s.MaxConn, limit, tc.want)
			}
		})
	}
}

func TestServerCompatible(t *testing.T) {
	s := NewServer("postgresql://user:pass@localhost:5432/postgres")
	s.Version = 160000
	s.Database = "postgres"
	s.Username = "monitor"
	s.Extensions = map[string]bool{"pg_stat_statements": true}
	s.Namespaces = map[string]bool{"public": true}
	s.Tags = []string{"foo"}

	tests := []struct {
		name string
		q    *Query
		ok   bool
	}{
		{"skip", &Query{Name: "q", Skip: true}, false},
		{"pgbouncer mismatch", &Query{Name: "q", Tags: []string{"pgbouncer"}}, false},
		{"min version", &Query{Name: "q", MinVersion: 170000}, false},
		{"max version", &Query{Name: "q", MaxVersion: 160000}, false},
		{"extension exists", &Query{Name: "q", Tags: []string{"extension:pg_stat_statements"}}, true},
		{"extension missing", &Query{Name: "q", Tags: []string{"extension:missing"}}, false},
		{"schema exists", &Query{Name: "q", Tags: []string{"schema:public"}}, true},
		{"schema missing", &Query{Name: "q", Tags: []string{"schema:private"}}, false},
		{"dbname mismatch", &Query{Name: "q", Tags: []string{"dbname:other"}}, false},
		{"username match", &Query{Name: "q", Tags: []string{"username:monitor"}}, true},
		{"username mismatch", &Query{Name: "q", Tags: []string{"username:other"}}, false},
		{"forbidden not tag", &Query{Name: "q", Tags: []string{"not:foo"}}, false},
		{"server tag match", &Query{Name: "q", Tags: []string{"foo"}}, true},
	}

	for _, tt := range tests {
		if got, _ := s.Compatible(tt.q); got != tt.ok {
			t.Fatalf("%s compatible = %v, want %v", tt.name, got, tt.ok)
		}
	}

	s.Forked = true
	if ok, _ := s.Compatible(&Query{Name: "q", Tags: []string{"cluster"}}); ok {
		t.Fatal("cluster query should not run on forked server")
	}
	s.Forked = false

	s.Recovery = true
	if ok, _ := s.Compatible(&Query{Name: "q", Tags: []string{"primary"}}); ok {
		t.Fatal("primary query should not run on recovery server")
	}
	if ok, _ := s.Compatible(&Query{Name: "q", Tags: []string{"replica"}}); !ok {
		t.Fatal("replica query should run on recovery server")
	}
}

func TestPlanResetAndCollectCached(t *testing.T) {
	s := NewServer("postgresql://user:pass@localhost:5432/postgres")
	s.Version = 160000
	s.Database = "postgres"
	s.Username = "monitor"
	s.Namespaces = map[string]bool{"public": true}
	s.Extensions = map[string]bool{}
	s.queries = map[string]*Query{"q1": makeGaugeQuery("q1", 20), "q2": makeGaugeQuery("q2", 10)}

	s.Plan()
	if !s.Planned || len(s.Collectors) != 2 || s.Collectors[0].Name != "q2" || s.Collectors[1].Name != "q1" {
		t.Fatalf("unexpected planned collectors: %+v", s.Collectors)
	}

	c := s.Collectors[0]
	c.result = []prometheus.Metric{prometheus.MustNewConstMetric(c.descriptors["value"], prometheus.GaugeValue, 1, "db")}
	c.TTL = 3600
	c.lastScrape = time.Now()
	s.beforeScrape = func(_ context.Context, s *Server) error { s.UP = true; return nil }
	s.Collectors = []*Collector{c}
	s.ResetStats()
	s.Planned = true

	ch := make(chan prometheus.Metric, 10)
	s.Collect(ch)

	st := s.queryStats[c.Name]
	if !s.UP || s.totalCount != 1 || st.totalCount != 1 || st.metricCount != 1 || st.hitCount != 1 {
		t.Fatalf("unexpected stats after cached collect: up=%v total=%v st=%+v", s.UP, s.totalCount, st)
	}
	if s.Error() != nil || s.Duration() < 0 || s.Uptime() < 0 || s.Explain() == "" || !strings.Contains(s.Stat(), c.Name) {
		t.Fatal("server introspection helpers returned unexpected values")
	}
	if c.ResultSize() != 1 || c.Duration() < 0 {
		t.Fatal("collector introspection helpers returned unexpected values")
	}
	if skip, _ := c.PredicateSkip(); skip {
		t.Fatal("collector PredicateSkip should be false")
	}
}

func TestServerPlanVariadicPreservesSameNameBranches(t *testing.T) {
	q16 := makeGaugeQuery("pg_test", 10)
	q16.Branch, q16.MinVersion, q16.MaxVersion = "pg_test_16", 160000, 180000
	q18 := makeGaugeQuery("pg_test", 10)
	q18.Branch, q18.MinVersion = "pg_test_18", 180000

	s := NewServer("postgresql://u:p@localhost:5432/postgres")
	s.Version = 160000
	s.Plan(q16, q18)
	if len(s.Collectors) != 1 || s.Collectors[0].Branch != "pg_test_16" {
		t.Fatalf("expected pg_test_16 on PG16, got %+v", s.Collectors)
	}
}

func TestPostgresPoolApplicationName(t *testing.T) {
	dsn := os.Getenv("PG_EXPORTER_TEST_DSN")
	if dsn == "" {
		t.Skip("set PG_EXPORTER_TEST_DSN for PostgreSQL integration checks")
	}
	cfg, err := pq.NewConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	want := cfg.ApplicationName
	if want == "" {
		want = "pg_exporter"
	}
	s := NewServer(dsn, WithServerConnectTimeout(2000))
	t.Cleanup(func() { _ = s.Close() })
	if err := s.Check(); err != nil {
		t.Fatal(err)
	}

	// Hold each connection so the next checkout opens a different backend.
	for i := range s.MaxConn {
		conn, err := s.currentDB().Conn(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		var got string
		if err := conn.QueryRowContext(t.Context(), "SHOW application_name").Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("connection %d: application_name = %q, want %q", i+1, got, want)
		}
	}
}

func TestPrecheckReplansOnEligibilityChanges(t *testing.T) {
	username, namespaces, extensions := "monitor", "{public}", "{plpgsql}"
	version := int64(180006)
	databaseOID := int64(1<<31 + 17)
	calls := 0
	failErr := error(nil)
	db := openStubDB(t, stubDBOpts{
		query: func(_ context.Context, query string) (driver.Rows, error) {
			calls++
			if failErr != nil {
				return nil, failErr
			}
			if query != postgresMetadataSQL {
				return nil, fmt.Errorf("unexpected query: %s", query)
			}
			return &stubRows{
				columns: []string{"version", "database", "username", "recovery", "database_oid", "databases", "namespaces", "extensions"},
				values:  [][]driver.Value{{version, "postgres", username, false, databaseOID, "{postgres}", namespaces, extensions}},
			}, nil
		},
	})
	s := NewServer("postgres://monitor@localhost/postgres", WithQueries(map[string]*Query{
		"schema":    makeGaugeQuery("schema", 1, "schema:custom"),
		"extension": makeGaugeQuery("extension", 2, "extension:hstore"),
		"user":      makeGaugeQuery("user", 3, "username:renamed"),
	}))
	s.db = db

	for _, step := range []struct {
		name, user, ns, ext string
		want                []string
		changed             bool
	}{
		{"initial", "monitor", "{public}", "{plpgsql}", nil, true},
		{"add schema", "monitor", "{public,custom}", "{plpgsql}", []string{"schema"}, true},
		{"add extension", "monitor", "{public,custom}", "{plpgsql,hstore}", []string{"extension", "schema"}, true},
		{"same sets reordered", "monitor", "{custom,public}", "{hstore,plpgsql}", []string{"extension", "schema"}, false},
		{"rename user", "renamed", "{public,custom}", "{plpgsql,hstore}", []string{"extension", "schema", "user"}, true},
		{"drop schema and extension", "renamed", "{public}", "{plpgsql}", []string{"user"}, true},
	} {
		t.Run(step.name, func(t *testing.T) {
			username, namespaces, extensions = step.user, step.ns, step.ext
			before := calls
			if err := s.Check(); err != nil {
				t.Fatal(err)
			}
			if calls-before != 1 {
				t.Errorf("precheck ran %d queries, want 1", calls-before)
			}
			if s.Planned == step.changed {
				t.Errorf("planned=%v after metadata change=%v", s.Planned, step.changed)
			}
			if !s.Planned {
				s.Plan()
			}
			var got []string
			for _, c := range s.Collectors {
				got = append(got, c.Name)
			}
			sort.Strings(got)
			if !reflect.DeepEqual(got, step.want) {
				t.Errorf("selected collectors %v; want %v", got, step.want)
			}
		})
	}

	version++
	if err := s.Check(); err != nil {
		t.Fatal(err)
	}
	if !s.UP || s.Version != int(version) || s.Planned {
		t.Fatalf("changed version: up=%v version=%d planned=%v", s.UP, s.Version, s.Planned)
	}
	s.Plan()

	// Metadata failure marks server down and preserves last known version and plan.
	failErr = errors.New("permission denied for table pg_extension")
	if err := s.Check(); err == nil {
		t.Fatal("expected metadata error")
	}
	if s.UP || s.Version != int(version) || !s.Planned {
		t.Fatalf("failed precheck state: up=%v version=%d planned=%v", s.UP, s.Version, s.Planned)
	}

	// The OID column can decode successfully before a later column fails.
	failErr = nil
	databaseOID++
	extensions = "{unterminated"
	if err := s.Check(); err == nil || s.UP || int64(s.databaseOID) != databaseOID-1 || !s.Planned {
		t.Fatalf("partial row: err=%v up=%v oid=%d planned=%v", err, s.UP, s.databaseOID, s.Planned)
	}
	extensions = "{plpgsql}"
	if err := s.Check(); err != nil || !s.UP || int64(s.databaseOID) != databaseOID || s.Planned {
		t.Fatalf("complete row: err=%v up=%v oid=%d planned=%v", err, s.UP, s.databaseOID, s.Planned)
	}
}

func TestCatalogChangesPreserveCachedBranches(t *testing.T) {
	old := makeGaugeQuery("same_name", 1, "schema:old")
	next := makeGaugeQuery("same_name", 1, "schema:next")
	old.Branch, next.Branch = "old", "next"
	old.TTL, next.TTL = 300, 300
	s := NewServer("postgres://monitor@localhost/postgres", WithQueries(map[string]*Query{"old": old, "next": next}))
	var namespaces, extensions string
	var databaseOID int64
	var sqlCalls int
	s.db = openStubDB(t, stubDBOpts{query: func(_ context.Context, sql string) (driver.Rows, error) {
		switch sql {
		case postgresMetadataSQL:
			return &stubRows{
				columns: []string{"version", "database", "username", "recovery", "database_oid", "databases", "namespaces", "extensions"},
				values:  [][]driver.Value{{int64(180007), "postgres", "monitor", false, databaseOID, "{postgres}", namespaces, extensions}},
			}, nil
		case old.SQL: // both branches use the same metric name and SQL
			sqlCalls++
			return &stubRows{columns: []string{"datname", "value"}, values: [][]driver.Value{{"postgres", int64(sqlCalls)}}}, nil
		default:
			return nil, fmt.Errorf("unexpected SQL: %s", sql)
		}
	}})
	for _, step := range []struct {
		oid        int64
		namespaces string
		extensions string
		branch     string
		sqlCalls   int
		planCalls  float64
	}{
		{42, "{public,old}", "{plpgsql}", "old", 1, 1},
		{42, "{public,old,business}", "{plpgsql}", "old", 1, 2},
		{42, "{public,old,business,pg_temp_4}", "{plpgsql}", "old", 1, 3},
		{42, "{public,old,business,pg_temp_4}", "{plpgsql,hstore}", "old", 1, 4},
		{42, "{public,next}", "{plpgsql,hstore}", "next", 2, 1},
		{42, "{next,public}", "{plpgsql}", "next", 2, 2},
		{43, "{next,public}", "{plpgsql}", "next", 3, 1}, // same name, new database object
		{43, "{next,public}", "{plpgsql}", "next", 3, 2},
	} {
		databaseOID, namespaces, extensions = step.oid, step.namespaces, step.extensions
		ch := make(chan prometheus.Metric, len(s.queries))
		s.Collect(ch)
		if len(s.Collectors) != 1 || s.Collectors[0].Branch != step.branch || len(ch) != 1 {
			t.Fatalf("namespaces=%s extensions=%s: want one sample from branch %s", namespaces, extensions, step.branch)
		}
		if stat := s.queryStats["same_name"]; sqlCalls != step.sqlCalls || stat.totalCount != step.planCalls {
			t.Fatalf("namespaces=%s extensions=%s: SQL calls=%d plan calls=%v, want %d/%v",
				namespaces, extensions, sqlCalls, stat.totalCount, step.sqlCalls, step.planCalls)
		}
	}
}

func TestForkedDatabaseReplacementClearsPredicateAndRetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := makeGaugeQuery("ledger", 1)
		q.TTL = 300
		q.PredicateQueries = []PredicateQuery{{SQL: "SELECT gate", TTL: 300}}
		s := NewServer("postgres://monitor@localhost/app", withForked(true), WithQueries(map[string]*Query{q.Name: q}))
		databaseOID := int64(101)
		predicatePass := false
		queryErr := errors.New("relation is missing")
		var predicates, queries int
		s.db = openStubDB(t, stubDBOpts{query: func(_ context.Context, sql string) (driver.Rows, error) {
			switch sql {
			case postgresForkedMetadataSQL:
				return &stubRows{
					columns: []string{"version", "database", "username", "recovery", "database_oid", "namespaces", "extensions"},
					values:  [][]driver.Value{{int64(180007), "app", "monitor", false, databaseOID, "{public}", "{plpgsql}"}},
				}, nil
			case q.PredicateQueries[0].SQL:
				predicates++
				return &stubRows{columns: []string{"gate"}, colTypes: []string{"BOOL"}, values: [][]driver.Value{{predicatePass}}}, nil
			case q.SQL:
				queries++
				if queryErr != nil {
					return nil, queryErr
				}
				return &stubRows{columns: []string{"datname", "value"}, values: [][]driver.Value{{"app", int64(42)}}}, nil
			default:
				return nil, fmt.Errorf("unexpected SQL: %s", sql)
			}
		}})
		scrape := func(wantSamples, wantPredicates, wantQueries int) {
			t.Helper()
			ch := make(chan prometheus.Metric, 1)
			s.Collect(ch)
			if !s.UP || len(ch) != wantSamples || predicates != wantPredicates || queries != wantQueries {
				t.Fatalf("oid=%d up=%v samples=%d predicates=%d queries=%d, want up and %d/%d/%d",
					databaseOID, s.UP, len(ch), predicates, queries, wantSamples, wantPredicates, wantQueries)
			}
		}

		scrape(0, 1, 0) // false predicate cached in the first database
		databaseOID++
		predicatePass = true
		scrape(0, 2, 1) // same name, re-evaluate the predicate and try SQL
		scrape(0, 2, 2) // second failure starts backoff
		scrape(0, 2, 2) // same OID, still in backoff
		databaseOID++
		queryErr = nil
		scrape(1, 3, 3) // new OID, retry immediately
		scrape(1, 3, 3) // cache the successful result
	})
}

func TestForkedPrecheckSkipsDatabaseList(t *testing.T) {
	var seenQueries []string
	version := int64(180007)
	extensions := "{plpgsql}"
	db := openStubDB(t, stubDBOpts{
		query: func(_ context.Context, query string) (driver.Rows, error) {
			seenQueries = append(seenQueries, query)
			switch query {
			case postgresForkedMetadataSQL:
				return &stubRows{
					columns: []string{"version", "database", "username", "recovery", "database_oid", "namespaces", "extensions"},
					values:  [][]driver.Value{{version, "appdb", "monitor", false, int64(42), "{public,app}", extensions}},
				}, nil
			case postgresMetadataSQL:
				return &stubRows{
					columns: []string{"version", "database", "username", "recovery", "database_oid", "databases", "namespaces", "extensions"},
					values:  [][]driver.Value{{version, "appdb", "monitor", false, int64(42), "{postgres,appdb}", "{public,app}", extensions}},
				}, nil
			default:
				return nil, fmt.Errorf("unexpected query: %s", query)
			}
		},
	})

	s := NewServer("postgres://monitor@localhost/appdb", withForked(true), WithQueries(map[string]*Query{
		"hist": makeGaugeQuery("hist", 1, "extension:hstore"),
	}))
	s.db = db
	if err := s.Check(); err != nil {
		t.Fatal(err)
	}
	if len(seenQueries) != 1 || seenQueries[0] != postgresForkedMetadataSQL {
		t.Fatalf("forked precheck queries = %v, want single postgresForkedMetadataSQL", seenQueries)
	}
	if !s.UP || s.Version != 180007 || s.Database != "appdb" || !s.Namespaces["app"] || !s.Extensions["plpgsql"] {
		t.Fatalf("unexpected forked precheck state: up=%v ver=%d db=%q ns=%v ext=%v", s.UP, s.Version, s.Database, s.Namespaces, s.Extensions)
	}
	if !reflect.DeepEqual(s.Databases, map[string]bool{"appdb": true}) {
		t.Fatalf("forked Databases = %v, want self only", s.Databases)
	}
	s.Plan()

	extensions = "{plpgsql,unreferenced}"
	if err := s.Check(); err != nil {
		t.Fatal(err)
	}
	if !s.Planned || !s.Extensions["unreferenced"] {
		t.Fatalf("unreferenced extension caused replan: %v", s.Extensions)
	}
	extensions = "{plpgsql,unreferenced,hstore}"
	if err := s.Check(); err != nil {
		t.Fatal(err)
	}
	if s.Planned || !s.Extensions["hstore"] {
		t.Fatalf("forked extension change did not invalidate plan: planned=%v ext=%v", s.Planned, s.Extensions)
	}

	// If a caller explicitly hooks onDatabaseChange, fall back to the full query.
	var discovered map[string]bool
	s.onDatabaseChange = func(c map[string]bool) { discovered = c }
	seenQueries = nil
	if err := s.Check(); err != nil {
		t.Fatal(err)
	}
	if len(seenQueries) != 1 || seenQueries[0] != postgresMetadataSQL {
		t.Fatalf("forked server with onDatabaseChange ran %v, want postgresMetadataSQL", seenQueries)
	}
	if !discovered["postgres"] {
		t.Fatalf("expected discovery callback to report postgres, got %v", discovered)
	}
}

func TestServerConnLifetimeStaggered(t *testing.T) {
	seen := make(map[time.Duration]bool)
	for i := range 16 {
		dsn := fmt.Sprintf("postgresql://monitor@127.0.0.1:5432/app_%02d?sslmode=disable", i)
		s := NewServer(dsn)
		d := s.connLifetime()
		if d < connMaxLifeTime || d >= connMaxLifeTime+connMaxLifeTimeJitter {
			t.Fatalf("dsn %s lifetime %v outside [%v, %v)", dsn, d, connMaxLifeTime, connMaxLifeTime+connMaxLifeTimeJitter)
		}
		if again := NewServer(dsn).connLifetime(); again != d {
			t.Fatalf("connLifetime not deterministic for %s: %v vs %v", dsn, d, again)
		}
		seen[d] = true
	}
	if len(seen) < 8 {
		t.Fatalf("expected staggered lifetimes across 16 DSNs, got only %d distinct values", len(seen))
	}
}

func TestProbeHealthPgbouncerDoesNotPingAndTreatsNoRowsAsUp(t *testing.T) {
	errPingCalled := errors.New("ping called")
	db := openStubDB(t, stubDBOpts{
		ping: func(context.Context) error { return errPingCalled },
		query: func(context.Context, string) (driver.Rows, error) {
			return &stubRows{columns: []string{"version"}}, nil // empty resultset -> sql.ErrNoRows
		},
	})
	s := &Server{db: db, PgbouncerMode: true, ConnectTimeout: 500}
	up, recovery, starting, err := s.ProbeHealth()
	if err != nil || !up || recovery || starting {
		t.Fatalf("ProbeHealth = (up=%v, recovery=%v, starting=%v, err=%v)", up, recovery, starting, err)
	}
}

func TestPgBouncerPrecheckRowNoticeAndErrorPaths(t *testing.T) {
	t.Run("parses row version and replans on change", func(t *testing.T) {
		versionRow := "PgBouncer 1.24.0"
		db := openStubDB(t, stubDBOpts{
			query: func(context.Context, string) (driver.Rows, error) {
				return &stubRows{columns: []string{"version"}, values: [][]driver.Value{{versionRow}}}, nil
			},
		})
		s := NewServer("postgres://monitor@localhost/pgbouncer", WithServerConnectTimeout(200))
		s.db = db
		s.Planned = true

		if err := s.Check(); err != nil {
			t.Fatalf("first check failed: %v", err)
		}
		if !s.UP || s.Version != 12400 || s.Planned {
			t.Fatalf("unexpected state after version change: up=%v ver=%d planned=%v", s.UP, s.Version, s.Planned)
		}

		s.Planned = true
		if err := s.Check(); err != nil {
			t.Fatalf("second check failed: %v", err)
		}
		if !s.Planned {
			t.Fatal("unchanged version should keep planned state")
		}
	})

	t.Run("falls back to NOTICE version on ErrNoRows", func(t *testing.T) {
		var s *Server
		db := openStubDB(t, stubDBOpts{
			query: func(context.Context, string) (driver.Rows, error) {
				s.noticeMu.Lock()
				s.lastNotice = "PgBouncer 1.26.1"
				s.noticeMu.Unlock()
				return &stubRows{columns: []string{"version"}}, nil
			},
		})
		s = NewServer("postgres://monitor@localhost/pgbouncer", WithServerConnectTimeout(200))
		s.db = db
		if err := s.Check(); err != nil {
			t.Fatalf("notice check failed: %v", err)
		}
		if !s.UP || s.Version != 12601 {
			t.Fatalf("expected version 12601 from NOTICE, got up=%v ver=%d", s.UP, s.Version)
		}
	})

	t.Run("unparseable version stays UP and query error marks down", func(t *testing.T) {
		fail := false
		db := openStubDB(t, stubDBOpts{
			query: func(context.Context, string) (driver.Rows, error) {
				if fail {
					return nil, errors.New("admin console rejected")
				}
				return &stubRows{columns: []string{"version"}, values: [][]driver.Value{{"unparseable"}}}, nil
			},
		})
		s := NewServer("postgres://monitor@localhost/pgbouncer", WithServerConnectTimeout(200))
		s.db = db
		if err := s.Check(); err != nil || !s.UP || s.Version != 0 {
			t.Fatalf("unparseable version: up=%v ver=%d err=%v", s.UP, s.Version, err)
		}
		fail = true
		if err := s.Check(); err == nil || s.UP {
			t.Fatalf("failed precheck should set UP=false: up=%v err=%v", s.UP, err)
		}
	})
}

func TestServerPlanDeterministicTieBreakAndConcurrentAccess(t *testing.T) {
	s := NewServer("postgres://monitor@localhost/postgres", WithQueries(map[string]*Query{
		"zeta":  makeGaugeQuery("zeta", 0),
		"alpha": makeGaugeQuery("alpha", 0),
		"mid":   makeGaugeQuery("mid", 0),
	}))
	s.Version = 160000
	s.Plan()

	wantOrder := []string{"alpha", "mid", "zeta"}
	for i, want := range wantOrder {
		if s.Collectors[i].Branch != want {
			t.Fatalf("collector[%d] = %s, want %s", i, s.Collectors[i].Branch, want)
		}
	}
	snap := s.snapshotStats()
	for i, want := range wantOrder {
		if snap.queries[i].name != want {
			t.Fatalf("snapshotStats[%d] = %s, want %s", i, snap.queries[i].name, want)
		}
	}

	var wg sync.WaitGroup
	stop := make(chan struct{})
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
				_ = s.Name()
				_ = s.Error()
				_ = s.Explain()
				_ = s.Stat()
				_, _ = s.Compatible(makeGaugeQuery("alpha", 0))
				_ = s.snapshotStats()
			}
		}
	}()
	for range 30 {
		s.Plan()
		s.ResetStats()
	}
	close(stop)
	wg.Wait()
}

func TestServerCloseIsTerminal(t *testing.T) {
	s := NewServer("postgresql://u:p@127.0.0.1:1/postgres?sslmode=disable", WithServerConnectTimeout(10))
	if err := s.initDB(); err != nil {
		t.Fatalf("initial initDB failed: %v", err)
	}
	if s.currentDB() == nil {
		t.Fatal("expected db to be initialized")
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close failed: %v", err)
	}
	if s.currentDB() != nil {
		t.Fatal("expected db to be nil after Close")
	}

	if err := s.initDB(); err == nil || !strings.Contains(err.Error(), "closed") {
		t.Fatalf("initDB after Close = %v, want closed error", err)
	}
	if err := s.Check(); err == nil || !strings.Contains(err.Error(), "closed") {
		t.Fatalf("Check after Close = %v, want closed error", err)
	}
	s.Collect(make(chan prometheus.Metric, 8))
	if db := s.currentDB(); db != nil {
		_ = db.Close()
		t.Fatal("Server reopened sql.DB after Close")
	}
	if s.Error() == nil || !strings.Contains(s.Error().Error(), "closed") {
		t.Fatalf("Collect after Close recorded error = %v, want closed error", s.Error())
	}
}

func TestServerCheckAndCollectUnlockOnPanic(t *testing.T) {
	s := NewServer("postgresql://u:p@localhost:5432/postgres?sslmode=disable")
	s.beforeScrape = func(context.Context, *Server) error {
		panic("precheck boom")
	}

	expectPanic := func(name string, fn func()) {
		t.Helper()
		var recovered any
		func() {
			defer func() { recovered = recover() }()
			fn()
		}()
		if recovered != "precheck boom" {
			t.Fatalf("%s recovered = %v, want precheck boom", name, recovered)
		}
		// Must not deadlock acquiring s.lock.RLock().
		done := make(chan string, 1)
		go func() { done <- s.Name() }()
		select {
		case got := <-done:
			if got != "postgres" {
				t.Fatalf("%s: Name() after panic = %q, want postgres", name, got)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("%s: s.lock remained locked after panic", name)
		}
	}

	expectPanic("Check", func() { _ = s.Check() })
	expectPanic("Collect", func() { s.Collect(make(chan prometheus.Metric, 8)) })
}
