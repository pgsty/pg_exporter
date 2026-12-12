package exporter

import (
	"bufio"
	"bytes"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"go.yaml.in/yaml/v4"
)

// repoRootDir skips repository-asset tests in Go-only source distributions.
// The package working directory is reliable under -trimpath. A Git checkout
// or any release/config asset makes the rest of the layout mandatory.
func repoRootDir(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs("..")
	if err != nil {
		t.Fatalf("resolve repository root: %v", err)
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		switch entry.Name() {
		case ".git", ".goreleaser.yml", "Makefile", "Dockerfile", "package", "config", "legacy", "pg_exporter.yml":
			return root
		}
	}
	t.Skip("Go source tree without repository assets")
	return ""
}

func loadConfigDirForTest(t *testing.T, rel string) map[string]*Query {
	t.Helper()
	configDir := filepath.Join(repoRootDir(t), filepath.FromSlash(rel))
	queries, err := LoadConfig(configDir)
	if err != nil {
		t.Fatalf("LoadConfig(%s) failed: %v", configDir, err)
	}
	return queries
}

func branchesMutuallyExclusive(appl []*Query) bool {
	return len(appl) == 2 &&
		((slices.ContainsFunc(appl[0].Tags, isPrimaryRoleTag) && slices.ContainsFunc(appl[1].Tags, isReplicaRoleTag)) ||
			(slices.ContainsFunc(appl[0].Tags, isReplicaRoleTag) && slices.ContainsFunc(appl[1].Tags, isPrimaryRoleTag)))
}

func assertConfigVersionCoverage(t *testing.T, relDir string, versions []int, wantPgbouncer, allowRoleSplit bool) {
	t.Helper()
	queries := loadConfigDirForTest(t, relDir)

	byName := make(map[string][]*Query)
	for _, q := range queries {
		if q.HasTag("pgbouncer") != wantPgbouncer {
			continue
		}
		byName[q.Name] = append(byName[q.Name], q)
	}

	for name, qs := range byName {
		minMin := 0
		for i, q := range qs {
			if i == 0 || q.MinVersion < minMin {
				minMin = q.MinVersion
			}
		}
		for _, v := range versions {
			if minMin != 0 && v < minMin {
				continue
			}
			var appl []*Query
			for _, q := range qs {
				if (q.MinVersion != 0 && v < q.MinVersion) || (q.MaxVersion != 0 && v >= q.MaxVersion) {
					continue
				}
				appl = append(appl, q)
			}
			if len(appl) == 0 {
				t.Errorf("collector %q in %s has no branch for version=%d", name, relDir, v)
				continue
			}
			if len(appl) > 1 && (!allowRoleSplit || !branchesMutuallyExclusive(appl)) {
				branches := make([]string, len(appl))
				for i, q := range appl {
					branches[i] = q.Branch
				}
				t.Errorf("collector %q in %s has %d overlapping branches for version=%d: %v", name, relDir, len(appl), v, branches)
			}
		}
	}
}

func TestConfigVersionCoverage(t *testing.T) {
	t.Run("PG10..PG19", func(t *testing.T) {
		var versions []int
		for v := 100000; v <= 190000; v += 10000 {
			versions = append(versions, v)
		}
		assertConfigVersionCoverage(t, "config", versions, false, true)
	})
	t.Run("PgBouncer 1.8..1.26", func(t *testing.T) {
		var versions []int
		for v := 10800; v <= 12600; v += 100 {
			versions = append(versions, v)
		}
		assertConfigVersionCoverage(t, "config", versions, true, false)
	})
	t.Run("Legacy PG9.1..PG9.6", func(t *testing.T) {
		assertConfigVersionCoverage(t, "legacy/config", []int{90100, 90200, 90300, 90400, 90500, 90600}, false, true)
	})
}

