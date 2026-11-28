package exporter

import "testing"

func TestConfigureLoggerAndNilFallback(t *testing.T) {
	for _, tc := range []struct{ level, format string }{
		{"debug", "json"},
		{"info", "logfmt"},
		{"warn", "logfmt"},
		{"error", "json"},
		{"bad-level", "logfmt"},
		{"info", "unknown-format"},
	} {
		if l := configureLogger(tc.level, tc.format); l == nil {
			t.Fatalf("configureLogger(%q, %q) returned nil", tc.level, tc.format)
		}
	}

	origin := Logger
	Logger = nil
	t.Cleanup(func() { Logger = origin })

	logDebugf("debug %d", 1)
	logInfof("info %d", 1)
	logWarnf("warn %d", 1)
	logErrorf("error %d", 1)
}
