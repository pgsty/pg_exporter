package exporter

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"hash/fnv"
	"maps"
	"net"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lib/pq"
	"github.com/prometheus/client_golang/prometheus"
)

const (
	connMaxLifeTime            = 10 * time.Minute
	connMaxLifeTimeJitter      = 2 * time.Minute
	pgSQLStateCannotConnectNow = "57P03"
)

var semverRe = regexp.MustCompile(`(\d+)\.(\d+)(?:\.(\d+)|\s*$)`)

type queryStat struct {
	cacheTTL           float64
	totalCount         float64
	hitCount           float64
	errorCount         float64
	predicateSkipCount float64
	metricCount        float64
	duration           float64
	hasPredicate       bool
}

type namedQueryStat struct {
	name string
	queryStat
}

type serverStatsSnapshot struct {
	datname      string
	scrapeDur    float64
	totalSeconds float64
	totalCount   float64
	errorCount   float64
	queries      []namedQueryStat
}

// Server represents a PostgreSQL or PgBouncer target connection along with its
// discovered facts, planned collectors, and per-scrape statistics.
type Server struct {
	db     *sql.DB      // database pool; access through dbMu when outside scrape lock
	dsn    string       // data source name
	lock   sync.RWMutex // serializes scrapes, prechecks, planning, and stat resets
	dbMu   sync.RWMutex // guards db initialization/close and closed flag; never held during SQL
	closed bool         // set under dbMu during Close; blocks post-close pool creation
	err    error        // last scrape error
	// interrupted reports that the last pass ended due to request cancellation
	// or budget exhaustion rather than a target failure.
	interrupted bool

	// PgBouncer before 1.12 delivers SHOW VERSION via a NOTICE message.
	noticeMu   sync.Mutex
	lastNotice string

	// hooks
	beforeScrape     func(context.Context, *Server) error
	onDatabaseChange func(change map[string]bool)
	pendingDBChanges map[string]bool

	// target metadata gathered by precheck
	UP          bool
	Recovery    bool
	Version     int
	Database    string
	databaseOID uint32
	Username    string
	Databases   map[string]bool
	Namespaces  map[string]bool
	Extensions  map[string]bool

	// runtime options
	Tags           []string
	PgbouncerMode  bool
	DisableCache   bool
	Forked         bool // true for auto-discovered peripheral databases (skips cluster queries)
	Planned        bool
	MaxConn        int // pool capacity, finalized at first use
	ConnectTimeout int // precheck/probe timeout in ms

	// query planning
	Collectors []*Collector
	queries    map[string]*Query
	labels     prometheus.Labels

	// internal stats
	serverInit  time.Time
	scrapeBegin time.Time
	scrapeDone  time.Time
	errorCount  float64 // cumulative fatal scrape failures
	totalCount  float64
	totalTime   float64
	queryStats  map[string]*queryStat
}

func (s *Server) GetConnectTimeout() time.Duration {
	if s.ConnectTimeout <= 0 {
		return 100 * time.Millisecond
	}
	return time.Duration(s.ConnectTimeout) * time.Millisecond
}

func (s *Server) databaseName() string {
	s.lock.RLock()
	defer s.lock.RUnlock()
	return s.Database
}

func (s *Server) collectorScrapeParams() (scrapeBegin time.Time, disableCache bool, datname string) {
	s.lock.RLock()
	defer s.lock.RUnlock()
	return s.scrapeBegin, s.DisableCache, s.Database
}

// takePendingDBChangesLocked hands the database change set recorded by the
// precheck to Check/collect, which invoke the callback only after releasing
// s.lock. Change sets therefore apply in scrape order only because those
// callers are serialized: the startup Check runs before the Exporter is
// shared, and every later collect runs under Exporter.lock.
func (s *Server) takePendingDBChangesLocked() (map[string]bool, func(map[string]bool)) {
	changes := s.pendingDBChanges
	s.pendingDBChanges = nil
	return changes, s.onDatabaseChange
}