func TestBundledObservations(t *testing.T) {
	placeholder := regexp.MustCompile(`'N/A'\s+AS primary_conninfo\b`)
	unknownLag := regexp.MustCompile(`NULL::FLOAT\s+AS lag\b`)
	for _, dir := range []string{"config", "legacy/config"} {
		queries := loadConfigDirForTest(t, dir)
		for branch, q := range queries {
			switch q.Name {
			case "pg":
				lag := q.Columns["lag"]
				if lag == nil || lag.Usage != GAUGE || lag.hasDefault || !q.Fatal {
					t.Errorf("%s/%s must keep pg_lag nullable and the base query fatal", dir, branch)
				}
				if !q.HasTag("replica") {
					continue
				}
				if q.MinVersion < 90600 {
					if !unknownLag.MatchString(q.SQL) || strings.Contains(q.SQL, "wal_receiver") {
						t.Errorf("%s/%s must return NULL lag without receiver statistics", dir, branch)
					}
				} else if !strings.Contains(q.SQL, "pg_stat_get_wal_receiver()") {
					t.Errorf("%s/%s must check receiver status", dir, branch)
				}
			case "pg_meta":
				if !slices.Contains(q.LabelNames, "primary_conninfo") || !placeholder.MatchString(q.SQL) ||
					strings.Count(q.SQL, "primary_conninfo") != 1 {
					t.Errorf("%s/%s must keep the placeholder without reading primary_conninfo", dir, branch)
				}
			case "pg_wait":
				pid := "pid"
				if q.MinVersion == 90100 {
					pid = "procpid"
				}
				if !strings.Contains(q.SQL, "WHERE "+pid+" <> pg_backend_pid()") {
					t.Errorf("%s/%s must exclude its own backend", dir, branch)
				}
			}
		}
		if dir == "config" {
			q := queries["pg_seq"]
			for name, usage := range map[string]string{"last_value": GAUGE, "blks_read": COUNTER, "blks_hit": COUNTER} {
				if q == nil || q.Columns[name] == nil || q.Columns[name].Usage != usage {
					t.Errorf("pg_seq_%s must be a %s", name, usage)
				}
			}
		}
	}
}

func TestReplicaLagSQL(t *testing.T) {
	dsn := os.Getenv("PG_EXPORTER_TEST_DSN")
	if dsn == "" {
		t.Skip("set PG_EXPORTER_TEST_DSN for PostgreSQL integration checks")
	}
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	var version int
	if err := db.QueryRow("SHOW server_version_num").Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version < 90400 {
		t.Skip("the receiver fixtures require the pg_lsn type")
	}

	// Run the bundled SELECTs on a regular primary. Substitute only standby
	// inputs so transient receiver states and a fixed replay age are repeatable.
	for _, tc := range []struct{ dir, branch, receive, replay, paused string }{
		{"config", "pg_replica_only", "pg_last_wal_receive_lsn()", "pg_last_wal_replay_lsn()", "pg_is_wal_replay_paused()"},
		{"legacy/config", "pg_replica_96", "pg_last_xlog_receive_location()", "pg_last_xlog_replay_location()", "pg_is_xlog_replay_paused()"},
	} {
		q := loadConfigDirForTest(t, tc.dir)[tc.branch]
		if q == nil {
			t.Fatalf("missing %s/%s", tc.dir, tc.branch)
		}
		query := strings.NewReplacer(
			"pg_catalog.has_column_privilege('pg_catalog.pg_stat_wal_receiver', 'status', 'SELECT')", "$1::boolean",
			"(pg_catalog.pg_stat_get_wal_receiver()).status", "$2::text",
			tc.receive, "$3::pg_lsn", tc.replay, "'0/1'::pg_lsn", tc.paused, "false",
			"pg_last_xact_replay_timestamp()", "now() - $4::interval",
		).Replace(strings.TrimSuffix(strings.TrimSpace(q.SQL), ";"))
		for _, test := range []struct {
			visible bool
			status  any
			receive string
			age     any
			want    float64
		}{
			{true, "streaming", "0/1", "42 seconds", 0},
			{true, "streaming", "0/2", "42 seconds", 42},
			{true, "streaming", "0/2", nil, math.NaN()},
			{true, nil, "0/1", "42 seconds", math.NaN()},
			{true, "waiting", "0/2", "42 seconds", math.NaN()},
			{true, "connecting", "0/1", "42 seconds", math.NaN()},
			{false, "streaming", "0/1", "42 seconds", math.NaN()},
		} {
			var raw any
			err := db.QueryRow("SELECT lag FROM ("+query+") AS sample", test.visible, test.status, test.receive, test.age).Scan(&raw)
			if err != nil {
				t.Fatalf("%s: %v", tc.branch, err)
			}
			got := castFloat64(raw, q.Columns["lag"])
			if got != test.want && !(math.IsNaN(got) && math.IsNaN(test.want)) {
				t.Errorf("%s %+v: got %v", tc.branch, test, got)
			}
		}
	}
}

