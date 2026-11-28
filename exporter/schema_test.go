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
	if got := (&Column{Name: "g", Usage: GAUGE}).PrometheusValueType(); got != prometheus.GaugeValue {
		t.Fatalf("gauge type = %v, want GaugeValue", got)
	}
	if got := (&Column{Name: "c", Usage: COUNTER}).PrometheusValueType(); got != prometheus.CounterValue {
		t.Fatalf("counter type = %v, want CounterValue", got)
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
	if yaml := q.MarshalYAML(); !strings.Contains(yaml, "sample_branch:") {
		t.Fatalf("MarshalYAML missing branch key: %s", yaml)
	}
	if explain := q.Explain(); !strings.Contains(explain, "SYNOPSIS") {
		t.Fatalf("Explain output unexpected: %s", explain)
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