func (s *Server) nameLocked() string {
	if s.Database != "" {
		return s.Database
	}
	return ShadowPGURL(s.dsn)
}

// Name returns the connected database name or the redacted DSN as fallback.
func (s *Server) Name() string {
	s.lock.RLock()
	defer s.lock.RUnlock()
	return s.nameLocked()
}

func (s *Server) Error() error {
	s.lock.RLock()
	defer s.lock.RUnlock()
	return s.err
}

func (s *Server) currentDB() *sql.DB {
	s.dbMu.RLock()
	db := s.db
	s.dbMu.RUnlock()
	return db
}

func (s *Server) queryContext(ctx context.Context, query string) (*sql.Rows, error) {
	db := s.currentDB()
	if db == nil {
		return nil, errors.New("database connection is not initialized")
	}
	return db.QueryContext(ctx, query)
}

// Close safely closes the underlying sql.DB connection pool if initialized and
// marks the server closed so later scrapes or checks cannot reopen a pool.
func (s *Server) Close() error {
	s.dbMu.Lock()
	s.closed = true
	db := s.db
	s.db = nil
	s.dbMu.Unlock()
	if db == nil {
		return nil
	}
	return db.Close()
}

// Check establishes the pool and runs the precheck hook under the scrape lock.
// Any database-discovery callbacks run after releasing s.lock so the documented
// Exporter -> Server lock hierarchy is never inverted.
func (s *Server) Check() error {
	var (
		err     error
		changes map[string]bool
		cb      func(map[string]bool)
	)
	func() {
		s.lock.Lock()
		defer s.lock.Unlock()
		err = s.beforeScrape(context.Background(), s)
		changes, cb = s.takePendingDBChangesLocked()
	}()
	if len(changes) > 0 && cb != nil {
		cb(changes)
	}
	return err
}

// ResetQueries replaces the server's query map and forces re-planning on the next scrape.
func (s *Server) ResetQueries(queries map[string]*Query) {
	s.lock.Lock()
	defer s.lock.Unlock()
	s.queries = queries
	s.Collectors = nil
	s.Planned = false
	s.resetStatsLocked()
}

// ProbeHealth performs a lightweight reachability and role probe without acquiring
// the scrape lock. It reports whether the database is reachable, in recovery, or
// starting up (SQLSTATE 57P03).
func (s *Server) ProbeHealth() (up, recovery, starting bool, err error) {
	return s.probeHealthContext(context.Background())
}

func (s *Server) probeHealthContext(parent context.Context) (up, recovery, starting bool, err error) {
	db := s.currentDB()
	if db == nil {
		return false, false, false, errors.New("database connection is not initialized")
	}

	ctx, cancel := context.WithTimeout(parent, s.GetConnectTimeout())
	defer cancel()

	if s.PgbouncerMode {
		// Do NOT use db.PingContext() for PgBouncer: lib/pq sends ";" which
		// PgBouncer rejects with an error log on every probe. SHOW VERSION may
		// respond via NOTICE only (sql.ErrNoRows), which still proves liveness.
		var dummy string
		if qerr := db.QueryRowContext(ctx, `SHOW VERSION;`).Scan(&dummy); qerr != nil && !errors.Is(qerr, sql.ErrNoRows) {
			return false, false, false, qerr
		}
		return true, false, false, nil
	}

	if err = db.QueryRowContext(ctx, `SELECT pg_catalog.pg_is_in_recovery();`).Scan(&recovery); err != nil {
		return false, false, isPostgresStartupError(err), err
	}
	return true, recovery, false, nil
}

func isPostgresStartupError(err error) bool {
	var pgErr *pq.Error
	return errors.As(err, &pgErr) && string(pgErr.Code) == pgSQLStateCannotConnectNow
}

