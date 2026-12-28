package exporter

import (
	"bytes"
	"context"
	"database/sql/driver"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
)

// With another result set available, database/sql leaves Close to the caller.
type trailingRows struct {
	driver.Rows
	closeErr error
}

func (*trailingRows) HasNextResultSet() bool { return true }
func (*trailingRows) NextResultSet() error   { return errors.New("unexpected second result set") }
func (r *trailingRows) Close() error         { return r.closeErr }

func TestCollectorChecksTrailingResults(t *testing.T) {
	late := errors.New("late statement failed")
	var closeErr error
	s := contextTestServer(t, func(context.Context, string) (driver.Rows, error) {
		return &trailingRows{scalarRows(int64(42)), closeErr}, nil
	})
	c := contextTestCollector(t, s, blockingCollector)
	c.Fatal = true
	ch := make(chan prometheus.Metric, 2)
	s.Collect(ch)
	if !s.UP || len(ch) != 1 || c.ResultSize() != 1 {
		t.Fatal("first result set was not published")
	}
	closeErr = late
	s.DisableCache = true
	s.Collect(ch)
	if s.UP || !errors.Is(c.Error(), late) || len(ch) != 1 || c.ResultSize() != 0 {
		t.Fatalf("late failure: up=%v err=%v sent=%d cached=%d", s.UP, c.Error(), len(ch), c.ResultSize())
	}
}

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
	origin := currentLogger()
	SetLogger(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn})))
	t.Cleanup(func() { SetLogger(origin) })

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

func TestCollectorRefreshesAtTTLBoundary(t *testing.T) {
	query := makeTestQuery("at_boundary", nil, map[string]*Column{"value": {Name: "value", Usage: GAUGE}}, []string{"value"})
	query.TTL = 10
	var calls int
	c := newStubCollector(t, query, func() driver.Rows { return scalarRows(int64(calls)) }, &calls)
	start := time.Unix(100, 0)
	for _, step := range []struct {
		elapsed time.Duration
		hit     bool
		calls   int
	}{
		{0, false, 1},
		{10*time.Second - time.Nanosecond, true, 1},
		{10 * time.Second, false, 2},
		{20*time.Second + time.Nanosecond, false, 3},
	} {
		ch := make(chan prometheus.Metric, 1)
		out := c.collectWithParams(context.Background(), ch, start.Add(step.elapsed), false, "postgres")
		if out.err != nil || len(ch) != 1 || out.cacheHit != step.hit || calls != step.calls {
			t.Fatalf("at %s: err=%v metrics=%d cache hit=%t SQL calls=%d, want hit=%t calls=%d",
				step.elapsed, out.err, len(ch), out.cacheHit, calls, step.hit, step.calls)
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

func TestCollectorPredicateErrorDoesNotReportSkipped(t *testing.T) {
	cases := []struct {
		name  string
		query func(context.Context, string) (driver.Rows, error)
		want  string
	}{
		{
			name: "driver error",
			query: func(context.Context, string) (driver.Rows, error) {
				return nil, errors.New("boom")
			},
			want: "boom",
		},
		{
			name: "non-boolean column",
			query: func(context.Context, string) (driver.Rows, error) {
				return &stubRows{columns: []string{"n"}, colTypes: []string{"INT4"}, values: [][]driver.Value{{int64(1)}}}, nil
			},
			want: "expect bool",
		},
		{
			name: "multiple rows",
			query: func(context.Context, string) (driver.Rows, error) {
				return &stubRows{columns: []string{"b"}, colTypes: []string{"BOOL"}, values: [][]driver.Value{{true}, {false}}}, nil
			},
			want: "more than one row",
		},
		{
			name: "wrong column count",
			query: func(context.Context, string) (driver.Rows, error) {
				return &stubRows{columns: []string{"a", "b"}, colTypes: []string{"BOOL", "BOOL"}, values: [][]driver.Value{{true, true}}}, nil
			},
			want: "expected 1",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			q := makeTestQuery("pred_err", []string{"datname"}, map[string]*Column{"value": {Name: "value", Usage: GAUGE}}, []string{"value"})
			q.PredicateQueries = []PredicateQuery{{Name: "check", SQL: "SELECT true"}}
			db := openStubDB(t, stubDBOpts{query: tc.query})
			c := NewCollector(q, &Server{db: db, Database: "postgres"})
			c.scrapeBegin = time.Now()
			if c.executePredicateQueries(context.Background()) {
				t.Fatal("expected predicate error to return false")
			}
			if c.Error() == nil || !strings.Contains(c.Error().Error(), tc.want) {
				t.Fatalf("error = %v, want %q", c.Error(), tc.want)
			}
			if skipped, name := c.PredicateSkip(); skipped || name != "" {
				t.Fatalf("predicate error must not report skipped: skipped=%v name=%q", skipped, name)
			}
		})
	}
}

func TestCollectorDescriptorsAndConcurrentGetters(t *testing.T) {
	q := makeTestQuery("det_desc", []string{"datname"}, map[string]*Column{
		"zeta":  {Name: "zeta", Usage: GAUGE, Desc: "z"},
		"alpha": {Name: "alpha", Usage: HISTOGRAM, Bucket: []float64{1}, Desc: "a"},
		"beta":  {Name: "beta", Usage: COUNTER, Desc: "b"},
	}, []string{"zeta", "alpha", "beta"})
	c := newStubCollector(t, q, func() driver.Rows {
		return &stubRows{columns: []string{"datname", "zeta", "alpha", "beta"}, values: [][]driver.Value{{"db", float64(1), float64(0.5), float64(2)}}}
	}, nil)
	c.Server.DisableCache = true

	// A pedantic gather checks that collected samples match the registered
	// descriptors. Desc.String is a debug representation owned by the client.
	want := map[string]dto.MetricType{
		"det_desc_zeta":         dto.MetricType_GAUGE,
		"det_desc_alpha_bucket": dto.MetricType_GAUGE,
		"det_desc_alpha_count":  dto.MetricType_GAUGE,
		"det_desc_alpha_sum":    dto.MetricType_GAUGE,
		"det_desc_beta":         dto.MetricType_COUNTER,
	}
	descCh := make(chan *prometheus.Desc, 8)
	c.Describe(descCh)
	if len(descCh) != len(want) {
		t.Fatalf("Describe emitted %d descriptors, want %d", len(descCh), len(want))
	}
	reg := prometheus.NewPedanticRegistry()
	reg.MustRegister(c)
	families, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, family := range families {
		name := family.GetName()
		if typ, ok := want[name]; !ok || typ != family.GetType() {
			t.Errorf("unexpected metric family %s (%s)", name, family.GetType())
		}
		delete(want, name)
	}
	if len(want) > 0 {
		t.Errorf("missing metric families: %v", want)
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
				_ = c.ResultSize()
				_ = c.Error()
				_, _ = c.PredicateSkip()
				_ = c.Duration()
				_ = c.CacheHit()
				ch := make(chan *prometheus.Desc, 8)
				c.Describe(ch)
			}
		}
	}()
	for range 30 {
		ch := make(chan prometheus.Metric, 16)
		c.Collect(ch)
	}
	close(stop)
	wg.Wait()
}

