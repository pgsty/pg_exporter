package exporter

import (
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/common/model"
	"go.yaml.in/yaml/v4"
)

// resolveConfigPath resolves the config path with precedence: CLI flag > env > default files.
func resolveConfigPath(cliPath string, getenv func(string) string, stat func(string) (os.FileInfo, error)) string {
	if cliPath != "" {
		logInfof("retrieve config path %s from command line", cliPath)
		return cliPath
	}
	if res := getenv("PG_EXPORTER_CONFIG"); res != "" {
		logInfof("retrieve config path %s from PG_EXPORTER_CONFIG", res)
		return res
	}
	for _, res := range []string{"pg_exporter.yml", "/etc/pg_exporter.yml", "/etc/pg_exporter"} {
		if _, err := stat(res); err == nil {
			logInfof("fallback on default config path: %s", res)
			return res
		}
	}
	return ""
}

// loadConfigReader reads, parses, and finalizes YAML query definitions from r.
// Error prefixes match the v1.6 WithConfigReader messages.
func loadConfigReader(r io.Reader) (map[string]*Query, error) {
	b, err := io.ReadAll(r)
	if err != nil {
		return nil, fmt.Errorf("fail reading config file: %w", err)
	}
	queries, err := ParseConfig(b)
	if err != nil {
		return nil, fmt.Errorf("fail parsing config file: %w", err)
	}
	if err := FinalizeQueries(queries, "<reader>"); err != nil {
		return nil, fmt.Errorf("fail finalizing config: %w", err)
	}
	return queries, nil
}

func parseAndFinalizeQueries(content []byte, source string) (map[string]*Query, error) {
	queries, err := ParseConfig(content)
	if err != nil {
		return nil, err
	}
	if err := FinalizeQueries(queries, source); err != nil {
		return nil, err
	}
	return queries, nil
}

// ParseConfig unmarshals and validates YAML query definitions.
func ParseConfig(content []byte) (map[string]*Query, error) {
	queries := make(map[string]*Query)
	// Keep the classic API's empty-document and trailing-content handling.
	if err := yaml.Unmarshal(content, &queries); err != nil {
		return nil, fmt.Errorf("malformed config: %w", err)
	}
	for branch, query := range queries {
		if err := parseQuery(branch, query); err != nil {
			return nil, err
		}
	}
	return queries, nil
}

func parseQuery(branch string, q *Query) error {
	if q == nil {
		return fmt.Errorf("query %q is null", branch)
	}
	q.Branch = branch
	if q.Name == "" {
		q.Name = branch
	}
	if strings.TrimSpace(q.SQL) == "" {
		return fmt.Errorf("query %q has empty SQL", branch)
	}
	if q.TTL < 0 {
		return fmt.Errorf("query %q has negative ttl: %v", branch, q.TTL)
	}
	if !validDurationSeconds(q.TTL) || !validDurationSeconds(q.Timeout) {
		return fmt.Errorf("query %q ttl and timeout must be finite and fit in time.Duration", branch)
	}
	for i, pq := range q.PredicateQueries {
		if strings.TrimSpace(pq.SQL) == "" {
			return fmt.Errorf("query %q has empty predicate_query at index %d", branch, i)
		}
		if pq.TTL < 0 {
			return fmt.Errorf("query %q has negative predicate_queries[%d].ttl: %v", branch, i, pq.TTL)
		}
		if !validDurationSeconds(pq.TTL) {
			return fmt.Errorf("query %q predicate_queries[%d].ttl must be finite and fit in time.Duration", branch, i)
		}
	}
	if len(q.Metrics) == 0 {
		return fmt.Errorf("query %q has no metrics definition", branch)
	}
	if err := parseQueryColumns(branch, q); err != nil {
		return err
	}
	return validateQueryNames(branch, q)
}

