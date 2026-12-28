package exporter

import (
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

func makeSampleQuery() *Query {
	return &Query{
		Name:    "sample",
		Branch:  "sample_branch",
		SQL:     "SELECT 'db' AS datname, 42 AS value",
		Desc:    "sample query",
		Tags:    []string{"tag1", "tag2"},
		Timeout: 1.5,
		Columns: map[string]*Column{
			"datname": {Name: "datname", Usage: LABEL, Rename: "db", Desc: "database name"},
			"value":   {Name: "value", Usage: GAUGE, Rename: "val", Desc: "metric value"},
		},
		ColumnNames: []string{"datname", "value"},
		LabelNames:  []string{"datname"},
		MetricNames: []string{"value"},
		Metrics: []map[string]*Column{
			{"datname": {Name: "datname", Usage: LABEL, Rename: "db", Desc: "database name"}},
			{"value": {Name: "value", Usage: GAUGE, Rename: "val", Desc: "metric value"}},
		},
	}
}

func TestColumnPrometheusValueType(t *testing.T) {
	for usage, want := range map[string]prometheus.ValueType{
		GAUGE: prometheus.GaugeValue, "gauge": prometheus.GaugeValue,
		COUNTER: prometheus.CounterValue, "Counter": prometheus.CounterValue,
	} {
		if got := (&Column{Name: "value", Usage: usage}).PrometheusValueType(); got != want {
			t.Errorf("PrometheusValueType(%q) = %v, want %v", usage, got, want)
		}
	}

	defer func() {
		if r := recover(); r == nil {
			t.Fatal("PrometheusValueType should panic for non-value usage")
		}
	}()
	_ = (&Column{Name: "x", Usage: LABEL}).PrometheusValueType()
}

func TestColumnEffectiveNameAndString(t *testing.T) {
	c := &Column{Name: "value", Usage: GAUGE, Desc: "desc"}
	if c.EffectiveName() != "value" {
		t.Fatalf("EffectiveName = %q, want value", c.EffectiveName())
	}
	if !strings.Contains(c.String(), "value") {
		t.Fatalf("column string does not contain name: %s", c.String())
	}

	renamed := &Column{Name: "value", Rename: "val", Usage: GAUGE}
	if renamed.EffectiveName() != "val" {
		t.Fatalf("EffectiveName(renamed) = %q, want val", renamed.EffectiveName())
	}
}

func TestQueryHelpersAndRender(t *testing.T) {
	q := makeSampleQuery()

	if !q.HasTag("tag1") || q.HasTag("missing") {
		t.Fatalf("HasTag result unexpected for tags %v", q.Tags)
	}
	cols := q.ColumnList()
	if len(cols) != 2 || cols[0].Name != "datname" || cols[1].Name != "value" {
		t.Fatalf("ColumnList order unexpected: %#v", cols)
	}
	labels := q.LabelList()
	if len(labels) != 1 || labels[0] != "db" {
		t.Fatalf("LabelList = %#v, want [db]", labels)
	}
	if got := q.MetricFullName(q.Columns["value"]); got != "sample_val" {
		t.Fatalf("MetricFullName = %q, want sample_val", got)
	}
	if got := q.TimeoutDuration(); got != 1500*time.Millisecond {
		t.Fatalf("TimeoutDuration = %v, want 1500ms", got)
	}
	for mode, output := range map[string]string{"marshal": q.MarshalYAML(), "explain": q.Explain()} {
		got, err := ParseQuery(output)
		if err != nil || got.Branch != q.Branch || got.Name != q.Name || got.SQL != q.SQL {
			t.Errorf("%s did not preserve the query: got %+v, err=%v", mode, got, err)
		}
	}
}

func TestExplainPreservesQueryDeadline(t *testing.T) {
	for _, tc := range []struct {
		timeout string
		want    time.Duration
	}{
		{"-1", 0},
		{"0", 100 * time.Millisecond},
		{"0.25", 250 * time.Millisecond},
	} {
		q, err := ParseQuery("sample:\n  query: SELECT 1 AS n\n  timeout: " + tc.timeout + "\n  metrics: [{n: {usage: GAUGE}}]")
		if err != nil {
			t.Fatal(err)
		}
		// ParseQuery already finalized q. Updating the source must preserve the deadline.
		if err := FinalizeQueries(map[string]*Query{q.Branch: q}, "plan.yml"); err != nil {
			t.Fatal(err)
		}
		again, err := ParseQuery(q.Explain())
		if err != nil {
			t.Fatal(err)
		}
		if q.TimeoutDuration() != tc.want || again.TimeoutDuration() != tc.want {
			t.Errorf("timeout %s: finalized=%v reloaded=%v, want %v", tc.timeout, q.TimeoutDuration(), again.TimeoutDuration(), tc.want)
		}
	}
}

func TestColumnParseNumbersRejectsNonFinite(t *testing.T) {
	for _, bad := range []string{"NaN", "+Inf", "-Inf", "Inf"} {
		if err := (&Column{Name: "v", Usage: GAUGE, Scale: bad}).parseNumbers(); err == nil {
			t.Fatalf("expected non-finite scale %q to fail validation", bad)
		}
		if err := (&Column{Name: "v", Usage: GAUGE, Default: bad}).parseNumbers(); err == nil {
			t.Fatalf("expected non-finite default %q to fail validation", bad)
		}
	}
}
