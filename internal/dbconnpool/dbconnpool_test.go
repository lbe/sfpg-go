package dbconnpool

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/golang-migrate/migrate/v4"
	"github.com/golang-migrate/migrate/v4/source/iofs"
	_ "github.com/ncruces/go-sqlite3/driver"

	"github.com/lbe/sfpg-go/internal/gallerydb"
	"github.com/lbe/sfpg-go/migrations"
)

const testLogLevelEnv = "DBCONPOOL_LOG_LEVEL"

func testLogLevelFromEnv() slog.Level {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(testLogLevelEnv))) {
	case "debug":
		return slog.LevelDebug
	case "info":
		return slog.LevelInfo
	case "warn", "warning":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	case "":
		return slog.LevelError
	default:
		return slog.LevelError
	}
}

var (
	testDBTemplateMain   string
	testDBTemplateThumbs string
)

func initTestDBTemplates() error {
	dir, err := os.MkdirTemp("", "dbconnpool-db-template-")
	if err != nil {
		return fmt.Errorf("mkdir template dir: %w", err)
	}
	mainPath := filepath.Join(dir, "test.db")
	thumbsPath := filepath.Join(dir, "thumbs.db")

	d, err := iofs.New(migrations.FS, "migrations")
	if err != nil {
		return fmt.Errorf("iofs source: %w", err)
	}
	m, err := migrate.NewWithSourceInstance("iofs", d, "sqlite://"+filepath.ToSlash(mainPath))
	if err != nil {
		return fmt.Errorf("migrate instance: %w", err)
	}
	if err = m.Up(); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		m.Close()
		return fmt.Errorf("main migrations: %w", err)
	}
	m.Close()

	m2, err := migrations.NewThumbsMigrator(thumbsPath)
	if err != nil {
		return fmt.Errorf("thumbs migrator: %w", err)
	}
	if err = m2.Up(); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		m2.Close()
		return fmt.Errorf("thumbs migrations: %w", err)
	}
	m2.Close()

	testDBTemplateMain = mainPath
	testDBTemplateThumbs = thumbsPath
	return nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer out.Close()
	_, err = io.Copy(out, in)
	return err
}

func TestMain(m *testing.M) {
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{
		Level: testLogLevelFromEnv(),
	}))
	slog.SetDefault(logger)
	if err := initTestDBTemplates(); err != nil {
		slog.Error("init test DB templates", "err", err)
		os.Exit(1)
	}
	templateDir := filepath.Dir(testDBTemplateMain)
	code := m.Run()
	_ = os.RemoveAll(templateDir)
	os.Exit(code)
}

// setupTestDB creates temporary main and thumbs databases for testing by
// copying golden migrated templates (see initTestDBTemplates). Returns both
// database paths and a cleanup function.
func setupTestDB(t testing.TB) (dbPath, thumbsDBPath string, cleanup func()) {
	t.Helper()
	dir := t.TempDir()
	dbPath = filepath.Join(dir, "test.db")
	thumbsDBPath = filepath.Join(dir, "thumbs.db")
	if err := copyFile(testDBTemplateMain, dbPath); err != nil {
		t.Fatalf("copy main test db: %v", err)
	}
	if err := copyFile(testDBTemplateThumbs, thumbsDBPath); err != nil {
		t.Fatalf("copy thumbs test db: %v", err)
	}
	return dbPath, thumbsDBPath, func() {}
}

// setPoolShutdownWaitForTest shortens Close()'s wait for checked-out connections.
func setPoolShutdownWaitForTest(t *testing.T, pool *DbSQLConnPool, d time.Duration) {
	t.Helper()
	pool.shutdownWait = d
}

const testShutdownWait = 50 * time.Millisecond

const (
	testMonitorInterval    = 20 * time.Millisecond
	testMonitorPollWait    = 5 * time.Millisecond
	testMonitorWaitTimeout = 500 * time.Millisecond
)

func TestNewDbSQLConnPool(t *testing.T) {
	tests := []struct {
		name      string
		config    Config
		wantErr   bool
		errString string
	}{
		{
			name: "invalid max connections",
			config: Config{
				MaxConnections: 0,
			},
			wantErr:   true,
			errString: "maxConnections must be greater than 0",
		},
		{
			name: "min idle exceeds max",
			config: Config{
				MaxConnections:     5,
				MinIdleConnections: 10,
			},
			wantErr:   true,
			errString: "minIdleConnections (10) cannot exceed maxConnections (5)",
		},
		{
			name: "valid config with defaults",
			config: Config{
				MaxConnections: 8,
			},
			wantErr: false,
		},
		{
			name: "zero min idle stays zero",
			config: Config{
				MaxConnections:     8,
				MinIdleConnections: 0,
			},
			wantErr: false,
		},
		{
			name: "negative min idle rejected",
			config: Config{
				MaxConnections:     8,
				MinIdleConnections: -1,
			},
			wantErr:   true,
			errString: "minIdleConnections (-1) must be non-negative",
		},
		{
			name: "valid config with explicit values",
			config: Config{
				MaxConnections:     10,
				MinIdleConnections: 2,
			},
			wantErr: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dbPath := filepath.Join(t.TempDir(), "unused.db")

			ctx := context.Background()
			// Add DriverName to the test case config
			tt.config.DriverName = "sqlite3"
			pool, err := NewDbSQLConnPool(ctx, dbPath, tt.config)

			if tt.wantErr {
				if err == nil {
					t.Error("expected error, got nil")
				} else if err.Error() != tt.errString {
					t.Errorf("expected error %q, got %q", tt.errString, err.Error())
				}
				return
			}

			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			if pool == nil {
				t.Fatal("expected non-nil pool")
			}

			if pool.maxConnections != tt.config.MaxConnections {
				t.Errorf("maxConnections = %d, want %d", pool.maxConnections, tt.config.MaxConnections)
			}

			// MinIdleConnections is honored verbatim: configured 0 stays 0 and
			// is not rewritten to max(max/4, 1).
			if got := pool.minIdleConnections.Load(); got != tt.config.MinIdleConnections {
				t.Errorf("minIdleConnections = %d, want %d", got, tt.config.MinIdleConnections)
			}
			if pool.Config.MinIdleConnections != tt.config.MinIdleConnections {
				t.Errorf("Config.MinIdleConnections = %d, want %d", pool.Config.MinIdleConnections, tt.config.MinIdleConnections)
			}
		})
	}
}

func TestMonitor(t *testing.T) {
	dbPath, thumbsDBPath, cleanup := setupTestDB(t)
	defer cleanup()

	ctx := context.Background()
	config := Config{
		DriverName:         "sqlite3",
		MaxConnections:     4,
		MinIdleConnections: 2,
		QueriesFunc:        gallerydb.NewCustomQueries,
		ThumbsDBPath:       thumbsDBPath,
	}

	pool, err := NewDbSQLConnPool(ctx, dbPath, config)
	if err != nil {
		t.Fatalf("failed to create pool: %v", err)
	}

	// Test maintaining minimum connections
	t.Run("maintains minimum connections", func(t *testing.T) {
		cpcQ := []*CpConn{}
		// Add connections manually since we don't want to wait for the monitor
		for i := int64(0); i < config.MinIdleConnections; i++ {
			cpc, err := pool.Get()
			if err != nil {
				t.Fatalf("failed to create connection: %v", err)
			}
			err = cpc.Conn.PingContext(ctx)
			if err != nil {
				cpc.Close()
				t.Fatalf("failed to ping connection: %v", err)
			}
			cpcQ = append(cpcQ, cpc)
		}

		for _, cpc := range cpcQ {
			// Return connections to the pool
			pool.Put(cpc)
		}

		// Verify connection count and prepared statements
		idleCount := pool.NumIdleConnections()
		if idleCount < int(config.MinIdleConnections) {
			t.Errorf("idle connections = %d, want >= %d", idleCount, config.MinIdleConnections)
		}

		// Verify a connection from the pool has prepared statements
		cpc, err := pool.Get()
		if err != nil {
			t.Fatalf("failed to create connection: %v", err)
		}

		pool.Put(cpc)
	})

	t.Run("monitor stops on context cancel", func(t *testing.T) {
		ctxWithCancel, cancel := context.WithCancel(context.Background())
		poolWithCancel, err := NewDbSQLConnPool(ctxWithCancel, dbPath, config)
		if err != nil {
			t.Fatalf("failed to create pool: %v", err)
		}

		// Add one connection to verify it stays after cancel
		cpc, err := poolWithCancel.Get()
		if err != nil {
			t.Fatalf("failed to create connection: %v", err)
		}
		poolWithCancel.Put(cpc)

		monitorDone := make(chan struct{})
		go func() {
			defer close(monitorDone)
			poolWithCancel.monitor()
		}()
		cancel() // Cancel immediately

		// Monitor should stop when the context is cancelled. Wait for it to
		// return instead of sleeping.
		select {
		case <-monitorDone:
			// Monitor stopped on context cancellation.
		case <-time.After(3 * time.Second):
			t.Fatal("monitor did not stop after context cancel")
		}

		// The single returned connection must still be idle; the monitor must
		// not have changed the pool after cancellation.
		if n := poolWithCancel.NumIdleConnections(); n != 1 {
			t.Errorf("connection count changed after context cancel: got %d, want 1", n)
		}

		// Cleanup
		poolWithCancel.Close()
	})

	if err := pool.Close(); err != nil {
		t.Fatalf("failed to close pool: %v", err)
	}
}

