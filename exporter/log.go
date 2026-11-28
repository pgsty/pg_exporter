package exporter

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"sync/atomic"
)

var pkgLogger atomic.Pointer[slog.Logger]

// SetLogger replaces the package logger atomically. Passing nil reverts to slog.Default().
func SetLogger(l *slog.Logger) {
	pkgLogger.Store(l)
}

func currentLogger() *slog.Logger {
	if l := pkgLogger.Load(); l != nil {
		return l
	}
	return slog.Default()
}

func configureLogger(levelStr, formatStr string, w io.Writer) *slog.Logger {
	if w == nil {
		w = os.Stderr
	}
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
		return slog.New(slog.NewJSONHandler(w, opts))
	}
	return slog.New(slog.NewTextHandler(w, opts))
}

func logf(level slog.Level, format string, args ...any) {
	l := currentLogger()
	if !l.Enabled(context.Background(), level) {
		return
	}
	l.Log(context.Background(), level, fmt.Sprintf(format, args...))
}

func logDebugf(format string, v ...any) { logf(slog.LevelDebug, format, v...) }
func logInfof(format string, v ...any)  { logf(slog.LevelInfo, format, v...) }
func logWarnf(format string, v ...any)  { logf(slog.LevelWarn, format, v...) }
func logErrorf(format string, v ...any) { logf(slog.LevelError, format, v...) }
