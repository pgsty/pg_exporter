package exporter

import (
	"fmt"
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

var (
	defaultPGURL = "postgresql:///?sslmode=disable"
	Logger       = slog.Default()
)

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

// DryRun loads and prints all configured queries sorted by priority.
func DryRun() {
	configs, err := LoadConfig(*configPath)
	if err != nil {
		logFatalf("fail loading config %s, %v", *configPath, err)
	}

	queries := make([]*Query, 0, len(configs))
	for _, query := range configs {
		queries = append(queries, query)
	}
	sort.Slice(queries, func(i, j int) bool {
		return queries[i].Priority < queries[j].Priority
	})
	for _, query := range queries {
		fmt.Println(query.Explain())
	}
	fmt.Println()
	os.Exit(0)
}

// Run parses arguments, constructs the Exporter, and serves HTTP endpoints.
func Run() {
	ParseArgs()
	clearLibPQEnvironment()

	if *dryRun {
		DryRun()
	}
	if *configPath == "" {
		logFatalf("no valid config path, exit")
	}
	if len(*webConfig.WebListenAddresses) == 0 {
		logFatalf("invalid listen address: %v", *webConfig.WebListenAddresses)
	}
	listenAddr := (*webConfig.WebListenAddresses)[0]
	if err := validateTelemetryPath(*metricPath); err != nil {
		logFatalf("%v", err)
	}

	exp, err := NewExporter(
		*pgURL,
		WithConfig(*configPath),
		WithConstLabels(*constLabels),
		WithCacheDisabled(*disableCache),
		WithIntroDisabled(*disableIntro),
		WithFailFast(*failFast),
		WithNamespace(*exporterNamespace),
		WithAutoDiscovery(*autoDiscovery),
		WithExcludeDatabase(*excludeDatabase),
		WithIncludeDatabase(*includeDatabase),
		WithTags(*serverTags),
		WithConnectTimeout(*connectTimeout),
	)
	if err != nil {
		logErrorf("fail creating pg_exporter: %s", err.Error())
		os.Exit(2)
	}

	if *explainOnly {
		exp.server.Plan()
		fmt.Println(exp.Explain())
		os.Exit(0)
	}
	defer exp.Close()

	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, reloadSignals...)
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
	registerHTTPRoutes(mux, exp, *metricPath, metrics)

	logInfof("pg_exporter for %s start, listen on %s%s", ShadowPGURL(*pgURL), listenAddr, *metricPath)

	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      httpWriteTimeout,
		IdleTimeout:       2 * time.Minute,
	}
	if err := web.ListenAndServe(srv, webConfig, Logger); err != nil {
		logFatalf("http server failed: %s", err.Error())
	}
}
