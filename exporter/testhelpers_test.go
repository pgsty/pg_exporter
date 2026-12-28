package exporter

import (
	"compress/gzip"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"github.com/prometheus/common/expfmt"
	"github.com/prometheus/common/model"
)

// lib/pq reads the environment even when only parsing a URL. Keep the
// caller's connection settings available only to the opt-in database tests.
var postgresEnv = make(map[string]string)

func TestMain(m *testing.M) {
	withPostgres := os.Getenv("PG_EXPORTER_TEST_DSN") != ""
	for _, entry := range os.Environ() {
		key, value, _ := strings.Cut(entry, "=")
		if !strings.HasPrefix(key, "PG") || strings.HasPrefix(key, "PG_EXPORTER_TEST_") {
			continue
		}
		if withPostgres && !strings.HasPrefix(key, "PG_EXPORTER_") && key != "PGURL" {
			postgresEnv[key] = value
		}
		if err := os.Unsetenv(key); err != nil {
			panic(err)
		}
	}
	SetLogger(configureLogger("error", "logfmt", nil))
	os.Exit(m.Run())
}

func postgresTestDSN(t *testing.T) string {
	t.Helper()
	dsn := os.Getenv("PG_EXPORTER_TEST_DSN")
	if dsn == "" {
		t.Skip("set PG_EXPORTER_TEST_DSN for PostgreSQL integration checks")
	}
	for key, value := range postgresEnv {
		t.Setenv(key, value)
	}
	return dsn
}

// stubDBOpts configures a lightweight in-memory database/sql/driver stub shared
// across unit tests without registering global drivers.
type stubDBOpts struct {
	query   func(ctx context.Context, query string) (driver.Rows, error)
	ping    func(ctx context.Context) error
	onClose func()
}

type stubConnector struct{ opts stubDBOpts }

func (c stubConnector) Connect(context.Context) (driver.Conn, error) {
	return &stubConn{opts: c.opts}, nil
}
func (stubConnector) Driver() driver.Driver { return stubDriver{} }

type stubDriver struct{}

func (stubDriver) Open(string) (driver.Conn, error) {
	return nil, errors.New("stub driver must be opened through its connector")
}

type stubConn struct{ opts stubDBOpts }

func (*stubConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("prepare not supported")
}
func (*stubConn) Begin() (driver.Tx, error) { return nil, errors.New("tx not supported") }
func (c *stubConn) Close() error {
	if c.opts.onClose != nil {
		c.opts.onClose()
	}
	return nil
}
func (c *stubConn) Ping(ctx context.Context) error {
	if c.opts.ping != nil {
		return c.opts.ping(ctx)
	}
	return nil
}
func (c *stubConn) QueryContext(ctx context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	if c.opts.query != nil {
		return c.opts.query(ctx, query)
	}
	return nil, errors.New("stub query handler not set")
}

// stubRows implements driver.Rows and driver.RowsColumnTypeDatabaseTypeName.
type stubRows struct {
	columns  []string
	values   [][]driver.Value
	colTypes []string
	err      error
	onEOF    func()
	index    int
}

func (r *stubRows) Columns() []string { return r.columns }
func (*stubRows) Close() error        { return nil }
func (r *stubRows) ColumnTypeDatabaseTypeName(i int) string {
	if i < len(r.colTypes) {
		return r.colTypes[i]
	}
	return ""
}
func (r *stubRows) Next(dest []driver.Value) error {
	if r.index < len(r.values) {
		copy(dest, r.values[r.index])
		r.index++
		return nil
	}
	if r.onEOF != nil {
		r.onEOF()
	}
	if r.err != nil {
		return r.err
	}
	return io.EOF
}