func TestGet_ReturnsErrWhenClosed(t *testing.T) {
	dbPath, _, cleanup := setupTestDB(t)
	defer cleanup()

	ctx := context.Background()
	config := Config{
		DriverName:     "sqlite3",
		MaxConnections: 1,
	}
	pool, err := NewDbSQLConnPool(ctx, dbPath, config)
	if err != nil {
		t.Fatalf("failed to create pool: %v", err)
	}

	if err := pool.Close(); err != nil {
		t.Fatalf("close failed: %v", err)
	}
	if _, err := pool.Get(); !errors.Is(err, ErrPoolClosed) {
		t.Fatalf("expected ErrPoolClosed, got %v", err)
	}
}

func TestGet_RetryOnBadIdleConnection(t *testing.T) {
	dbPath, thumbsDBPath, cleanup := setupTestDB(t)
	defer cleanup()

	ctx := context.Background()
	config := Config{
		DriverName:           "sqlite3",
		MaxConnections:       2,
		ThumbsDBPath:         thumbsDBPath,
		HealthCheckThreshold: -1, // ping on every Get
	}
	pool, err := NewDbSQLConnPool(ctx, dbPath, config)
	if err != nil {
		t.Fatalf("failed to create pool: %v", err)
	}
	defer pool.Close()

	cpc, err := pool.Get()
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if err = cpc.Conn.Close(); err != nil {
		t.Fatalf("Close conn: %v", err)
	}
	pool.Put(cpc)

	// The ping fails. Get closes the bad connection, which finalizes its
	// statements, and returns a new one.
	got, err := pool.Get()
	if err != nil {
		t.Fatalf("Get after bad idle: %v", err)
	}
	if got == cpc {
		t.Error("Get returned the connection that failed its ping")
	}
	pool.Put(got)
}

func TestGet_ContextCanceledWhenAtCapacity(t *testing.T) {
	dbPath, thumbsDBPath, cleanup := setupTestDB(t)
	defer cleanup()

	ctx, cancel := context.WithCancel(context.Background())
	config := Config{
		DriverName:     "sqlite3",
		MaxConnections: 1,
		ThumbsDBPath:   thumbsDBPath,
	}
	pool, err := NewDbSQLConnPool(ctx, dbPath, config)
	if err != nil {
		t.Fatalf("failed to create pool: %v", err)
	}
	defer pool.Close()

	cpc, err := pool.Get()
	if err != nil {
		t.Fatalf("Get: %v", err)
	}

	cancel()
	_, err = pool.Get()
	if err == nil {
		t.Fatal("expected error when context canceled")
	}
	var connErr *ConnectionError
	if !errors.As(err, &connErr) || connErr.Op != "acquire" {
		t.Fatalf("expected acquire ConnectionError, got %v", err)
	}

	pool.Put(cpc)
}

func TestPut_ClosedPoolClosesConnection(t *testing.T) {
	dbPath, thumbsDBPath, cleanup := setupTestDB(t)
	defer cleanup()

	ctx := context.Background()
	config := Config{
		DriverName:     "sqlite3",
		MaxConnections: 1,
		ThumbsDBPath:   thumbsDBPath,
	}
	pool, err := NewDbSQLConnPool(ctx, dbPath, config)
	if err != nil {
		t.Fatalf("failed to create pool: %v", err)
	}
	setPoolShutdownWaitForTest(t, pool, testShutdownWait)

	cpc, err := pool.Get()
	if err != nil {
		t.Fatalf("Get: %v", err)
	}

	if err := pool.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if pool.NumConnections() != 1 {
		t.Fatalf("expected 1 in-use connection, got %d", pool.NumConnections())
	}

	pool.Put(cpc)
	if pool.NumConnections() != 0 {
		t.Fatalf("expected 0 connections after Put on closed pool, got %d", pool.NumConnections())
	}
}

func TestClose_DoubleClose(t *testing.T) {
	dbPath, _, cleanup := setupTestDB(t)
	defer cleanup()

	ctx := context.Background()
	config := Config{
		DriverName:     "sqlite3",
		MaxConnections: 1,
	}
	pool, err := NewDbSQLConnPool(ctx, dbPath, config)
	if err != nil {
		t.Fatalf("failed to create pool: %v", err)
	}

	if err = pool.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	err = pool.Close()
	if !errors.Is(err, ErrPoolClosed) {
		t.Fatalf("expected ErrPoolClosed on double Close, got %v", err)
	}
}

// waitForIdle polls until the pool has at least want idle connections or the
// timeout expires. It returns the final idle count.
func waitForIdle(t *testing.T, pool *DbSQLConnPool, want int, timeout time.Duration) int {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if n := pool.NumIdleConnections(); n >= want {
			return n
		}
		time.Sleep(testMonitorPollWait)
	}
	return pool.NumIdleConnections()
}

// waitForIdleAtMost polls until the pool has at most want idle connections or the
// timeout expires. It returns the final idle count.
func waitForIdleAtMost(t *testing.T, pool *DbSQLConnPool, want int, timeout time.Duration) int {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if n := pool.NumIdleConnections(); n <= want {
			return n
		}
		time.Sleep(testMonitorPollWait)
	}
	return pool.NumIdleConnections()
}

// waitForNumConnectionsAtMost polls until NumConnections is at most want or the
// timeout expires. Closing an idle connection removes it from the channel
// before numConnections is decremented; callers that require both must wait
// for this after waitForIdleAtMost.
func waitForNumConnectionsAtMost(t *testing.T, pool *DbSQLConnPool, want int64, timeout time.Duration) int64 {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if n := pool.NumConnections(); n <= want {
			return n
		}
		time.Sleep(testMonitorPollWait)
	}
	return pool.NumConnections()
}

// logSignalHandler forwards records to an inner handler and signals a buffered
// channel (non-blocking) the first time a record message contains the given
// substring. Tests use it to observe a background goroutine (e.g. the monitor)
// hitting a specific error path without sleeping.
type logSignalHandler struct {
	inner slog.Handler
	msg   string
	sig   chan struct{}
}

func (h *logSignalHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.inner.Enabled(ctx, level)
}

func (h *logSignalHandler) Handle(ctx context.Context, r slog.Record) error {
	if strings.Contains(r.Message, h.msg) {
		select {
		case h.sig <- struct{}{}:
		default:
		}
	}
	return h.inner.Handle(ctx, r)
}

func (h *logSignalHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &logSignalHandler{inner: h.inner.WithAttrs(attrs), msg: h.msg, sig: h.sig}
}

func (h *logSignalHandler) WithGroup(name string) slog.Handler {
	return &logSignalHandler{inner: h.inner.WithGroup(name), msg: h.msg, sig: h.sig}
}