// A failed dial or a server refusing connections affects databases sharing
// the endpoint. lib/pq joins failures for multi-host DSNs: a single host
// that answered with a database-specific error can still serve other DBs.
func instanceUnavailable(err error) bool {
	for ; err != nil; err = errors.Unwrap(err) {
		switch cause := err.(type) { //nolint:errorlint // Inspect each node. errors.As can match just one host in a joined error.
		case *net.OpError:
			return cause.Op == "dial"
		case *pq.Error:
			return cause.Code == pgSQLStateCannotConnectNow
		case interface{ Unwrap() []error }:
			causes := cause.Unwrap()
			for _, hostErr := range causes {
				if !instanceUnavailable(hostErr) {
					return false
				}
			}
			return len(causes) > 0
		}
	}
	return false
}

func (s *Server) poolCapacity() int {
	if s.Forked {
		return 1
	}
	if s.PgbouncerMode {
		return 2 // one serial scrape and one independent health probe
	}
	return 3
}

func (s *Server) connLifetime() time.Duration {
	if connMaxLifeTimeJitter <= 0 {
		return connMaxLifeTime
	}
	h := fnv.New64a()
	_, _ = h.Write([]byte(s.dsn))
	return connMaxLifeTime + time.Duration(h.Sum64()%uint64(connMaxLifeTimeJitter))
}

// initDB initializes the sql.DB pool lazily under dbMu. sql.OpenDB does not dial immediately.
func (s *Server) initDB() error {
	s.dbMu.Lock()
	defer s.dbMu.Unlock()
	if s.closed {
		return errors.New("server closed")
	}
	if s.db != nil {
		return nil
	}
	cfg, err := pq.NewConfig(s.dsn)
	if err != nil {
		return err
	}
	// Apply the default at startup for every PostgreSQL connection in the pool.
	if !s.PgbouncerMode && cfg.ApplicationName == "" {
		cfg.ApplicationName = "pg_exporter"
	}
	base, err := pq.NewConnectorConfig(cfg)
	if err != nil {
		return err
	}
	var connector driver.Connector = base
	maxConn := s.poolCapacity()
	if s.PgbouncerMode {
		connector = pq.ConnectorWithNoticeHandler(base, func(notice *pq.Error) {
			s.noticeMu.Lock()
			s.lastNotice = notice.Message
			s.noticeMu.Unlock()
		})
	}
	db := sql.OpenDB(connector)
	db.SetMaxIdleConns(maxConn)
	db.SetMaxOpenConns(maxConn)
	db.SetConnMaxLifetime(s.connLifetime())
	// Go callers can set Forked after NewServer and before the first check.
	if s.MaxConn != maxConn {
		s.MaxConn = maxConn
	}
	s.db = db
	return nil
}

func pgbouncerPrecheck(parent context.Context, s *Server) error {
	if err := s.initDB(); err != nil {
		s.UP = false
		return err
	}
	db := s.currentDB()
	if db == nil {
		s.UP = false
		return errors.New("database connection is not initialized")
	}

	s.noticeMu.Lock()
	s.lastNotice = ""
	s.noticeMu.Unlock()

	ctx, cancel := context.WithTimeout(parent, s.GetConnectTimeout())
	defer cancel()

	var versionStr string
	qerr := db.QueryRowContext(ctx, `SHOW VERSION;`).Scan(&versionStr)
	if qerr != nil && !errors.Is(qerr, sql.ErrNoRows) {
		s.UP = false
		return fmt.Errorf("fail fetching pgbouncer version: %w", qerr)
	}
	s.UP = true

	// SHOW VERSION can return the version in a row or a NOTICE.
	newVer := 0
	if qerr == nil {
		newVer = ParseSemver(versionStr)
	}
	if newVer == 0 {
		s.noticeMu.Lock()
		notice := s.lastNotice
		s.noticeMu.Unlock()
		if notice != "" {
			newVer = ParseSemver(notice)
		}
	}

	if newVer != 0 {
		if s.Version != newVer {
			logInfof("server [%s] pgbouncer version changed: from [%d] to [%d]", s.nameLocked(), s.Version, newVer)
			s.Planned = false
		}
		s.Version = newVer
	} else {
		logWarnf("server [%s] connected but failed to parse pgbouncer version (row=%q)", s.nameLocked(), versionStr)
	}
	return nil
}

