package exporter

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

func TestParseSemver(t *testing.T) {
	if got := ParseSemver("1.2.3"); got != 10203 {
		t.Fatalf("ParseSemver 1.2.3 = %d, want 10203", got)
	}
	if got := ParseSemver("PgBouncer 1.22.1"); got != 12201 {
		t.Fatalf("ParseSemver pgbouncer string = %d, want 12201", got)
	}
	if got := ParseSemver("invalid"); got != 0 {
		t.Fatalf("ParseSemver invalid = %d, want 0", got)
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

func TestPrecheckReplansOnEligibilityChanges(t *testing.T) {
	username, namespaces, extensions := "monitor", "{public}", "{plpgsql}"
	db := openStubDB(t, stubDBOpts{
		query: func(_ context.Context, query string) (driver.Rows, error) {
			if strings.HasPrefix(query, "SHOW server_version_num") {
				return &stubRows{columns: []string{"version"}, values: [][]driver.Value{{int64(180006)}}}, nil
			}
			if strings.HasPrefix(query, "SELECT current_catalog") {
				return &stubRows{
					columns: []string{"database", "username", "recovery", "databases", "namespaces", "extensions"},
					values:  [][]driver.Value{{"postgres", username, false, "{postgres}", namespaces, extensions}},
				}, nil
			}
			return nil, fmt.Errorf("unexpected query: %s", query)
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
			if err := s.Check(); err != nil {
				t.Fatal(err)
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
