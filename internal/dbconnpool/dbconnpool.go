// Package dbconnpool provides a connection pool for SQLite databases using database/sql.
// It manages connection lifecycle including acquisition, validation, release and cleanup.
// The pool maintains both maximum total connections and minimum idle connections,
// automatically scaling between these bounds based on demand.
//
// Memory-VFS mode requires Config.TestUseMemDB plus an empty
// dataSourceName: live main and thumbs databases are named, process-local
// memdb VFS images restored from process-local seeds (see internal/testdb).
// A non-empty DSN selects the normal file-backed path even when the flag
// selects mem mode.
package dbconnpool

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lbe/sfpg-go/internal/gallerydb"
	"github.com/lbe/sfpg-go/internal/sqlite3stat"
)

// Common errors that can be returned by the connection pool.
var (
	// ErrPoolClosed is returned when attempting to get a connection from a closed pool.
	ErrPoolClosed = errors.New("connection pool is closed")
)

// ConnectionPool abstracts database connection pool operations.
// Implementations manage connection lifecycle, pooling, and health checks.
type ConnectionPool interface {
	// Get acquires a connection from the pool. Blocks if pool is at capacity.
	// Returns ErrPoolClosed if the pool has been closed.
	Get() (*CpConn, error)

	// Put returns a connection to the pool for reuse.
	// Safe to call with nil (no-op).
	Put(cpc *CpConn)

	// Close gracefully shuts down the pool, closing all connections.
	// Returns ErrPoolClosed if already closed.
	Close() error

	// DB returns the underlying *sql.DB for operations that need direct access
	// (e.g., migrations). Use sparingly.
	DB() *sql.DB

	// NumIdleConnections returns the current number of idle connections.
	NumIdleConnections() int

	// NumConnections returns the total number of connections (idle + in-use).
	NumConnections() int64
}

// Ensure DbSQLConnPool implements ConnectionPool
var _ ConnectionPool = (*DbSQLConnPool)(nil)

// ConnectionError represents an error that occurred with a specific connection.
type ConnectionError struct {
	Op  string // the operation that failed (e.g., "ping", "connect")
	Err error  // the underlying error
}

// Error returns a formatted connection error message.
func (e *ConnectionError) Error() string {
	return fmt.Sprintf("connection %s failed: %v", e.Op, e.Err)
}

// Unwrap returns the underlying error.
func (e *ConnectionError) Unwrap() error {
	return e.Err
}

// Config holds the configuration parameters for DbSQLConnPool.
type Config struct {
	// DriverName specifies the name of the database driver to use (e.g., "sqlite").
	DriverName string

	// ReadOnly opens connections in read-only mode. When true, connection
	// creation is not serialized, allowing parallel preparation of statements.
	ReadOnly bool

	// Maximum number of connections the pool will create.
	MaxConnections int64

	// Minimum number of idle connections to maintain.
	MinIdleConnections int64

	// QueriesFunc is a function to instantiate a Queries object for a new connection.
	QueriesFunc func(db gallerydb.DBTX) *gallerydb.CustomQueries

	// ThumbsDBPath is the path to the thumbnail blob database (thumbs.db).
	// When non-empty, each new connection will ATTACH this database as "thumbs"
	// before preparing statements, enabling cross-database queries.
	ThumbsDBPath string

	// MonitorInterval specifies how often the connection maintenance monitor should run.
	MonitorInterval time.Duration

	// HealthCheckThreshold is the minimum idle duration before a connection is
	// pinged on Get(). Connections idle for less than this are assumed healthy
	// and returned without a round-trip ping.
	// Zero selects the default, 30s. A negative value pings on every Get().
	HealthCheckThreshold time.Duration

	// TestUseMemDB selects memory-VFS mode when dataSourceName is empty
	// (process-local seeds from internal/testdb). Tests only. Production
	// must leave this false.
	TestUseMemDB bool
}

// RW pool recycle thresholds on Put (close instead of returning to idle channel).
var (
	rwRecycleMemBytes int64 = 10 * 1024 * 1024
	rwRecyclePutCount int   = 100
)

