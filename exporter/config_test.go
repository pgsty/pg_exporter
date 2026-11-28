package exporter

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"syscall"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
)

func TestParseConfigUsageCaseInsensitive(t *testing.T) {
	config := `
test_query:
  query: SELECT 1 AS metric, 'db' AS datname
  metrics:
    - metric:
        usage: gauge
        description: metric value
    - datname:
        usage: label
        description: database name
`
	queries, err := ParseConfig([]byte(config))
	if err != nil {
		t.Fatalf("ParseConfig returned error: %v", err)
	}
	query := queries["test_query"]
	if query == nil {
		t.Fatal("query test_query not found")
	}
	if got := query.Columns["metric"].Usage; got != GAUGE {
		t.Fatalf("metric usage = %s, want %s", got, GAUGE)
	}
	if got := query.Columns["datname"].Usage; got != LABEL {
		t.Fatalf("datname usage = %s, want %s", got, LABEL)
	}
}

func TestParseConfigInvalidUsageAndMultiColumnEntry(t *testing.T) {
	badUsage := `
bad_query:
  query: SELECT 1 AS metric
  metrics:
    - metric:
        usage: bad_usage
`
	if _, err := ParseConfig([]byte(badUsage)); err == nil {
		t.Fatal("ParseConfig should fail on unsupported usage")
	}

	multiCol := `
bad_query:
  query: SELECT 1 AS a, 2 AS b
  metrics:
    - a:
        usage: gauge
      b:
        usage: gauge
`
	if _, err := ParseConfig([]byte(multiCol)); err == nil {
		t.Fatal("ParseConfig should fail when one metrics entry defines multiple columns")
	}
}

func TestParseQueryErrors(t *testing.T) {
	if _, err := ParseQuery(`{}`); err == nil {
		t.Fatal("ParseQuery should fail when no query is defined")
	}
	multi := `
q1:
  query: SELECT 1 AS metric
  metrics:
    - metric: {usage: gauge}
q2:
  query: SELECT 2 AS metric
  metrics:
    - metric: {usage: gauge}
`
	if _, err := ParseQuery(multi); err == nil {
		t.Fatal("ParseQuery should fail when multiple queries are defined")
	}
}

