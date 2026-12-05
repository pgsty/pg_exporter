package study

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	_ "github.com/lib/pq"
)

// Every method uses the same 24 collectors, TTL policy and prewarmed
// sessions. The only switching cost omitted is startup/authentication.
func TestRoundTrips(t *testing.T) {
	if os.Getenv("PGX_STUDY_TIMING") == "" {
		t.Skip("set PGX_STUDY_TIMING to run the timing comparison")
	}
	localConfig(t)
	dsn := os.Getenv("PGX_STUDY_DSN")
	pqDB, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pqDB.Close()
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	pgxDB := stdlib.OpenDB(*cfg, stdlib.OptionShouldPing(func(context.Context, stdlib.ShouldPingParams) bool { return false }))
	defer pgxDB.Close()
	for _, db := range []*sql.DB{pqDB, pgxDB} {
		db.SetMaxOpenConns(3)
		db.SetMaxIdleConns(3)
		if err := db.PingContext(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	type method struct {
		name  string
		db    *sql.DB
		width int
	}
	methods := []method{{"pq", pqDB, 0}, {"pgx", pgxDB, 0}, {"pgx-window-1", pgxDB, 1}, {"pgx-window-8", pgxDB, 8}}
	const n = 24
	queries := make([]string, n)
	for i := range queries {
		queries[i] = fmt.Sprintf("SELECT %d::integer AS v", i+1)
	}
	for _, misses := range []int{24, 4} {
		times := make([][]time.Duration, len(methods))
		// Each method warms its own cache on iteration zero. Expired entries
		// are a prefix in this fixture, with the other entries valid for 60s.
		type entry struct {
			at    time.Time
			value int
		}
		caches := make([][n]entry, len(methods))
		for iteration := 0; iteration < 21; iteration++ {
			for k := range methods {
				j := (iteration + k) % len(methods)
				m := methods[j]
				start := time.Now()
				cache := &caches[j]
				due := misses
				for due < n && start.Sub(cache[due].at) >= time.Minute {
					due++
				}
				if iteration > 0 && due != misses {
					t.Fatal("TTL expired during timing sample")
				}
				var values []int
				if m.width == 0 {
					for _, query := range queries[:due] {
						var v int
						if err := m.db.QueryRowContext(t.Context(), query).Scan(&v); err != nil {
							t.Fatal(err)
						}
						values = append(values, v)
					}
				} else {
					conn, err := m.db.Conn(t.Context())
					if err != nil {
						t.Fatal(err)
					}
					err = conn.Raw(func(raw any) error {
						c := raw.(*stdlib.Conn).Conn().PgConn()
						for group := range slices.Chunk(queries[:due], m.width) {
							result, err := runWindow(t.Context(), c, group, 1000)
							if err != nil {
								return err
							}
							for _, q := range result {
								if q.state != "" || len(q.values) != 1 {
									return fmt.Errorf("unexpected scalar: %+v", q)
								}
								v, err := strconv.Atoi(q.values[0])
								if err != nil {
									return err
								}
								values = append(values, v)
							}
						}
						return nil
					})
					conn.Close()
					if err != nil {
						t.Fatal(err)
					}
				}
				if len(values) != due {
					t.Fatalf("expected %d SQL results, got %d", due, len(values))
				}
				for i, v := range values {
					cache[i] = entry{at: start, value: v}
				}
				for i := due; i < n; i++ {
					values = append(values, cache[i].value)
				}
				for i, v := range values {
					if v != i+1 {
						t.Fatalf("query %d returned %d", i, v)
					}
				}
				if len(values) != n {
					t.Fatalf("only %d results", len(values))
				}
				if iteration > 0 {
					times[j] = append(times[j], time.Since(start))
				}
			}
		}
		for j, elapsed := range times {
			slices.Sort(elapsed)
			t.Logf("%2d misses, %-13s median=%v p95=%v", misses, methods[j].name, (elapsed[9]+elapsed[10])/2, elapsed[18])
		}
	}
}