// CpConn wraps an underlying *sql.Conn and holds a set of prepared queries
// associated with that connection.
type CpConn struct {
	// Conn is the underlying database connection.
	Conn *sql.Conn

	// Queries holds the sqlc-generated query methods for this connection.
	Queries *gallerydb.CustomQueries

	// idleSince tracks when this connection was last returned to the pool.
	// Used to determine whether a health-check ping is needed on Get().
	idleSince time.Time

	// putCount is the number of times this connection has been returned via Put.
	putCount int
}

// Close closes the underlying connection and its prepared queries.
func (cpc *CpConn) Close() error {
	var errs []error

	if qErr := cpc.Queries.Close(); qErr != nil {
		errs = append(errs, fmt.Errorf("queries close error: %w", qErr))
	}
	if cErr := cpc.Conn.Close(); cErr != nil {
		errs = append(errs, fmt.Errorf("connection close error: %w", cErr))
	}

	if len(errs) > 0 {
		for i, err := range errs {
			slog.Error("close error", "err", err, "index", i)
		}
		return errs[0]
	}
	return nil
}

// PragmaOptimize runs SQLite PRAGMA optimize on the connection with the
// given mask. Delegates to RunPragmaOptimize.
func (cpc *CpConn) PragmaOptimize(ctx context.Context, mask int) {
	if err := RunPragmaOptimize(ctx, cpc.Conn, mask); err != nil {
		slog.Debug("PRAGMA optimize via CpConn", "err", err)
	}
}

// DbSQLConnPool manages a pool of SQL database connections.
// It provides thread-safe access to connections through a buffered channel,
// maintains connection health, and automatically scales the pool size.
//
// All mutable state is managed via atomic operations and channels;
// no mutex is required on the Get/Put hot path.
type DbSQLConnPool struct {
	// Config holds the pool's configuration.
	Config Config

	// name is "RO" or "RW" for diagnostics in log messages.
	name string

	// ctx manages connection lifecycles and cancellation.
	ctx context.Context

	// pool is the underlying database/sql connection pool.
	pool *sql.DB

	// connections is a buffered channel of available (idle) connections.
	connections chan *CpConn

	// maxConnections is the maximum number of connections in the pool.
	maxConnections int64

	// minIdleConnections is the minimum number of idle connections to maintain.
	minIdleConnections atomic.Int64

	// monitorInterval specifies how often the monitor should run.
	monitorInterval time.Duration

	// healthCheckThreshold is the idle duration after which Get() pings
	// a connection before returning it. Connections idle for less than
	// this are returned immediately without a ping.
	healthCheckThreshold time.Duration

	// numConnections is the current total number of connections (idle + in-use).
	numConnections atomic.Int64

	// creationMu serializes connection creation for read-write pools to prevent
	// SQLITE_BUSY during concurrent statement preparation. Not used for read-only pools.
	creationMu sync.Mutex

	// done channel for graceful shutdown of Monitor.
	done chan struct{}

	// monitorWG tracks the monitor goroutine; Close waits for it.
	monitorWG sync.WaitGroup

	// closed indicates if the pool has been closed (atomic for lock-free fast path).
	closed atomic.Bool

	// shutdownWait caps how long Close waits for checked-out connections. Zero
	// means the production default (5s). Tests in this package set a shorter value.
	shutdownWait time.Duration

	// memRelease releases the schema-key memory-VFS slot reference. It runs
	// exactly once, only after this pool's p.pool.Close() returns.
	memRelease func()

	// isMemory records explicitly that the pool uses the memory VFS.
	isMemory bool

	// thumbsAttachURI is the ATTACH DATABASE URI for thumbs in memory-VFS mode.
	thumbsAttachURI string
}