func TestLoadConfigDirectory(t *testing.T) {
	t.Run("YAML symlink to a directory", func(t *testing.T) {
		dir := t.TempDir()
		site := filepath.Join(dir, "site.yml")
		if err := os.Mkdir(site, 0o755); err != nil {
			t.Fatal(err)
		}
		const query = "\n  query: SELECT 1 AS value\n  metrics:\n    - value: {usage: gauge}\n"
		if err := os.WriteFile(filepath.Join(site, "custom.yml"), []byte("q_site:"+query), 0o644); err != nil {
			t.Fatal(err)
		}
		if qs, err := LoadConfig(dir); err != nil || len(qs) != 0 {
			t.Fatalf("ordinary subdirectory: got %v, err %v", qs, err)
		}
		if err := os.Symlink("site.yml", filepath.Join(dir, "20-site.yaml")); err != nil {
			// Windows without Developer Mode may require the symlink privilege (1314).
			if runtime.GOOS == "windows" && (os.IsPermission(err) || errors.Is(err, syscall.Errno(1314))) {
				t.Skipf("cannot create directory symlink: %v", err)
			}
			t.Fatal(err)
		}
		if qs, err := LoadConfig(dir); err != nil || len(qs) != 1 || qs["q_site"] == nil {
			t.Errorf("symlink alone: got %v, err %v", qs, err)
		}
		if err := os.WriteFile(filepath.Join(dir, "10-base.yml"), []byte("q_base:"+query), 0o644); err != nil {
			t.Fatal(err)
		}
		if qs, err := LoadConfig(dir); err != nil || len(qs) != 2 || qs["q_site"] == nil || qs["q_base"] == nil {
			t.Errorf("symlink alongside a file: got %v, err %v", qs, err)
		}
	})

	t.Run("cyclic directory symlink fails safely", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.Symlink(".", filepath.Join(dir, "loop.yml")); err != nil {
			if runtime.GOOS == "windows" && (os.IsPermission(err) || errors.Is(err, syscall.Errno(1314))) {
				t.Skipf("cannot create directory symlink: %v", err)
			}
			t.Fatal(err)
		}
		if _, err := LoadConfig(dir); err == nil || !strings.Contains(err.Error(), "cyclic config directory symlink") {
			t.Fatalf("expected cyclic symlink error, got %v", err)
		}
	})

	t.Run("relative dir with absolute cyclic symlink does not re-enter", func(t *testing.T) {
		parent := t.TempDir()
		confDir := filepath.Join(parent, "conf")
		if err := os.Mkdir(confDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(confDir, "01-a.yml"), []byte("q_a:\n  query: SELECT 1 AS v\n  metrics:\n    - v: {usage: gauge}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(confDir, filepath.Join(confDir, "02-loop.yml")); err != nil {
			if runtime.GOOS == "windows" && (os.IsPermission(err) || errors.Is(err, syscall.Errno(1314))) {
				t.Skipf("cannot create directory symlink: %v", err)
			}
			t.Fatal(err)
		}
		origWD, err := os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Chdir(parent); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chdir(origWD) })

		queries, err := LoadConfig("conf")
		if err != nil {
			t.Fatalf("LoadConfig relative dir failed: %v", err)
		}
		if len(queries) != 1 || queries["q_a"] == nil || queries["q_a"].Priority != 101 {
			t.Fatalf("expected q_a loaded once with priority 101, got %#v", queries["q_a"])
		}
	})

	t.Run("priority and override", func(t *testing.T) {
		dir := t.TempDir()
		cfg1 := "q_common:\n  query: SELECT 1 AS metric\n  metrics:\n    - metric: {usage: gauge}\n"
		cfg2 := "q_common:\n  query: SELECT 2 AS metric\n  metrics:\n    - metric: {usage: gauge}\nq_extra:\n  query: SELECT 3 AS metric\n  metrics:\n    - metric: {usage: gauge}\n"
		if err := os.WriteFile(filepath.Join(dir, "0100-a.yml"), []byte(cfg1), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "0200-b.yml"), []byte(cfg2), 0o644); err != nil {
			t.Fatal(err)
		}

		queries, err := LoadConfig(dir)
		if err != nil {
			t.Fatalf("LoadConfig dir failed: %v", err)
		}
		if len(queries) != 2 || queries["q_common"].SQL != "SELECT 2 AS metric" {
			t.Fatalf("unexpected override result: %#v", queries)
		}
		if queries["q_common"].Priority != 102 || queries["q_extra"].Priority != 102 {
			t.Fatalf("priorities = %d, %d; want 102", queries["q_common"].Priority, queries["q_extra"].Priority)
		}
	})

	t.Run("all invalid returns first error", func(t *testing.T) {
		dir := t.TempDir()
		bad := "q_bad:\n  query: SELECT 1 AS metric\n  metrics:\n    - metric: {usage: bad_usage}\n"
		if err := os.WriteFile(filepath.Join(dir, "0100-bad.yml"), []byte(bad), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadConfig(dir); err == nil || !strings.Contains(err.Error(), "unsupported usage: bad_usage") {
			t.Fatalf("LoadConfig error = %v, want unsupported usage", err)
		}
	})

	t.Run("skips invalid file", func(t *testing.T) {
		dir := t.TempDir()
		invalid := "q_invalid:\n  query: SELECT 1 AS metric\n  metrics:\n    - metric: {usage: bad_usage}\n"
		valid := "q_valid:\n  query: SELECT 1 AS metric\n  metrics:\n    - metric: {usage: gauge}\n"
		if err := os.WriteFile(filepath.Join(dir, "0100-invalid.yml"), []byte(invalid), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "0200-valid.yml"), []byte(valid), 0o644); err != nil {
			t.Fatal(err)
		}
		queries, err := LoadConfig(dir)
		if err != nil {
			t.Fatalf("LoadConfig should skip invalid file: %v", err)
		}
		if len(queries) != 1 || queries["q_valid"] == nil || queries["q_valid"].Priority != 101 {
			t.Fatalf("unexpected queries: %#v", queries)
		}
	})

	t.Run("allows documentation YAML", func(t *testing.T) {
		dir := t.TempDir()
		valid := "q_valid:\n  query: SELECT 1 AS metric\n  metrics:\n    - metric: {usage: gauge}\n"
		if err := os.WriteFile(filepath.Join(dir, "0000-doc.yml"), []byte("# documentation only\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "0100-valid.yml"), []byte(valid), 0o644); err != nil {
			t.Fatal(err)
		}
		queries, err := LoadConfig(dir)
		if err != nil || queries["q_valid"] == nil {
			t.Fatalf("LoadConfig failed with doc YAML: queries=%#v err=%v", queries, err)
		}
	})

	t.Run("empty dir vs empty YAML", func(t *testing.T) {
		queries, err := LoadConfig(t.TempDir())
		if err != nil || len(queries) != 0 {
			t.Fatalf("empty dir: queries=%d err=%v", len(queries), err)
		}
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "0000-empty.yml"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "0001-comment.yaml"), []byte("# comment\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if queries, err := LoadConfig(dir); err == nil {
			t.Fatalf("LoadConfig returned %d queries from empty YAML files, want error", len(queries))
		}
	})
}

