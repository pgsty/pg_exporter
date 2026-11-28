package exporter

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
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

func TestParseCLIArgsDefaultsFlagsAndEnv(t *testing.T) {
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
	originLogger := currentLogger()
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
		if code != 1 {
			t.Fatalf("invalid telemetry path code=%d, want 1", code)
		}
	})

	t.Run("invalid namespace returns 2 from NewExporter", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := run([]string{"--config=" + cfgPath, "--namespace=bad-ns!", "--log.level=error"}, &stdout, &stderr)
		if code != 2 {
			t.Fatalf("invalid namespace code=%d, want 2", code)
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