func TestPgBouncerStatsLoginColumns(t *testing.T) {
	queries, err := LoadConfig(filepath.Join(repoRootDir(t), "config", "0930-pgbouncer_stat.yml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		version int
		branch  string
		columns int
	}{
		{12599, "pgbouncer_stat_124", 23},
		{12600, "pgbouncer_stat_126", 25},
	} {
		s := NewServer("postgres://localhost/pgbouncer", WithQueries(queries))
		s.Version = tc.version
		s.Plan()
		if len(s.Collectors) != 1 {
			t.Fatalf("version %d selected %d SHOW STATS collectors, want 1", tc.version, len(s.Collectors))
		}
		q := s.Collectors[0]
		if q.Branch != tc.branch || len(q.Columns) != tc.columns {
			t.Errorf("version %d selected %s (%d columns), want %s (%d columns)", tc.version, q.Branch, len(q.Columns), tc.branch, tc.columns)
		}
		for name, usage := range map[string]string{"total_client_login_count": COUNTER, "avg_client_login_count": GAUGE} {
			col := q.Columns[name]
			if tc.version < 12600 {
				if col != nil {
					t.Errorf("%s unexpectedly includes %s", q.Branch, name)
				}
			} else if col == nil || col.Usage != usage || q.MetricFullName(col) != "pgbouncer_stat_"+name {
				t.Errorf("%s must expose pgbouncer_stat_%s as %s", q.Branch, name, usage)
			}
		}
	}
}

func listSortedYAMLFiles(t *testing.T, dir string, ymlOnly bool) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir(%s) failed: %v", dir, err)
	}
	var names []string
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		ext := filepath.Ext(entry.Name())
		if ext == ".yml" || (!ymlOnly && ext == ".yaml") {
			names = append(names, entry.Name())
		}
	}
	slices.Sort(names)
	return names
}

func TestRepositoryAssetGates(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	const versions = "TestArchVersionSingleSourceOfTruth"
	const bundles = "TestMergedConfigsMatchSplitDirectories"
	const legacy = bundles + "/legacy"
	for _, tc := range []struct {
		name, marker, test string
		wantSkip           bool
	}{
		{"source only versions", "", versions, true},
		{"source only configs", "", bundles, true},
		{"worktree missing all version files", ".git", versions, false},
		{"archive missing both config paths", ".goreleaser.yml", legacy, false},
		{"merged without split", "legacy/pg_exporter.yml", legacy, false},
		{"split without merged", "legacy/config/example.yml", legacy, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			dir := filepath.Join(root, "exporter")
			if err := os.Mkdir(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			if tc.marker != "" {
				path := filepath.Join(root, filepath.FromSlash(tc.marker))
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, nil, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			cmd := exec.CommandContext(t.Context(), exe, "-test.run", "^"+tc.test+"$", "-test.v")
			cmd.Dir = dir
			out, err := cmd.CombinedOutput()
			if tc.wantSkip {
				if err != nil || !strings.Contains(string(out), "--- SKIP: "+tc.test) {
					t.Fatalf("expected source-only skip, got %v\n%s", err, out)
				}
			} else if err == nil || !strings.Contains(string(out), "--- FAIL: "+tc.test) {
				t.Fatalf("expected missing repository assets to fail, got %v\n%s", err, out)
			}
		})
	}
}

func TestMergedConfigsMatchSplitDirectories(t *testing.T) {
	root := repoRootDir(t)
	cases := []struct{ name, dir, merged string }{
		{"current", filepath.Join(root, "config"), "pg_exporter.yml"},
		{"legacy", filepath.Join(root, "legacy", "config"), "legacy/pg_exporter.yml"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			splitQueries := make(map[string]*Query)
			for _, name := range listSortedYAMLFiles(t, tc.dir, false) {
				content, err := os.ReadFile(filepath.Join(tc.dir, name))
				if err != nil {
					t.Fatal(err)
				}
				parsed, err := ParseConfig(content)
				if err != nil {
					t.Fatalf("ParseConfig(%s) failed: %v", name, err)
				}
				for branch, q := range parsed {
					splitQueries[branch] = q
				}
			}

			var wantBytes []byte
			for _, name := range listSortedYAMLFiles(t, tc.dir, true) {
				content, err := os.ReadFile(filepath.Join(tc.dir, name))
				if err != nil {
					t.Fatal(err)
				}
				wantBytes = append(wantBytes, content...)
			}

			mergedPath := filepath.Join(root, filepath.FromSlash(tc.merged))
			mergedContent, err := os.ReadFile(mergedPath)
			if err != nil {
				t.Fatalf("read %s (split dir %s exists): %v", tc.merged, tc.dir, err)
			}
			if !bytes.Equal(mergedContent, wantBytes) {
				t.Fatalf("%s is not byte-for-byte generated from %s; run make conf", tc.merged, tc.dir)
			}
			mergedQueries, err := ParseConfig(mergedContent)
			if err != nil {
				t.Fatalf("ParseConfig(%s) failed: %v", tc.merged, err)
			}
			if !reflect.DeepEqual(splitQueries, mergedQueries) {
				t.Fatalf("parsed queries differ between %s and %s", tc.dir, tc.merged)
			}
		})
	}
}