// isThumbsDBAttached reports whether the "thumbs" schema is already ATTACHed on
// conn. Pool Monitor shrink returns driver connections to sql.DB with thumbs
// still attached; without this guard newCpConn would ATTACH again and fail.
func isThumbsDBAttached(conn *sql.Conn, ctx context.Context) (bool, error) {
	var one int
	err := conn.QueryRowContext(ctx, "SELECT 1 FROM pragma_database_list() WHERE name='thumbs' LIMIT 1").
		Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("error querying database list: %w", err)
	}
	return true, nil
}

const defaultShutdownWait = 5 * time.Second

func (p *DbSQLConnPool) closeWaitTimeout() time.Duration {
	if p.shutdownWait > 0 {
		return p.shutdownWait
	}
	return defaultShutdownWait
}

// newCpConn creates, pings, and initializes a new CpConn, wrapping a raw *sql.Conn.
// For read-write pools, creation is serialized via creationMu to avoid SQLITE_BUSY.
// For read-only pools, connections are created concurrently.
func (p *DbSQLConnPool) newCpConn() (*CpConn, error) {
	// Only serialize for read-write pools where concurrent statement
	// preparation can cause SQLITE_BUSY.
	if !p.Config.ReadOnly {
		p.creationMu.Lock()
		defer p.creationMu.Unlock()
	}

	conn, err := p.pool.Conn(p.ctx)
	if err != nil {
		return nil, &ConnectionError{Op: "connect", Err: err}
	}

	if err = conn.PingContext(p.ctx); err != nil {
		conn.Close()
		return nil, &ConnectionError{Op: "ping", Err: err}
	}

	var thumbsAttached bool
	wantThumbs := p.thumbsAttachURI != "" || p.Config.ThumbsDBPath != ""
	if wantThumbs {
		if thumbsAttached, err = isThumbsDBAttached(conn, p.ctx); err != nil {
			conn.Close()
			return nil, fmt.Errorf("check thumbs database attachment: %w", err)
		}
	}

	// ATTACH the thumbs database when configured and not already present on
	// recycled driver connections (see isThumbsDBAttached).
	thumbsTarget := p.thumbsAttachURI
	if thumbsTarget == "" && p.Config.ThumbsDBPath != "" {
		thumbsTarget = "file:" + filepath.ToSlash(p.Config.ThumbsDBPath)
	}
	if thumbsTarget != "" && !thumbsAttached {
		attachSQL := fmt.Sprintf("ATTACH DATABASE '%s' AS thumbs", thumbsTarget)
		if _, err = conn.ExecContext(p.ctx, attachSQL); err != nil {
			conn.Close()
			return nil, fmt.Errorf("attach thumbs database: %w", err)
		}

		// Apply per-database pragmas to the thumbs schema, matching main DB settings.
		// journal_mode and synchronous require a write-capable connection (they modify
		// the database file header). On RO connections the file header already has these
		// values set persistently by the RW pool, so we skip to avoid write-attempt errors.
		// Memory images use SQLite memory journaling; file pools retain WAL.
		// RO pools perform no write-requiring pragma.
		if p.isMemory && !p.Config.ReadOnly {
			thumbsPragmas := `PRAGMA thumbs.journal_mode=MEMORY;` +
				`PRAGMA thumbs.synchronous=NORMAL;` +
				`PRAGMA thumbs.cache_size=10240`
			if _, err = conn.ExecContext(p.ctx, thumbsPragmas); err != nil {
				conn.Close()
				return nil, fmt.Errorf("set thumbs pragmas: %w", err)
			}
		} else if thumbsTarget != "" && !p.Config.ReadOnly {
			thumbsPragmas := `PRAGMA thumbs.journal_mode=WAL;` +
				`PRAGMA thumbs.synchronous=NORMAL;` +
				`PRAGMA thumbs.cache_size=10240`
			if _, err = conn.ExecContext(p.ctx, thumbsPragmas); err != nil {
				conn.Close()
				return nil, fmt.Errorf("set thumbs pragmas: %w", err)
			}
		}
	}

	queries, err := gallerydb.PrepareCustomQueries(p.ctx, conn)
	if err != nil {
		slog.Error("error preparing custom queries", "err", err)
		conn.Close()
		return nil, fmt.Errorf("error preparing custom queries: %w", err)
	}

	return &CpConn{
		Conn:    conn,
		Queries: queries,
	}, nil
}

