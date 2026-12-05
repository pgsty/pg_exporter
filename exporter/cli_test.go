package exporter

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/alecthomas/kingpin/v2"
)

func TestNormalizeKingpinBoolEqualsArgs_Long(t *testing.T) {
	app := kingpin.New("test", "")
	app.Flag("auto-discovery", "").Short('a').Default("true").Bool()
	app.Flag("disable-cache", "").Short('C').Default("false").Bool()
	app.Flag("log.level", "").Default("info").String()

	tests := []struct {
		in   []string
		want []string
	}{
		{[]string{"--auto-discovery=false"}, []string{"--no-auto-discovery"}},
		{[]string{"--auto-discovery=true"}, []string{"--auto-discovery"}},
		{[]string{"--disable-cache=false"}, []string{"--no-disable-cache"}},
		{[]string{"--disable-cache=true"}, []string{"--disable-cache"}},
		{[]string{"--log.level=debug"}, []string{"--log.level=debug"}},
		{[]string{"--unknown=false"}, []string{"--unknown=false"}},
	}

	for _, tt := range tests {
		if got := normalizeKingpinBoolEqualsArgs(tt.in, app.Model()); !reflect.DeepEqual(got, tt.want) {
			t.Fatalf("normalize(%v) = %v, want %v", tt.in, got, tt.want)
		}
	}
}

func TestNormalizeKingpinBoolEqualsArgs_Short(t *testing.T) {
	app := kingpin.New("test", "")
	app.Flag("auto-discovery", "").Short('a').Default("true").Bool()
	app.Flag("disable-cache", "").Short('C').Default("false").Bool()
	app.Flag("dry-run", "").Short('D').Default("false").Bool()

	tests := []struct {
		in   []string
		want []string
	}{
		{[]string{"-a=false"}, []string{"--no-auto-discovery"}},
		{[]string{"-a=true"}, []string{"-a"}},
		{[]string{"-C=false"}, []string{"--no-disable-cache"}},
		{[]string{"-C=true"}, []string{"-C"}},
		{[]string{"-D=false"}, []string{"--no-dry-run"}},
		{[]string{"-D=true"}, []string{"-D"}},
		{[]string{"-x=false"}, []string{"-x=false"}},
	}

	for _, tt := range tests {
		if got := normalizeKingpinBoolEqualsArgs(tt.in, app.Model()); !reflect.DeepEqual(got, tt.want) {
			t.Fatalf("normalize(%v) = %v, want %v", tt.in, got, tt.want)
		}
	}
}

// cliEnvVars lists every environment variable the CLI or kingpin help formatting
// reads or clears.
var cliEnvVars = []string{
	"COLUMNS",
	"PG_EXPORTER_URL", "PG_EXPORTER_URL_FILE", "PGURL", "PG_EXPORTER_CONFIG",
	"PG_EXPORTER_LABEL", "PG_EXPORTER_TAG", "PG_EXPORTER_DISABLE_CACHE",
	"PG_EXPORTER_DISABLE_INTRO", "PG_EXPORTER_AUTO_DISCOVERY",
	"PG_EXPORTER_EXCLUDE_DATABASE", "PG_EXPORTER_INCLUDE_DATABASE",
	"PG_EXPORTER_NAMESPACE", "PG_EXPORTER_FAIL_FAST", "PG_EXPORTER_CONNECT_TIMEOUT",
	"PG_EXPORTER_TELEMETRY_PATH",
	"PGSYSCONFDIR", "PGLOCALEDIR", "PGREALM", "PGSERVICEFILE", "PGSERVICE",
}

// isolateCLIEnv unsets every CLI-related environment variable for the test,
// so results do not depend on the developer shell, and restores the original
// values afterwards (run() clears libpq variables from the process env).
func isolateCLIEnv(t *testing.T) {
	t.Helper()
	for _, name := range cliEnvVars {
		t.Setenv(name, "")
		if err := os.Unsetenv(name); err != nil {
			t.Fatalf("unset %s: %v", name, err)
		}
	}
}