var inlineMetricDescriptionRE = regexp.MustCompile(`^\s*-\s*[^:]+:\s*\{.*\bdescription:\s*(.+)\}\s*$`)

func TestConfigStyleConventions(t *testing.T) {
	root := repoRootDir(t)
	for _, rel := range []string{"config", filepath.Join("legacy", "config")} {
		dir := filepath.Join(root, rel)
		t.Run("double_quotes/"+rel, func(t *testing.T) {
			for _, name := range listSortedYAMLFiles(t, dir, true) {
				path := filepath.Join(dir, name)
				f, err := os.Open(path)
				if err != nil {
					t.Fatal(err)
				}
				scanner := bufio.NewScanner(f)
				for lineNo := 1; scanner.Scan(); lineNo++ {
					m := inlineMetricDescriptionRE.FindStringSubmatch(scanner.Text())
					if m == nil {
						continue
					}
					desc := strings.TrimSpace(m[1])
					if len(desc) < 2 || desc[0] != '"' || desc[len(desc)-1] != '"' {
						t.Errorf("%s:%d inline metric description must use double quotes: %s", path, lineNo, desc)
					}
				}
				if err := scanner.Err(); err != nil {
					_ = f.Close()
					t.Fatal(err)
				}
				if err := f.Close(); err != nil {
					t.Fatal(err)
				}
			}
		})
	}

	t.Run("legacy_two_blank_lines", func(t *testing.T) {
		dir := filepath.Join(root, "legacy", "config")
		for _, name := range listSortedYAMLFiles(t, dir, true) {
			path := filepath.Join(dir, name)
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if n := len(data) - len(bytes.TrimRight(data, "\n")); n != 3 {
				t.Errorf("%s must end with exactly two blank lines (3 trailing newlines), got %d", path, n)
			}
		}
	})
}

func progressQueries(t *testing.T) map[string]*Query {
	t.Helper()
	all := loadConfigDirForTest(t, "config")
	queries := make(map[string]*Query)
	for key, q := range all {
		switch q.Name {
		case "pg_vacuuming", "pg_indexing", "pg_clustering":
			queries[key] = q
		}
	}
	return queries
}

func TestProgressCollectorsStayClusterScoped(t *testing.T) {
	queries := progressQueries(t)
	for version := 120000; version <= 190000; version += 10000 {
		for _, forked := range []bool{false, true} {
			for _, recovery := range []bool{false, true} {
				s := NewServer("postgres://monitor@localhost/app", WithQueries(queries))
				s.Version, s.Forked, s.Recovery = version, forked, recovery
				s.Plan()
				want := 3
				if recovery || forked {
					want = 0
				}
				if len(s.Collectors) != want {
					t.Fatalf("PG %d forked=%v recovery=%v: %d collectors, want %d", version, forked, recovery, len(s.Collectors), want)
				}
			}
		}
	}
}