// reserveSlot atomically increments numConnections if below maxConnections.
// Returns true if a slot was successfully reserved, false if at capacity.
func (p *DbSQLConnPool) reserveSlot() bool {
	for {
		current := p.numConnections.Load()
		if current >= p.maxConnections {
			return false
		}
		if p.numConnections.CompareAndSwap(current, current+1) {
			return true
		}
	}
}

// needsHealthCheck returns true if the connection has been idle long enough
// to warrant a ping before reuse.
func (p *DbSQLConnPool) needsHealthCheck(cpc *CpConn) bool {
	if p.healthCheckThreshold == 0 {
		return true
	}
	return !cpc.idleSince.IsZero() &&
		time.Since(cpc.idleSince) > p.healthCheckThreshold
}

// NewDbSQLConnPool creates a new connection pool with the specified parameters.
// config.DriverName and dataSourceName select the backing store: with
// Config.TestUseMemDB enabled, an empty dataSourceName opens restored
// memory-VFS test databases (each pool owns a distinct *sql.DB over shared
// named memdb images); with a non-empty DSN the normal file-backed path is
// used even when the flag selects mem mode.
func NewDbSQLConnPool(
	ctx context.Context,
	dataSourceName string,
	config Config,
) (*DbSQLConnPool, error) {
	// A non-empty DSN selects the normal file-backed path even when the
	// flag selects mem mode; execution falls through to sql.Open.
	// No validation error is returned for the combined inputs.
	if config.DriverName == "" {
		return nil, fmt.Errorf("DriverName must be specified in config")
	}
	if config.MaxConnections <= 0 {
		return nil, fmt.Errorf("maxConnections must be greater than 0")
	}

	if config.MinIdleConnections < 0 {
		return nil, fmt.Errorf(
			"minIdleConnections (%d) must be non-negative",
			config.MinIdleConnections,
		)
	}

	if config.MinIdleConnections > config.MaxConnections {
		return nil, fmt.Errorf(
			"minIdleConnections (%d) cannot exceed maxConnections (%d)",
			config.MinIdleConnections, config.MaxConnections,
		)
	}

	healthCheck := max(config.HealthCheckThreshold, 0)
	if healthCheck == 0 && config.HealthCheckThreshold == 0 {
		// User didn't set it — apply default
		healthCheck = 30 * time.Second
	}

	var memOpen *memPoolOpen
	var err error
	if useMemDB(dataSourceName, config.TestUseMemDB) && config.DriverName == "sqlite3" {
		memOpen, err = openMemTestPool(config)
		if err != nil {
			return nil, err
		}
	}

	var db *sql.DB
	if memOpen != nil {
		db = memOpen.db
	} else {
		db, err = sql.Open(config.DriverName, dataSourceName)
		if err != nil {
			return nil, fmt.Errorf(
				"failed to open database %s: %w", dataSourceName, err,
			)
		}
	}

	// Determine pool name from ReadOnly config for diagnostics
	poolName := "RW"
	if config.ReadOnly {
		poolName = "RO"
	}

	p := &DbSQLConnPool{
		Config:               config,
		name:                 poolName,
		ctx:                  ctx,
		pool:                 db,
		connections:          make(chan *CpConn, config.MaxConnections),
		maxConnections:       config.MaxConnections,
		monitorInterval:      config.MonitorInterval,
		healthCheckThreshold: healthCheck,
		done:                 make(chan struct{}),
	}
	if memOpen != nil {
		p.memRelease = memOpen.release
		p.thumbsAttachURI = memOpen.thumbsAttachURI
		p.isMemory = memOpen.isMemory
	}
	p.minIdleConnections.Store(config.MinIdleConnections)

	// Auto-start monitor if interval is configured.
	if p.monitorInterval > 0 {
		p.monitorWG.Go(p.monitor)
	}

	return p, nil
}