func TestResolveConfigPathPrecedence(t *testing.T) {
	env := map[string]string{"PG_EXPORTER_CONFIG": "/tmp/from-env.yml"}
	getenv := func(k string) string { return env[k] }
	noFile := func(string) (os.FileInfo, error) { return nil, os.ErrNotExist }

	if got := resolveConfigPath("/tmp/from-cli.yml", getenv, noFile); got != "/tmp/from-cli.yml" {
		t.Fatalf("CLI precedence = %s", got)
	}
	if got := resolveConfigPath("", getenv, noFile); got != "/tmp/from-env.yml" {
		t.Fatalf("env fallback = %s", got)
	}
	delete(env, "PG_EXPORTER_CONFIG")
	hasEtc := func(path string) (os.FileInfo, error) {
		if path == "/etc/pg_exporter.yml" {
			return nil, nil
		}
		return nil, os.ErrNotExist
	}
	if got := resolveConfigPath("", getenv, hasEtc); got != "/etc/pg_exporter.yml" {
		t.Fatalf("default fallback = %s, want /etc/pg_exporter.yml", got)
	}
	if got := resolveConfigPath("", getenv, noFile); got != "" {
		t.Fatalf("missing default = %q, want empty", got)
	}
}

func TestConfigDurations(t *testing.T) {
	for _, value := range []string{".nan", ".inf", "-.inf", "1e20", "9223372036.854776"} {
		for _, field := range []string{"ttl", "timeout", "predicate"} {
			t.Run(field+"/"+value, func(t *testing.T) {
				setting := fmt.Sprintf("  %s: %s\n", field, value)
				if field == "predicate" {
					setting = fmt.Sprintf("  predicate_queries:\n    - predicate_query: SELECT true\n      ttl: %s\n", value)
				}
				config := "q:\n  query: SELECT 1 AS value\n" + setting + "  metrics:\n    - value: {usage: GAUGE}\n"
				if _, err := ParseQuery(config); err == nil {
					t.Fatal("invalid duration accepted")
				} else if !strings.Contains(err.Error(), "ttl") && !strings.Contains(err.Error(), "timeout") {
					t.Fatalf("rejected for unrelated reason: %v", err)
				}
			})
		}
	}

	for _, timeout := range []float64{0, -1, -1e20, 0.25} {
		config := fmt.Sprintf("q:\n  query: SELECT 1 AS value\n  ttl: 0\n  timeout: %g\n  predicate_queries:\n    - predicate_query: SELECT true\n      ttl: 60\n  metrics:\n    - value: {usage: GAUGE}\n", timeout)
		q, err := ParseQuery(config)
		if err != nil {
			t.Fatal(err)
		}
		want := timeout
		if timeout == 0 {
			want = 0.1
		}
		if timeout < 0 {
			want = 0
		}
		if q.Timeout != want || q.TTL != 0 {
			t.Fatalf("defaults changed: %#v", q)
		}
	}
}