func TestParseCLIArgsDefaultsFlagsAndEnv(t *testing.T) {
	isolateCLIEnv(t)
	t.Setenv("PG_EXPORTER_LABEL", "env=prod")
	t.Setenv("PG_EXPORTER_TAG", "cluster,primary")
	t.Setenv("PG_EXPORTER_CONNECT_TIMEOUT", "250")
	t.Setenv("PG_EXPORTER_AUTO_DISCOVERY", "true")

	var out bytes.Buffer
	cfg, exitCode, handled, err := parseCLIArgs([]string{
		"--url=postgresql://u:p@localhost:5432/postgres",
		"--config=/tmp/test.yml",
		"--auto-discovery=false",
		"-C=true",
		"--web.telemetry-path=/custom/metrics",
		"--log.level=debug",
		"--log.format=json",
	}, &out)
	if err != nil || handled || exitCode != 0 {
		t.Fatalf("parseCLIArgs failed: cfg=%+v exit=%d handled=%v err=%v", cfg, exitCode, handled, err)
	}
	if cfg.pgURL != "postgresql://u:p@localhost:5432/postgres" || cfg.configPath != "/tmp/test.yml" {
		t.Fatalf("unexpected url/config: %+v", cfg)
	}
	if cfg.autoDiscovery || !cfg.disableCache {
		t.Fatalf("bool equals flags not applied: autoDiscovery=%v disableCache=%v", cfg.autoDiscovery, cfg.disableCache)
	}
	if cfg.constLabels != "env=prod" || cfg.serverTags != "cluster,primary" || cfg.connectTimeout != 250 {
		t.Fatalf("env defaults not applied: %+v", cfg)
	}
	if cfg.metricPath != "/custom/metrics" || cfg.logLevel != "debug" || cfg.logFormat != "json" {
		t.Fatalf("flags mismatch: %+v", cfg)
	}
}

func TestParseCLIArgsVersionHelpAndUnknownFlag(t *testing.T) {
	var verOut bytes.Buffer
	cfg, code, handled, err := parseCLIArgs([]string{"--version"}, &verOut)
	if err != nil || !handled || code != 0 || cfg != nil {
		t.Fatalf("--version: cfg=%v code=%d handled=%v err=%v", cfg, code, handled, err)
	}
	if !strings.Contains(verOut.String(), "pg_exporter "+Version) {
		t.Fatalf("--version output missing version: %q", verOut.String())
	}

	var helpOut bytes.Buffer
	cfg, code, handled, err = parseCLIArgs([]string{"--help"}, &helpOut)
	if err != nil || !handled || code != 0 || cfg != nil {
		t.Fatalf("--help: cfg=%v code=%d handled=%v err=%v", cfg, code, handled, err)
	}
	if !strings.Contains(helpOut.String(), "--web.telemetry-path") {
		t.Fatalf("--help output missing expected flag: %q", helpOut.String())
	}

	var errOut bytes.Buffer
	cfg, code, handled, err = parseCLIArgs([]string{"--not-a-real-flag"}, &errOut)
	if err == nil || handled || code != 1 || cfg != nil {
		t.Fatalf("unknown flag: cfg=%v code=%d handled=%v err=%v", cfg, code, handled, err)
	}
	if !strings.Contains(errOut.String(), "try --help") {
		t.Fatalf("unknown flag error output unexpected: %q", errOut.String())
	}
}

// TestCLIHelpMatchesBaselineGolden pins the --help / -h layout and the parse
// error prefix to the output of the v1.6.x global kingpin.CommandLine
// (testdata goldens were captured from a 2571cc3 binary named pg_exporter).
// kingpinflag registers --web.systemd-socket only on Linux, which also widens
// the flag column, so Linux has its own golden.
func TestCLIHelpMatchesBaselineGolden(t *testing.T) {
	isolateCLIEnv(t)
	golden := "testdata/cli_help.golden"
	if runtime.GOOS == "linux" {
		golden = "testdata/cli_help_linux.golden"
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatalf("read %s: %v", golden, err)
	}
	progName := filepath.Base(os.Args[0])

	for _, flag := range []string{"--help", "-h"} {
		var out bytes.Buffer
		if _, code, handled, err := parseCLIArgs([]string{flag}, &out); err != nil || !handled || code != 0 {
			t.Fatalf("%s: code=%d handled=%v err=%v", flag, code, handled, err)
		}
		got := strings.Replace(out.String(), "usage: "+progName+" ", "usage: pg_exporter ", 1)
		if got != string(want) {
			t.Errorf("%s output drifted from %s:\n--- got ---\n%s\n--- want ---\n%s", flag, golden, got, want)
		}
	}

	var errOut bytes.Buffer
	if _, code, _, err := parseCLIArgs([]string{"--not-a-real-flag"}, &errOut); err == nil || code != 1 {
		t.Fatalf("unknown flag: code=%d err=%v", code, err)
	}
	wantErr := progName + ": error: unknown long flag '--not-a-real-flag', try --help\n"
	if errOut.String() != wantErr {
		t.Fatalf("unknown flag error = %q, want %q", errOut.String(), wantErr)
	}
}