// DB returns the underlying *sql.DB instance. This method should be used with
// caution, primarily for tools like database migrators that require direct access
// to the *sql.DB object. The connection pool should not be in active use when
// the returned *sql.DB is being manipulated.
func (p *DbSQLConnPool) DB() *sql.DB {
	return p.pool
}

var ct_get, ct_put atomic.Int64

// Get acquires a connection from the pool. It will:
//   - Return an existing idle connection if available (skipping ping if recently used)
//   - Create a new connection if below maxConnections (slot reserved via CAS)
//   - Block waiting for a connection if at maxConnections
//
// Returns ErrPoolClosed if pool has been closed.
func (p *DbSQLConnPool) Get() (*CpConn, error) {
	ct_get.Add(1)
	slog.Debug("Get connection", "pool", p.name, "total_gets", ct_get.Load(), "num_connections", p.numConnections.Load(), "idle_connections", len(p.connections))
retry:
	if p.closed.Load() {
		return nil, ErrPoolClosed
	}

	// Fast path: try to grab an idle connection without blocking.
	select {
	case cpc := <-p.connections:
		// A nil cpc signals a closed channel (pool shutdown).
		if cpc == nil {
			return nil, ErrPoolClosed
		}
		if p.needsHealthCheck(cpc) {
			if err := cpc.Conn.PingContext(p.ctx); err != nil {
				slog.Warn(
					"Idle connection failed ping, closing and retrying",
					"pool", p.name,
					"error", err,
				)
				cpc.Close()
				p.numConnections.Add(-1)
				goto retry
			}
		}
		return cpc, nil
	case <-p.done:
		return nil, ErrPoolClosed
	default:
	}

	// No idle connections. Try to reserve a slot atomically (CAS).
	if p.reserveSlot() {
		cpc, err := p.newCpConn()
		if err != nil {
			p.numConnections.Add(-1)
			slog.Warn("Failed to create new connection", "pool", p.name, "error", err)
			return nil, err
		}
		slog.Debug(
			"New connection created",
			"pool", p.name,
			"num_connections", p.numConnections.Load(),
		)
		return cpc, nil
	}

	// At capacity — block until a connection is returned, pool closes, or context cancelled.
	select {
	case cpc := <-p.connections:
		// A nil cpc signals a closed channel (pool shutdown).
		if cpc == nil {
			return nil, ErrPoolClosed
		}
		if p.needsHealthCheck(cpc) {
			if err := cpc.Conn.PingContext(p.ctx); err != nil {
				slog.Warn(
					"Blocked-wait connection failed ping, closing and retrying",
					"pool", p.name,
					"error", err,
				)
				cpc.Close()
				p.numConnections.Add(-1)
				goto retry
			}
		}
		return cpc, nil
	case <-p.done:
		return nil, ErrPoolClosed
	case <-p.ctx.Done():
		return nil, &ConnectionError{Op: "acquire", Err: p.ctx.Err()}
	}
}

func (p *DbSQLConnPool) logPut(cpc *CpConn) {
	ctx := context.Background()
	attrs := []slog.Attr{
		slog.String("pool", p.name),
		slog.Int64("total_puts", ct_put.Load()),
		slog.Int64("num_connections", p.numConnections.Load()),
		slog.Int("idle_connections", len(p.connections)),
	}
	if slog.Default().Enabled(ctx, slog.LevelDebug) && cpc != nil {
		attrs = append(attrs, sqlite3stat.PutDebugAttrs(cpc.Conn)...)
	}
	slog.LogAttrs(ctx, slog.LevelDebug, "Put connection", attrs...)
}

func (p *DbSQLConnPool) rwRecycleReason(cpc *CpConn) string {
	if cpc.putCount > rwRecyclePutCount {
		return "put_count"
	}
	return "db_status_mem"
}

