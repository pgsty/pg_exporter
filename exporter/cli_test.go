package exporter

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v4"
)

func TestNormalizeKingpinBoolEqualsArgs(t *testing.T) {
	model := newCLIApp(&cliConfig{}, nil).Model()
	for _, tt := range []struct{ in, want string }{
		{"--auto-discovery=false", "--no-auto-discovery"},
		{"--disable-cache=true", "--disable-cache"},
		{"-a=false", "--no-auto-discovery"},
		{"-C=true", "-C"},
		{"-D=false", "--no-dry-run"},
		{"--log.level=debug", "--log.level=debug"},
		{"--label=true", "--label=true"},
		{"-x=false", "-x=false"},
		{"--unknown=false", "--unknown=false"},
		{"--fail-fast=invalid", "--fail-fast=invalid"},
	} {
		if got := normalizeKingpinBoolEqualsArgs([]string{tt.in}, model); len(got) != 1 || got[0] != tt.want {
			t.Errorf("normalize(%s) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func mustParseCLI(t *testing.T, args ...string) *cliConfig {
	t.Helper()
	cfg, code, handled, err := parseCLIArgs(args, nil)
	if err != nil || handled || code != 0 || cfg == nil {
		t.Fatalf("parseCLIArgs(%q): code=%d handled=%v err=%v", args, code, handled, err)
	}
	return cfg
}

func TestParseCLIArgsDefaults(t *testing.T) {
	cfg := mustParseCLI(t)
	if cfg.pgURL != "" || cfg.configPath != "" || cfg.constLabels != "" || cfg.serverTags != "" || cfg.exporterNamespace != "" {
		t.Errorf("unexpected target or label defaults before resolution: %+v", cfg)
	}
	if cfg.includeDatabase != "" || cfg.excludeDatabase != "template0,template1,postgres" || !cfg.autoDiscovery ||
		cfg.connectTimeout != 100 || cfg.disableCache || cfg.disableIntro || cfg.failFast {
		t.Errorf("unexpected collection defaults: %+v", cfg)
	}
	if cfg.dryRun || cfg.explainOnly || cfg.logLevel != "info" || cfg.logFormat != "logfmt" || cfg.metricPath != "/metrics" {
		t.Errorf("unexpected mode, logging or metrics defaults: %+v", cfg)
	}
	if got := *cfg.webConfig.WebListenAddresses; !slices.Equal(got, []string{":9630"}) {
		t.Errorf("default listen addresses = %q, want [:9630]", got)
	}
	if *cfg.webConfig.WebSystemdSocket {
		t.Error("systemd socket activation enabled by default")
	}
}

func TestCLIShortFlags(t *testing.T) {
	// Check the bindings individually so a swap of two boolean aliases is
	// visible even when both flags would otherwise be set in the same test.
	app := newCLIApp(&cliConfig{}, nil)
	for name, short := range map[string]rune{
		"url": 'u', "config": 'c', "label": 'l', "tag": 't',
		"disable-cache": 'C', "disable-intro": 'm', "auto-discovery": 'a',
		"exclude-database": 'x', "include-database": 'i', "namespace": 'n',
		"fail-fast": 'f', "connect-timeout": 'T', "web.telemetry-path": 'P',
		"dry-run": 'D', "explain": 'E', "help": 'h',
	} {
		if flag := app.GetFlag(name); flag == nil || flag.Model().Short != short {
			t.Errorf("expected -%c as an alias for --%s", short, name)
		}
	}
}

func TestParseCLIArgsFlagsAndEnv(t *testing.T) {
	t.Setenv("PG_EXPORTER_LABEL", "env=prod")
	t.Setenv("PG_EXPORTER_TAG", "cluster,primary")
	t.Setenv("PG_EXPORTER_CONNECT_TIMEOUT", "250")
	t.Setenv("PG_EXPORTER_AUTO_DISCOVERY", "false")
	t.Setenv("PG_EXPORTER_DISABLE_CACHE", "true")
	t.Setenv("PG_EXPORTER_DISABLE_INTRO", "true")
	t.Setenv("PG_EXPORTER_EXCLUDE_DATABASE", "test")
	t.Setenv("PG_EXPORTER_INCLUDE_DATABASE", "prod")
	t.Setenv("PG_EXPORTER_NAMESPACE", "app")
	t.Setenv("PG_EXPORTER_FAIL_FAST", "true")
	t.Setenv("PG_EXPORTER_TELEMETRY_PATH", "/env")

	env := mustParseCLI(t)
	if env.autoDiscovery || !env.disableCache || env.metricPath != "/env" {
		t.Fatalf("unexpected environment defaults: %+v", env)
	}
	cfg := mustParseCLI(t,
		"-u", "postgresql://u:p@localhost:5432/postgres",
		"-c", "/tmp/test.yml", "--auto-discovery=true", "-C=false",
		"--web.telemetry-path=/custom/metrics", "--log.level=debug", "--log.format=json",
	)
	if cfg.pgURL != "postgresql://u:p@localhost:5432/postgres" || cfg.configPath != "/tmp/test.yml" {
		t.Fatalf("unexpected url/config: %+v", cfg)
	}
	if !cfg.autoDiscovery || cfg.disableCache {
		t.Fatalf("boolean flags did not override the environment: autoDiscovery=%v disableCache=%v", cfg.autoDiscovery, cfg.disableCache)
	}
	if cfg.constLabels != "env=prod" || cfg.serverTags != "cluster,primary" || cfg.connectTimeout != 250 {
		t.Fatalf("env defaults not applied: %+v", cfg)
	}
	if !cfg.disableIntro || !cfg.failFast || cfg.excludeDatabase != "test" || cfg.includeDatabase != "prod" || cfg.exporterNamespace != "app" {
		t.Fatalf("collection environment defaults not applied: %+v", cfg)
	}
	if cfg.metricPath != "/custom/metrics" || cfg.logLevel != "debug" || cfg.logFormat != "json" {
		t.Fatalf("flags mismatch: %+v", cfg)
	}
}

func TestParseCLIArgsWebFlags(t *testing.T) {
	cfg := mustParseCLI(t, "--web.listen-address=:1234", "--web.listen-address=:5678")
	if got := *cfg.webConfig.WebListenAddresses; !slices.Equal(got, []string{":1234", ":5678"}) {
		t.Errorf("repeated listen addresses = %q", got)
	}

	for _, tt := range []struct {
		args []string
		want string
	}{
		{nil, ""},
		{[]string{"--web.config.file="}, ""},
		{[]string{"--web.config.file=/etc/pg_exporter/web.yml"}, "/etc/pg_exporter/web.yml"},
	} {
		cfg := mustParseCLI(t, tt.args...)
		if got := *cfg.webConfig.WebConfigFile; got != tt.want {
			t.Errorf("parseCLIArgs(%q): web.config.file = %q, want %q", tt.args, got, tt.want)
		}
	}
}

// Check the public options independently of Kingpin's quoting, column widths,
// help prose and wrapping. In particular, an empty default may be unquoted (#118).
func TestCLIHelp(t *testing.T) {
	want := strings.Fields("help version url config label tag disable-cache disable-intro auto-discovery " +
		"exclude-database include-database namespace fail-fast connect-timeout dry-run explain " +
		"web.listen-address web.config.file web.telemetry-path log.level log.format")
	options := regexp.MustCompile(`--(?:\[no-\])?([[:alnum:]_.-]+)`)
	for _, flag := range []string{"--help", "-h"} {
		var out bytes.Buffer
		if cfg, code, handled, err := parseCLIArgs([]string{flag}, &out); err != nil || !handled || code != 0 || cfg != nil {
			t.Fatalf("%s: code=%d handled=%v err=%v", flag, code, handled, err)
		}
		shown := make(map[string]bool)
		for _, match := range options.FindAllStringSubmatch(out.String(), -1) {
			shown[match[1]] = true
		}
		for _, name := range want {
			if !shown[name] {
				t.Errorf("%s missing --%s", flag, name)
			}
		}
		if shown["web.systemd-socket"] != (runtime.GOOS == "linux") {
			t.Errorf("%s: unexpected systemd socket availability on %s", flag, runtime.GOOS)
		}
	}
}

func TestParseCLIArgsVersionAndUnknownFlag(t *testing.T) {
	var verOut bytes.Buffer
	cfg, code, handled, err := parseCLIArgs([]string{"--version"}, &verOut)
	if err != nil || !handled || code != 0 || cfg != nil {
		t.Fatalf("--version: cfg=%v code=%d handled=%v err=%v", cfg, code, handled, err)
	}
	if !strings.Contains(verOut.String(), "pg_exporter "+Version) {
		t.Fatalf("--version output missing version: %q", verOut.String())
	}

	var errOut bytes.Buffer
	cfg, code, handled, err = parseCLIArgs([]string{"--not-a-real-flag"}, &errOut)
	if err == nil || handled || code != 1 || cfg != nil {
		t.Fatalf("unknown flag: cfg=%v code=%d handled=%v err=%v", cfg, code, handled, err)
	}
	for _, want := range []string{filepath.Base(os.Args[0]), "--not-a-real-flag", "--help"} {
		if !strings.Contains(errOut.String(), want) {
			t.Errorf("unknown flag diagnostic %q missing %q", errOut.String(), want)
		}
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
	// YAML mapping keys retain their output order even when quoted.
	var doc yaml.Node
	if err := yaml.Unmarshal(buf.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		t.Fatalf("expected dry-run to emit a YAML mapping, got %s", buf.String())
	}
	var branches []string
	for i, node := range doc.Content[0].Content {
		if i%2 == 0 {
			branches = append(branches, node.Value)
		}
	}
	if !slices.Equal(branches, []string{"first_query", "a_query", "z_query"}) {
		t.Fatalf("dry-run branch order = %v", branches)
	}
}

func TestRunCLIModesAndValidation(t *testing.T) {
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
		if q, err := ParseQuery(stdout.String()); code != 0 || err != nil || q.Branch != "q_demo" {
			t.Fatalf("dry-run code=%d parse=%v stdout=%q stderr=%q", code, err, stdout.String(), stderr.String())
		}
	})

	t.Run("dry-run missing config returns 1", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := run([]string{"--dry-run", "--config=" + filepath.Join(t.TempDir(), "missing.yml"), "--log.level=error"}, &stdout, &stderr)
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
		if q, err := ParseQuery(stdout.String()); code != 0 || err != nil || q.Branch != "q_demo" {
			t.Fatalf("explain code=%d parse=%v stdout=%q stderr=%q", code, err, stdout.String(), stderr.String())
		}
	})
}