func TestRenderDryRunDeterministicOrder(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "queries.yml")
	content := `
z_query:
  query: SELECT 1 AS value
  priority: 10
  metrics:
    - value: {usage: GAUGE}
a_query:
  query: SELECT 2 AS value
  priority: 10
  metrics:
    - value: {usage: GAUGE}
first_query:
  query: SELECT 3 AS value
  priority: 1
  metrics:
    - value: {usage: GAUGE}
`
	if err := os.WriteFile(cfgPath, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	if err := renderDryRun(cfgPath, &buf); err != nil {
		t.Fatalf("renderDryRun failed: %v", err)
	}
	out := buf.String()
	iFirst := strings.Index(out, "first_query:")
	iA := strings.Index(out, "a_query:")
	iZ := strings.Index(out, "z_query:")
	if iFirst < 0 || iA < 0 || iZ < 0 || iFirst >= iA || iA >= iZ {
		t.Fatalf("dry-run order not deterministic (first=%d, a=%d, z=%d):\n%s", iFirst, iA, iZ, out)
	}
}

func TestRunCLIModesAndValidation(t *testing.T) {
	isolateCLIEnv(t)
	originLogger := pkgLogger.Load()
	t.Cleanup(func() { SetLogger(originLogger) })

	cfgPath := filepath.Join(t.TempDir(), "pg_exporter.yml")
	content := "q_demo:\n  query: SELECT 1 AS value\n  metrics:\n    - value: {usage: GAUGE}\n"
	if err := os.WriteFile(cfgPath, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	t.Run("dry-run succeeds", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := run([]string{"--dry-run", "--config=" + cfgPath, "--url=postgresql://u:p@localhost:5432/postgres", "--log.level=error"}, &stdout, &stderr)
		if code != 0 || !strings.Contains(stdout.String(), "q_demo:") {
			t.Fatalf("dry-run code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
		}
	})

	t.Run("dry-run missing config returns 1", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := run([]string{"--dry-run", "--config=/nonexistent/pg_exporter.yml", "--log.level=error"}, &stdout, &stderr)
		if code != 1 {
			t.Fatalf("dry-run missing config code=%d, want 1", code)
		}
	})

	t.Run("invalid URL returns 1", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := run([]string{"--url=not-a-pg-url", "--config=" + cfgPath, "--log.level=error"}, &stdout, &stderr)
		if code != 1 {
			t.Fatalf("invalid URL code=%d, want 1", code)
		}
	})

	t.Run("invalid telemetry path returns 1", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := run([]string{"--config=" + cfgPath, "--web.telemetry-path=/up", "--log.level=error"}, &stdout, &stderr)
		if code != 1 || !strings.Contains(stderr.String(), "web.telemetry-path") {
			t.Fatalf("invalid telemetry path code=%d stderr=%q, want 1 with telemetry-path error", code, stderr.String())
		}
	})

	t.Run("invalid namespace returns 2 from NewExporter", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := run([]string{"--config=" + cfgPath, "--namespace=bad-ns!", "--log.level=error"}, &stdout, &stderr)
		if code != 2 || !strings.Contains(stderr.String(), "invalid metric namespace") {
			t.Fatalf("invalid namespace code=%d stderr=%q, want 2 with namespace error", code, stderr.String())
		}
	})

	t.Run("explain mode prints planned queries and closes cleanly", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := run([]string{
			"--explain",
			"--config=" + cfgPath,
			"--url=postgresql://monitor@127.0.0.1:1/postgres?sslmode=disable",
			"--connect-timeout=10",
			"--log.level=error",
		}, &stdout, &stderr)
		if code != 0 || !strings.Contains(stdout.String(), "q_demo:") {
			t.Fatalf("explain code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
		}
	})
}