// ParseSemver converts a PgBouncer version to an integer, treating an omitted patch as zero.
func ParseSemver(semverStr string) int {
	semver := semverRe.FindStringSubmatch(semverStr)
	logDebugf("parse pgbouncer semver string %s", semverStr)
	if len(semver) != 4 {
		return 0
	}
	major, err1 := strconv.Atoi(semver[1])
	minor, err2 := strconv.Atoi(semver[2])
	patch, err3 := strconv.Atoi(cmp.Or(semver[3], "0"))
	if err1 != nil || err2 != nil || err3 != nil {
		return 0
	}
	return major*10000 + minor*100 + patch
}

const postgresMetadataSQL = `SELECT pg_catalog.current_setting('server_version_num')::int, current_catalog, current_user, pg_catalog.pg_is_in_recovery(),
	(SELECT d.oid FROM pg_catalog.pg_database AS d WHERE d.datname = current_catalog) AS database_oid,
	(SELECT pg_catalog.array_agg(d.datname)::text[] AS databases FROM pg_catalog.pg_database d WHERE d.datallowconn AND NOT d.datistemplate),
	(SELECT pg_catalog.array_agg(n.nspname)::text[] AS namespaces FROM pg_catalog.pg_namespace n),
	(SELECT pg_catalog.array_agg(e.extname)::text[] AS extensions FROM pg_catalog.pg_extension e);`

const postgresForkedMetadataSQL = `SELECT pg_catalog.current_setting('server_version_num')::int, current_catalog, current_user, pg_catalog.pg_is_in_recovery(),
	(SELECT d.oid FROM pg_catalog.pg_database AS d WHERE d.datname = current_catalog) AS database_oid,
	(SELECT pg_catalog.array_agg(n.nspname)::text[] AS namespaces FROM pg_catalog.pg_namespace n),
	(SELECT pg_catalog.array_agg(e.extname)::text[] AS extensions FROM pg_catalog.pg_extension e);`

func postgresPrecheck(parent context.Context, s *Server) error {
	if err := s.initDB(); err != nil {
		s.UP = false
		return err
	}
	db := s.currentDB()
	if db == nil {
		s.UP = false
		return errors.New("database connection is not initialized")
	}

	var version int
	var recovery bool
	var databaseOID uint32
	var datname, username string
	var databases, namespaces, extensions []string
	discoverDatabases := !s.Forked || s.onDatabaseChange != nil

	ctx, cancel := context.WithTimeout(parent, s.GetConnectTimeout())
	defer cancel()
	var err error
	if discoverDatabases {
		err = db.QueryRowContext(ctx, postgresMetadataSQL).Scan(
			&version, &datname, &username, &recovery, &databaseOID, pq.Array(&databases), pq.Array(&namespaces), pq.Array(&extensions),
		)
	} else {
		err = db.QueryRowContext(ctx, postgresForkedMetadataSQL).Scan(
			&version, &datname, &username, &recovery, &databaseOID, pq.Array(&namespaces), pq.Array(&extensions),
		)
	}
	if err != nil {
		s.UP = false
		return fmt.Errorf("fail fetching server metadata: %w", err)
	}
	s.UP = true

	if s.Version != version {
		logInfof("server [%s] version changed: from [%d] to [%d]", s.nameLocked(), s.Version, version)
		s.Planned = false
	}
	s.Version = version
	if s.Recovery != recovery {
		logInfof("server [%s] recovery status changed: from [%v] to [%v]", s.nameLocked(), s.Recovery, recovery)
		s.Planned = false
	}
	s.Recovery = recovery
	if s.Username != username {
		s.Planned = false
	}
	s.Username = username
	if s.Database != datname {
		logInfof("server [%s] datname changed: from [%s] to [%s]", s.nameLocked(), s.Database, datname)
		s.Planned = false
	}
	s.Database = datname
	if s.databaseOID != databaseOID {
		s.databaseOID = databaseOID
		s.Planned = false
	}

	newNamespaces := sliceToSet(namespaces)
	newExtensions := sliceToSet(extensions)
	metadataChanged := !maps.Equal(s.Namespaces, newNamespaces) || !maps.Equal(s.Extensions, newExtensions)
	s.Namespaces, s.Extensions = newNamespaces, newExtensions
	if s.Planned && metadataChanged {
		s.Planned = s.planMatchesMetadataLocked()
	}

	if !discoverDatabases {
		s.Databases = map[string]bool{datname: true}
		return nil
	}

	if s.Databases == nil {
		s.Databases = make(map[string]bool, 1)
	}
	s.Databases[datname] = true

	newDBList := sliceToSet(databases)
	changes := make(map[string]bool)
	for dbname := range newDBList {
		if !s.Databases[dbname] {
			logDebugf("server [%s] found new database %s", s.nameLocked(), dbname)
			changes[dbname] = true
		}
	}
	for dbname := range s.Databases {
		if !newDBList[dbname] {
			logDebugf("server [%s] found vanished database %s", s.nameLocked(), dbname)
			changes[dbname] = false
		}
	}
	if len(changes) > 0 && s.onDatabaseChange != nil {
		logDebugf("server [%s] auto discovery database list change : %v", s.nameLocked(), changes)
		s.pendingDBChanges = changes
	}
	s.Databases = newDBList
	return nil
}