func openStubDB(t *testing.T, opts stubDBOpts) *sql.DB {
	t.Helper()
	db := sql.OpenDB(stubConnector{opts: opts})
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func scalarRows(value driver.Value) driver.Rows {
	return &stubRows{columns: []string{"value"}, values: [][]driver.Value{{value}}}
}

func makeGaugeQuery(name string, priority int, tags ...string) *Query {
	return &Query{
		Name:     name,
		Branch:   name,
		SQL:      "SELECT 'db' AS datname, 1 AS value",
		Tags:     tags,
		Priority: priority,
		Columns: map[string]*Column{
			"datname": {Name: "datname", Usage: LABEL, Desc: "database"},
			"value":   {Name: "value", Usage: GAUGE, Desc: "value"},
		},
		ColumnNames: []string{"datname", "value"},
		LabelNames:  []string{"datname"},
		MetricNames: []string{"value"},
	}
}

func makeTestQuery(name string, labels []string, metrics map[string]*Column, metricNames []string) *Query {
	columns := make(map[string]*Column, len(labels)+len(metrics))
	columnNames := make([]string, 0, len(labels)+len(metrics))
	for _, label := range labels {
		columns[label] = &Column{Name: label, Usage: LABEL}
		columnNames = append(columnNames, label)
	}
	for _, metricName := range metricNames {
		col := metrics[metricName]
		columns[metricName] = col
		columnNames = append(columnNames, metricName)
		if err := col.parseNumbers(); err != nil {
			panic(err)
		}
	}
	return &Query{
		Name:        name,
		Branch:      name,
		SQL:         "SELECT test data",
		Columns:     columns,
		ColumnNames: columnNames,
		LabelNames:  append([]string(nil), labels...),
		MetricNames: append([]string(nil), metricNames...),
	}
}

func newStubCollector(t *testing.T, query *Query, rowsFactory func() driver.Rows, queryCount *int) *Collector {
	t.Helper()
	db := openStubDB(t, stubDBOpts{
		query: func(context.Context, string) (driver.Rows, error) {
			if queryCount != nil {
				*queryCount++
			}
			return rowsFactory(), nil
		},
	})
	return NewCollector(query, &Server{
		db:       db,
		Database: "postgres",
		labels:   prometheus.Labels{"cluster": "c1"},
	})
}

func newStubErrorCollector(t *testing.T, query *Query, queryErr error) *Collector {
	t.Helper()
	db := openStubDB(t, stubDBOpts{
		query: func(context.Context, string) (driver.Rows, error) {
			return nil, queryErr
		},
	})
	return NewCollector(query, &Server{
		db:       db,
		Database: "postgres",
		labels:   prometheus.Labels{"cluster": "c1"},
	})
}

// Read the exposition format so tests compare samples independently of
// whitespace, label ordering and the spelling of numbers.
func readMetrics(t *testing.T, w *httptest.ResponseRecorder) map[string]*dto.MetricFamily {
	t.Helper()
	if w.Code != http.StatusOK {
		t.Fatalf("metrics HTTP %d: %s", w.Code, w.Body)
	}
	var body io.Reader = w.Body
	if w.Header().Get("Content-Encoding") == "gzip" {
		z, err := gzip.NewReader(body)
		if err != nil {
			t.Fatal(err)
		}
		defer z.Close()
		body = z
	}
	return parseMetrics(t, body)
}

func parseMetrics(t *testing.T, body io.Reader) map[string]*dto.MetricFamily {
	t.Helper()
	parser := expfmt.NewTextParser(model.UTF8Validation)
	families, err := parser.TextToMetricFamilies(body)
	if err != nil {
		t.Fatalf("parse metrics: %v", err)
	}
	return families
}

func metricLabels(m *dto.Metric) map[string]string {
	labels := make(map[string]string, len(m.Label))
	for _, pair := range m.Label {
		labels[pair.GetName()] = pair.GetValue()
	}
	return labels
}

func sampleValue(t *testing.T, families map[string]*dto.MetricFamily, name string, labels map[string]string) float64 {
	t.Helper()
	for _, m := range families[name].GetMetric() {
		if !maps.Equal(metricLabels(m), labels) {
			continue
		}
		switch {
		case m.Gauge != nil:
			return m.Gauge.GetValue()
		case m.Counter != nil:
			return m.Counter.GetValue()
		default:
			t.Fatalf("%s: expected gauge or counter, got %s", name, m)
		}
	}
	t.Fatalf("missing %s with labels %v, got %v", name, labels, families[name])
	return 0
}

func requireSample(t *testing.T, families map[string]*dto.MetricFamily, name string, labels map[string]string, want float64) {
	t.Helper()
	got := sampleValue(t, families, name, labels)
	if math.IsNaN(got) || math.Abs(got-want) > 1e-12 {
		t.Fatalf("%s with labels %v = %v, want %v", name, labels, got, want)
	}
}

func readGauge(t *testing.T, gauge prometheus.Gauge) float64 {
	t.Helper()
	var m dto.Metric
	if err := gauge.Write(&m); err != nil || m.Gauge == nil {
		t.Fatalf("read gauge: %v, metric=%v", err, &m)
	}
	return m.Gauge.GetValue()
}

func readCounter(t *testing.T, counter prometheus.Counter) float64 {
	t.Helper()
	var m dto.Metric
	if err := counter.Write(&m); err != nil || m.Counter == nil {
		t.Fatalf("read counter: %v, metric=%v", err, &m)
	}
	return m.Counter.GetValue()
}

func awaitTest(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(2 * time.Second):
		t.Fatal("operation did not complete")
	}
}

// executePredicateQueries and executeContext are test-only shorthands that
// read the owning server's database name under Server.lock's read lock. They
// must never be called while Server.lock is held for writing (the production
// scrape path), which is why production code passes datname explicitly.
func (q *Collector) executePredicateQueries(ctx context.Context) bool {
	return q.executePredicateQueriesWithDatname(ctx, collectorDatnameForTest(q))
}

func (q *Collector) executeContext(ctx context.Context) {
	q.executeContextWithDatname(ctx, collectorDatnameForTest(q))
}

func collectorDatnameForTest(q *Collector) string {
	if q.Server == nil {
		return ""
	}
	return q.Server.databaseName()
}