func (p *DbSQLConnPool) shouldRecycleRWOnPut(cpc *CpConn) bool {
	if p.name != "RW" {
		return false
	}
	if cpc.putCount > rwRecyclePutCount {
		return true
	}
	mem, ok := sqlite3stat.DBStatusMem(cpc.Conn)
	return ok && mem > rwRecycleMemBytes
}

func (p *DbSQLConnPool) recycleRWOnPut(cpc *CpConn) {
	reason := p.rwRecycleReason(cpc)
	mem, _ := sqlite3stat.DBStatusMem(cpc.Conn)
	slog.Debug(
		"RW connection recycled on Put",
		"pool", p.name,
		"reason", reason,
		"put_count", cpc.putCount,
		"db_status_mem", mem,
	)
	p.numConnections.Add(-1)
	if err := cpc.Close(); err != nil {
		slog.Error("Error closing recycled RW connection", "pool", p.name, "err", err)
	}
}

// Put returns a connection to the pool for reuse.
// The connection's idleSince is stamped so that Get() can skip health-check
// pings for recently-returned connections.
// If the pool is closed, the connection is closed immediately.
// Safe to call with nil (no-op).
func (p *DbSQLConnPool) Put(cpc *CpConn) {
	ct_put.Add(1)

	if cpc != nil {
		cpc.putCount++
	}
	p.logPut(cpc)

	if cpc == nil {
		return
	}

	if p.closed.Load() {
		p.numConnections.Add(-1)
		if err := cpc.Close(); err != nil {
			slog.Error(
				"Error closing connection in closed pool", "pool", p.name, "err", err,
			)
		}
		return
	}

	if p.shouldRecycleRWOnPut(cpc) {
		p.recycleRWOnPut(cpc)
		return
	}

	cpc.idleSince = time.Now()

	select {
	case p.connections <- cpc:
		// Successfully returned to pool.
	case <-p.done:
		// Pool is shutting down — close the connection immediately.
		p.numConnections.Add(-1)
		if err := cpc.Close(); err != nil {
			slog.Error("Error closing connection during pool shutdown", "pool", p.name, "err", err)
		}
	default:
		// Channel full (shouldn't happen with proper sizing).
		cpc.Close()
		p.numConnections.Add(-1)
	}
}

// Close gracefully shuts down the pool and releases all resources.
// Uses atomic CompareAndSwap to guarantee exactly-once shutdown.
// Waits for active connections to be returned before closing the underlying pool.
// Returns ErrPoolClosed if already closed.
func (p *DbSQLConnPool) Close() error {
	if !p.closed.CompareAndSwap(false, true) {
		return ErrPoolClosed
	}

	// Stop the monitor and wait for a tick in progress.
	close(p.done)
	p.monitorWG.Wait()

	// Close the idle connections in p.connections first. Closing a CpConn
	// finalizes its prepared statements. SQLite cannot close a driver
	// connection, or release its database files, while the connection has
	// unfinalized statements.
	for {
		select {
		case conn := <-p.connections:
			if conn != nil {
				conn.Close()
				p.numConnections.Add(-1)
			}
		default:
			goto afterDrain
		}
	}

afterDrain:
	// With no idle connections allowed, sql.DB closes the driver connections
	// the CpConns above returned to it.
	p.pool.SetMaxIdleConns(0)
	p.pool.SetMaxOpenConns(1) // Keep at least 1 to allow final operations
	p.pool.SetConnMaxLifetime(0)

	// Wait for all active (checked-out) connections to be returned.
	// This prevents "database is locked: unable to close due to unfinalized statements" errors.
	const pollInterval = 10 * time.Millisecond
	deadline := time.Now().Add(p.closeWaitTimeout())

	for time.Now().Before(deadline) {
		activeConns := p.numConnections.Load()
		dbStats := p.pool.Stats()

		// Wait until both our pool counter and sql.DB's counter show no open connections
		if activeConns == 0 && dbStats.OpenConnections == 0 {
			break
		}

		if activeConns > 0 || dbStats.OpenConnections > 0 {
			slog.Debug("waiting for active connections to be returned before closing pool",
				"pool", p.name,
				"pool_active_connections", activeConns,
				"sqldb_open_connections", dbStats.OpenConnections,
				"sqldb_in_use", dbStats.InUse,
				"remaining_time", time.Until(deadline).Round(time.Millisecond))
		}
		time.Sleep(pollInterval)
	}

	// Check final count
	finalActive := p.numConnections.Load()
	finalDBStats := p.pool.Stats()
	if finalActive > 0 || finalDBStats.OpenConnections > 0 {
		slog.Warn("closing pool with connections still outstanding",
			"pool", p.name,
			"pool_active_connections", finalActive,
			"sqldb_open_connections", finalDBStats.OpenConnections,
			"sqldb_in_use", finalDBStats.InUse)
	}

	close(p.connections)

	// Final attempt to clean up before closing: call SetMaxOpenConns(0) to force cleanup
	p.pool.SetMaxOpenConns(0)

	// Give sql.DB a moment to process the connection limit change
	time.Sleep(50 * time.Millisecond)

	// Close this pool's *sql.DB first; only then release the schema-key
	// memory-VFS slot reference, exactly once.
	err := p.pool.Close()
	if p.memRelease != nil {
		release := p.memRelease
		p.memRelease = nil
		release()
	}
	return err
}

