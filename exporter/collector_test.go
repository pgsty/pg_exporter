package exporter

import (
	"bytes"
	"context"
	"database/sql/driver"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

func TestCollectorMissingLabelColumnFailsAtomically(t *testing.T) {
	tests := []struct {
		name   string
		values [][]driver.Value
	}{
		{name: "non-empty result", values: [][]driver.Value{{"db", float64(1)}}},
		{name: "empty result"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			query := makeTestQuery(
				"test_missing_label",
				[]string{"datname"},
				map[string]*Column{"value": {Name: "value", Usage: GAUGE}},
				[]string{"value"},
			)
			collector := newStubCollector(t, query, func() driver.Rows {
				return &stubRows{columns: []string{"wrong_label", "value"}, values: tt.values}
			}, nil)

			// A failed refresh must discard an earlier successful snapshot.
			collector.result = []prometheus.Metric{
				prometheus.MustNewConstMetric(collector.descriptors["value"], prometheus.GaugeValue, 1, "old"),
			}
			collector.scrapeBegin = time.Now()
			collector.executeContext(context.Background())

			if err := collector.Error(); err == nil ||
				!strings.Contains(err.Error(), "missing label column") ||
				!strings.Contains(err.Error(), "datname") {
				t.Fatalf("missing label error = %v", err)
			}
			if got := collector.ResultSize(); got != 0 {
				t.Fatalf("missing label published %d metrics", got)
			}
		})
	}
}

func TestCollectorMissingScalarColumnWarnsOncePerExecute(t *testing.T) {
	var logs bytes.Buffer
	origin := Logger
	Logger = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn}))
	t.Cleanup(func() { Logger = origin })

	query := makeTestQuery(
		"test_missing_scalar",
		[]string{"datname"},
		map[string]*Column{
			"present": {Name: "present", Usage: GAUGE},
			"absent":  {Name: "absent", Usage: GAUGE},
		},
		[]string{"present", "absent"},
	)
	collector := newStubCollector(t, query, func() driver.Rows {
		return &stubRows{
			columns: []string{"datname", "present"},
			values: [][]driver.Value{
				{"db1", float64(1)},
				{"db2", float64(2)},
				{"db3", float64(3)},
				{"db4", float64(4)},
			},
		}
	}, nil)

	collector.scrapeBegin = time.Now()
	collector.executeContext(context.Background())
	if err := collector.Error(); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := collector.ResultSize(); got != 4 {
		t.Fatalf("ResultSize = %d, want 4", got)
	}
	if count := strings.Count(logs.String(), "missing metric column"); count != 1 {
		t.Fatalf("missing scalar column warned %d times across 4 rows, want 1:\n%s", count, logs.String())
	}
}

func TestServerNonFatalMissingLabelDoesNotStopOtherCollectors(t *testing.T) {
	rowsFactory := func() driver.Rows {
		return &stubRows{columns: []string{"datname", "value"}, values: [][]driver.Value{{"db", float64(1)}}}
	}

	badQuery := makeTestQuery("test_bad_label", []string{"missing_label"}, map[string]*Column{"value": {Name: "value", Usage: GAUGE}}, []string{"value"})
	badCollector := newStubCollector(t, badQuery, rowsFactory, nil)

	goodQuery := makeTestQuery("test_good_label", []string{"datname"}, map[string]*Column{"value": {Name: "value", Usage: GAUGE}}, []string{"value"})
	server := badCollector.Server
	goodCollector := NewCollector(goodQuery, server)
	server.Collectors = []*Collector{badCollector, goodCollector}
	server.scrapeBegin = time.Now()
	server.ResetStats()

	ch := make(chan prometheus.Metric, 2)
	_ = server.collectQueries(context.Background(), ch, false)

	if got := len(ch); got != 1 {
		t.Fatalf("non-fatal collectors emitted %d metrics, want 1", got)
	}
	if badCollector.Error() == nil || badCollector.ResultSize() != 0 {
		t.Fatalf("bad collector err=%v results=%d", badCollector.Error(), badCollector.ResultSize())
	}
	if err := goodCollector.Error(); err != nil || goodCollector.ResultSize() != 1 {
		t.Fatalf("good collector err=%v results=%d", err, goodCollector.ResultSize())
	}
	if got := server.queryStats[badCollector.Name].errorCount; got != 1 {
		t.Fatalf("bad collector error count = %v, want 1", got)
	}
	if got := server.queryStats[goodCollector.Name].errorCount; got != 0 {
		t.Fatalf("good collector error count = %v, want 0", got)
	}
	if got := server.queryStats[goodCollector.Name].totalCount; got != 1 {
		t.Fatalf("good collector scrape count = %v, want 1", got)
	}
}

