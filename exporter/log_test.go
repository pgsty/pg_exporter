package exporter

import (
	"bytes"
	"testing"
)

func TestConfigureLoggerAndNilFallback(t *testing.T) {
	var buf bytes.Buffer
	for _, tc := range []struct{ level, format string }{
		{"debug", "json"},
		{"info", "logfmt"},
		{"warn", "logfmt"},
		{"error", "json"},
		{"bad-level", "logfmt"},
		{"info", "unknown-format"},
	} {
		if l := configureLogger(tc.level, tc.format, &buf); l == nil {
			t.Fatalf("configureLogger(%q, %q) returned nil", tc.level, tc.format)
		}
	}

	origin := currentLogger()
	SetLogger(nil)
	t.Cleanup(func() { SetLogger(origin) })

	logDebugf("debug %d", 1)
	logInfof("info %d", 1)
	logWarnf("warn %d", 1)
	logErrorf("error %d", 1)
}