// DbStats returns database/sql DBStats for the underlying sql.DB pool.
func (p *DbSQLConnPool) DbStats() sql.DBStats {
	return p.pool.Stats()
}

// NumIdleConnections returns the current number of idle connections in the pool.
func (p *DbSQLConnPool) NumIdleConnections() int {
	return len(p.connections)
}

// NumConnections returns the current total number of connections in the pool.
func (p *DbSQLConnPool) NumConnections() int64 {
	return p.numConnections.Load()
}

// monitor maintains the pool's connection count within configured bounds.
// Running as a goroutine, it periodically:
//   - Creates connections up to the full deficit if idle < minIdleConnections
//   - Closes all excess idle connections per tick if idle > minIdleConnections
//
// Exits when context is cancelled or done channel is closed.
func (p *DbSQLConnPool) monitor() {
	interval := p.monitorInterval
	if interval <= 0 {
		interval = 1 * time.Minute // safety net
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-p.done:
			slog.Debug(
				"DbSQLConnPool monitor stopped due to p.done signal.",
			)
			return
		case <-p.ctx.Done():
			slog.Debug(
				"DbSQLConnPool monitor stopped due to context cancellation.",
			)
			return
		case <-ticker.C:
			if p.closed.Load() {
				return
			}

			currentIdle := int64(len(p.connections))
			currentOpen := p.numConnections.Load()

			// Grow: fill up to the full deficit in one tick.
			minIdle := p.minIdleConnections.Load()
			deficit := minIdle - currentIdle
			available := p.maxConnections - currentOpen
			if deficit > available {
				deficit = available
			}

			if deficit > 0 {
				slog.Debug(
					"Monitor: growing pool",
					"pool", p.name,
					"deficit", deficit,
					"current_idle", currentIdle,
					"current_open", currentOpen,
				)
			}

			for i := int64(0); i < deficit; i++ {
				if !p.reserveSlot() {
					break
				}
				cpc, err := p.newCpConn()
				if err != nil {
					slog.Error(
						"Monitor: failed to create connection",
						"pool", p.name,
						"error", err,
					)
					p.numConnections.Add(-1)
					break // Stop on first failure.
				}
				select {
				case p.connections <- cpc:
				default:
					cpc.Close()
					p.numConnections.Add(-1)
				}
			}

			// Shrink: drain all excess idle connections down to minIdle in one tick.
			currentIdle = int64(len(p.connections))
			excess := currentIdle - minIdle
		shrinkLoop:
			for range excess {
				select {
				case cpc := <-p.connections:
					cpc.Close()
					p.numConnections.Add(-1)
				default:
					break shrinkLoop // channel empty, nothing more to drain
				}
			}
		}
	}
}
