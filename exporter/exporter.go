package exporter

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

const (
	healthStatusUnknown int32 = iota
	healthStatusDown
	healthStatusStarting
	healthStatusPrimary
	healthStatusReplica
)

// Exporter coordinates scraping, auto-discovery, configuration reload, and
// independent health probing across a primary target and discovered databases.
type Exporter struct {
	// configuration from ExporterOpt
	dsn             string
	configPath      string
	configReader    io.Reader
	disableCache    bool
	disableIntro    bool
	autoDiscovery   bool
	pgbouncerMode   bool
	failFast        bool
	excludeDatabase map[string]bool
	includeDatabase map[string]bool
	constLabels     prometheus.Labels
	tags            []string
	namespace       string
	connectTimeout  int

	// runtime state
	reloadMu    sync.Mutex         // serializes Reload config reads and swaps without blocking scrapes during I/O
	lock        collectionLock     // serializes collection, reload, and close
	server      *Server            // primary server
	sLock       sync.RWMutex       // guards peripheral servers map
	servers     map[string]*Server // auto-discovered peripheral databases
	queries     map[string]*Query
	scrapeBegin time.Time
	scrapeDone  time.Time
	metrics     *internalMetrics

	// lock-free health snapshot published only by serialized probes after startup
	healthStatus    atomic.Int32
	healthProbeLock sync.Mutex
	healthLoopLock  sync.Mutex
	healthLoopStop  chan struct{}
	healthLoopDone  chan struct{}
}

/* ================ Health State & Probe Loop ================ */

func (e *Exporter) Up() bool {
	status := e.healthStatus.Load()
	return status == healthStatusPrimary || status == healthStatusReplica
}

func (e *Exporter) Recovery() bool {
	return e.healthStatus.Load() == healthStatusReplica
}

func (e *Exporter) Status() string {
	return healthStatusText(e.healthStatus.Load())
}

func healthStatusText(status int32) string {
	switch status {
	case healthStatusPrimary:
		return "primary"
	case healthStatusReplica:
		return "replica"
	case healthStatusStarting:
		return "starting"
	case healthStatusDown:
		return "down"
	default:
		return "unknown"
	}
}

func (e *Exporter) updateHealthState(up, recovery bool) {
	e.updateHealthStateWithStartup(up, recovery, false)
}

func (e *Exporter) updateHealthStateWithStartup(up, recovery, starting bool) {
	status := healthStatusDown
	if starting {
		status = healthStatusStarting
	} else if up {
		status = healthStatusPrimary
		if recovery {
			status = healthStatusReplica
		}
	}
	e.healthStatus.Store(status)
}

func (e *Exporter) updateHealthStateFromServer() {
	if e.server == nil {
		e.healthStatus.Store(healthStatusUnknown)
		return
	}
	e.server.lock.RLock()
	up, recovery := e.server.UP, e.server.Recovery
	e.server.lock.RUnlock()
	e.updateHealthState(up, recovery)
}

func (e *Exporter) probeAndUpdateHealthState() error {
	e.healthProbeLock.Lock()
	defer e.healthProbeLock.Unlock()
	if e.server == nil {
		e.healthStatus.Store(healthStatusUnknown)
		return errors.New("primary server is nil")
	}
	up, recovery, starting, err := e.server.ProbeHealth()
	e.updateHealthStateWithStartup(up, recovery, starting)
	return err
}

func (e *Exporter) startHealthLoop() {
	e.healthLoopLock.Lock()
	if e.healthLoopStop != nil {
		e.healthLoopLock.Unlock()
		return
	}
	stopCh, doneCh := make(chan struct{}), make(chan struct{})
	e.healthLoopStop, e.healthLoopDone = stopCh, doneCh
	e.healthLoopLock.Unlock()

	go func() {
		defer close(doneCh)
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()

		// Decoupled 1s probe loop: HTTP health checks stay lock-free and never
		// wait on slow or failing /metrics scrapes.
		_ = e.probeAndUpdateHealthState()
		for {
			select {
			case <-stopCh:
				return
			case <-ticker.C:
				_ = e.probeAndUpdateHealthState()
			}
		}
	}()
}

