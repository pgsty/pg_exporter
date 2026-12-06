package exporter

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"os"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

func TestMain(m *testing.M) {
	SetLogger(configureLogger("error", "logfmt", nil))
	os.Exit(m.Run())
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

func readGauge(t *testing.T, gauge prometheus.Gauge) float64 {
	t.Helper()
	registry := prometheus.NewRegistry()
	registry.MustRegister(gauge)
	families, err := registry.Gather()
	if err != nil {
		t.Fatalf("gather gauge metric: %v", err)
	}
	if len(families) != 1 || len(families[0].GetMetric()) != 1 || families[0].GetMetric()[0].GetGauge() == nil {
		t.Fatalf("gathered metric is not a single gauge: %v", families)
	}
	return families[0].GetMetric()[0].GetGauge().GetValue()
}

func readCounter(t *testing.T, counter prometheus.Counter) float64 {
	t.Helper()
	registry := prometheus.NewRegistry()
	registry.MustRegister(counter)
	families, err := registry.Gather()
	if err != nil {
		t.Fatalf("gather counter metric: %v", err)
	}
	if len(families) != 1 || len(families[0].GetMetric()) != 1 || families[0].GetMetric()[0].GetCounter() == nil {
		t.Fatalf("gathered metric is not a single counter: %v", families)
	}
	return families[0].GetMetric()[0].GetCounter().GetValue()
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