func TestProgressDatabaseScopeSQL(t *testing.T) {
	dsn := os.Getenv("PG_EXPORTER_TEST_DSN")
	if dsn == "" {
		t.Skip("set PG_EXPORTER_TEST_DSN for PostgreSQL integration checks")
	}
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	s := NewServer(dsn, WithQueries(progressQueries(t)), WithServerConnectTimeout(2000))
	s.db = db
	if err := s.Check(); err != nil {
		t.Fatal(err)
	}
	if s.Version < 120000 {
		t.Skip("progress collectors require PostgreSQL 12+")
	}
	fixture := `CREATE TEMP TABLE progress_local(i int);
CREATE TEMP VIEW progress_fixture AS
SELECT oid AS datid, datname, 123 AS pid, 'progress_local'::regclass::oid AS relid
FROM pg_database WHERE datname = current_database()
UNION ALL SELECT 0::oid, 'foreign_database', 456, 'progress_local'::regclass::oid
UNION ALL SELECT 0::oid, 'foreign_catalog', 789, 'pg_catalog.pg_attribute'::regclass::oid;
CREATE TEMP VIEW pg_stat_progress_vacuum AS
SELECT *, 'scanning heap'::text AS phase, 2 AS heap_blks_total, 1 AS heap_blks_scanned,
0 AS heap_blks_vacuumed, 1 AS indexes_total, 0 AS indexes_processed,
0 AS dead_tuple_bytes, 0 AS delay_time FROM progress_fixture;
CREATE TEMP VIEW pg_stat_progress_create_index AS
SELECT *, 2 AS blocks_total, 1 AS blocks_done, 2 AS tuples_total, 1 AS tuples_done,
2 AS partitions_total, 1 AS partitions_done, 2 AS lockers_total, 1 AS lockers_done FROM progress_fixture;
CREATE TEMP VIEW pg_stat_progress_cluster AS
SELECT *, 1 AS heap_tuples_scanned, 2 AS heap_blks_total, 1 AS heap_blks_scanned FROM progress_fixture;`
	if _, err := db.Exec(fixture); err != nil {
		t.Fatal(err)
	}
	var relationOID string
	if err := db.QueryRow("SELECT 'progress_local'::regclass::oid::text").Scan(&relationOID); err != nil {
		t.Fatal(err)
	}
	reg := prometheus.NewRegistry()
	reg.MustRegister(s)
	families, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	if len(families) == 0 {
		t.Fatal("no progress metrics")
	}
	seen := map[string]bool{}
	for _, family := range families {
		if len(family.Metric) != 3 {
			t.Fatalf("%s: want 3 samples, got %d", family.GetName(), len(family.Metric))
		}
		for _, prefix := range []string{"pg_vacuuming_", "pg_indexing_", "pg_clustering_"} {
			if strings.HasPrefix(family.GetName(), prefix) {
				seen[prefix] = true
			}
		}
		identities := map[string]string{}
		for _, metric := range family.Metric {
			var datname, relname string
			for _, label := range metric.Label {
				switch label.GetName() {
				case "datname":
					datname = label.GetValue()
				case "relname":
					relname = label.GetValue()
				}
			}
			identities[datname] = relname
		}
		if len(identities) != 3 || identities[s.Database] != "progress_local" || identities["foreign_database"] != relationOID ||
			identities["foreign_catalog"] != "pg_attribute" {
			t.Fatalf("wrong local/foreign identity for %s: %v, foreign OID=%s", family.GetName(), identities, relationOID)
		}
	}
	if len(seen) != 3 {
		t.Fatalf("missing progress collectors: %v", seen)
	}
}

func TestConfigBundlesStrictYAMLFields(t *testing.T) {
	root := repoRootDir(t)
	for _, rel := range []string{"config", filepath.Join("legacy", "config")} {
		dir := filepath.Join(root, rel)
		t.Run(rel, func(t *testing.T) {
			for _, name := range listSortedYAMLFiles(t, dir, true) {
				path := filepath.Join(dir, name)
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				dec := yaml.NewDecoder(bytes.NewReader(data))
				dec.KnownFields(true)
				var queries map[string]*Query
				if err := dec.Decode(&queries); err != nil && !errors.Is(err, io.EOF) {
					t.Errorf("%s contains unknown or invalid YAML fields: %v", path, err)
				}
			}
		})
	}
}