func (e *Exporter) stopHealthLoop() {
	e.healthLoopLock.Lock()
	stopCh, doneCh := e.healthLoopStop, e.healthLoopDone
	e.healthLoopStop, e.healthLoopDone = nil, nil
	e.healthLoopLock.Unlock()

	if stopCh == nil {
		return
	}
	close(stopCh)
	if doneCh != nil {
		<-doneCh
	}
}

/* ================ Collection & Lifecycle ================ */

// Describe implements prometheus.Collector. Emits nothing so Prometheus treats
// this dynamic exporter (reloads, auto-discovered DBs) as an unchecked collector.
func (e *Exporter) Describe(chan<- *prometheus.Desc) {}

// Collect implements prometheus.Collector.
func (e *Exporter) Collect(ch chan<- prometheus.Metric) {
	e.lock.Lock()
	defer e.lock.Unlock()
	e.collect(context.Background(), ch)
}

// collect requires e.lock. HTTP callers pass their request context.
func (e *Exporter) collect(ctx context.Context, ch chan<- prometheus.Metric) {
	if ctx.Err() != nil {
		return
	}
	emitIntro := !e.disableIntro && e.metrics != nil
	if emitIntro {
		e.metrics.scrapeTotalCount.Add(1)
	}

	e.scrapeBegin = time.Now()
	s := e.server
	s.collect(ctx, ch)
	for _, srv := range e.IterateServer() {
		if ctx.Err() != nil {
			break
		}
		srv.collect(ctx, ch)
	}
	e.scrapeDone = time.Now()

	if !emitIntro {
		return
	}
	s.lock.RLock()
	version, up, recovery, interrupted := s.Version, s.UP, s.Recovery, s.interrupted
	s.lock.RUnlock()

	// Only probes publish HTTP health after startup; scrapes update Prometheus metrics only.
	e.metrics.recordScrape(e.scrapeBegin, e.scrapeDone, version, up, recovery, interrupted, s.Uptime())
	e.metrics.collect(ch, e.allServers())
}

func (e *Exporter) Explain() string { return e.server.Explain() }

func (e *Exporter) Stat() string {
	logDebugf("stats invoked")
	return e.server.Stat()
}

// Reload re-reads queries from configPath and invalidates server plans in place.
func (e *Exporter) Reload() error {
	e.reloadMu.Lock()
	defer e.reloadMu.Unlock()

	logDebugf("reload request received, reloading configuration")
	if e.configPath == "" {
		return fmt.Errorf("no valid config path")
	}
	queries, err := LoadConfig(e.configPath)
	if err != nil {
		return fmt.Errorf("fail loading config %s: %w", e.configPath, err)
	}
	if err := validateConstLabelConflicts(e.constLabels, queries, e.disableIntro); err != nil {
		return fmt.Errorf("invalid configuration with current constant labels: %w", err)
	}

	e.lock.Lock()
	defer e.lock.Unlock()

	e.queries = queries
	for _, s := range e.allServers() {
		if s != nil {
			s.ResetQueries(queries)
		}
	}
	logInfof("server reloaded, %d queries applied", len(queries))
	return nil
}

// Close stops background probing and closes all database pools.
func (e *Exporter) Close() {
	e.stopHealthLoop()
	e.lock.Lock()
	defer e.lock.Unlock()

	for _, srv := range e.allServers() {
		if srv == nil {
			continue
		}
		if err := srv.Close(); err != nil {
			logErrorf("fail closing server %s: %s", srv.Name(), err.Error())
		}
	}
	logInfof("pg exporter closed")
}