func TestMonitor_Scaling(t *testing.T) {
	dbPath, thumbsDBPath, cleanup := setupTestDB(t)
	defer cleanup()

	t.Run("grows pool to minIdle", func(t *testing.T) {
		ctx := t.Context()

		config := Config{
			DriverName:         "sqlite3",
			MaxConnections:     10,
			MinIdleConnections: 4,
			MonitorInterval:    testMonitorInterval,
			QueriesFunc:        gallerydb.NewCustomQueries,
			ThumbsDBPath:       thumbsDBPath,
		}

		pool, err := NewDbSQLConnPool(ctx, dbPath, config)
		if err != nil {
			t.Fatalf("failed to create pool: %v", err)
		}
		defer pool.Close()

		// Monitor auto-starts because MonitorInterval > 0.
		// Poll until the monitor grows idle connections to minIdle.
		if n := waitForIdle(t, pool, int(config.MinIdleConnections), testMonitorWaitTimeout); n < int(config.MinIdleConnections) {
			t.Errorf("pool did not grow to minIdleConnections. got %d, want %d", n, config.MinIdleConnections)
		}
	})

	t.Run("shrinks pool to minIdle", func(t *testing.T) {
		ctx := t.Context()

		config := Config{
			DriverName:         "sqlite3",
			MaxConnections:     10,
			MinIdleConnections: 2,
			MonitorInterval:    testMonitorInterval,
			QueriesFunc:        gallerydb.NewCustomQueries,
			ThumbsDBPath:       thumbsDBPath,
		}

		pool, err := NewDbSQLConnPool(ctx, dbPath, config)
		if err != nil {
			t.Fatalf("failed to create pool: %v", err)
		}
		defer pool.Close()

		// Manually create connections to exceed minIdle.
		// Get enough connections to leave 0 idle so the monitor
		// does not race with us.
		conns := make([]*CpConn, 5)
		for i := range 5 {
			c, err := pool.Get()
			if err != nil {
				t.Fatalf("failed to get connection: %v", err)
			}
			conns[i] = c
		}
		// Put them all back; the pool now holds 5 idle connections, above
		// minIdle. The auto-started monitor must drain the excess.
		for _, c := range conns {
			pool.Put(c)
		}

		// Monitor auto-starts because MonitorInterval > 0.
		// Poll until the monitor shrinks idle connections to minIdle.
		if n := waitForIdleAtMost(t, pool, int(config.MinIdleConnections), testMonitorWaitTimeout); n > int(config.MinIdleConnections) {
			t.Errorf("pool did not shrink to minIdleConnections. got %d, want %d", n, config.MinIdleConnections)
		}
	})

	t.Run("shrinks pool to zero when minIdle is 0", func(t *testing.T) {
		ctx := t.Context()

		config := Config{
			DriverName:         "sqlite3",
			MaxConnections:     10,
			MinIdleConnections: 0,
			MonitorInterval:    testMonitorInterval,
			QueriesFunc:        gallerydb.NewCustomQueries,
			ThumbsDBPath:       thumbsDBPath,
		}

		pool, err := NewDbSQLConnPool(ctx, dbPath, config)
		if err != nil {
			t.Fatalf("failed to create pool: %v", err)
		}
		defer pool.Close()

		// Manually create idle connections above minIdle (0). Get them all
		// first so the monitor sees 0 idle while we work.
		conns := make([]*CpConn, 5)
		for i := range 5 {
			c, err := pool.Get()
			if err != nil {
				t.Fatalf("failed to get connection: %v", err)
			}
			conns[i] = c
		}
		for _, c := range conns {
			pool.Put(c)
		}

		// Monitor auto-starts because MonitorInterval > 0. Poll until it
		// drains every surplus idle connection down to minIdle (0).
		if n := waitForIdleAtMost(t, pool, 0, testMonitorWaitTimeout); n > 0 {
			t.Errorf("pool did not shrink idle connections to 0. got %d, want 0", n)
		}
		// Close runs after the channel receive; wait for the decrement, not
		// the same tick that first sees idle == 0.
		if total := waitForNumConnectionsAtMost(t, pool, 0, testMonitorWaitTimeout); total != 0 {
			t.Errorf("pool total connections after shrink = %d, want 0", total)
		}
	})
}

// TestMonitor_ContinuesAfterEmptyShrinkDefault pins that the monitor goroutine
// survives a shrink tick whose idle channel is empty. The shrink loop must
// labeled-`break` on an empty channel, not `return` from monitor() (an unlabeled
// break would exit only the select and busy-spin the for loop). With the old
// `default: return`, the monitor died during the empty-channel tick and a later
// surplus of idle connections was never drained to minIdle.
//
// Sequence: drain the idle channel and hold the conns, then set
// p.minIdleConnections to -3 so the next tick computes a positive excess while
// the channel is empty (grow is skipped because the deficit is negative). That
// forces the shrink `default` path.
func TestMonitor_ContinuesAfterEmptyShrinkDefault(t *testing.T) {
	ctx := t.Context()
	dbPath, thumbsDBPath, cleanup := setupTestDB(t)
	defer cleanup()

	config := Config{
		DriverName:         "sqlite3",
		MaxConnections:     8,
		MinIdleConnections: 1,
		MonitorInterval:    testMonitorInterval,
		QueriesFunc:        gallerydb.NewCustomQueries,
		ThumbsDBPath:       thumbsDBPath,
	}

	pool, err := NewDbSQLConnPool(ctx, dbPath, config)
	if err != nil {
		t.Fatalf("failed to create pool: %v", err)
	}
	defer pool.Close() // monitor is running, so Close is required

	// Drain idle via Get and hold the CpConns so the channel is empty.
	held := make([]*CpConn, 0, 5)
	for range 5 {
		c, err := pool.Get()
		if err != nil {
			t.Fatalf("failed to get connection: %v", err)
		}
		held = append(held, c)
	}

	// Same-package: negative minIdle makes the next tick compute
	// excess = currentIdle - (-3) > 0 while the channel is empty; grow is
	// skipped (deficit negative). That forces the shrink `default` path.
	pool.minIdleConnections.Store(-3)

	// Let several ticks run with the empty channel + negative minIdle so the
	// shrink default path fires at least once before we restore minIdle.
	interval := config.MonitorInterval
	time.Sleep(3 * interval)
	time.Sleep(interval)

	// Restore minIdle. Put held conns back and add surplus idle so idle > 1.
	pool.minIdleConnections.Store(1)
	for _, c := range held {
		pool.Put(c)
	}

	// The auto-started monitor must drain the surplus down to minIdle. On the
	// old `default: return` the monitor is already dead, so the surplus
	// remains and the assertion fails.
	if n := waitForIdleAtMost(t, pool, 1, testMonitorWaitTimeout); n > 1 {
		t.Errorf("pool did not shrink to minIdleConnections. got %d, want %d", n, 1)
	}
}

func TestMonitor_StartsAutomatically(t *testing.T) {
	dbPath, thumbsDBPath, cleanup := setupTestDB(t)
	defer cleanup()

	ctx := t.Context()
	config := Config{
		DriverName:         "sqlite3",
		MaxConnections:     10,
		MinIdleConnections: 2,
		MonitorInterval:    testMonitorInterval,
		QueriesFunc:        gallerydb.NewCustomQueries,
		ThumbsDBPath:       thumbsDBPath,
	}

	pool, err := NewDbSQLConnPool(ctx, dbPath, config)
	if err != nil {
		t.Fatalf("failed to create pool: %v", err)
	}
	defer pool.Close()

	// Fill idle connections (6 above minIdle=2).
	// Get all connections first so the monitor sees 0 idle while we work.
	conns := make([]*CpConn, 8)
	for i := range 8 {
		c, err := pool.Get()
		if err != nil {
			t.Fatalf("Get: %v", err)
		}
		conns[i] = c
	}
	for _, c := range conns {
		pool.Put(c)
	}

	// Monitor should be auto-started (MonitorInterval > 0).
	// Must NOT call pool.monitor() explicitly — that's the wiring we're testing.
	// Wait for Monitor to drain all excess down to minIdle (2).
	if n := waitForIdleAtMost(t, pool, 2, testMonitorWaitTimeout); n > 2 {
		t.Fatalf("Monitor did not drain excess idle connections within timeout: got %d idle, want <= 2", n)
	}
}

func TestGet(t *testing.T) {
	dbPath, thumbsDBPath, cleanup := setupTestDB(t)
	defer cleanup()

	ctx := context.Background()
	config := Config{
		DriverName:         "sqlite3",
		MaxConnections:     2,
		MinIdleConnections: 1,
		QueriesFunc:        gallerydb.NewCustomQueries,
		ThumbsDBPath:       thumbsDBPath,
	}

	pool, err := NewDbSQLConnPool(ctx, dbPath, config)
	if err != nil {
		t.Fatalf("failed to create pool: %v", err)
	}
	setPoolShutdownWaitForTest(t, pool, testShutdownWait)
	defer func() {
		if err := pool.Close(); err != nil {
			t.Errorf("failed to close pool: %v", err)
		}
	}()

	t.Run("get connection success", func(t *testing.T) {
		cpc, err := pool.Get()
		if err != nil {
			t.Fatalf("failed to get connection: %v", err)
		}
		if cpc == nil {
			t.Fatal("expected non-nil connection")
		}

		pool.Put(cpc)
	})

	t.Run("get connection at max capacity", func(t *testing.T) {
		// Get all connections
		conn1, err := pool.Get()
		if err != nil {
			t.Fatalf("failed to get first connection: %v", err)
		}

		conn2, err := pool.Get()
		if err != nil {
			t.Fatalf("failed to get second connection: %v", err)
		}

		// Try to get one more connection
		slog.Debug("Trying to get third connection")
		done := make(chan struct{})
		cancelled := make(chan struct{})

		go func() {
			defer close(done)
			slog.Debug("Getting third connection")
			cpc, err := pool.Get() // This should block
			select {
			case <-cancelled:
				if cpc != nil {
					pool.Put(cpc)
				}
				return
			default:
				if err == nil {
					t.Error("expected Get to block when pool is at capacity")
					pool.Put(cpc)
				} else {
					t.Errorf("unexpected error: %v", err)
				}
			}
		}()

		// Wait for goroutine to block
		slog.Debug("Waiting for goroutine to block")
		select {
		case <-done:
			t.Fatal("expected Get to block, but it returned immediately")
		case <-time.After(100 * time.Millisecond):
			// Good - the Get call is blocked as expected
		}

		// Signal cancellation and cleanup
		close(cancelled)

		// Cleanup in reverse order
		pool.Put(conn2)
		pool.Put(conn1)

		// Wait for goroutine to finish before test cleanup
		<-done
	})

	/*
		// t.Run("get after close", func(t *testing.T) {
		// 	if err := pool.Close(); err != nil {
		// 		t.Fatalf("failed to close pool: %v", err)
		// 	}
		// 	cpc, err := pool.Get()
		// 	if err != ErrPoolClosed {
		// 		t.Errorf("expected ErrPoolClosed, got %v", err)
		// 	}
		// 	if cpc != nil {
		// 		t.Error("expected nil connection")
		// 		cpc.Close()
		// 	}
		// })
	*/
}