func TestCollectorDuplicateLabelTupleIsolatedFromOtherCollectors(t *testing.T) {
	dupQuery := makeTestQuery("test_dup_label", []string{"datname"}, map[string]*Column{"value": {Name: "value", Usage: GAUGE}}, []string{"value"})
	dupCollector := newStubCollector(t, dupQuery, func() driver.Rows {
		return &stubRows{
			columns: []string{"datname", "value"},
			values:  [][]driver.Value{{"same_db", float64(1)}, {"same_db", float64(2)}},
		}
	}, nil)

	goodQuery := makeTestQuery("test_healthy", []string{"datname"}, map[string]*Column{"value": {Name: "value", Usage: GAUGE}}, []string{"value"})
	goodCollector := newStubCollector(t, goodQuery, func() driver.Rows {
		return &stubRows{columns: []string{"datname", "value"}, values: [][]driver.Value{{"ok_db", float64(42)}}}
	}, nil)

	server := dupCollector.Server
	server.beforeScrape = func(_ context.Context, s *Server) error { s.UP = true; return nil }
	server.Planned = true
	server.Collectors = []*Collector{dupCollector, goodCollector}
	server.ResetStats()

	reg := prometheus.NewRegistry()
	reg.MustRegister(server)
	families, err := reg.Gather()
	if err != nil {
		t.Fatalf("Registry.Gather failed despite non-fatal duplicate row isolation: %v", err)
	}
	if dupCollector.Error() == nil || !strings.Contains(dupCollector.Error().Error(), "duplicate label set") {
		t.Fatalf("dupCollector error = %v, want duplicate label set", dupCollector.Error())
	}
	if dupCollector.ResultSize() != 0 {
		t.Fatalf("dupCollector ResultSize = %d, want 0", dupCollector.ResultSize())
	}
	if len(families) != 1 || families[0].GetName() != "test_healthy_value" {
		t.Fatalf("unexpected gathered families: %+v", families)
	}
}

func TestCollectorDirectCollectZeroTTLRunsWithoutServerScrapeBegin(t *testing.T) {
	q := makeTestQuery("test_zero_ttl", []string{"datname"}, map[string]*Column{"value": {Name: "value", Usage: GAUGE}}, []string{"value"})
	q.TTL = 0
	c := newStubCollector(t, q, func() driver.Rows {
		return &stubRows{columns: []string{"datname", "value"}, values: [][]driver.Value{{"db", float64(7)}}}
	}, nil)

	for i := range 2 {
		ch := make(chan prometheus.Metric, 2)
		c.Collect(ch)
		if c.CacheHit() {
			t.Fatalf("pass %d unexpectedly hit cache when TTL=0", i)
		}
		if len(ch) != 1 {
			t.Fatalf("pass %d emitted %d metrics, want 1", i, len(ch))
		}
	}
}

func TestPredicateCache(t *testing.T) {
	newPredicateCollector := func(ttl float64, calls *int) *Collector {
		q := &Query{
			Name:             "q",
			Branch:           "q",
			PredicateQueries: []PredicateQuery{{Name: "p1", SQL: "SELECT true", TTL: ttl}},
		}
		db := openStubDB(t, stubDBOpts{
			query: func(context.Context, string) (driver.Rows, error) {
				*calls++
				return &stubRows{columns: []string{"pass"}, colTypes: []string{"BOOL"}, values: [][]driver.Value{{true}}}, nil
			},
		})
		return NewCollector(q, &Server{db: db, Database: "postgres"})
	}

	t.Run("cache hit skips DB query", func(t *testing.T) {
		calls := 0
		c := newPredicateCollector(10, &calls)
		now := time.Now()
		c.scrapeBegin = now

		c.predicateCache[0] = predicateCacheEntry{at: now.Add(-time.Second), pass: true}
		if !c.executePredicateQueries(context.Background()) {
			t.Fatal("expected cached pass=true to allow query execution")
		}
		c.predicateCache[0] = predicateCacheEntry{at: now.Add(-time.Second), pass: false}
		if c.executePredicateQueries(context.Background()) {
			t.Fatal("expected cached pass=false to skip query execution")
		}
		if calls != 0 {
			t.Fatalf("predicate cache hit executed %d DB queries, want 0", calls)
		}
	})

	t.Run("cache miss triggers DB query", func(t *testing.T) {
		calls := 0
		c := newPredicateCollector(10, &calls)
		c.scrapeBegin = time.Now()
		if !c.executePredicateQueries(context.Background()) || calls != 1 {
			t.Fatalf("predicate miss: calls=%d err=%v", calls, c.Error())
		}
	})

	t.Run("disabled when TTL is zero", func(t *testing.T) {
		calls := 0
		c := newPredicateCollector(0, &calls)
		c.scrapeBegin = time.Now()
		c.predicateCache[0] = predicateCacheEntry{at: time.Now(), pass: true}
		if !c.executePredicateQueries(context.Background()) || calls != 1 {
			t.Fatalf("TTL=0 should bypass predicate cache: calls=%d err=%v", calls, c.Error())
		}
	})
}