func parseQueryColumns(branch string, q *Query) error {
	columns := make(map[string]*Column, len(q.Metrics))
	var allColumns, labelColumns, metricColumns []string

	for _, colMap := range q.Metrics {
		if len(colMap) == 0 {
			return fmt.Errorf("query %q has an empty metrics entry", branch)
		}
		if len(colMap) != 1 {
			return fmt.Errorf("query %q has invalid metrics entry with %d columns, expect exactly 1", branch, len(colMap))
		}
		for colName, column := range colMap {
			if err := parseColumn(branch, colName, column); err != nil {
				return err
			}
			if _, exists := columns[column.Name]; exists {
				return fmt.Errorf("query %q has duplicate column name %q", branch, column.Name)
			}
			columns[column.Name] = column
			allColumns = append(allColumns, column.Name)
			switch column.Usage {
			case LABEL:
				labelColumns = append(labelColumns, column.Name)
			case GAUGE, COUNTER, HISTOGRAM:
				metricColumns = append(metricColumns, column.Name)
			}
		}
	}
	if len(metricColumns) == 0 {
		return fmt.Errorf("query %q defines no GAUGE/COUNTER/HISTOGRAM columns", branch)
	}
	q.Columns, q.ColumnNames, q.LabelNames, q.MetricNames = columns, allColumns, labelColumns, metricColumns
	return nil
}

func parseColumn(branch, colName string, col *Column) error {
	if col == nil {
		return fmt.Errorf("query %q has null column definition for %q", branch, colName)
	}
	if col.Name == "" {
		col.Name = colName
	}
	usage := strings.ToUpper(strings.TrimSpace(col.Usage))
	if usage == "" {
		return fmt.Errorf("query %q column %q has empty usage", branch, colName)
	}
	if _, valid := ColumnUsage[usage]; !valid {
		return fmt.Errorf("query %q column %q has unsupported usage: %s", branch, colName, col.Usage)
	}
	col.Usage = usage
	if err := col.parseNumbers(); err != nil {
		return fmt.Errorf("query %q column %q: %w", branch, colName, err)
	}
	if col.IsHistogram() {
		if err := validateHistogramBuckets(col.Bucket); err != nil {
			return fmt.Errorf("query %q column %q: %w", branch, colName, err)
		}
	}
	return nil
}

// validateQueryNames validates Prometheus label and metric names up front to prevent scrape-time panics.
func validateQueryNames(branch string, q *Query) error {
	hasHistogram := q.HasHistogram()
	seenLabels := make(map[string]bool, len(q.LabelNames))
	for _, labelColName := range q.LabelNames {
		c := q.Columns[labelColName]
		if c == nil {
			return fmt.Errorf("query %q missing label column %q", branch, labelColName)
		}
		lbl := c.EffectiveName()
		if err := validatePromLabelName(lbl); err != nil {
			return fmt.Errorf("query %q label %q: %w", branch, lbl, err)
		}
		if hasHistogram && lbl == histogramBucketLabel {
			return fmt.Errorf("query %q label %q conflicts with generated Histogram bucket label %q", branch, lbl, histogramBucketLabel)
		}
		if seenLabels[lbl] {
			return fmt.Errorf("query %q has duplicate label name %q", branch, lbl)
		}
		seenLabels[lbl] = true
	}

	// Reserve every logical base name and every emitted family name so renamed
	// metrics remain unambiguous even though histograms only emit _bucket/_count/_sum.
	seenMetrics := make(map[string]string, len(q.MetricNames)*4)
	for _, metricColName := range q.MetricNames {
		c := q.Columns[metricColName]
		if c == nil {
			return fmt.Errorf("query %q missing metric column %q", branch, metricColName)
		}
		metricName := q.MetricFullName(c)
		if err := validatePromMetricName(metricName); err != nil {
			return fmt.Errorf("query %q metric %q: %w", branch, metricName, err)
		}
		familyNames := []string{metricName}
		if c.IsHistogram() {
			familyNames = append(familyNames, histogramFamilyNames(metricName)...)
		}
		for _, familyName := range familyNames {
			if err := validatePromMetricName(familyName); err != nil {
				return fmt.Errorf("query %q metric %q derived family %q: %w", branch, metricName, familyName, err)
			}
			if previous, exists := seenMetrics[familyName]; exists {
				return fmt.Errorf("query %q metric %q family %q conflicts with metric %q", branch, metricName, familyName, previous)
			}
			seenMetrics[familyName] = metricName
		}
	}
	return nil
}