func (e *Exporter) setupInternalMetrics() {
	if e.namespace == "" {
		if e.pgbouncerMode {
			e.namespace = "pgbouncer"
		} else {
			e.namespace = "pg"
		}
	}
	e.metrics = newInternalMetrics(e.namespace, e.constLabels)
	e.healthStatus.Store(healthStatusUnknown)
}

/* ================ Auto-Discovery ================ */

// OnDatabaseChange spawns or tears down peripheral database Servers when the
// primary cluster's database list changes.
func (e *Exporter) OnDatabaseChange(change map[string]bool) {
	for dbname, add := range change {
		verb := "del"
		if add {
			verb = "add"
		}
		if dbname == e.server.Database {
			continue
		}
		if e.excludeDatabase[dbname] {
			logInfof("skip database change: %v %v according to excluded database list", verb, dbname)
			continue
		}
		if len(e.includeDatabase) > 0 && !e.includeDatabase[dbname] {
			logInfof("skip database change: %v %v according to not in include database list", verb, dbname)
			continue
		}
		if add {
			e.CreateServer(dbname)
		} else {
			e.RemoveServer(dbname)
		}
	}
}

// CreateServer registers a forked Server for an auto-discovered database.
func (e *Exporter) CreateServer(dbname string) {
	newDSN := ReplaceDatname(e.dsn, dbname)
	logInfof("spawn new server for database %s : %s", dbname, ShadowPGURL(newDSN))
	newServer := NewServer(
		newDSN,
		WithQueries(e.queries),
		WithConstLabel(e.constLabels),
		WithCachePolicy(e.disableCache),
		WithServerTags(e.tags),
		WithServerConnectTimeout(e.connectTimeout),
	)
	newServer.Forked = true

	e.sLock.Lock()
	old := e.servers[dbname]
	e.servers[dbname] = newServer
	logInfof("database %s is installed due to auto-discovery", dbname)
	e.sLock.Unlock()

	if old != nil {
		closeServerAsync(dbname, old, "replaced")
	}
}

// RemoveServer unregisters and asynchronously closes a dropped database Server.
func (e *Exporter) RemoveServer(dbname string) {
	e.sLock.Lock()
	srv, ok := e.servers[dbname]
	if ok {
		delete(e.servers, dbname)
	}
	e.sLock.Unlock()

	if ok && srv != nil {
		closeServerAsync(dbname, srv, "removed")
	}
	logWarnf("database %s is removed due to auto-discovery", dbname)
}

func closeServerAsync(dbname string, srv *Server, action string) {
	go func() {
		srv.lock.Lock()
		defer srv.lock.Unlock()
		if err := srv.Close(); err != nil {
			logErrorf("fail closing %s database server %s: %s", action, dbname, err.Error())
		}
	}()
}

// IterateServer returns a snapshot slice of peripheral auto-discovered servers.
func (e *Exporter) IterateServer() []*Server {
	e.sLock.RLock()
	defer e.sLock.RUnlock()
	if len(e.servers) == 0 {
		return nil
	}
	res := make([]*Server, 0, len(e.servers))
	for _, srv := range e.servers {
		res = append(res, srv)
	}
	return res
}

func (e *Exporter) allServers() []*Server {
	servers := e.IterateServer()
	if e.server != nil {
		servers = append(servers, e.server)
	}
	return servers
}

/* ================ Construction & Options ================ */

// NewExporter constructs an Exporter for the given PostgreSQL/PgBouncer DSN.
func NewExporter(dsn string, opts ...ExporterOpt) (*Exporter, error) {
	return newExporterWithServerFactory(dsn, NewServer, opts...)
}

