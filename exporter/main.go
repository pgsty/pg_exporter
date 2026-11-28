package exporter

import (
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"runtime"
	"sort"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/prometheus/exporter-toolkit/web"
)

// Build metadata injected via -ldflags in Makefile, Dockerfile, and .goreleaser.yml.
var (
	Version   = "v1.7.0"
	Branch    = "main"
	Revision  = "HEAD"
	BuildDate = "unknown"
	GoVersion = runtime.Version()
	GOOS      = runtime.GOOS
	GOARCH    = runtime.GOARCH
)

// Logger is the package logger configured from CLI flags.
var Logger = slog.Default()

func versionBanner() string {
	return fmt.Sprintf("pg_exporter %s (built with %s on %s/%s)\n", Version, GoVersion, GOOS, GOARCH)
}

func buildInfoText() string {
	return fmt.Sprintf("pg_exporter version %s\nrevision: %s\nbranch: %s\ngo version: %s\nbuild date: %s\ngoos: %s\ngoarch: %s",
		Version, Revision, Branch, GoVersion, BuildDate, GOOS, GOARCH)
}

// clearLibPQEnvironment removes ambient libpq settings that can override the
// explicit connection URL selected by pg_exporter or fail in lib/pq.
func clearLibPQEnvironment() {
	variables := []struct {
		name   string
		reason string
	}{
		{"PGSYSCONFDIR", "kept isolated for compatibility with older lib/pq"},
		{"PGLOCALEDIR", "kept isolated for compatibility with older lib/pq"},
		{"PGREALM", "rejected by lib/pq"},
		{"PGSERVICEFILE", "may override the explicit pg_exporter URL"},
		{"PGSERVICE", "may override the explicit pg_exporter URL"},
	}

	for _, v := range variables {
		if _, exists := os.LookupEnv(v.name); !exists {
			continue
		}
		logWarnf("clearing environment variable %s (%s)", v.name, v.reason)
		if err := os.Unsetenv(v.name); err != nil {
			logWarnf("failed to clear environment variable %s: %v", v.name, err)
		}
	}
}

// renderDryRun loads and writes all configured queries in deterministic
// (Priority, Branch) order.
func renderDryRun(configPath string, w io.Writer) error {
	configs, err := LoadConfig(configPath)
	if err != nil {
		return fmt.Errorf("fail loading config %s: %w", configPath, err)
	}

	queries := make([]*Query, 0, len(configs))
	for _, query := range configs {
		queries = append(queries, query)
	}
	sort.Slice(queries, func(i, j int) bool {
		if queries[i].Priority != queries[j].Priority {
			return queries[i].Priority < queries[j].Priority
		}
		return queries[i].Branch < queries[j].Branch
	})
	for _, query := range queries {
		if _, err := fmt.Fprintln(w, query.Explain()); err != nil {
			return err
		}
	}
	_, err = fmt.Fprintln(w)
	return err
}

// run executes the full pg_exporter CLI lifecycle and returns a process exit code.
func run(args []string, stdout, stderr io.Writer) int {
	cfg, exitCode, handled, err := parseCLIArgs(args, stderr)
	if handled || err != nil {
		return exitCode
	}

	Logger = configureLogger(cfg.logLevel, cfg.logFormat)
	logDebugf("init pg_exporter, configPath=%v constLabels=%v disableCache=%v autoDiscovery=%v excludeDatabase=%v includeDatabase=%v connectTimeout=%vms webConfig=%v metricPath=%v",
		cfg.configPath, cfg.constLabels, cfg.disableCache, cfg.autoDiscovery, cfg.excludeDatabase, cfg.includeDatabase, cfg.connectTimeout, *cfg.webConfig.WebListenAddresses, cfg.metricPath)

	if err := cfg.resolve(os.Getenv, os.ReadFile, os.Stat); err != nil {
		logErrorf("%s", err.Error())
		return 1
	}
	clearLibPQEnvironment()

	if cfg.dryRun {
		if err := renderDryRun(cfg.configPath, stdout); err != nil {
			logErrorf("%s", err.Error())
			return 1
		}
		return 0
	}
	if cfg.configPath == "" {
		logErrorf("no valid config path, exit")
		return 1
	}
	if len(*cfg.webConfig.WebListenAddresses) == 0 {
		logErrorf("invalid listen address: %v", *cfg.webConfig.WebListenAddresses)
		return 1
	}
	listenAddr := (*cfg.webConfig.WebListenAddresses)[0]
	if err := validateTelemetryPath(cfg.metricPath); err != nil {
		logErrorf("%v", err)
		return 1
	}

	exp, err := NewExporter(cfg.pgURL, cfg.exporterOpts()...)
	if err != nil {
		logErrorf("fail creating pg_exporter: %s", err.Error())
		return 2
	}
	defer exp.Close()

	if cfg.explainOnly {
		exp.server.Plan()
		_, _ = fmt.Fprintln(stdout, exp.Explain())
		return 0
	}

	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, reloadSignals...)
	defer func() {
		signal.Stop(sigs)
		close(sigs)
	}()
	go func() {
		for sig := range sigs {
			logInfof("%v received, reloading", sig)
			if err := exp.Reload(); err != nil {
				logErrorf("reload failed: %s", err.Error())
			}
		}
	}()

	mux := http.NewServeMux()
	metrics := promhttp.InstrumentMetricHandler(
		prometheus.DefaultRegisterer,
		newMetricsHandler(exp, prometheus.DefaultGatherer),
	)
	registerHTTPRoutes(mux, exp, cfg.metricPath, metrics)

	logInfof("pg_exporter for %s start, listen on %s%s", ShadowPGURL(cfg.pgURL), listenAddr, cfg.metricPath)

	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      httpWriteTimeout,
		IdleTimeout:       2 * time.Minute,
	}
	if err := web.ListenAndServe(srv, cfg.webConfig, Logger); err != nil {
		logErrorf("http server failed: %s", err.Error())
		return 1
	}
	return 0
}

// Run parses arguments, constructs the Exporter, and serves HTTP endpoints.
func Run() {
	if code := run(os.Args[1:], os.Stdout, os.Stderr); code != 0 {
		os.Exit(code)
	}
}
