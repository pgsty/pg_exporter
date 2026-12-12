package exporter

import (
	"bytes"
	"cmp"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	texttmpl "text/template"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"go.yaml.in/yaml/v4"
)

const (
	DISCARD   = "DISCARD"   // Ignore this column (when SELECT *)
	LABEL     = "LABEL"     // Use this column as a label
	COUNTER   = "COUNTER"   // Use this column as a counter
	GAUGE     = "GAUGE"     // Use this column as a gauge
	HISTOGRAM = "HISTOGRAM" // Use this column as a snapshot histogram observation
)

// ColumnUsage determines whether a column usage represents a metric value column.
var ColumnUsage = map[string]bool{
	DISCARD:   false,
	LABEL:     false,
	COUNTER:   true,
	GAUGE:     true,
	HISTOGRAM: true,
}

// Column holds the metadata of a query result column.
type Column struct {
	Name    string    `yaml:"name"`
	Usage   string    `yaml:"usage,omitempty"`
	Rename  string    `yaml:"rename,omitempty"`
	Bucket  []float64 `yaml:"bucket,omitempty"`
	Scale   string    `yaml:"scale,omitempty"`
	Default string    `yaml:"default,omitempty"`
	Desc    string    `yaml:"description,omitempty"`

	// Parsed numeric options filled during config parsing.
	scaleFactor  float64
	hasScale     bool
	defaultValue float64
	hasDefault   bool
}

func parseFiniteFloat(field, raw string) (float64, error) {
	f, err := strconv.ParseFloat(raw, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid %s %q: %w", field, raw, err)
	}
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, fmt.Errorf("invalid %s %q: must be finite", field, raw)
	}
	return f, nil
}

func (c *Column) parseNumbers() error {
	if c.Scale != "" {
		f, err := parseFiniteFloat("scale", c.Scale)
		if err != nil {
			return err
		}
		c.scaleFactor, c.hasScale = f, true
	}
	if c.Default != "" {
		f, err := parseFiniteFloat("default", c.Default)
		if err != nil {
			return err
		}
		c.defaultValue, c.hasDefault = f, true
	}
	return nil
}

// EffectiveName returns the column's renamed identifier if set, otherwise its SQL name.
func (c *Column) EffectiveName() string {
	if c.Rename != "" {
		return c.Rename
	}
	return c.Name
}

// IsHistogram reports whether this column is a HISTOGRAM value column.
// Usage is normalized to uppercase during config parsing, so exact comparison
// is the single predicate every path shares.
func (c *Column) IsHistogram() bool {
	return c.Usage == HISTOGRAM
}

// PrometheusValueType returns the column's corresponding Prometheus value type.
func (c *Column) PrometheusValueType() prometheus.ValueType {
	switch strings.ToUpper(c.Usage) {
	case GAUGE:
		return prometheus.GaugeValue
	case COUNTER:
		return prometheus.CounterValue
	default:
		panic(fmt.Errorf("column %s does not have a valid value type %s", c.Name, c.Usage))
	}
}

func (c *Column) String() string {
	return fmt.Sprintf("%-8s %-20s %s", c.Usage, c.Name, c.Desc)
}

// Query holds the definition of how to fetch and parse metrics from PostgreSQL.
type Query struct {
	Name             string           `yaml:"name,omitempty"`
	Desc             string           `yaml:"desc,omitempty"`
	SQL              string           `yaml:"query"`
	PredicateQueries []PredicateQuery `yaml:"predicate_queries,omitempty"`
	Branch           string           `yaml:"-"`

	Tags       []string `yaml:"tags,omitempty"`
	TTL        float64  `yaml:"ttl,omitempty"`
	Timeout    float64  `yaml:"timeout,omitempty"`
	Priority   int      `yaml:"priority,omitempty"`
	MinVersion int      `yaml:"min_version,omitempty"`
	MaxVersion int      `yaml:"max_version,omitempty"`
	Fatal      bool     `yaml:"fatal,omitempty"`
	Skip       bool     `yaml:"skip,omitempty"`

	Metrics []map[string]*Column `yaml:"metrics"`

	// Derived metadata populated during config parsing.
	Path            string             `yaml:"-"`
	Columns         map[string]*Column `yaml:"-"`
	ColumnNames     []string           `yaml:"-"`
	LabelNames      []string           `yaml:"-"`
	MetricNames     []string           `yaml:"-"`
	timeoutDisabled bool               // distinguishes a normalized negative timeout from an unset raw value
}