func TestPut(t *testing.T) {
	dbPath, thumbsDBPath, cleanup := setupTestDB(t)
	defer cleanup()

	ctx := context.Background()
	config := Config{
		DriverName:         "sqlite3",
		MaxConnections:     2,
		MinIdleConnections: 1,
		QueriesFunc:        gallerydb.NewCustomQueries,
		ThumbsDBPath:       thumbsDBPath,
	}

	pool, err := NewDbSQLConnPool(ctx, dbPath, config)
	if err != nil {
		t.Fatalf("failed to create pool: %v", err)
	}
	setPoolShutdownWaitForTest(t, pool, testShutdownWait)

	t.Run("put nil connection", func(t *testing.T) {
		// Should not panic
		pool.Put(nil)
	})

	t.Run("put to active pool", func(t *testing.T) {
		cpc, err := pool.Get()
		if err != nil {
			t.Fatalf("failed to get connection: %v", err)
		}

		// Put the connection back
		pool.Put(cpc)

		// Get the same connection back from the pool
		conn2, err := pool.Get()
		if err != nil {
			t.Fatalf("failed to get connection after put: %v", err)
		}

		pool.Put(conn2)
	})

	t.Run("put to closed pool", func(t *testing.T) {
		cpc, err := pool.Get()
		if err != nil {
			t.Fatalf("failed to get connection: %v", err)
		}

		// Record initial connection count
		initialCount := pool.NumConnections()

		if err := pool.Close(); err != nil {
			t.Fatalf("failed to close pool: %v", err)
		}

		// Put should close the connection and its prepared statements
		pool.Put(cpc)

		// Verify connection count decreased
		finalCount := pool.NumConnections()
		if finalCount != initialCount-1 {
			t.Errorf("connection count = %d, want %d", finalCount, initialCount-1)
		}

		// // Try to use the prepared statement after close - should fail
		// rows2, err := stmt().Query()
		// if err == nil {
		// 	rows2.Close()
		// 	t.Error("prepared statement still usable after connection close")
		// }
	})
}

func TestPut_RWRecyclesOnPutCount(t *testing.T) {
	dbPath, thumbsDBPath, cleanup := setupTestDB(t)
	defer cleanup()

	ctx := context.Background()
	pool, err := NewDbSQLConnPool(ctx, dbPath, Config{
		DriverName:         "sqlite3",
		MaxConnections:     1,
		MinIdleConnections: 0,
		QueriesFunc:        gallerydb.NewCustomQueries,
		ThumbsDBPath:       thumbsDBPath,
	})
	if err != nil {
		t.Fatalf("NewDbSQLConnPool: %v", err)
	}
	t.Cleanup(func() { _ = pool.Close() })

	cpc, err := pool.Get()
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	initial := pool.NumConnections()

	for range rwRecyclePutCount {
		pool.Put(cpc)
		cpc, err = pool.Get()
		if err != nil {
			t.Fatalf("Get after put: %v", err)
		}
	}

	if cpc.putCount != rwRecyclePutCount {
		t.Fatalf("putCount = %d, want %d", cpc.putCount, rwRecyclePutCount)
	}

	pool.Put(cpc)

	if got := pool.NumConnections(); got != initial-1 {
		t.Fatalf("NumConnections after recycle = %d, want %d", got, initial-1)
	}
	if pool.NumIdleConnections() != 0 {
		t.Fatalf("idle connections = %d, want 0", pool.NumIdleConnections())
	}
}

func TestPut_RWRecyclesOnDBStatusMem(t *testing.T) {
	dbPath, thumbsDBPath, cleanup := setupTestDB(t)
	defer cleanup()

	oldMem := rwRecycleMemBytes
	oldPut := rwRecyclePutCount
	rwRecycleMemBytes = 1
	rwRecyclePutCount = 1_000_000
	t.Cleanup(func() {
		rwRecycleMemBytes = oldMem
		rwRecyclePutCount = oldPut
	})

	ctx := context.Background()
	pool, err := NewDbSQLConnPool(ctx, dbPath, Config{
		DriverName:         "sqlite3",
		MaxConnections:     1,
		MinIdleConnections: 0,
		QueriesFunc:        gallerydb.NewCustomQueries,
		ThumbsDBPath:       thumbsDBPath,
	})
	if err != nil {
		t.Fatalf("NewDbSQLConnPool: %v", err)
	}
	t.Cleanup(func() { _ = pool.Close() })

	cpc, err := pool.Get()
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	initial := pool.NumConnections()

	pool.Put(cpc)

	if got := pool.NumConnections(); got != initial-1 {
		t.Fatalf("NumConnections after recycle = %d, want %d", got, initial-1)
	}
	if pool.NumIdleConnections() != 0 {
		t.Fatalf("idle connections = %d, want 0", pool.NumIdleConnections())
	}
}

func TestPut_RODoesNotRecycle(t *testing.T) {
	dbPath, thumbsDBPath, cleanup := setupTestDB(t)
	defer cleanup()

	oldMem := rwRecycleMemBytes
	oldPut := rwRecyclePutCount
	rwRecycleMemBytes = 1
	rwRecyclePutCount = 1
	t.Cleanup(func() {
		rwRecycleMemBytes = oldMem
		rwRecyclePutCount = oldPut
	})

	ctx := context.Background()
	pool, err := NewDbSQLConnPool(ctx, dbPath, Config{
		DriverName:         "sqlite3",
		ReadOnly:           true,
		MaxConnections:     1,
		MinIdleConnections: 0,
		QueriesFunc:        gallerydb.NewCustomQueries,
		ThumbsDBPath:       thumbsDBPath,
	})
	if err != nil {
		t.Fatalf("NewDbSQLConnPool: %v", err)
	}
	t.Cleanup(func() { _ = pool.Close() })

	cpc, err := pool.Get()
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	initial := pool.NumConnections()

	pool.Put(cpc)

	if got := pool.NumConnections(); got != initial {
		t.Fatalf("NumConnections = %d, want %d (no recycle)", got, initial)
	}
	if pool.NumIdleConnections() != 1 {
		t.Fatalf("idle connections = %d, want 1", pool.NumIdleConnections())
	}
}

func TestConcurrency(t *testing.T) {
	dbPath, thumbsDBPath, cleanup := setupTestDB(t)
	defer cleanup()

	ctx := context.Background()
	config := Config{
		DriverName:         "sqlite3",
		MaxConnections:     5,
		MinIdleConnections: 2,
		QueriesFunc:        gallerydb.NewCustomQueries,
		ThumbsDBPath:       thumbsDBPath,
	}

	pool, err := NewDbSQLConnPool(ctx, dbPath, config)
	if err != nil {
		t.Fatalf("failed to create pool: %v", err)
	}

	go pool.monitor()

	t.Run("concurrent get and put", func(t *testing.T) {
		const numGoroutines = 10
		const iterations = 5

		var wg sync.WaitGroup
		errChan := make(chan error, numGoroutines)

		for range numGoroutines {
			wg.Go(func() {
				for range iterations {
					cpc, err := pool.Get()
					if err != nil {
						if !errors.Is(err, ErrPoolClosed) {
							select {
							case errChan <- err:
							default:
							}
						}
						continue
					}

					// Simulate some work
					time.Sleep(time.Millisecond * 10)

					pool.Put(cpc)
				}
			})
		}

		// Wait for all goroutines to complete; WaitGroup completion is the
		// synchronization point (no sleep-based assert).
		wg.Wait()
		close(errChan)
		for err := range errChan {
			t.Errorf("goroutine error: %v", err)
		}
	})

	if err := pool.Close(); err != nil {
		t.Fatalf("failed to close pool: %v", err)
	}
}

func TestPragmaOptimize(t *testing.T) {
	dbPath, thumbsDBPath, cleanup := setupTestDB(t)
	defer cleanup()

	ctx := context.Background()
	config := Config{
		DriverName:         "sqlite3",
		MaxConnections:     2,
		MinIdleConnections: 1,
		QueriesFunc:        gallerydb.NewCustomQueries,
		ThumbsDBPath:       thumbsDBPath,
	}

	pool, err := NewDbSQLConnPool(ctx, dbPath, config)
	if err != nil {
		t.Fatalf("failed to create pool: %v", err)
	}
	defer pool.Close()

	cpc, err := pool.Get()
	if err != nil {
		t.Fatalf("failed to get connection: %v", err)
	}

	// Should not panic or error
	cpc.PragmaOptimize(ctx, PragmaOptimizeDefault)

	pool.Put(cpc)
}