func validDurationSeconds(seconds float64) bool {
	// Negative finite timeouts disable the deadline and are never converted.
	// The float64 representation of MaxInt64 rounds up, so equality is unsafe.
	return !math.IsNaN(seconds) && !math.IsInf(seconds, 0) && seconds < float64(math.MaxInt64)/float64(time.Second)
}

// FinalizeQueries sets query source metadata and normalizes timeout defaults.
func FinalizeQueries(queries map[string]*Query, source string) error {
	for branch, q := range queries {
		if q == nil {
			return fmt.Errorf("query %q is null", branch)
		}
		q.Path = source
		// Default timeout is 100ms; negative timeout disables the per-query deadline.
		if q.Timeout == 0 {
			q.Timeout = 0.1
		}
		if q.Timeout < 0 {
			q.Timeout = 0
		}
	}
	return nil
}

// ParseQuery parses a single query from a YAML config snippet.
func ParseQuery(config string) (*Query, error) {
	queries, err := ParseConfig([]byte(config))
	if err != nil {
		return nil, err
	}
	if len(queries) == 0 {
		return nil, fmt.Errorf("no query definition found")
	}
	if len(queries) > 1 {
		return nil, fmt.Errorf("multiple query definition found")
	}
	if err := FinalizeQueries(queries, "<inline>"); err != nil {
		return nil, err
	}
	for _, q := range queries {
		return q, nil
	}
	return nil, fmt.Errorf("no query definition found")
}

// LoadConfig loads a single YAML config file or all top-level YAML files in a directory
// in lexical order, where later definitions with the same key override earlier ones.
func LoadConfig(configPath string) (map[string]*Query, error) {
	return loadConfig(configPath, make(map[string]bool))
}

func loadConfig(configPath string, activeDirs map[string]bool) (map[string]*Query, error) {
	stat, err := os.Stat(configPath)
	if err != nil {
		return nil, fmt.Errorf("invalid config path: %s: %w", configPath, err)
	}
	if stat.IsDir() {
		return loadConfigDir(configPath, activeDirs)
	}
	return loadConfigFile(configPath, stat.Name())
}

func loadConfigDir(dir string, activeDirs map[string]bool) (map[string]*Query, error) {
	absDir, err := filepath.Abs(dir)
	if err != nil {
		absDir = filepath.Clean(dir)
	}
	canonical, err := filepath.EvalSymlinks(absDir)
	if err != nil {
		canonical = absDir
	}
	if activeDirs[canonical] {
		return nil, fmt.Errorf("cyclic config directory symlink detected: %s", dir)
	}
	activeDirs[canonical] = true
	defer delete(activeDirs, canonical)

	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("fail reading config dir: %s: %w", dir, err)
	}
	logDebugf("load config from dir: %s", dir)

	var confFiles []string
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if strings.HasSuffix(name, ".yaml") || strings.HasSuffix(name, ".yml") {
			confFiles = append(confFiles, filepath.Join(dir, name))
		}
	}

	// Priorities 1-99 are reserved for manual override; auto-assigned priorities start at 101.
	queries := make(map[string]*Query)
	var queryCount, configCount int
	var firstErr error
	for _, confPath := range confFiles {
		// A YAML-named symlink can point to a configuration directory.
		singleQueries, err := loadConfig(confPath, activeDirs)
		if err != nil {
			logWarnf("skip config %s due to error: %s", confPath, err.Error())
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		configCount++
		for name, query := range singleQueries {
			queryCount++
			if query.Priority == 0 {
				query.Priority = 100 + configCount
			}
			queries[name] = query
		}
	}
	if len(confFiles) > 0 && len(queries) == 0 {
		if firstErr != nil {
			return nil, fmt.Errorf("no valid queries loaded from config dir %s (%d yaml files), first error: %w", dir, len(confFiles), firstErr)
		}
		return nil, fmt.Errorf("no queries loaded from config dir %s (%d yaml files)", dir, len(confFiles))
	}
	logDebugf("load %d of %d queries from %d config files", len(queries), queryCount, configCount)
	return queries, nil
}