func sliceToSet(items []string) map[string]bool {
	set := make(map[string]bool, len(items))
	for _, item := range items {
		set[item] = true
	}
	return set
}

// Plan installs all queries compatible with the server's current facts,
// sorted deterministically by (Priority, Branch).
func (s *Server) Plan(queries ...*Query) {
	s.lock.Lock()
	defer s.lock.Unlock()
	s.planLocked(queries...)
}

// Query definitions identify branches even when they export the same metric name.
func (s *Server) planMatchesMetadataLocked() bool {
	installed := make(map[*Query]bool, len(s.Collectors))
	for _, collector := range s.Collectors {
		installed[collector.Query] = true
	}
	for _, query := range s.queries {
		if query == nil {
			continue
		}
		if eligible, _ := s.compatibleLocked(query); eligible != installed[query] {
			return false
		}
	}
	return true
}

func (s *Server) planLocked(queries ...*Query) {
	if len(queries) > 0 {
		newQueries := make(map[string]*Query, len(queries))
		for _, q := range queries {
			if q == nil {
				continue
			}
			key := q.Branch
			if key == "" {
				key = q.Name
			}
			newQueries[key] = q
		}
		s.queries = newQueries
	}

	instances := make([]*Collector, 0)
	var installedNames, discardedNames []string
	for name, query := range s.queries {
		if query == nil {
			continue
		}
		if ok, reason := s.compatibleLocked(query); ok {
			instances = append(instances, NewCollector(query, s))
			installedNames = append(installedNames, query.Branch)
		} else {
			discardedNames = append(discardedNames, query.Branch)
			logDebugf("query [%s].%s discarded because of %s", query.Name, name, reason)
		}
	}

	slices.SortFunc(instances, func(a, b *Collector) int {
		return compareQueryOrder(a.Query, b.Query)
	})
	slices.Sort(installedNames)
	slices.Sort(discardedNames)

	s.Collectors = instances
	s.resetStatsLocked()
	s.Planned = true
	logInfof("server [%s] planned with %d queries, %d installed, %d discarded, installed: %s , discarded: %s",
		s.nameLocked(), len(s.queries), len(installedNames), len(discardedNames), strings.Join(installedNames, ", "), strings.Join(discardedNames, ", "))
}

// ResetStats initializes fresh per-query statistics for all installed collectors.
func (s *Server) ResetStats() {
	s.lock.Lock()
	defer s.lock.Unlock()
	s.resetStatsLocked()
}

func (s *Server) resetStatsLocked() {
	s.queryStats = make(map[string]*queryStat, len(s.Collectors))
	for _, query := range s.Collectors {
		if existing := s.queryStats[query.Name]; existing != nil {
			existing.hasPredicate = existing.hasPredicate || len(query.PredicateQueries) > 0
			continue
		}
		s.queryStats[query.Name] = &queryStat{
			hasPredicate: len(query.PredicateQueries) > 0,
		}
	}
}