func TestDB(t *testing.T) {
	dbPath, _, cleanup := setupTestDB(t)
	defer cleanup()

	ctx := context.Background()
	config := Config{
		DriverName:         "sqlite3",
		MaxConnections:     2,
		MinIdleConnections: 1,
		QueriesFunc:        gallerydb.NewCustomQueries,
	}

	pool, err := NewDbSQLConnPool(ctx, dbPath, config)
	if err != nil {
		t.Fatalf("failed to create pool: %v", err)
	}
	defer pool.Close()

	db := pool.DB()
	if db == nil {
		t.Fatal("DB() returned nil")
	}

	// Verify we can use the underlying sql.DB
	if err := db.PingContext(ctx); err != nil {
		t.Fatalf("ping failed: %v", err)
	}
}

func TestDbStats(t *testing.T) {
	dbPath, _, cleanup := setupTestDB(t)
	defer cleanup()

	ctx := context.Background()
	config := Config{
		DriverName:         "sqlite3",
		MaxConnections:     2,
		MinIdleConnections: 1,
		QueriesFunc:        gallerydb.NewCustomQueries,
	}

	pool, err := NewDbSQLConnPool(ctx, dbPath, config)
	if err != nil {
		t.Fatalf("failed to create pool: %v", err)
	}
	defer pool.Close()

	// Set MaxOpenConns on the underlying sql.DB
	pool.DB().SetMaxOpenConns(int(config.MaxConnections))

	stats := pool.DbStats()
	if stats.MaxOpenConnections != int(config.MaxConnections) {
		t.Errorf("MaxOpenConnections = %d, want %d", stats.MaxOpenConnections, config.MaxConnections)
	}
}

func TestConnectionError(t *testing.T) {
	err := &ConnectionError{
		Op:  "ping",
		Err: errors.New("connection reset"),
	}

	t.Run("error message", func(t *testing.T) {
		expected := "connection ping failed: connection reset"
		if err.Error() != expected {
			t.Errorf("error message = %q, want %q", err.Error(), expected)
		}
	})

	t.Run("unwrap", func(t *testing.T) {
		underlying := errors.Unwrap(err)
		if underlying == nil || underlying.Error() != "connection reset" {
			t.Errorf("unwrapped error = %v, want 'connection reset'", underlying)
		}
	})
}

// TestConnectionPoolInterface verifies that DbSQLConnPool implements the ConnectionPool interface.
// This test documents Phase 2a of the handler dependency refactor.
func TestConnectionPoolInterface(t *testing.T) {
	ctx := context.Background()
	dbPath, thumbsDBPath, _ := setupTestDB(t)

	pool, err := NewDbSQLConnPool(ctx, dbPath, Config{
		DriverName:         "sqlite3",
		MaxConnections:     5,
		MinIdleConnections: 1,
		QueriesFunc:        func(db gallerydb.DBTX) *gallerydb.CustomQueries { return nil },
		ThumbsDBPath:       thumbsDBPath,
	})
	if err != nil {
		t.Fatalf("failed to create pool: %v", err)
	}
	defer pool.Close()

	// Verify DbSQLConnPool implements ConnectionPool interface
	var _ ConnectionPool = pool

	// Test NumConnections method
	initialCount := pool.NumConnections()
	if initialCount != 0 {
		t.Errorf("expected initial NumConnections to be 0, got %d", initialCount)
	}

	// Get a connection and verify count increases
	conn, err := pool.Get()
	if err != nil {
		t.Fatalf("failed to get connection: %v", err)
	}

	countAfterGet := pool.NumConnections()
	if countAfterGet != 1 {
		t.Errorf("expected NumConnections to be 1 after Get, got %d", countAfterGet)
	}

	// Put the connection back and verify count stays the same
	pool.Put(conn)

	countAfterPut := pool.NumConnections()
	if countAfterPut != 1 {
		t.Errorf("expected NumConnections to be 1 after Put, got %d", countAfterPut)
	}
}

// TestConnectionPoolInterfaceMethods verifies each method of the ConnectionPool interface.
func TestConnectionPoolInterfaceMethods(t *testing.T) {
	ctx := context.Background()
	dbPath, thumbsDBPath, _ := setupTestDB(t)

	pool, err := NewDbSQLConnPool(ctx, dbPath, Config{
		DriverName:         "sqlite3",
		MaxConnections:     3,
		MinIdleConnections: 1,
		QueriesFunc:        func(db gallerydb.DBTX) *gallerydb.CustomQueries { return nil },
		ThumbsDBPath:       thumbsDBPath,
	})
	if err != nil {
		t.Fatalf("failed to create pool: %v", err)
	}
	// Note: defer pool.Close() removed - we close explicitly later to test the close behavior

	// Test Get
	conn1, err := pool.Get()
	if err != nil {
		t.Fatalf("Get() error = %v", err)
	}
	if conn1 == nil {
		t.Fatal("Get() returned nil connection")
	}

	// Test NumIdleConnections
	idleCount := pool.NumIdleConnections()
	if idleCount != 0 {
		t.Errorf("NumIdleConnections() = %d, want 0", idleCount)
	}

	// Test Put
	pool.Put(conn1)

	// After put, should have 1 idle connection
	idleCount = pool.NumIdleConnections()
	if idleCount != 1 {
		t.Errorf("NumIdleConnections() after Put = %d, want 1", idleCount)
	}

	// Test DB
	db := pool.DB()
	if db == nil {
		t.Fatal("DB() returned nil")
	}

	// Test NumConnections
	numConns := pool.NumConnections()
	if numConns != 1 {
		t.Errorf("NumConnections() = %d, want 1", numConns)
	}

	// Test Close (remove defer, close explicitly to test error case)
	// Note: we're removing the defer pool.Close() above for this test
	err = pool.Close()
	if err != nil {
		t.Errorf("Close() error = %v", err)
	}

	// After close, Get should return ErrPoolClosed
	_, err = pool.Get()
	if !errors.Is(err, ErrPoolClosed) {
		t.Errorf("Get() after Close error = %v, want ErrPoolClosed", err)
	}
}

func TestThumbsDBAttach(t *testing.T) {
	tempDir := t.TempDir()
	mainDBPath := filepath.Join(tempDir, "test.db")
	thumbsDBPath := filepath.Join(tempDir, "thumbs.db")

	// Initialize main database via migration
	d, err := iofs.New(migrations.FS, "migrations")
	if err != nil {
		t.Fatalf("iofs for main DB: %v", err)
	}
	mainMigrator, err := migrate.NewWithSourceInstance("iofs", d, "sqlite://"+filepath.ToSlash(mainDBPath))
	if err != nil {
		t.Fatalf("migrate for main DB: %v", err)
	}
	if upErr := mainMigrator.Up(); upErr != nil && !errors.Is(upErr, migrate.ErrNoChange) {
		mainMigrator.Close()
		t.Fatalf("main migrate up: %v", upErr)
	}
	mainMigrator.Close()

	// Initialize thumbs.db via migration
	m, err := migrations.NewThumbsMigrator(thumbsDBPath)
	if err != nil {
		t.Fatalf("NewThumbsMigrator: %v", err)
	}
	if upErr := m.Up(); upErr != nil && !errors.Is(upErr, migrate.ErrNoChange) {
		m.Close()
		t.Fatalf("thumbs migrate up: %v", upErr)
	}
	m.Close()

	ctx := context.Background()
	pool, err := NewDbSQLConnPool(ctx, mainDBPath,
		Config{
			DriverName:         "sqlite3",
			MaxConnections:     1,
			MinIdleConnections: 1,
			ThumbsDBPath:       thumbsDBPath,
		})
	if err != nil {
		t.Fatalf("NewDbSQLConnPool: %v", err)
	}
	defer pool.Close()

	cpc, err := pool.Get()
	if err != nil {
		t.Fatalf("pool.Get: %v", err)
	}
	defer pool.Put(cpc)

	// Verify thumbs schema is visible
	var name string
	err = cpc.Conn.QueryRowContext(ctx,
		`SELECT name FROM thumbs.sqlite_master WHERE type='table' AND name='thumbnail_blobs'`,
	).Scan(&name)
	if err != nil {
		t.Fatalf("thumbs.thumbnail_blobs not visible after ATTACH: %v", err)
	}
	if name != "thumbnail_blobs" {
		t.Errorf("expected thumbnail_blobs, got %q", name)
	}
}