func TestConfigNoCrossCollectorMetricCollisions(t *testing.T) {
	allTags := func(queries map[string]*Query) (exts, schemas map[string]bool, tags []string) {
		exts, schemas = map[string]bool{}, map[string]bool{}
		tagSet := map[string]bool{}
		for _, q := range queries {
			for _, tag := range q.Tags {
				switch {
				case strings.HasPrefix(tag, "extension:"):
					exts[strings.TrimPrefix(tag, "extension:")] = true
				case strings.HasPrefix(tag, "schema:"):
					schemas[strings.TrimPrefix(tag, "schema:")] = true
				case tag == "cluster" || tag == "pgbouncer" || isPrimaryRoleTag(tag) || isReplicaRoleTag(tag) ||
					strings.HasPrefix(tag, "dbname:") || strings.HasPrefix(tag, "username:") || strings.HasPrefix(tag, "not:"):
				default:
					tagSet[tag] = true
				}
			}
		}
		for tag := range tagSet {
			tags = append(tags, tag)
		}
		return exts, schemas, tags
	}

	checkMatrix := func(t *testing.T, relDir string, versions []int, pgbouncer bool) {
		t.Helper()
		queries := loadConfigDirForTest(t, relDir)
		exts, schemas, tags := allTags(queries)
		roles := []bool{false, true}
		scopes := []bool{false, true}
		if pgbouncer {
			roles = []bool{false}
			scopes = []bool{false}
		}

		for _, ver := range versions {
			for _, recovery := range roles {
				for _, forked := range scopes {
					dsn := "postgres://monitor@localhost/postgres"
					if pgbouncer {
						dsn = "postgres://monitor@localhost/pgbouncer"
					}
					s := NewServer(dsn, WithQueries(queries), WithServerTags(tags), withForked(forked))
					s.Version = ver
					s.Recovery = recovery
					s.Extensions = exts
					s.Namespaces = schemas
					s.Plan()

					seen := make(map[string]string)
					for _, c := range s.Collectors {
						for _, metricCol := range c.MetricNames {
							col := c.Columns[metricCol]
							base := c.MetricFullName(col)
							families := []string{base}
							if col.IsHistogram() {
								families = histogramFamilyNames(base)
							}
							for _, fam := range families {
								if prev, exists := seen[fam]; exists {
									t.Errorf("%s ver=%d recovery=%v forked=%v: metric family %q collides between %s and %s",
										relDir, ver, recovery, forked, fam, prev, c.Branch)
								}
								seen[fam] = c.Branch
							}
						}
					}
				}
			}
		}
	}

	var pgVersions []int
	for v := 100000; v <= 190000; v += 10000 {
		pgVersions = append(pgVersions, v)
	}
	var pgbVersions []int
	for v := 10800; v <= 12600; v += 100 {
		pgbVersions = append(pgbVersions, v)
	}
	t.Run("PG10..PG19", func(t *testing.T) { checkMatrix(t, "config", pgVersions, false) })
	t.Run("PgBouncer1.8..1.26", func(t *testing.T) { checkMatrix(t, "config", pgbVersions, true) })
	t.Run("LegacyPG9.1..9.6", func(t *testing.T) {
		checkMatrix(t, "legacy/config", []int{90100, 90200, 90300, 90400, 90500, 90600}, false)
	})
}

// TestREADMEBundleCountsMatchConfig is a documentation-sync gate: it fails
// when README.md prose quoting bundle counts drifts from config/. Rewording
// those sentences requires updating the snippets below as well.
func TestREADMEBundleCountsMatchConfig(t *testing.T) {
	root := repoRootDir(t)
	configDir := filepath.Join(root, "config")
	files := listSortedYAMLFiles(t, configDir, true)
	queries := loadConfigDirForTest(t, "config")

	namespaces := make(map[string]struct{})
	metrics := make(map[string]struct{})
	for _, q := range queries {
		namespaces[q.Name] = struct{}{}
		for _, colName := range q.MetricNames {
			metrics[q.MetricFullName(q.Columns[colName])] = struct{}{}
		}
	}

	data, err := os.ReadFile(filepath.Join(root, "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	readme := string(data)

	wantSnippets := []string{
		fmt.Sprintf("**%d distinct metrics** across **%d collector branches** and **%d namespaces**", len(metrics), len(queries), len(namespaces)),
		fmt.Sprintf("**%d YAML files**", len(files)),
		fmt.Sprintf("**%d query branches**", len(queries)),
		fmt.Sprintf("**%d collector namespaces**", len(namespaces)),
		fmt.Sprintf("**%d distinct metric definitions**", len(metrics)),
		fmt.Sprintf("ships %s collector definition files", strconv.Itoa(len(files))),
	}
	for _, want := range wantSnippets {
		if !strings.Contains(readme, want) {
			t.Errorf("README.md out of sync with config/: missing %q", want)
		}
	}
}
