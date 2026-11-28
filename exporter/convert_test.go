package exporter

import (
	"math"
	"testing"
	"time"
)

func TestCastFloat64(t *testing.T) {
	now := time.Unix(1700000000, 0)
	withScale := func(scale, def string) *Column {
		c := &Column{Scale: scale, Default: def}
		if err := c.parseNumbers(); err != nil {
			t.Fatalf("parseNumbers(%q, %q) failed: %v", scale, def, err)
		}
		return c
	}

	if got := castFloat64(int64(3), withScale("2", "")); got != 6 {
		t.Fatalf("int64 scale cast = %v, want 6", got)
	}
	if got := castFloat64(float64(1.5), withScale("2", "")); got != 3 {
		t.Fatalf("float64 scale cast = %v, want 3", got)
	}
	if got := castFloat64(now, withScale("10", "")); got != float64(now.Unix()) {
		t.Fatalf("time cast = %v, want %v (unscaled)", got, now.Unix())
	}
	if got := castFloat64([]byte("3.25"), withScale("10", "")); got != 32.5 {
		t.Fatalf("[]byte cast = %v, want 32.5", got)
	}
	if got := castFloat64("2.5", withScale("4", "")); got != 10 {
		t.Fatalf("string cast = %v, want 10", got)
	}
	if got := castFloat64(true, withScale("10", "")); got != 1 {
		t.Fatalf("bool true cast = %v, want 1 (unscaled)", got)
	}
	if got := castFloat64(false, nil); got != 0 {
		t.Fatalf("bool false cast = %v, want 0", got)
	}
	if got := castFloat64(nil, withScale("", "2.5")); got != 2.5 {
		t.Fatalf("nil default cast = %v, want 2.5", got)
	}
	if got := castFloat64(nil, withScale("10", "2.5")); got != 25 {
		t.Fatalf("nil default cast should apply scale: %v, want 25", got)
	}
	if got := castFloat64("abc", nil); !math.IsNaN(got) {
		t.Fatalf("invalid string cast = %v, want NaN", got)
	}
	if got := castFloat64(struct{}{}, nil); !math.IsNaN(got) {
		t.Fatalf("unknown type cast = %v, want NaN", got)
	}
	if err := (&Column{Scale: "bad"}).parseNumbers(); err == nil {
		t.Fatal("parseNumbers should fail for invalid scale")
	}
	if err := (&Column{Default: "bad"}).parseNumbers(); err == nil {
		t.Fatal("parseNumbers should fail for invalid default")
	}
}

func TestCastString(t *testing.T) {
	now := time.Unix(1700000000, 0)
	if got := castString(int64(3)); got != "3" {
		t.Fatalf("int64 cast = %q, want 3", got)
	}
	if got := castString(float64(1.5)); got != "1.5" {
		t.Fatalf("float64 cast = %q, want 1.5", got)
	}
	if got := castString(now); got != "1700000000" {
		t.Fatalf("time cast = %q, want 1700000000", got)
	}
	if got := castString([]byte("abc")); got != "abc" {
		t.Fatalf("[]byte cast = %q, want abc", got)
	}
	if got := castString(true); got != "true" {
		t.Fatalf("bool true cast = %q, want true", got)
	}
	if got := castString(nil); got != "" {
		t.Fatalf("nil cast = %q, want empty", got)
	}
	if got := castString(struct{}{}); got != "" {
		t.Fatalf("unknown cast = %q, want empty", got)
	}
}

func TestEncodeLabelTupleCollisionFree(t *testing.T) {
	if k1, k2 := encodeLabelTuple([]string{"a", "bc"}), encodeLabelTuple([]string{"ab", "c"}); k1 == k2 {
		t.Fatalf("label tuples collided: %q", k1)
	}
	if k1, k2 := encodeLabelTuple([]string{"a:b", "c"}), encodeLabelTuple([]string{"a", "b:c"}); k1 == k2 {
		t.Fatalf("colon label tuples collided: %q", k1)
	}
}