func newExporterWithServerFactory(dsn string, serverFactory func(string, ...ServerOpt) *Server, opts ...ExporterOpt) (*Exporter, error) {
	e := &Exporter{
		dsn:     dsn,
		servers: make(map[string]*Server),
	}
	for _, opt := range opts {
		opt(e)
	}
	if e.configPath != "" && e.configReader != nil {
		return nil, errors.New("exporter configPath and configReader options are mutually exclusive")
	}
	if e.configPath != "" {
		queries, err := LoadConfig(e.configPath)
		if err != nil {
			return nil, fmt.Errorf("fail loading config file %s: %w", e.configPath, err)
		}
		e.queries = queries
	}
	if e.configReader != nil {
		b, err := io.ReadAll(e.configReader)
		if err != nil {
			return nil, fmt.Errorf("fail reading config file: %w", err)
		}
		queries, err := ParseConfig(b)
		if err != nil {
			return nil, fmt.Errorf("fail parsing config file: %w", err)
		}
		if err := FinalizeQueries(queries, "<reader>"); err != nil {
			return nil, fmt.Errorf("fail finalizing config: %w", err)
		}
		e.queries = queries
	}
	if e.namespace != "" {
		if err := validatePromMetricName(e.namespace + "_up"); err != nil {
			return nil, fmt.Errorf("invalid metric namespace %q: %w", e.namespace, err)
		}
	}
	if err := validateConstLabelConflicts(e.constLabels, e.queries, e.disableIntro); err != nil {
		return nil, fmt.Errorf("invalid constant labels: %w", err)
	}

	logDebugf("exporter init with %d queries", len(e.queries))
	e.server = serverFactory(
		dsn,
		WithQueries(e.queries),
		WithConstLabel(e.constLabels),
		WithCachePolicy(e.disableCache),
		WithServerTags(e.tags),
		WithServerConnectTimeout(e.connectTimeout),
	)
	if e.autoDiscovery {
		logInfof("auto discovery is enabled, excludeDatabase=%v, includeDatabase=%v", e.excludeDatabase, e.includeDatabase)
		e.server.onDatabaseChange = e.OnDatabaseChange
	}

	logDebugf("check primary server connectivity")
	if err := e.server.Check(); err != nil {
		if e.failFast {
			if closeErr := e.server.Close(); closeErr != nil {
				logErrorf("fail closing primary server after connectivity check failure: %s", closeErr.Error())
			}
			return nil, fmt.Errorf("fail connecting to primary server: %w", err)
		}
		logErrorf("fail connecting to primary server: %s (startup will continue)", err.Error())
	}

	e.pgbouncerMode = e.server.PgbouncerMode
	e.setupInternalMetrics()
	e.updateHealthStateFromServer()
	e.startHealthLoop()
	return e, nil
}

// ExporterOpt configures an Exporter.
type ExporterOpt func(*Exporter)

func WithConfig(configPath string) ExporterOpt {
	return func(e *Exporter) { e.configPath = configPath }
}
func WithConfigReader(reader io.Reader) ExporterOpt {
	return func(e *Exporter) { e.configReader = reader }
}
func WithConstLabels(s string) ExporterOpt {
	return func(e *Exporter) { e.constLabels = parseConstLabels(s) }
}
func WithCacheDisabled(v bool) ExporterOpt { return func(e *Exporter) { e.disableCache = v } }
func WithIntroDisabled(v bool) ExporterOpt { return func(e *Exporter) { e.disableIntro = v } }
func WithFailFast(v bool) ExporterOpt      { return func(e *Exporter) { e.failFast = v } }
func WithNamespace(namespace string) ExporterOpt {
	return func(e *Exporter) { e.namespace = namespace }
}
func WithTags(tags string) ExporterOpt        { return func(e *Exporter) { e.tags = parseCSV(tags) } }
func WithAutoDiscovery(flag bool) ExporterOpt { return func(e *Exporter) { e.autoDiscovery = flag } }
func WithExcludeDatabase(s string) ExporterOpt {
	return func(e *Exporter) { e.excludeDatabase = parseCSVSet(s) }
}
func WithIncludeDatabase(s string) ExporterOpt {
	return func(e *Exporter) { e.includeDatabase = parseCSVSet(s) }
}
func WithConnectTimeout(timeout int) ExporterOpt {
	return func(e *Exporter) { e.connectTimeout = timeout }
}