func TestConfigYAMLCompatibility(t *testing.T) {
	const config = `
base: &base
  query: "SELECT \n  'on' AS state, 1 AS value\n"
  fatal: yes
  tags: [primary, on]
  future_option: ignored
  metrics:
    - state: {usage: LABEL, description: on}
    - value: {usage: GAUGE, default: 0, scale: 1}
derived:
  <<: *base
  query: SELECT 'off' AS state, 2 AS value
`
	queries, err := ParseConfig([]byte(config))
	if err != nil {
		t.Fatal(err)
	}
	if len(queries) != 2 {
		t.Fatalf("got %d queries, want 2", len(queries))
	}
	for branch, sql := range map[string]string{
		"base":    "SELECT \n  'on' AS state, 1 AS value\n",
		"derived": "SELECT 'off' AS state, 2 AS value",
	} {
		q := queries[branch]
		if q == nil || q.SQL != sql || !q.Fatal || !reflect.DeepEqual(q.Tags, []string{"primary", "on"}) {
			t.Fatalf("YAML merge or scalar conversion changed for %s: %#v", branch, q)
		}
		if q.Columns["state"].Desc != "on" || q.Columns["value"].Default != "0" || q.Columns["value"].Scale != "1" {
			t.Fatalf("YAML string conversion changed: %#v", q.Metrics)
		}
		roundTrip, err := ParseConfig([]byte(q.MarshalYAML()))
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(roundTrip[branch], q) {
			t.Fatalf("query changed after YAML round trip: got %#v, want %#v", roundTrip[branch], q)
		}
	}

	dupKeys := "sample:\n  query: SELECT 1 AS value\n  query: SELECT 2 AS value\n  metrics:\n    - value: {usage: GAUGE}\n"
	if _, err := ParseConfig([]byte(dupKeys)); err == nil {
		t.Fatal("duplicate YAML mapping keys must be rejected")
	}

	multiDoc := "first:\n  query: SELECT 1 AS value\n  metrics:\n    - value: {usage: GAUGE}\n---\nsecond:\n  query: SELECT 2 AS value\n  metrics:\n    - value: {usage: GAUGE}\n"
	firstOnly, err := ParseConfig([]byte(multiDoc))
	if err != nil || len(firstOnly) != 1 || firstOnly["first"] == nil {
		t.Fatalf("expected only first YAML document, got %#v, err=%v", firstOnly, err)
	}
}

func TestValidateConstLabelConflicts(t *testing.T) {
	cfg := `
q1:
  query: SELECT 1 AS value, 'x' AS datname
  metrics:
    - datname: {usage: LABEL, rename: db, description: database}
    - value: {usage: GAUGE, description: value}
`
	queries, err := ParseConfig([]byte(cfg))
	if err != nil {
		t.Fatalf("ParseConfig failed: %v", err)
	}
	if err := validateConstLabelConflicts(parseConstLabels("db=foo"), queries, false); err == nil {
		t.Fatal("expected const label conflict error")
	}

	datnameLabels := parseConstLabels("datname=foo")
	if err := validateConstLabelConflicts(datnameLabels, nil, false); err == nil {
		t.Fatal("expected reserved label conflict with intro metrics enabled")
	}
	if err := validateConstLabelConflicts(datnameLabels, nil, true); err != nil {
		t.Fatalf("expected no error with intro metrics disabled, got %v", err)
	}

	if _, err := NewExporter(
		"postgresql://u:p@localhost:5432/postgres?sslmode=disable",
		WithConfigReader(strings.NewReader(cfg)),
		WithConstLabels("db=foo"),
	); err == nil {
		t.Fatal("expected NewExporter to fail on const label conflict")
	}
}