func TestCanceledEntryDoesNotReplayStaleCollectorStats(t *testing.T) {
	q := makeTestQuery("stale_err", []string{"datname"}, map[string]*Column{"value": {Name: "value", Usage: GAUGE}}, []string{"value"})
	c := newStubErrorCollector(t, q, errors.New("boom"))
	s := c.Server
	s.Collectors = []*Collector{c}
	s.ResetStats()

	ch := make(chan prometheus.Metric, 4)
	if executed, err := s.executeQuery(context.Background(), c, ch); !executed || err == nil {
		t.Fatalf("first execution: executed=%v err=%v, want executed with error", executed, err)
	}
	if s.queryStats[q.Name].totalCount != 1 || s.queryStats[q.Name].errorCount != 1 {
		t.Fatalf("first execution stats = %+v", s.queryStats[q.Name])
	}

	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if executed, err := s.executeQuery(canceled, c, ch); executed || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled entry executed=%v err=%v, want not executed with context.Canceled", executed, err)
	}
	if s.queryStats[q.Name].totalCount != 1 || s.queryStats[q.Name].errorCount != 1 {
		t.Fatalf("canceled entry must not mutate stats: %+v", s.queryStats[q.Name])
	}
}

// cancelAfterFirstErrCtx reports no error on its first Err() call and
// context.Canceled afterwards, deterministically hitting the window where a
// pass sees a live context but the collector itself sees it canceled.
type cancelAfterFirstErrCtx struct {
	context.Context
	calls atomic.Int32
}

func (c *cancelAfterFirstErrCtx) Err() error {
	if c.calls.Add(1) == 1 {
		return nil
	}
	return context.Canceled
}

func TestCollectQueriesDoesNotLogCollectorCanceledBeforeRun(t *testing.T) {
	var logs bytes.Buffer
	origin := currentLogger()
	SetLogger(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn})))
	t.Cleanup(func() { SetLogger(origin) })

	for _, fatal := range []bool{true, false} {
		logs.Reset()
		q := makeTestQuery("canceled_entry", []string{"datname"}, map[string]*Column{"value": {Name: "value", Usage: GAUGE}}, []string{"value"})
		q.Fatal = fatal
		c := newStubErrorCollector(t, q, errors.New("must not run"))
		s := c.Server
		s.Collectors = []*Collector{c}
		s.ResetStats()

		ctx := &cancelAfterFirstErrCtx{Context: context.Background()}
		if err := s.collectQueries(ctx, make(chan prometheus.Metric, 4), fatal); !errors.Is(err, context.Canceled) {
			t.Fatalf("fatal=%v: collectQueries err = %v, want context.Canceled", fatal, err)
		}
		if logs.Len() != 0 {
			t.Fatalf("fatal=%v: collector canceled before running must not log at WARN/ERROR: %s", fatal, logs.String())
		}
		if st := s.queryStats[q.Name]; st != nil && st.totalCount != 0 {
			t.Fatalf("fatal=%v: unexecuted collector recorded stats: %+v", fatal, st)
		}
	}
}