func TestThumbsDBAttachPragmas(t *testing.T) {
	tempDir := t.TempDir()
	mainDBPath := filepath.Join(tempDir, "test.db")
	thumbsDBPath := filepath.Join(tempDir, "thumbs.db")

	// Initialize main database via migration
	d, err := iofs.New(migrations.FS, "migrations")
	if err != nil {
		t.Fatalf("iofs for main DB: %v", err)
	}
	mainMigrator, err := migrate.NewWithSourceInstance("iofs", d, "sqlite://"+filepath.ToSlash(mainDBPath))
	if err != nil {
		t.Fatalf("migrate for main DB: %v", err)
	}
	if upErr := mainMigrator.Up(); upErr != nil && !errors.Is(upErr, migrate.ErrNoChange) {
		mainMigrator.Close()
		t.Fatalf("main migrate up: %v", upErr)
	}
	mainMigrator.Close()

	// Initialize thumbs.db via migration
	m, err := migrations.NewThumbsMigrator(thumbsDBPath)
	if err != nil {
		t.Fatalf("NewThumbsMigrator: %v", err)
	}
	if upErr := m.Up(); upErr != nil && !errors.Is(upErr, migrate.ErrNoChange) {
		m.Close()
		t.Fatalf("thumbs migrate up: %v", upErr)
	}
	m.Close()

	ctx := context.Background()

	// Use a RW pool so that thumbs pragmas get applied
	pool, err := NewDbSQLConnPool(ctx, mainDBPath,
		Config{
			DriverName:         "sqlite3",
			MaxConnections:     1,
			MinIdleConnections: 1,
			ReadOnly:           false,
			ThumbsDBPath:       thumbsDBPath,
		})
	if err != nil {
		t.Fatalf("NewDbSQLConnPool: %v", err)
	}
	defer pool.Close()

	cpc, err := pool.Get()
	if err != nil {
		t.Fatalf("pool.Get: %v", err)
	}
	defer pool.Put(cpc)

	// Verify thumbs is in WAL mode
	var journalMode string
	err = cpc.Conn.QueryRowContext(ctx, `PRAGMA thumbs.journal_mode`).Scan(&journalMode)
	if err != nil {
		t.Fatalf("query thumbs journal_mode: %v", err)
	}
	if journalMode != "wal" {
		t.Errorf("thumbs journal_mode = %q, want %q", journalMode, "wal")
	}

	// Verify thumbs has NORMAL synchronous
	var syncMode int64
	err = cpc.Conn.QueryRowContext(ctx, `PRAGMA thumbs.synchronous`).Scan(&syncMode)
	if err != nil {
		t.Fatalf("query thumbs synchronous: %v", err)
	}
	if syncMode != 1 {
		t.Errorf("thumbs synchronous = %d, want %d (NORMAL)", syncMode, 1)
	}

	// Verify thumbs cache_size matches main DB setting (10240 pages)
	var cacheSize int64
	err = cpc.Conn.QueryRowContext(ctx, `PRAGMA thumbs.cache_size`).Scan(&cacheSize)
	if err != nil {
		t.Fatalf("query thumbs cache_size: %v", err)
	}
	// cache_size is reported in pages; positive value means pages, negative means kibibytes
	if cacheSize != 10240 {
		t.Errorf("thumbs cache_size = %d, want %d", cacheSize, 10240)
	}
}

func assertThumbsTableVisible(t *testing.T, ctx context.Context, conn *sql.Conn) {
	t.Helper()
	var name string
	err := conn.QueryRowContext(ctx,
		`SELECT name FROM thumbs.sqlite_master WHERE type='table' AND name='thumbnail_blobs'`,
	).Scan(&name)
	if err != nil {
		t.Fatalf("thumbs.thumbnail_blobs not visible: %v", err)
	}
	if name != "thumbnail_blobs" {
		t.Errorf("expected thumbnail_blobs, got %q", name)
	}
}

func TestIsThumbsDBAttached(t *testing.T) {
	dbPath, thumbsDBPath, cleanup := setupTestDB(t)
	defer cleanup()

	ctx := context.Background()
	db, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	defer db.Close()

	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatalf("db.Conn: %v", err)
	}
	defer conn.Close()

	attached, err := isThumbsDBAttached(conn, ctx)
	if err != nil {
		t.Fatalf("isThumbsDBAttached on fresh conn: %v", err)
	}
	if attached {
		t.Fatal("expected fresh connection to have thumbs unattached")
	}

	attachSQL := fmt.Sprintf("ATTACH DATABASE 'file:%s' AS thumbs", filepath.ToSlash(thumbsDBPath))
	if _, err = conn.ExecContext(ctx, attachSQL); err != nil {
		t.Fatalf("attach thumbs: %v", err)
	}

	attached, err = isThumbsDBAttached(conn, ctx)
	if err != nil {
		t.Fatalf("isThumbsDBAttached after attach: %v", err)
	}
	if !attached {
		t.Fatal("expected thumbs to be attached")
	}
}

// TestNewCpConn_RecycledDriverConnThumbsAlreadyAttached verifies that newCpConn
// skips ATTACH when pool.Conn() returns a recycled driver connection that still
// has the thumbs schema attached (Monitor shrink / sql.DB reuse path).
func TestNewCpConn_RecycledDriverConnThumbsAlreadyAttached(t *testing.T) {
	dbPath, thumbsDBPath, cleanup := setupTestDB(t)
	defer cleanup()

	ctx := context.Background()
	pool, err := NewDbSQLConnPool(ctx, dbPath, Config{
		DriverName:         "sqlite3",
		MaxConnections:     4,
		MinIdleConnections: 0,
		MonitorInterval:    0,
		QueriesFunc:        gallerydb.NewCustomQueries,
		ThumbsDBPath:       thumbsDBPath,
	})
	if err != nil {
		t.Fatalf("NewDbSQLConnPool: %v", err)
	}
	defer pool.Close()

	cpc1, err := pool.newCpConn()
	if err != nil {
		t.Fatalf("first newCpConn: %v", err)
	}
	assertThumbsTableVisible(t, ctx, cpc1.Conn)

	if err = cpc1.Close(); err != nil {
		t.Fatalf("close first connection: %v", err)
	}

	cpc2, err := pool.newCpConn()
	if err != nil {
		t.Fatalf("second newCpConn after driver conn recycle: %v", err)
	}
	defer cpc2.Close()

	assertThumbsTableVisible(t, ctx, cpc2.Conn)
}

