package exporter

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"strings"
)

// Logger is the package logger configured from CLI flags.
var Logger = slog.Default()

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
