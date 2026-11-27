package exporter

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

/* ================ Logger ================ */

func configureLogger(levelStr, formatStr string) *slog.Logger {
	var level slog.Level
	switch strings.ToLower(levelStr) {
	case "debug":
		level = slog.LevelDebug
	case "warn":
		level = slog.LevelWarn
	case "error":
		level = slog.LevelError
	default:
		level = slog.LevelInfo
	}

	opts := &slog.HandlerOptions{Level: level}
	if strings.EqualFold(formatStr, "json") {
		return slog.New(slog.NewJSONHandler(os.Stderr, opts))
	}
	return slog.New(slog.NewTextHandler(os.Stderr, opts))
}

func loggerOrDefault() *slog.Logger {
	if Logger != nil {
		return Logger
	}
	return slog.Default()
}

func logf(level slog.Level, format string, args ...any) {
	l := loggerOrDefault()
	if !l.Enabled(context.Background(), level) {
		return
	}
	l.Log(context.Background(), level, fmt.Sprintf(format, args...))
}

func logDebugf(format string, v ...any) { logf(slog.LevelDebug, format, v...) }
func logInfof(format string, v ...any)  { logf(slog.LevelInfo, format, v...) }
func logWarnf(format string, v ...any)  { logf(slog.LevelWarn, format, v...) }
func logErrorf(format string, v ...any) { logf(slog.LevelError, format, v...) }

func logFatalf(format string, v ...any) {
	logf(slog.LevelError, format, v...)
	os.Exit(1)
}

/* ================ Value Conversion ================ */

// parseFloat64 converts a raw SQL datum into a float64 using a Column's pre-parsed
// scale and default options. Epoch timestamps and booleans are never scaled so every
// column usage yields the same numeric value.
func parseFloat64(raw any, c *Column) (val float64, present bool, err error) {
	scale := 1.0
	if c != nil && c.hasScale {
		scale = c.scaleFactor
	}
	if raw == nil {
		if c == nil || !c.hasDefault {
			return 0, false, nil
		}
		return c.defaultValue * scale, true, nil
	}

	switch v := raw.(type) {
	case int64:
		return float64(v) * scale, true, nil
	case float64:
		return v * scale, true, nil
	case time.Time:
		return float64(v.Unix()), true, nil
	case []byte:
		f, err := strconv.ParseFloat(string(v), 64)
		return f * scale, err == nil, err
	case string:
		f, err := strconv.ParseFloat(v, 64)
		return f * scale, err == nil, err
	case bool:
		if v {
			return 1.0, true, nil
		}
		return 0.0, true, nil
	default:
		return 0, false, fmt.Errorf("cannot cast %T to float64", raw)
	}
}

// castFloat64 converts a scalar SQL value to float64, returning NaN on NULL without default or parse error.
func castFloat64(raw any, c *Column) float64 {
	val, present, err := parseFloat64(raw, c)
	if err != nil {
		logWarnf("fail casting %T to float64: %v", raw, raw)
		return math.NaN()
	}
	if !present {
		return math.NaN()
	}
	return val
}

// castHistogramFloat64 converts one raw SQL histogram observation. A NULL is absent
// unless the column defines a default; non-finite observations fail the whole snapshot.
func castHistogramFloat64(raw any, c *Column) (float64, bool, error) {
	val, present, err := parseFloat64(raw, c)
	if err != nil || !present {
		return 0, false, err
	}
	if math.IsNaN(val) || math.IsInf(val, 0) {
		return 0, false, fmt.Errorf("non-finite observation %v", val)
	}
	return val, true, nil
}

// encodeLabelTuple returns a collision-safe map key for an ordered label tuple.
// Length-prefixing avoids collisions such as ["a", "bc"] vs ["ab", "c"].
func encodeLabelTuple(labels []string) string {
	var b strings.Builder
	for _, label := range labels {
		b.WriteString(strconv.Itoa(len(label)))
		b.WriteByte(':')
		b.WriteString(label)
	}
	return b.String()
}

// castString converts a raw SQL label value into a string.
func castString(raw any) string {
	switch v := raw.(type) {
	case int64:
		return strconv.FormatInt(v, 10)
	case float64:
		return strconv.FormatFloat(v, 'g', -1, 64)
	case time.Time:
		return strconv.FormatInt(v.Unix(), 10)
	case nil:
		return ""
	case []byte:
		return string(v)
	case string:
		return v
	case bool:
		return strconv.FormatBool(v)
	default:
		logWarnf("fail casting unknown to string: %v", raw)
		return ""
	}
}

/* ================ Option Parsing ================ */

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
