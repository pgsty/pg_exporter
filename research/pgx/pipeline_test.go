package study

import (
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// Fixtures return at most a handful of rows. Keeping them in memory lets the
// test compare the result actually published with the point of failure.
type observation struct {
	values []string
	state  string
}

type segment struct {
	tags   []string
	values []string
	state  string
}

func (s *segment) recordError(err error) error {
	var pe *pgconn.PgError
	if !errors.As(err, &pe) {
		return err
	}
	severity := pe.SeverityUnlocalized
	if severity == "" {
		severity = pe.Severity
	}
	if severity != "ERROR" {
		return err
	}
	if s.state == "" {
		s.state = pe.Code
	}
	return nil
}

func readSegment(p *pgconn.Pipeline) (segment, error) {
	var s segment
	for {
		next, err := p.GetResults()
		if err != nil {
			if err := s.recordError(err); err != nil {
				return s, err
			}
			continue
		}
		switch r := next.(type) {
		case *pgconn.PipelineSync:
			return s, nil
		case *pgconn.ResultReader:
			for r.NextRow() {
				s.values = append(s.values, string(r.Values()[0]))
			}
			tag, err := r.Close()
			if err != nil {
				if err := s.recordError(err); err != nil {
					return s, err
				}
			}
			s.tags = append(s.tags, tag.String())
		default:
			return s, fmt.Errorf("expected a result or Sync, received %T", next)
		}
	}
}

// runWindow is a wire experiment for known fixture SQL, not a scheduler for
// arbitrary collector definitions. Each slice element is published separately.
func runWindow(ctx context.Context, c *pgconn.PgConn, queries []string, timeoutMS int) (published []observation, err error) {
	p := c.StartPipeline(ctx)
	defer func() {
		err = errors.Join(err, p.Close())
	}()
	for _, query := range queries {
		p.SendQueryParams("BEGIN", nil, nil, nil, nil)
		p.SendQueryParams(fmt.Sprintf("SELECT pg_catalog.set_config('statement_timeout','%dms',true)", timeoutMS), nil, nil, nil, nil)
		p.SendPipelineSync()
		p.SendQueryParams(query, nil, nil, nil, nil)
		p.SendPipelineSync()
		p.SendQueryParams("COMMIT", nil, nil, nil, nil)
		p.SendPipelineSync()
	}
	if err := p.Flush(); err != nil {
		return nil, err
	}

	for range queries {
		setup, err := readSegment(p)
		if err != nil {
			return published, err
		}
		if setup.state != "" || len(setup.tags) != 2 || setup.tags[0] != "BEGIN" || setup.tags[1] != "SELECT 1" || c.TxStatus() != 'T' {
			return published, fmt.Errorf("invalid transaction setup: %+v, status %c", setup, c.TxStatus())
		}
		data, err := readSegment(p)
		if err != nil {
			return published, err
		}
		if data.state == "" && c.TxStatus() != 'T' || data.state != "" && c.TxStatus() != 'E' {
			return published, fmt.Errorf("invalid statement status %c", c.TxStatus())
		}
		finish, err := readSegment(p)
		if err != nil {
			return published, err
		}
		if c.TxStatus() != 'I' {
			return published, fmt.Errorf("transaction left open: %c", c.TxStatus())
		}
		out := observation{state: data.state}
		switch {
		case finish.state != "":
			out.state = finish.state
		case len(finish.tags) != 1:
			return published, errors.New("missing transaction completion")
		case out.state == "" && finish.tags[0] == "COMMIT":
			out.values = data.values
		case out.state != "" && finish.tags[0] == "ROLLBACK":
		default:
			return published, fmt.Errorf("unexpected transaction completion %q for SQLSTATE %q", finish.tags[0], out.state)
		}
		published = append(published, out)
	}
	return published, nil
}

func localConfig(t *testing.T) *pgconn.Config {
	t.Helper()
	dsn := os.Getenv("PGX_STUDY_DSN")
	if dsn == "" {
		t.Skip("set PGX_STUDY_DSN to a disposable local PostgreSQL database")
	}
	cfg, err := pgconn.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Host != "127.0.0.1" || len(cfg.Fallbacks) != 0 || cfg.TLSConfig != nil {
		t.Fatal("wire fixtures require one plaintext IPv4 loopback target")
	}
	return cfg
}

func connect(t *testing.T, cfg *pgconn.Config) *pgconn.PgConn {
	t.Helper()
	c, err := pgconn.ConnectConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close(context.Background()) })
	return c
}

func TestStatementAndCommitIsolation(t *testing.T) {
	c := connect(t, localConfig(t))
	ctx := t.Context()
	const schema = "CREATE TEMP TABLE delayed (v int UNIQUE DEFERRABLE INITIALLY DEFERRED); INSERT INTO delayed VALUES (1)"
	if err := c.Exec(ctx, schema).Close(); err != nil {
		t.Fatal(err)
	}
	queries := []string{
		"SELECT 11", "SELECT 1/(2-i) FROM generate_series(1,2) i",
		"SELECT 22", "INSERT INTO delayed VALUES (1) RETURNING v",
		"SELECT * FROM pg_temp.missing_relation", "SELECT 33",
	}
	got, err := runWindow(ctx, c, queries, 500)
	if err != nil {
		t.Fatal(err)
	}
	want := []observation{
		{values: []string{"11"}}, {state: "22012"}, {values: []string{"22"}},
		{state: "23505"}, {state: "42P01"}, {values: []string{"33"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("transaction outcomes %+v, want %+v", got, want)
	}
}

func TestTimeoutAfterSetupSync(t *testing.T) {
	c := connect(t, localConfig(t))
	before, err := c.Exec(t.Context(), "SHOW statement_timeout").ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	got, err := runWindow(t.Context(), c, []string{"SELECT 1", "SELECT 2 FROM pg_sleep(0.30)", "SELECT 3"}, 60)
	if err != nil {
		t.Fatal(err)
	}
	want := []observation{{values: []string{"1"}}, {state: "57014"}, {values: []string{"3"}}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("timeout outcomes %+v, want %+v", got, want)
	}
	after, err := c.Exec(t.Context(), "SHOW statement_timeout").ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if string(before[0].Rows[0][0]) != string(after[0].Rows[0][0]) {
		t.Fatal("local timeout leaked to the next borrower")
	}
}

func TestFatalServerResponseStopsWindow(t *testing.T) {
	cfg := localConfig(t)
	c := connect(t, cfg)
	got, err := runWindow(t.Context(), c, []string{"SELECT 11", "SELECT pg_terminate_backend(pg_backend_pid())", "SELECT 33"}, 500)
	want := []observation{{values: []string{"11"}}}
	if err == nil || !c.IsClosed() || !reflect.DeepEqual(got, want) {
		t.Fatalf("window %+v, closed %t, error %v", got, c.IsClosed(), err)
	}
	replacement := connect(t, cfg)
	if err := replacement.Exec(t.Context(), "SELECT 1").Close(); err != nil {
		t.Fatal(err)
	}
}