// snapshotStats returns a lock-free, deterministically ordered value copy of
// server and query statistics.
func (s *Server) snapshotStats() serverStatsSnapshot {
	s.lock.RLock()
	defer s.lock.RUnlock()

	snap := serverStatsSnapshot{
		datname:      s.Database,
		scrapeDur:    s.scrapeDone.Sub(s.scrapeBegin).Seconds(),
		totalSeconds: s.totalTime,
		totalCount:   s.totalCount,
		errorCount:   s.errorCount,
		queries:      make([]namedQueryStat, 0, len(s.queryStats)),
	}
	for name, st := range s.queryStats {
		snap.queries = append(snap.queries, namedQueryStat{name: name, queryStat: *st})
	}
	slices.SortFunc(snap.queries, func(a, b namedQueryStat) int {
		return cmp.Compare(a.name, b.name)
	})
	return snap
}

// Compatible reports whether query should run on this server given its version, mode, role, and tags.
func (s *Server) Compatible(query *Query) (bool, string) {
	s.lock.RLock()
	defer s.lock.RUnlock()
	return s.compatibleLocked(query)
}

func (s *Server) compatibleLocked(query *Query) (bool, string) {
	if query.Skip {
		return false, fmt.Sprintf("query %s is marked skip", query.Name)
	}
	if query.HasTag("pgbouncer") != s.PgbouncerMode {
		if s.PgbouncerMode {
			return false, fmt.Sprintf("pgbouncer server does not match normal postgres query %s", query.Name)
		}
		return false, fmt.Sprintf("pgbouncer query %s does not match normal postgres server", query.Name)
	}
	if s.Version != 0 {
		if query.MinVersion != 0 && s.Version < query.MinVersion {
			return false, fmt.Sprintf("server version %v lower than query min version %v", s.Version, query.MinVersion)
		}
		if query.MaxVersion != 0 && s.Version >= query.MaxVersion {
			return false, fmt.Sprintf("server version %v higher than query max version %v", s.Version, query.MaxVersion)
		}
	}

	serverName := s.nameLocked()
	for _, tag := range query.Tags {
		switch {
		case strings.HasPrefix(tag, "extension:"):
			if !s.Extensions[strings.TrimPrefix(tag, "extension:")] {
				return false, fmt.Sprintf("server [%s] does not have extension %s", serverName, tag)
			}
		case strings.HasPrefix(tag, "schema:"):
			if !s.Namespaces[strings.TrimPrefix(tag, "schema:")] {
				return false, fmt.Sprintf("server [%s] does not have schema %s", serverName, tag)
			}
		case strings.HasPrefix(tag, "dbname:"):
			if s.Database != strings.TrimPrefix(tag, "dbname:") {
				return false, fmt.Sprintf("server [%s] dbname %s does not match query tag %s", serverName, s.Database, tag)
			}
		case strings.HasPrefix(tag, "username:"):
			if s.Username != strings.TrimPrefix(tag, "username:") {
				return false, fmt.Sprintf("server [%s] username [%s] does not match %s", serverName, s.Username, tag)
			}
		case strings.HasPrefix(tag, "not:"):
			if negTag := strings.TrimPrefix(tag, "not:"); s.HasTag(negTag) {
				return false, fmt.Sprintf("server [%s] has tag %s that query %s forbids", serverName, negTag, query.Name)
			}
		case tag == "cluster":
			if s.Forked {
				return false, fmt.Sprintf("cluster level query %s will not run on forked server %v", query.Name, serverName)
			}
		case isPrimaryRoleTag(tag):
			if s.Recovery {
				return false, fmt.Sprintf("primary-only query %s will not run on standby server %v", query.Name, serverName)
			}
		case isReplicaRoleTag(tag):
			if !s.Recovery {
				return false, fmt.Sprintf("standby-only query %s will not run on primary server %v", query.Name, serverName)
			}
		case tag == "pgbouncer":
			// already checked above
		default:
			if !s.HasTag(tag) {
				return false, fmt.Sprintf("server [%s] does not have tag %s that query %s requires", serverName, tag, query.Name)
			}
		}
	}
	return true, ""
}