func loadConfigFile(path, source string) (map[string]*Query, error) {
	content, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("fail reading config file %s: %w", path, err)
	}
	queries, err := parseAndFinalizeQueries(content, source)
	if err != nil {
		return nil, err
	}
	logDebugf("load %d queries from %s", len(queries), path)
	return queries, nil
}

func validatePromLabelName(name string) error {
	if name == "" {
		return fmt.Errorf("empty label name")
	}
	if strings.HasPrefix(name, model.ReservedLabelPrefix) {
		return fmt.Errorf("label name %q uses reserved prefix %q", name, model.ReservedLabelPrefix)
	}
	if !model.LegacyValidation.IsValidLabelName(name) {
		return fmt.Errorf("invalid label name %q", name)
	}
	return nil
}

func validatePromMetricName(name string) error {
	if name == "" {
		return fmt.Errorf("empty metric name")
	}
	if !model.LegacyValidation.IsValidMetricName(name) {
		return fmt.Errorf("invalid metric name %q", name)
	}
	return nil
}

// validateConstLabelConflicts rejects constant label keys that collide with built-in
// dynamic labels (when intro metrics are enabled) or any query's label / Histogram le label.
func validateConstLabelConflicts(constLabels prometheus.Labels, queries map[string]*Query, disableIntro bool) error {
	if len(constLabels) == 0 {
		return nil
	}
	if !disableIntro {
		for _, reserved := range []string{"datname", "query"} {
			if _, exists := constLabels[reserved]; exists {
				return fmt.Errorf("const label %q conflicts with built-in exporter metric label %q", reserved, reserved)
			}
		}
	}
	if len(queries) == 0 {
		return nil
	}

	branches := make([]string, 0, len(queries))
	for b := range queries {
		branches = append(branches, b)
	}
	sort.Strings(branches)

	for _, branch := range branches {
		q := queries[branch]
		if q == nil {
			continue
		}
		if _, exists := constLabels[histogramBucketLabel]; exists && q.HasHistogram() {
			return fmt.Errorf("const label %q conflicts with query %q (name=%q) generated Histogram bucket label %q", histogramBucketLabel, branch, q.Name, histogramBucketLabel)
		}
		for _, lbl := range q.LabelList() {
			if _, exists := constLabels[lbl]; exists {
				return fmt.Errorf("const label %q conflicts with query %q (name=%q) label %q", lbl, branch, q.Name, lbl)
			}
		}
	}
	return nil
}

// parseConstLabels parses a comma-separated list of key=value constant labels.
func parseConstLabels(s string) prometheus.Labels {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	labels := make(prometheus.Labels)
	for _, p := range strings.Split(s, ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(p), "=")
		if !ok {
			logErrorf(`malformed labels format %q, should be "key=value"`, p)
			continue
		}
		key, val := strings.TrimSpace(k), strings.TrimSpace(v)
		if key == "" || val == "" {
			continue
		}
		if err := validatePromLabelName(key); err != nil {
			logWarnf("skip invalid const label name %q: %v", key, err)
			continue
		}
		labels[key] = val
	}
	if len(labels) == 0 {
		return nil
	}
	return labels
}

// parseCSV splits a comma-separated list into trimmed non-empty elements.
func parseCSV(s string) []string {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	var items []string
	for _, p := range strings.Split(s, ",") {
		if item := strings.TrimSpace(p); item != "" {
			items = append(items, item)
		}
	}
	return items
}

// parseCSVSet converts a comma-separated list into a lookup set.
func parseCSVSet(s string) map[string]bool {
	items := parseCSV(s)
	set := make(map[string]bool, len(items))
	for _, item := range items {
		set[item] = true
	}
	return set
}