func TestParseConfigHistogramValidation(t *testing.T) {
	t.Run("valid histogram-only query", func(t *testing.T) {
		config := `
activity_hist:
  name: pg_activity_hist
  query: SELECT 'app' AS datname, 0.5 AS duration
  metrics:
    - datname: {usage: label, rename: database}
    - duration:
        usage: histogram
        rename: query_duration_seconds
        bucket: [0.1, 1, 10]
        scale: "2"
        default: "0.25"
        description: Current query duration snapshot
`
		queries, err := ParseConfig([]byte(config))
		if err != nil {
			t.Fatalf("ParseConfig error: %v", err)
		}
		q := queries["activity_hist"]
		c := q.Columns["duration"]
		if c.Usage != HISTOGRAM || !ColumnUsage[HISTOGRAM] || !q.HasHistogram() {
			t.Fatalf("unexpected histogram metadata: %#v", c)
		}
		if len(q.MetricNames) != 1 || q.MetricNames[0] != "duration" || !reflect.DeepEqual(c.Bucket, []float64{0.1, 1, 10}) {
			t.Fatalf("unexpected metric names/buckets: %v %v", q.MetricNames, c.Bucket)
		}
		if !c.hasScale || c.scaleFactor != 2 || !c.hasDefault || c.defaultValue != 0.25 {
			t.Fatalf("parsed scale/default = (%v,%v) (%v,%v)", c.hasScale, c.scaleFactor, c.hasDefault, c.defaultValue)
		}
		if !strings.Contains(q.Explain(), "Bucket [0.1 1 10]") {
			t.Fatalf("Explain missing buckets:\n%s", q.Explain())
		}
		if marshaled := q.MarshalYAML(); !strings.Contains(marshaled, "bucket:") || !strings.Contains(marshaled, "- 0.1") {
			t.Fatalf("MarshalYAML lost buckets:\n%s", marshaled)
		}
	})

	t.Run("invalid buckets", func(t *testing.T) {
		tests := []struct{ name, bucket, want string }{
			{"missing", "", "at least one bucket"},
			{"empty", "bucket: []", "at least one bucket"},
			{"unsorted", "bucket: [1, 0.1]", "strictly increasing"},
			{"duplicate", "bucket: [0.1, 0.1]", "strictly increasing"},
			{"nan", "bucket: [.nan]", "must be finite"},
			{"pos inf", "bucket: [.inf]", "must be finite"},
			{"neg inf", "bucket: [-.inf]", "must be finite"},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				extra := ""
				if tt.bucket != "" {
					extra = "        " + tt.bucket + "\n"
				}
				config := "bad_hist:\n  query: SELECT 1 AS value\n  metrics:\n    - value:\n        usage: HISTOGRAM\n" + extra
				if _, err := ParseConfig([]byte(config)); err == nil || !strings.Contains(err.Error(), tt.want) {
					t.Fatalf("error = %v, want %q", err, tt.want)
				}
			})
		}
	})

	t.Run("reserved le label", func(t *testing.T) {
		for _, tc := range []struct{ name, label, rename string }{
			{"direct", "le", ""},
			{"renamed", "upper_bound", "        rename: le\n"},
		} {
			config := fmt.Sprintf("bad_hist:\n  query: SELECT 'x' AS %s, 1 AS value\n  metrics:\n    - %s:\n        usage: LABEL\n%s    - value:\n        usage: HISTOGRAM\n        bucket: [1]\n",
				tc.label, tc.label, tc.rename)
			if _, err := ParseConfig([]byte(config)); err == nil || !strings.Contains(err.Error(), `label "le"`) {
				t.Fatalf("%s: error = %v", tc.name, err)
			}
		}
		scalar := "scalar:\n  query: SELECT 'x' AS le, 1 AS value\n  metrics:\n    - le: {usage: LABEL}\n    - value: {usage: GAUGE}\n"
		if _, err := ParseConfig([]byte(scalar)); err != nil {
			t.Fatalf("scalar-only query should allow label le: %v", err)
		}
	})

	t.Run("derived family collisions", func(t *testing.T) {
		tests := []struct{ name, usage, rename string }{
			{"bucket scalar", GAUGE, "latency_bucket"},
			{"count scalar", COUNTER, "latency_count"},
			{"sum scalar", GAUGE, "latency_sum"},
			{"duplicate scalar base", GAUGE, "latency"},
			{"derived histogram base", HISTOGRAM, "latency_bucket"},
			{"duplicate logical base", HISTOGRAM, "latency"},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				bucket := ""
				if tt.usage == HISTOGRAM {
					bucket = "\n        bucket: [1, 2]"
				}
				config := fmt.Sprintf("collision:\n  name: pg_collision\n  query: SELECT 1 AS duration, 2 AS other\n  metrics:\n    - duration:\n        usage: HISTOGRAM\n        rename: latency\n        bucket: [0.1, 1]\n    - other:\n        usage: %s\n        rename: %s%s\n",
					tt.usage, tt.rename, bucket)
				if _, err := ParseConfig([]byte(config)); err == nil || !strings.Contains(err.Error(), "conflicts") {
					t.Fatalf("error = %v, want conflicts", err)
				}
			})
		}
	})

	t.Run("const label le conflicts only with histogram", func(t *testing.T) {
		hist, err := ParseConfig([]byte("hist:\n  query: SELECT 1 AS value\n  metrics:\n    - value: {usage: HISTOGRAM, bucket: [1]}\n"))
		if err != nil {
			t.Fatal(err)
		}
		labels := prometheus.Labels{"le": "site"}
		if err := validateConstLabelConflicts(labels, hist, true); err == nil || !strings.Contains(err.Error(), "generated Histogram bucket label") {
			t.Fatalf("expected le conflict, got %v", err)
		}
		scalar, err := ParseConfig([]byte("scalar:\n  query: SELECT 1 AS value\n  metrics:\n    - value: {usage: GAUGE}\n"))
		if err != nil {
			t.Fatal(err)
		}
		if err := validateConstLabelConflicts(labels, scalar, true); err != nil {
			t.Fatalf("unexpected conflict for scalar query: %v", err)
		}
	})
}