// Explain formats all planned collectors as plain text.
func (s *Server) Explain() string {
	s.lock.RLock()
	defer s.lock.RUnlock()
	res := make([]string, len(s.Collectors))
	for i, c := range s.Collectors {
		res[i] = c.Explain()
	}
	return strings.Join(res, "\n")
}

// Stat renders per-query runtime statistics as a plain-text table.
func (s *Server) Stat() string {
	s.lock.RLock()
	defer s.lock.RUnlock()
	var buf bytes.Buffer
	fmt.Fprintf(&buf, "%-24s %-10s %-10s %-10s %-10s %-10s %-6s %-10s\n",
		"name", "total", "hit", "error", "skip", "metric", "ttl/s", "duration/ms")
	for _, query := range s.Collectors {
		st := s.queryStats[query.Name]
		if st == nil {
			st = &queryStat{}
		}
		fmt.Fprintf(&buf, "%-24s %-10d %-10d %-10d %-10d %-10d %-6d %-10f\n",
			query.Name,
			int(st.totalCount),
			int(st.hitCount),
			int(st.errorCount),
			int(st.predicateSkipCount),
			int(st.metricCount),
			int(st.cacheTTL),
			st.duration*1000,
		)
	}
	return buf.String()
}

// Describe implements prometheus.Collector.
func (s *Server) Describe(ch chan<- *prometheus.Desc) {
	s.lock.RLock()
	defer s.lock.RUnlock()
	for _, c := range s.Collectors {
		c.Describe(ch)
	}
}

// Collect implements prometheus.Collector.
func (s *Server) Collect(ch chan<- prometheus.Metric) {
	_ = s.collect(context.Background(), ch)
}

// collect reports the precheck error separately from collector errors so the
// exporter can decide whether to scrape the other databases.
func (s *Server) collect(ctx context.Context, ch chan<- prometheus.Metric) (precheckErr error) {
	var (
		changes map[string]bool
		cb      func(map[string]bool)
	)
	func() {
		s.lock.Lock()
		defer s.lock.Unlock()
		s.scrapeBegin = time.Now()
		wasUP := s.UP

		var answered bool
		answered, s.err = s.runScrape(ctx, ch)
		if answered {
			wasUP = true
		} else {
			precheckErr = s.err
		}

		s.scrapeDone = time.Now()
		s.totalTime += s.scrapeDone.Sub(s.scrapeBegin).Seconds()
		s.totalCount++
		s.interrupted = s.err != nil && ctx.Err() != nil
		if s.interrupted {
			// Client disconnected or scrape budget expired: preserve last DB reachability
			// and do not count as a target error.
			s.UP = wasUP
			logInfof("scrape of server [%s] interrupted: %s", s.nameLocked(), s.err.Error())
		} else if s.err != nil {
			s.UP = false
			s.errorCount++
			logErrorf("fail scraping server [%s]: %s", s.nameLocked(), s.err.Error())
		} else {
			s.UP = true
			logDebugf("server [%s] scraped in %v", s.nameLocked(), s.scrapeDone.Sub(s.scrapeBegin).Seconds())
		}
		changes, cb = s.takePendingDBChangesLocked()
	}()

	if len(changes) > 0 && cb != nil {
		cb(changes)
	}
	return precheckErr
}

func (s *Server) runScrape(ctx context.Context, ch chan<- prometheus.Metric) (answered bool, err error) {
	if err = ctx.Err(); err != nil {
		return false, err
	}
	if err = s.beforeScrape(ctx, s); err != nil {
		logDebugf("fail establishing connection to %s: %s", s.nameLocked(), err.Error())
		return false, err
	}
	if !s.Planned {
		s.planLocked()
	}
	if err = s.collectQueries(ctx, ch, true); err != nil {
		return true, err
	}
	_ = s.collectQueries(ctx, ch, false)
	return true, ctx.Err()
}