func TestNeedsHealthCheck(t *testing.T) {
	tests := []struct {
		name      string
		threshold time.Duration
		idleSince time.Time
		want      bool
	}{
		{
			name:      "threshold zero always checks",
			threshold: 0,
			idleSince: time.Now(),
			want:      true,
		},
		{
			name:      "zero idle time never needs check",
			threshold: time.Minute,
			idleSince: time.Time{},
			want:      false,
		},
		{
			name:      "recent idle below threshold",
			threshold: time.Minute,
			idleSince: time.Now().Add(-30 * time.Second),
			want:      false,
		},
		{
			name:      "idle beyond threshold",
			threshold: time.Minute,
			idleSince: time.Now().Add(-2 * time.Minute),
			want:      true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := &DbSQLConnPool{healthCheckThreshold: tt.threshold}
			cpc := &CpConn{idleSince: tt.idleSince}
			if got := p.needsHealthCheck(cpc); got != tt.want {
				t.Errorf("needsHealthCheck() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestPragmaOptimize_Error(t *testing.T) {
	dbPath, thumbsDBPath, cleanup := setupTestDB(t)
	defer cleanup()

	ctx := context.Background()
	config := Config{
		DriverName:         "sqlite3",
		MaxConnections:     2,
		MinIdleConnections: 1,
		QueriesFunc:        gallerydb.NewCustomQueries,
		ThumbsDBPath:       thumbsDBPath,
	}

	pool, err := NewDbSQLConnPool(ctx, dbPath, config)
	if err != nil {
		t.Fatalf("failed to create pool: %v", err)
	}
	defer pool.Close()

	cpc, err := pool.Get()
	if err != nil {
		t.Fatalf("failed to get connection: %v", err)
	}

	// Close the underlying connection so PRAGMA optimize logs an error.
	if err := cpc.Conn.Close(); err != nil {
		t.Fatalf("failed to close connection: %v", err)
	}

	// Should not panic despite the closed connection.
	cpc.PragmaOptimize(ctx, PragmaOptimizeDefault)

	pool.Put(cpc)
}

func TestNewDbSQLConnPool_EmptyDriverName(t *testing.T) {
	dbPath, _, cleanup := setupTestDB(t)
	defer cleanup()

	ctx := context.Background()
	config := Config{
		DriverName:     "",
		MaxConnections: 1,
	}

	_, err := NewDbSQLConnPool(ctx, dbPath, config)
	if err == nil {
		t.Fatal("expected error for empty DriverName, got nil")
	}
	want := "DriverName must be specified in config"
	if err.Error() != want {
		t.Errorf("expected error %q, got %q", want, err.Error())
	}
}

func TestNewCpConn_ConnectError(t *testing.T) {
	dbPath, _, cleanup := setupTestDB(t)
	defer cleanup()

	ctx := context.Background()
	config := Config{
		DriverName:     "sqlite3",
		MaxConnections: 1,
	}

	pool, err := NewDbSQLConnPool(ctx, dbPath, config)
	if err != nil {
		t.Fatalf("failed to create pool: %v", err)
	}

	// Force subsequent connection attempts to fail.
	if closeErr := pool.DB().Close(); closeErr != nil {
		t.Fatalf("failed to close underlying DB: %v", closeErr)
	}

	_, err = pool.Get()
	if err == nil {
		t.Fatal("expected error after closing underlying DB, got nil")
	}
	var connErr *ConnectionError
	if !errors.As(err, &connErr) || connErr.Op != "connect" {
		t.Fatalf("expected connect ConnectionError, got %v", err)
	}
	// Pool.Close() is intentionally not called; the underlying DB is already closed.
}

func TestNewCpConn_AttachError(t *testing.T) {
	dbPath, _, cleanup := setupTestDB(t)
	defer cleanup()

	// Create a file that is not a valid SQLite database.
	badThumbs := filepath.Join(t.TempDir(), "notadb.txt")
	if err := os.WriteFile(badThumbs, []byte("not a database"), 0644); err != nil {
		t.Fatalf("failed to write bad thumbs file: %v", err)
	}

	ctx := context.Background()
	config := Config{
		DriverName:     "sqlite3",
		MaxConnections: 1,
		ThumbsDBPath:   badThumbs,
	}

	pool, err := NewDbSQLConnPool(ctx, dbPath, config)
	if err != nil {
		t.Fatalf("failed to create pool: %v", err)
	}
	defer pool.Close()

	_, err = pool.Get()
	if err == nil {
		t.Fatal("expected attach error, got nil")
	}
	if !strings.Contains(err.Error(), "attach thumbs database") {
		t.Fatalf("expected attach thumbs database error, got %v", err)
	}
}

func TestNewCpConn_ThumbsPragmasError(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("Skipping permission test as root, which bypasses permissions")
	}
	dbPath, thumbsDBPath, cleanup := setupTestDB(t)
	defer cleanup()

	// Make the existing thumbs database read-only so post-attach pragmas fail.
	if err := os.Chmod(thumbsDBPath, 0444); err != nil {
		t.Fatalf("failed to chmod thumbs db: %v", err)
	}
	defer os.Chmod(thumbsDBPath, 0644)

	ctx := context.Background()
	config := Config{
		DriverName:     "sqlite3",
		MaxConnections: 1,
		ReadOnly:       false,
		ThumbsDBPath:   thumbsDBPath,
	}

	pool, err := NewDbSQLConnPool(ctx, dbPath, config)
	if err != nil {
		t.Fatalf("failed to create pool: %v", err)
	}
	defer pool.Close()

	_, err = pool.Get()
	if err == nil {
		t.Fatal("expected thumbs pragmas error, got nil")
	}
	if !strings.Contains(err.Error(), "set thumbs pragmas") && !strings.Contains(err.Error(), "attach thumbs database") {
		t.Fatalf("expected thumbs database error, got %v", err)
	}
}

func TestNewCpConn_PrepareQueriesError(t *testing.T) {
	// Use an empty main database so PrepareCustomQueries fails.
	emptyDBPath := filepath.Join(t.TempDir(), "empty.db")
	emptyDB, err := sql.Open("sqlite3", emptyDBPath)
	if err != nil {
		t.Fatalf("failed to open empty DB: %v", err)
	}
	if closeErr := emptyDB.Close(); closeErr != nil {
		t.Fatalf("failed to close empty DB: %v", closeErr)
	}

	_, thumbsDBPath, thumbsCleanup := setupTestDB(t)
	defer thumbsCleanup()

	ctx := context.Background()
	config := Config{
		DriverName:     "sqlite3",
		MaxConnections: 1,
		ThumbsDBPath:   thumbsDBPath,
	}

	pool, err := NewDbSQLConnPool(ctx, emptyDBPath, config)
	if err != nil {
		t.Fatalf("failed to create pool: %v", err)
	}
	defer pool.Close()

	_, err = pool.Get()
	if err == nil {
		t.Fatal("expected prepare queries error, got nil")
	}
	if !strings.Contains(err.Error(), "error preparing custom queries") {
		t.Fatalf("expected error preparing custom queries, got %v", err)
	}
}

func TestGet_HealthCheckFailureOnFastPath(t *testing.T) {
	dbPath, thumbsDBPath, cleanup := setupTestDB(t)
	defer cleanup()

	ctx := context.Background()
	config := Config{
		DriverName:           "sqlite3",
		MaxConnections:       2,
		MinIdleConnections:   1,
		QueriesFunc:          gallerydb.NewCustomQueries,
		ThumbsDBPath:         thumbsDBPath,
		HealthCheckThreshold: -1, // force ping on every Get (negative avoids default 30s)
	}

	pool, err := NewDbSQLConnPool(ctx, dbPath, config)
	if err != nil {
		t.Fatalf("failed to create pool: %v", err)
	}
	defer pool.Close()

	cpc, err := pool.Get()
	if err != nil {
		t.Fatalf("failed to get connection: %v", err)
	}

	// Force sql.DB to discard the closed underlying driver connection so the
	// replacement connection gets a fresh one and can re-attach thumbs.
	pool.DB().SetMaxIdleConns(0)

	// Break the connection and return it to the pool.
	if closeErr := cpc.Close(); closeErr != nil {
		// Expected: connection close error because the connection is already broken.
		t.Logf("close returned expected error: %v", closeErr)
	}
	pool.Put(cpc)

	// The next Get should detect the broken idle connection and replace it.
	got, err := pool.Get()
	if err != nil {
		t.Fatalf("Get after bad idle connection: %v", err)
	}
	if got == cpc {
		t.Fatal("expected a new connection, got the same broken connection")
	}
	if err := got.Conn.PingContext(ctx); err != nil {
		t.Fatalf("replacement connection is not healthy: %v", err)
	}
	pool.Put(got)
}

func TestGet_BlockedWaitHealthCheckFailure(t *testing.T) {
	dbPath, thumbsDBPath, cleanup := setupTestDB(t)
	defer cleanup()

	ctx := context.Background()
	config := Config{
		DriverName:           "sqlite3",
		MaxConnections:       1,
		MinIdleConnections:   0,
		QueriesFunc:          gallerydb.NewCustomQueries,
		ThumbsDBPath:         thumbsDBPath,
		HealthCheckThreshold: -1, // force ping on every Get (negative avoids default 30s)
		MonitorInterval:      0,
	}

	pool, err := NewDbSQLConnPool(ctx, dbPath, config)
	if err != nil {
		t.Fatalf("failed to create pool: %v", err)
	}
	defer pool.Close()

	cpc, err := pool.Get()
	if err != nil {
		t.Fatalf("failed to get connection: %v", err)
	}

	// Force sql.DB to discard the closed underlying driver connection so the
	// replacement connection gets a fresh one and can re-attach thumbs.
	pool.DB().SetMaxIdleConns(0)

	// Break the only connection.
	if closeErr := cpc.Close(); closeErr != nil {
		// Expected: connection close error because the connection is already broken.
		t.Logf("close returned expected error: %v", closeErr)
	}

	// Start a Get that will block until the broken connection is returned.
	// With MaxConnections=1 and the only connection checked out, Get must wait
	// on the acquire channel, so no sleep is needed to reach the blocked state.
	started := make(chan struct{})
	gotConn := make(chan *CpConn, 1)
	gotErr := make(chan error, 1)
	go func() {
		close(started)
		c, err := pool.Get()
		if err != nil {
			gotErr <- err
			return
		}
		gotConn <- c
	}()
	<-started

	// Return the broken connection; Get should discard it and create a replacement.
	pool.Put(cpc)

	select {
	case c := <-gotConn:
		if c == cpc {
			t.Fatal("expected a new connection, got the same broken connection")
		}
		if err := c.Conn.PingContext(ctx); err != nil {
			t.Fatalf("replacement connection is not healthy: %v", err)
		}
		pool.Put(c)
	case err := <-gotErr:
		t.Fatalf("blocked Get returned error: %v", err)
	case <-time.After(3 * time.Second):
		t.Fatal("blocked Get timed out")
	}
}

func TestGet_BlockedWaitNewConnectionFailure(t *testing.T) {
	dbPath, thumbsDBPath, cleanup := setupTestDB(t)
	defer cleanup()

	ctx := context.Background()
	config := Config{
		DriverName:           "sqlite3",
		MaxConnections:       1,
		MinIdleConnections:   0,
		QueriesFunc:          gallerydb.NewCustomQueries,
		ThumbsDBPath:         thumbsDBPath,
		HealthCheckThreshold: -1, // force ping on every Get (negative avoids default 30s)
		MonitorInterval:      0,
	}

	pool, err := NewDbSQLConnPool(ctx, dbPath, config)
	if err != nil {
		t.Fatalf("failed to create pool: %v", err)
	}
	// Intentionally no defer Close; we close the underlying DB ourselves.

	cpc, err := pool.Get()
	if err != nil {
		t.Fatalf("failed to get connection: %v", err)
	}

	// Break the checked-out connection so the blocked Get's health check fails.
	if err := cpc.Close(); err != nil {
		// Expected: connection close error because the connection is already broken.
		t.Logf("close returned expected error: %v", err)
	}

	// Break the whole pool so no replacement connection can be created.
	if err := pool.DB().Close(); err != nil {
		t.Fatalf("failed to close underlying DB: %v", err)
	}

	// With MaxConnections=1 and the only connection checked out, Get must wait
	// on the acquire channel, so no sleep is needed to reach the blocked state.
	started := make(chan struct{})
	gotErr := make(chan error, 1)
	go func() {
		close(started)
		_, err := pool.Get()
		gotErr <- err
	}()
	<-started

	// Return the broken connection; Get should ping it, fail, then fail to create a new one.
	pool.Put(cpc)

	select {
	case err := <-gotErr:
		if err == nil {
			t.Fatal("expected error from blocked Get, got nil")
		}
		if _, ok := errors.AsType[*ConnectionError](err); !ok {
			t.Fatalf("expected ConnectionError, got %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("blocked Get timed out")
	}
}

func TestPut_DoneChannelDuringShutdown(t *testing.T) {
	dbPath, thumbsDBPath, cleanup := setupTestDB(t)
	defer cleanup()

	ctx := context.Background()
	configA := Config{
		DriverName:         "sqlite3",
		MaxConnections:     2,
		MinIdleConnections: 0,
		QueriesFunc:        gallerydb.NewCustomQueries,
		ThumbsDBPath:       thumbsDBPath,
		MonitorInterval:    0,
	}

	poolA, err := NewDbSQLConnPool(ctx, dbPath, configA)
	if err != nil {
		t.Fatalf("failed to create pool A: %v", err)
	}
	setPoolShutdownWaitForTest(t, poolA, testShutdownWait)
	// The test closes poolA.done directly, so poolA.Close would panic. Close
	// poolA's connections and database here instead.
	defer func() {
		for len(poolA.connections) > 0 {
			_ = (<-poolA.connections).Close()
		}
		if closeErr := poolA.pool.Close(); closeErr != nil {
			t.Errorf("close pool A database: %v", closeErr)
		}
	}()

	// Fill poolA's channel with both of its connections.
	cpcA1, err := poolA.Get()
	if err != nil {
		t.Fatalf("failed to get first connection: %v", err)
	}
	cpcA2, err := poolA.Get()
	if err != nil {
		t.Fatalf("failed to get second connection: %v", err)
	}
	poolA.Put(cpcA1)
	poolA.Put(cpcA2)

	if poolA.NumIdleConnections() != 2 {
		t.Fatalf("pre-condition failed: expected 2 idle connections, got %d", poolA.NumIdleConnections())
	}

	// Close the done channel without setting closed so the ticker branch can run.
	close(poolA.done)

	// Create a second pool and get a connection to Put into poolA. poolA's
	// channel is full, so the send blocks and the select takes the done branch.
	dbPathB, thumbsDBPathB, cleanupB := setupTestDB(t)
	defer cleanupB()

	poolB, err := NewDbSQLConnPool(ctx, dbPathB, Config{
		DriverName:         "sqlite3",
		MaxConnections:     1,
		MinIdleConnections: 0,
		QueriesFunc:        gallerydb.NewCustomQueries,
		ThumbsDBPath:       thumbsDBPathB,
		MonitorInterval:    0,
	})
	if err != nil {
		t.Fatalf("failed to create pool B: %v", err)
	}
	setPoolShutdownWaitForTest(t, poolB, testShutdownWait)
	defer poolB.Close()

	cpcB, err := poolB.Get()
	if err != nil {
		t.Fatalf("failed to get connection from pool B: %v", err)
	}

	poolA.Put(cpcB)

	if poolA.NumConnections() != 1 {
		t.Errorf("expected poolA total connections to drop to 1 after done-branch close, got %d", poolA.NumConnections())
	}
}

func TestPut_ChannelFullFallback(t *testing.T) {
	dbPath, thumbsDBPath, cleanup := setupTestDB(t)
	defer cleanup()

	ctx := context.Background()
	configA := Config{
		DriverName:         "sqlite3",
		MaxConnections:     1,
		MinIdleConnections: 0,
		QueriesFunc:        gallerydb.NewCustomQueries,
		ThumbsDBPath:       thumbsDBPath,
		MonitorInterval:    0,
	}

	poolA, err := NewDbSQLConnPool(ctx, dbPath, configA)
	if err != nil {
		t.Fatalf("failed to create pool A: %v", err)
	}
	setPoolShutdownWaitForTest(t, poolA, testShutdownWait)
	defer poolA.Close()

	// Fill poolA's channel with its own connection.
	cpcA, err := poolA.Get()
	if err != nil {
		t.Fatalf("failed to get connection from pool A: %v", err)
	}
	poolA.Put(cpcA)

	if poolA.NumIdleConnections() != 1 {
		t.Fatalf("pre-condition failed: expected 1 idle connection in pool A, got %d", poolA.NumIdleConnections())
	}

	// Create a second pool with a separate database.
	dbPathB, thumbsDBPathB, cleanupB := setupTestDB(t)
	defer cleanupB()

	poolB, err := NewDbSQLConnPool(ctx, dbPathB, Config{
		DriverName:         "sqlite3",
		MaxConnections:     1,
		MinIdleConnections: 0,
		QueriesFunc:        gallerydb.NewCustomQueries,
		ThumbsDBPath:       thumbsDBPathB,
		MonitorInterval:    0,
	})
	if err != nil {
		t.Fatalf("failed to create pool B: %v", err)
	}
	setPoolShutdownWaitForTest(t, poolB, testShutdownWait)
	defer poolB.Close()

	cpcB, err := poolB.Get()
	if err != nil {
		t.Fatalf("failed to get connection from pool B: %v", err)
	}

	// Returning B's connection to A should hit the channel-full fallback.
	poolA.Put(cpcB)

	if poolA.NumIdleConnections() != 1 {
		t.Errorf("expected pool A idle count to remain 1, got %d", poolA.NumIdleConnections())
	}
	if poolA.NumConnections() != 0 {
		t.Errorf("expected pool A total connections to drop to 0 after fallback close, got %d", poolA.NumConnections())
	}
}

func TestMonitor_NewCpConnFailure(t *testing.T) {
	dbPath, thumbsDBPath, cleanup := setupTestDB(t)
	defer cleanup()

	ctx := context.Background()
	config := Config{
		DriverName:         "sqlite3",
		MaxConnections:     2,
		MinIdleConnections: 2,
		QueriesFunc:        gallerydb.NewCustomQueries,
		ThumbsDBPath:       thumbsDBPath,
		MonitorInterval:    0, // auto-start disabled
	}

	pool, err := NewDbSQLConnPool(ctx, dbPath, config)
	if err != nil {
		t.Fatalf("failed to create pool: %v", err)
	}
	// Intentionally no defer Close; we close the underlying DB ourselves.

	// Close the underlying DB so the monitor's growth attempt fails.
	if closeErr := pool.DB().Close(); closeErr != nil {
		t.Fatalf("failed to close underlying DB: %v", closeErr)
	}

	// Watch the default logger for the monitor's connection-failure message so
	// we can wait for the failure path deterministically instead of sleeping.
	attempted := make(chan struct{}, 1)
	prevDefault := slog.Default()
	slog.SetDefault(slog.New(&logSignalHandler{
		inner: prevDefault.Handler(),
		msg:   "failed to create connection",
		sig:   attempted,
	}))
	defer slog.SetDefault(prevDefault)

	// Start the monitor with a short interval after the DB is already closed.
	pool.monitorInterval = 50 * time.Millisecond
	go pool.monitor()

	// Wait until the monitor has attempted growth and hit the newCpConn error
	// path (signalled via its failure log).
	select {
	case <-attempted:
	case <-time.After(3 * time.Second):
		t.Fatal("monitor never attempted to create a connection")
	}

	// The pool should not have grown to minIdleConnections.
	if pool.NumConnections() >= int64(config.MinIdleConnections) {
		t.Errorf("expected pool to remain below minIdle after monitor failure, got %d", pool.NumConnections())
	}

	// Stop the monitor. The underlying DB is already closed, so Close's final
	// db.Close() returns an error; ignore it.
	_ = pool.Close()
}

func TestMonitor_ClosedEarlyReturn(t *testing.T) {
	dbPath, thumbsDBPath, cleanup := setupTestDB(t)
	defer cleanup()

	ctx := context.Background()
	config := Config{
		DriverName:         "sqlite3",
		MaxConnections:     1,
		MinIdleConnections: 0,
		QueriesFunc:        gallerydb.NewCustomQueries,
		ThumbsDBPath:       thumbsDBPath,
		MonitorInterval:    10 * time.Millisecond,
	}

	pool, err := NewDbSQLConnPool(ctx, dbPath, config)
	if err != nil {
		t.Fatalf("failed to create pool: %v", err)
	}
	defer pool.Close()

	// Signal closed without closing the done channel so the ticker branch can run.
	pool.closed.Store(true)

	done := make(chan struct{})
	go func() {
		pool.monitor()
		close(done)
	}()

	select {
	case <-done:
		// Expected: monitor saw closed==true on the first tick and returned.
	case <-time.After(3 * time.Second):
		t.Fatal("monitor did not return promptly after closed was set")
	}
}
