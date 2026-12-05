package study

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/lib/pq"
)

// This pair carries the URL produced by the exporter to both real parsers.
// No backend needs to be running for the identity and startup comparison.
func TestConnectionParameters(t *testing.T) {
	params := url.Values{
		"database": {"pgbouncer"}, "dbname": {"postgres"}, "sslmode": {"disable"},
		"application_name": {"one two+three"}, "hostaddr": {"127.0.0.1"},
	}
	dsn := "postgres://monitor@localhost/postgres?" + params.Encode()
	baseline, err := pq.NewConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	candidate, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	if baseline.Database != "pgbouncer" || candidate.Database != "postgres" ||
		baseline.ApplicationName != "one two+three" || candidate.RuntimeParams["application_name"] != "one+two+three" ||
		baseline.Hostaddr.String() != "127.0.0.1" || candidate.RuntimeParams["hostaddr"] != "127.0.0.1" {
		t.Fatal("driver behavior changed; revisit the deployment compatibility decision")
	}
}

func TestAdminProbe(t *testing.T) {
	dsn := os.Getenv("PGX_STUDY_ADMIN_DSN")
	if dsn == "" {
		t.Skip("set PGX_STUDY_ADMIN_DSN to a disposable PgBouncer admin database")
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Host != "127.0.0.1" || len(cfg.Fallbacks) != 0 || cfg.Database != "pgbouncer" || cfg.TLSConfig != nil {
		t.Fatal("admin fixture requires a single plaintext loopback PgBouncer console")
	}
	var notice string
	cfg.OnNotice = func(_ *pgconn.PgConn, n *pgconn.Notice) { notice = n.Message }
	cfg.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	c := connect(t, &cfg.Config)
	for _, s := range []string{"", ";", "-- ping", "SELECT 1"} {
		err := c.Exec(t.Context(), s).Close()
		var pe *pgconn.PgError
		if !errors.As(err, &pe) || pe.Code != "08P01" {
			t.Fatalf("admin Q %q: %v", s, err)
		}
	}
	var logins atomic.Int32
	db := stdlib.OpenDB(*cfg,
		stdlib.OptionAfterConnect(func(context.Context, *pgx.Conn) error { logins.Add(1); return nil }),
		stdlib.OptionShouldPing(func(context.Context, stdlib.ShouldPingParams) bool { return false }),
		stdlib.OptionResetSession(func(_ context.Context, c *pgx.Conn) error {
			if c.PgConn().CheckConn() != nil {
				return driver.ErrBadConn
			}
			return nil
		}))
	defer db.Close()
	db.SetMaxOpenConns(1)
	for i := range 2 {
		if i > 0 {
			time.Sleep(1100 * time.Millisecond)
		}
		notice = ""
		var version string
		err := db.QueryRowContext(t.Context(), "SHOW VERSION;").Scan(&version)
		if !(err == nil && version != "" || errors.Is(err, sql.ErrNoRows) && notice != "") {
			t.Fatalf("version row %q, notice %q, error %v", version, notice, err)
		}
	}
	if got := logins.Load(); got != 1 {
		t.Fatalf("two successful SHOWs opened %d connections", got)
	}
	if err := db.PingContext(t.Context()); !errors.Is(err, driver.ErrBadConn) {
		t.Fatalf("explicit admin Ping: %v", err)
	}
}

// Supply a test-only login whose host rule requires password authentication.
// A new physical connection is forced on each attempt. The SQL handle and
// parsed configuration survive both the permission change and file rotation.
func TestPasswordFileAtConnect(t *testing.T) {
	source := os.Getenv("PGX_STUDY_PASSWORD_DSN")
	if source == "" || runtime.GOOS == "windows" {
		t.Skip("requires a Unix loopback password fixture")
	}
	u, err := url.Parse(source)
	if err != nil || u.Hostname() != "127.0.0.1" || u.Port() == "" || u.User == nil || u.Query().Encode() != "sslmode=disable" {
		t.Fatal("expected a plaintext IPv4 loopback URI with explicit port and test credentials")
	}
	user := u.User.Username()
	pw, ok := u.User.Password()
	if !ok || pw == "" {
		t.Fatal("fixture password missing")
	}
	u.User = url.User(user)
	t.Setenv("PGPASSWORD", "")
	file := filepath.Join(t.TempDir(), "pgpass")
	t.Setenv("PGPASSFILE", file)
	escape := strings.NewReplacer(`\`, `\\`, `:`, `\:`)
	write := func(password string, mode os.FileMode) {
		t.Helper()
		fields := []string{u.Hostname(), u.Port(), strings.TrimPrefix(u.Path, "/"), user, password}
		for i := range fields {
			fields[i] = escape.Replace(fields[i])
		}
		if err := os.WriteFile(file, []byte(strings.Join(fields, ":")+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(file, mode); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"pq", "pgx"} {
		t.Run(name, func(t *testing.T) {
			open := func() *sql.DB {
				t.Helper()
				if name == "pgx" {
					cfg, err := pgx.ParseConfig(u.String())
					if err != nil {
						t.Fatal("invalid pgx fixture")
					}
					db := stdlib.OpenDB(*cfg)
					db.SetMaxIdleConns(0)
					t.Cleanup(func() { db.Close() })
					return db
				}
				db, err := sql.Open("postgres", u.String())
				if err != nil {
					t.Fatal("invalid pq fixture")
				}
				db.SetMaxIdleConns(0)
				t.Cleanup(func() { db.Close() })
				return db
			}
			check := func(db *sql.DB, want bool) {
				t.Helper()
				var n int
				err := db.QueryRowContext(t.Context(), "SELECT 1").Scan(&n)
				if want && (err != nil || n != 1) {
					t.Fatalf("expected login success, error type %T", err)
				}
				var state interface{ SQLState() string }
				if !want && (!errors.As(err, &state) || state.SQLState() != "28P01") {
					t.Fatalf("expected authentication failure, error type %T", err)
				}
			}
			write(pw, 0600)
			check(open(), true)
			write(pw, 0644)
			check(open(), name == "pgx")
			write(pw+"-expired", 0600)
			db := open()
			check(db, false)
			write(pw, 0600)
			check(db, name == "pq")
		})
	}
}