// PredicateQuery returns a 1-row, 1-column boolean deciding whether to run the main query.
type PredicateQuery struct {
	Name string  `yaml:"name,omitempty"`
	SQL  string  `yaml:"predicate_query"`
	TTL  float64 `yaml:"ttl,omitempty"`
}

var queryTemplate = texttmpl.Must(texttmpl.New("Query").Parse(`##
# SYNOPSIS
#       {{ .Name }}{{ if ne .Name .Branch }}.{{ .Branch }}{{ end }}_*
#
# DESCRIPTION
#       {{ with .Desc }}{{ . }}{{ else }}N/A{{ end }}
#
# OPTIONS
#       Tags       [{{ range $i, $e := .Tags }}{{ if $i }}, {{ end }}{{ $e }}{{ end }}]
#       TTL        {{ .TTL }}
#       Priority   {{ .Priority }}
#       Timeout    {{ .TimeoutDuration }}
#       Fatal      {{ .Fatal }}
#       Version    {{ if ne .MinVersion 0 }}{{ .MinVersion }}{{ else }}lower{{ end }} ~ {{ if ne .MaxVersion 0 }}{{ .MaxVersion }}{{ else }}higher{{ end }}
#       Source     {{ .Path }}
#
# METRICS
{{- range .ColumnList }}
#       {{ .Name }} ({{ .Usage }})
#           {{ with .Desc }}{{ . }}{{ else }}N/A{{ end }}{{ if .Bucket }}
#           Bucket {{ .Bucket }}{{ end }}{{ end }}
#
{{.MarshalYAML -}}
`))

// MarshalYAML serializes the query definition back to YAML.
func (q *Query) MarshalYAML() string {
	definition := *q
	// Runtime zero disables the deadline. YAML zero selects the default.
	if definition.Timeout == 0 && q.timeoutDisabled {
		definition.Timeout = -1
	}
	buf, err := yaml.Marshal(map[string]Query{q.Branch: definition})
	if err != nil {
		msg := fmt.Sprintf("fail to marshall query yaml: %s", err.Error())
		logErrorf("%s", msg)
		return msg
	}
	return string(buf)
}

// Explain renders a plain-text synopsis and YAML representation of the query.
func (q *Query) Explain() string {
	var buf bytes.Buffer
	if err := queryTemplate.Execute(&buf, q); err != nil {
		msg := fmt.Sprintf("fail to explain query: %s", err.Error())
		logErrorf("%s", msg)
		return msg
	}
	return buf.String()
}

// HasTag reports whether the query carries the given tag.
func (q *Query) HasTag(tag string) bool {
	return slices.Contains(q.Tags, tag)
}

func isPrimaryRoleTag(tag string) bool {
	return tag == "primary" || tag == "master" || tag == "leader"
}

func isReplicaRoleTag(tag string) bool {
	return tag == "standby" || tag == "replica" || tag == "slave"
}

func compareQueryOrder(a, b *Query) int {
	if c := cmp.Compare(a.Priority, b.Priority); c != 0 {
		return c
	}
	return cmp.Compare(a.Branch, b.Branch)
}

// ColumnList returns columns in their declared order.
func (q *Query) ColumnList() []*Column {
	res := make([]*Column, len(q.ColumnNames))
	for i, name := range q.ColumnNames {
		res[i] = q.Columns[name]
	}
	return res
}

// LabelList returns effective (renamed) label names in declared order.
func (q *Query) LabelList() []string {
	labels := make([]string, len(q.LabelNames))
	for i, name := range q.LabelNames {
		labels[i] = q.Columns[name].EffectiveName()
	}
	return labels
}

// MetricFullName returns the Prometheus metric base name `<query.Name>_<column.EffectiveName()>`.
func (q *Query) MetricFullName(c *Column) string {
	return fmt.Sprintf("%s_%s", q.Name, c.EffectiveName())
}

// HasHistogram reports whether this query defines at least one HISTOGRAM column.
func (q *Query) HasHistogram() bool {
	for _, name := range q.MetricNames {
		if col := q.Columns[name]; col != nil && col.IsHistogram() {
			return true
		}
	}
	return false
}

// TimeoutDuration converts the configured timeout seconds to time.Duration.
func (q *Query) TimeoutDuration() time.Duration {
	return time.Duration(float64(time.Second) * q.Timeout)
}