// collectQueries runs either all Fatal queries (aborting on first error) or all
// non-Fatal queries (logging and skipping individual errors).
func (s *Server) collectQueries(ctx context.Context, ch chan<- prometheus.Metric, fatal bool) error {
	for _, query := range s.Collectors {
		if err := ctx.Err(); err != nil {
			return err
		}
		if query.Fatal != fatal {
			continue
		}
		executed, err := s.executeQuery(ctx, query, ch)
		if err == nil {
			continue
		}
		if !executed {
			// Canceled before this collector ran: end the pass without a
			// query-level log; the caller reports the interrupted pass at INFO.
			return err
		}
		if fatal {
			logErrorf("query [%s] error: %s", query.Name, err)
			return err
		}
		logWarnf("query [%s] error skipped: %s", query.Name, err)
	}
	return nil
}

// executeQuery runs one collector and records its stats. executed is false
// when the context was already done, in which case nothing is recorded.
func (s *Server) executeQuery(ctx context.Context, query *Collector, ch chan<- prometheus.Metric) (executed bool, err error) {
	out := query.collectWithParams(ctx, ch, s.scrapeBegin, s.DisableCache, s.Database)
	if !out.executed {
		return false, out.err
	}
	if s.queryStats == nil {
		s.queryStats = make(map[string]*queryStat)
	}
	st := s.queryStats[query.Name]
	if st == nil {
		st = &queryStat{hasPredicate: len(query.PredicateQueries) > 0}
		s.queryStats[query.Name] = st
	}
	st.cacheTTL = out.cacheTTL
	st.totalCount++
	st.metricCount = float64(out.metricCount)
	st.duration = out.execDuration

	if out.err != nil {
		st.errorCount++
		return true, out.err
	}
	if out.cacheHit {
		st.hitCount++
	}
	if st.hasPredicate && out.predicateSkipped {
		st.predicateSkipCount++
	}
	return true, nil
}

func (s *Server) HasTag(tag string) bool { return slices.Contains(s.Tags, tag) }

func (s *Server) Duration() float64 {
	s.lock.RLock()
	defer s.lock.RUnlock()
	return s.scrapeDone.Sub(s.scrapeBegin).Seconds()
}

func (s *Server) Uptime() float64 { return time.Since(s.serverInit).Seconds() }

/* ================ Server Creation ================ */

// NewServer constructs a Server from a DSN without opening a connection yet.
func NewServer(dsn string, opts ...ServerOpt) *Server {
	s := &Server{
		dsn:        dsn,
		Databases:  make(map[string]bool, 1),
		serverInit: time.Now(),
	}
	for _, opt := range opts {
		opt(s)
	}
	s.Database = ParseDatname(dsn)
	// Discovered names came from pg_database, even one named "pgbouncer".
	if !s.Forked && s.Database == "pgbouncer" {
		logInfof("datname pgbouncer detected, enabling pgbouncer mode")
		s.PgbouncerMode = true
		s.beforeScrape = pgbouncerPrecheck
	} else {
		s.beforeScrape = postgresPrecheck
	}
	s.MaxConn = s.poolCapacity()
	return s
}

// ServerOpt configures a Server.
type ServerOpt func(*Server)

func WithConstLabel(labels prometheus.Labels) ServerOpt {
	return func(s *Server) { s.labels = maps.Clone(labels) }
}

func WithCachePolicy(disableCache bool) ServerOpt {
	return func(s *Server) { s.DisableCache = disableCache }
}

func WithQueries(queries map[string]*Query) ServerOpt {
	return func(s *Server) { s.queries = queries }
}

func WithServerTags(tags []string) ServerOpt {
	return func(s *Server) { s.Tags = tags }
}

func WithServerConnectTimeout(timeout int) ServerOpt {
	return func(s *Server) { s.ConnectTimeout = timeout }
}

func withForked(forked bool) ServerOpt {
	return func(s *Server) { s.Forked = forked }
}
