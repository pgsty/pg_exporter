package exporter

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

const peripheralScrapeConcurrency = 4

// collectionLock is a zero-value-ready mutex with cancelable acquisition for
// HTTP callers. Collection, reload, and close serialize through the same lock.
type collectionLock struct {
	once  sync.Once
	token chan struct{}
}

func (l *collectionLock) Lock() {
	_ = l.LockContext(context.Background())
}

func (l *collectionLock) LockContext(ctx context.Context) error {
	l.once.Do(func() { l.token = make(chan struct{}, 1) })
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case l.token <- struct{}{}:
		if err := ctx.Err(); err != nil {
			l.Unlock()
			return err
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (l *collectionLock) Unlock() { <-l.token }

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
	serverFactory   func(string, ...ServerOpt) *Server // builds primary and discovered servers; nil means NewServer

	// runtime state (strict lock order: reloadMu -> lock -> sLock -> server.lock)
	reloadMu    sync.Mutex         // serializes Reload config reads and swaps without blocking scrapes during I/O
	lock        collectionLock     // serializes collection, reload, and close
	closed      bool               // set under lock and sLock during Close; prevents post-close scrapes/spawns
	server      *Server            // primary server
	sLock       sync.RWMutex       // guards closed, peripheral servers map, and queries reference
	servers     map[string]*Server // auto-discovered peripheral databases
	queries     map[string]*Query
	closingWG   sync.WaitGroup // tracks async close of removed/replaced peripheral servers
	scrapeBegin time.Time
	scrapeDone  time.Time
	metrics     *internalMetrics
	health      healthMonitor
}

/* ================ Health State ================ */

func (e *Exporter) Up() bool       { return e.health.up() }
func (e *Exporter) Recovery() bool { return e.health.recovery() }
func (e *Exporter) Status() string { return e.health.text() }

func (e *Exporter) updateHealthStateFromServer() {
	if e.server == nil {
		e.health.reset()
		return
	}
	e.server.lock.RLock()
	up, recovery := e.server.UP, e.server.Recovery
	e.server.lock.RUnlock()
	e.health.set(up, recovery, false)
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

// collect requires e.lock. HTTP scrapers share the active round's context.
func (e *Exporter) collect(ctx context.Context, ch chan<- prometheus.Metric) {
	if e == nil || e.closed || e.server == nil || ctx.Err() != nil {
		return
	}
	emitIntro := !e.disableIntro && e.metrics != nil
	if emitIntro {
		e.metrics.scrapeTotalCount.Add(1)
	}

	e.scrapeBegin = time.Now()
	s := e.server
	if precheckErr := s.collect(ctx, ch); ctx.Err() == nil && !instanceUnavailable(precheckErr) {
		e.collectPeripheralServers(ctx, ch)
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

// collectPeripheralServers scrapes auto-discovered databases with bounded
// concurrency. Each peripheral Server owns its own single-connection pool and
// lock, so parallel passes never contend with the primary pool or health probe.
func (e *Exporter) collectPeripheralServers(ctx context.Context, ch chan<- prometheus.Metric) {
	servers := e.IterateServer()
	if len(servers) == 0 || ctx.Err() != nil {
		return
	}
	if len(servers) == 1 {
		if servers[0] != nil {
			_ = servers[0].collect(ctx, ch)
		}
		return
	}

	workCh := make(chan *Server, len(servers))
	for _, srv := range servers {
		if srv != nil {
			workCh <- srv
		}
	}
	close(workCh)
	n := len(workCh)
	if n == 0 {
		return
	}

	workers := min(n, peripheralScrapeConcurrency)
	var wg sync.WaitGroup
	wg.Add(workers)
	for range workers {
		go func() {
			defer wg.Done()
			for srv := range workCh {
				if ctx.Err() != nil {
					return
				}
				_ = srv.collect(ctx, ch)
			}
		}()
	}
	wg.Wait()
}

func (e *Exporter) Explain() string {
	if e == nil || e.server == nil {
		return ""
	}
	return e.server.Explain()
}

func (e *Exporter) Stat() string {
	logDebugf("stats invoked")
	if e == nil || e.server == nil {
		return ""
	}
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
	if err := e.validateBuiltInFamilies(queries); err != nil {
		return err
	}

	e.lock.Lock()
	defer e.lock.Unlock()
	if e.closed {
		return errors.New("exporter closed")
	}

	e.sLock.Lock()
	e.queries = queries
	e.sLock.Unlock()

	for _, s := range e.allServers() {
		if s != nil {
			s.ResetQueries(queries)
		}
	}
	logInfof("server reloaded, %d queries applied", len(queries))
	return nil
}

// Close stops background probing, closes all database pools, and waits for any
// asynchronous peripheral server teardowns to finish.
func (e *Exporter) Close() {
	e.health.stop()

	e.lock.Lock()
	defer e.lock.Unlock()

	e.sLock.Lock()
	e.closed = true
	toClose := e.serversSnapshotLocked()
	e.servers = nil
	e.sLock.Unlock()

	if e.server != nil {
		toClose = append(toClose, e.server)
	}
	for _, srv := range toClose {
		if srv == nil {
			continue
		}
		if err := srv.Close(); err != nil {
			logErrorf("fail closing server %s: %s", srv.Name(), err.Error())
		}
	}
	// Safe under e.lock: closed==true blocks new closingWG.Add calls, and async
	// closers only touch detached servers (never e.lock or e.sLock).
	e.closingWG.Wait()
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
	e.health.reset()
}

// A query may share names with another version or role branch, but the
// built-in families of this target are reserved across all such branches.
func (e *Exporter) validateBuiltInFamilies(queries map[string]*Query) error {
	if e.disableIntro || e.metrics == nil {
		return nil
	}
	for _, branch := range slices.Sorted(maps.Keys(queries)) {
		q := queries[branch]
		if q.Skip || q.HasTag("pgbouncer") != e.pgbouncerMode {
			continue
		}
		for _, key := range q.MetricNames {
			column := q.Columns[key]
			name := q.MetricFullName(column)
			families := []string{name}
			if column.IsHistogram() {
				families = histogramFamilyNames(name)
			}
			for _, family := range families {
				if e.metrics.families[family] {
					return fmt.Errorf("query %q conflicts with built-in metric %q", branch, family)
				}
			}
		}
	}
	return nil
}

/* ================ Auto-Discovery ================ */

// OnDatabaseChange spawns or tears down peripheral database Servers when the
// primary cluster's database list changes. Called without primary Server.lock
// held; callers serialize invocations (see takePendingDBChangesLocked).
func (e *Exporter) OnDatabaseChange(change map[string]bool) {
	names := make([]string, 0, len(change))
	for dbname := range change {
		names = append(names, dbname)
	}
	slices.Sort(names)

	var primaryDB string
	if e.server != nil {
		primaryDB = e.server.databaseName()
	}

	for _, dbname := range names {
		add := change[dbname]
		verb := "del"
		if add {
			verb = "add"
		}
		if primaryDB != "" && dbname == primaryDB {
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
	if newDSN == "" {
		logErrorf("skip auto-discovery for database %s: invalid base DSN", dbname)
		return
	}
	logInfof("spawn new server for database %s : %s", dbname, ShadowPGURL(newDSN))

	var (
		old       *Server
		installed bool
	)
	func() {
		e.sLock.Lock()
		defer e.sLock.Unlock()
		if e.closed {
			return
		}
		if e.servers == nil {
			e.servers = make(map[string]*Server)
		}
		queries := e.queries
		factory := e.serverFactory
		if factory == nil {
			factory = NewServer
		}
		newServer := factory(
			newDSN,
			WithQueries(queries),
			WithConstLabel(e.constLabels),
			WithCachePolicy(e.disableCache),
			WithServerTags(e.tags),
			WithServerConnectTimeout(e.connectTimeout),
			withForked(true),
		)

		old = e.servers[dbname]
		e.servers[dbname] = newServer
		if old != nil {
			e.closingWG.Add(1)
		}
		installed = true
	}()
	if !installed {
		return
	}
	if old != nil {
		e.closeServerAsync(dbname, old, "replaced")
	}
	logInfof("database %s is installed due to auto-discovery", dbname)
}

// RemoveServer unregisters and asynchronously closes a dropped database Server.
func (e *Exporter) RemoveServer(dbname string) {
	var (
		srv     *Server
		ok      bool
		removed bool
	)
	func() {
		e.sLock.Lock()
		defer e.sLock.Unlock()
		if e.closed {
			return
		}
		srv, ok = e.servers[dbname]
		if ok {
			delete(e.servers, dbname)
			if srv != nil {
				e.closingWG.Add(1)
			}
		}
		removed = true
	}()
	if !removed {
		return
	}

	if ok && srv != nil {
		e.closeServerAsync(dbname, srv, "removed")
	}
	logWarnf("database %s is removed due to auto-discovery", dbname)
}

// closeServerAsync assumes the caller has already called e.closingWG.Add(1) under sLock.
func (e *Exporter) closeServerAsync(dbname string, srv *Server, action string) {
	go func() {
		defer e.closingWG.Done()
		srv.lock.Lock()
		defer srv.lock.Unlock()
		if err := srv.Close(); err != nil {
			logErrorf("fail closing %s database server %s: %s", action, dbname, err.Error())
		}
	}()
}

func (e *Exporter) serversSnapshotLocked() []*Server {
	if len(e.servers) == 0 {
		return nil
	}
	names := make([]string, 0, len(e.servers))
	for dbname := range e.servers {
		names = append(names, dbname)
	}
	slices.Sort(names)

	res := make([]*Server, 0, len(names))
	for _, dbname := range names {
		res = append(res, e.servers[dbname])
	}
	return res
}

// IterateServer returns a snapshot slice of peripheral auto-discovered servers
// ordered deterministically by database name.
func (e *Exporter) IterateServer() []*Server {
	e.sLock.RLock()
	defer e.sLock.RUnlock()
	return e.serversSnapshotLocked()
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
		dsn:           dsn,
		servers:       make(map[string]*Server),
		serverFactory: serverFactory,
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
		queries, err := loadConfigReader(e.configReader)
		if err != nil {
			return nil, err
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
	e.pgbouncerMode = e.server.PgbouncerMode
	e.setupInternalMetrics()
	if err := e.validateBuiltInFamilies(e.queries); err != nil {
		return nil, err
	}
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

	e.health.probeTimeout = e.server.GetConnectTimeout()
	e.updateHealthStateFromServer()
	e.health.start(e.server.probeHealthContext)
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
