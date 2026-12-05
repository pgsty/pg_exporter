package exporter

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
)

func TestConfigureLoggerAndNilFallback(t *testing.T) {
	t.Run("json format and debug level", func(t *testing.T) {
		var buf bytes.Buffer
		l := configureLogger("debug", "json", &buf)
		l.Debug("dbg-msg")
		var entry map[string]any
		if err := json.Unmarshal(bytes.TrimSpace(buf.Bytes()), &entry); err != nil {
			t.Fatalf("expected valid JSON log line, got %q: %v", buf.String(), err)
		}
		if entry["level"] != "DEBUG" || entry["msg"] != "dbg-msg" {
			t.Fatalf("unexpected JSON log entry: %v", entry)
		}
	})

	t.Run("level filtering and fallback defaults", func(t *testing.T) {
		cases := []struct {
			level, format string
			wantDebug     bool
			wantInfo      bool
			wantWarn      bool
			wantError     bool
		}{
			{"debug", "logfmt", true, true, true, true},
			{"info", "logfmt", false, true, true, true},
			{"warn", "logfmt", false, false, true, true},
			{"error", "logfmt", false, false, false, true},
			{"bad-level", "unknown-format", false, true, true, true},
		}
		for _, tc := range cases {
			var buf bytes.Buffer
			l := configureLogger(tc.level, tc.format, &buf)
			l.Debug("m-debug")
			l.Info("m-info")
			l.Warn("m-warn")
			l.Error("m-error")
			out := buf.String()
			if strings.Contains(out, "m-debug") != tc.wantDebug ||
				strings.Contains(out, "m-info") != tc.wantInfo ||
				strings.Contains(out, "m-warn") != tc.wantWarn ||
				strings.Contains(out, "m-error") != tc.wantError {
				t.Fatalf("level=%q format=%q unexpected output: %q", tc.level, tc.format, out)
			}
			if !strings.Contains(out, "msg=m-error") {
				t.Fatalf("level=%q format=%q expected text logfmt output, got: %q", tc.level, tc.format, out)
			}
		}
	})

	t.Run("SetLogger nil reverts to slog.Default", func(t *testing.T) {
		originPkg := pkgLogger.Load()
		originDef := slog.Default()
		t.Cleanup(func() {
			slog.SetDefault(originDef)
			SetLogger(originPkg)
		})

		var buf bytes.Buffer
		slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
		SetLogger(nil)

		logDebugf("debug %d", 1)
		logInfof("info %d", 2)
		logWarnf("warn %d", 3)
		logErrorf("error %d", 4)

		out := buf.String()
		for _, want := range []string{"debug 1", "info 2", "warn 3", "error 4"} {
			if !strings.Contains(out, want) {
				t.Fatalf("nil fallback log missing %q in %q", want, out)
			}
		}
	})
}