func TestParseCSV(t *testing.T) {
	if got := parseCSV(""); got != nil {
		t.Fatalf("parseCSV empty = %v, want nil", got)
	}
	if got := parseCSV(" a, b,, c , "); !reflect.DeepEqual(got, []string{"a", "b", "c"}) {
		t.Fatalf("parseCSV result = %#v, want [a b c]", got)
	}
	set := parseCSVSet("a, b")
	if !set["a"] || !set["b"] || len(set) != 2 {
		t.Fatalf("parseCSVSet = %#v", set)
	}
}

func TestParseConstLabels(t *testing.T) {
	if got := parseConstLabels(""); got != nil {
		t.Fatalf("parseConstLabels empty = %v, want nil", got)
	}
	labels := parseConstLabels("env=prod,region=us-east-1")
	if labels["env"] != "prod" || labels["region"] != "us-east-1" {
		t.Fatalf("parseConstLabels valid result = %v", labels)
	}
	if got := parseConstLabels("token=a=b=c")["token"]; got != "a=b=c" {
		t.Fatalf("parseConstLabels should preserve '=' in value, got %q", got)
	}
	labels = parseConstLabels("bad,noeq=,=noval,__reserved=1,ok=1")
	if len(labels) != 1 || labels["ok"] != "1" {
		t.Fatalf("parseConstLabels malformed handling = %v", labels)
	}
}
