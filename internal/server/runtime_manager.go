package server

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lbe/sfpg-go/internal/log"
	"github.com/lbe/sfpg-go/internal/server/metrics"
)

var (
	// osExit is a testable hook for os.Exit used by RuntimeManager.exit.
	osExit = os.Exit
)

// RuntimeManager owns application lifecycle, HTTP server, and restart state.
type RuntimeManager struct {
	cancel           context.CancelFunc
	ctx              context.Context
	wg               sync.WaitGroup
	stopProfiler     func()
	metricsCollector *metrics.Collector
	version          string

	restartRequired  atomic.Bool
	restartRequested atomic.Bool
	// stopMu orders a restart request against stop: once the app is stopping,
	// a restart is not requested.
	stopMu       sync.Mutex
	httpServerMu sync.Mutex
	httpServer   *http.Server
	execCommand  func(path string, args []string, env []string) error
	shutdownOnce sync.Once
	poolDone     chan struct{}

	galleryStats *GalleryStats

	testSeams RuntimeManagerTestSeams
	onListen  func()
}

// NewRuntimeManager constructs a runtime manager with a cancellable child context.
func NewRuntimeManager(parent context.Context) *RuntimeManager {
	ctx, cancel := context.WithCancel(parent)
	return &RuntimeManager{
		ctx:          ctx,
		cancel:       cancel,
		execCommand:  execReplacement,
		galleryStats: &GalleryStats{},
	}
}

// SetOnListen registers a callback invoked after the HTTP server begins listening.
func (m *RuntimeManager) SetOnListen(fn func()) {
	m.onListen = fn
}

// ─── Serve ──────────────────────────────────────────────────────────

// Serve starts the HTTP server and blocks until shutdown, error, or context cancellation.
func (m *RuntimeManager) Serve(handler http.Handler, addr string) error {
	if m.testSeams.BeforeListen != nil {
		m.testSeams.BeforeListen()
	}
	if m.IsRestartRequested() {
		slog.Info("restart already requested; skipping listen")
		return nil
	}

	m.httpServerMu.Lock()
	m.httpServer = &http.Server{Addr: addr, Handler: handler}
	httpServer := m.httpServer
	m.httpServerMu.Unlock()

	if m.IsRestartRequested() {
		slog.Info("restart already requested; skipping listen")
		return nil
	}

	slog.Info("starting web server", "addr", addr)

	serverErr := make(chan error, 1)
	go func() {
		if err := httpServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			serverErr <- err
		}
		close(serverErr)
	}()

	if m.onListen != nil {
		m.onListen()
	}

	select {
	case err := <-serverErr:
		if err != nil {
			return fmt.Errorf("server error: %w", err)
		}
		return nil
	case <-m.ctx.Done():
		slog.Info("context cancelled, shutting down server")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		m.httpServerMu.Lock()
		shutdownServer := m.httpServer
		m.httpServerMu.Unlock()
		if shutdownServer != nil {
			if err := m.shutdownServer(shutdownCtx, shutdownServer); err != nil {
				slog.Error("error during server shutdown", "err", err)
			}
		}
		return nil
	}
}

func (m *RuntimeManager) shutdownServer(ctx context.Context, srv *http.Server) error {
	if m.testSeams.Shutdown != nil {
		return m.testSeams.Shutdown(ctx)
	}
	return srv.Shutdown(ctx)
}

// ─── Restart ────────────────────────────────────────────────────────

// SetRestartRequired records whether a configuration change requires process restart.
func (m *RuntimeManager) SetRestartRequired(b bool) { m.restartRequired.Store(b) }

// IsRestartRequested reports whether a process restart has been requested.
func (m *RuntimeManager) IsRestartRequested() bool { return m.restartRequested.Load() }

// RestartRequired reports whether configuration changes require a restart.
func (m *RuntimeManager) RestartRequired() bool { return m.restartRequired.Load() }

// stop cancels the app context. A restart requested afterwards is refused.
func (m *RuntimeManager) stop() {
	m.stopMu.Lock()
	defer m.stopMu.Unlock()
	if m.cancel != nil {
		m.cancel()
	}
}

// TriggerRestart gracefully shuts down the HTTP server to prepare for exec
// restart. Once the app is stopping, it does nothing: a stop is not turned
// into a restart.
func (m *RuntimeManager) TriggerRestart() {
	m.stopMu.Lock()
	if m.ctx != nil && m.ctx.Err() != nil {
		m.stopMu.Unlock()
		slog.Info("process restart not requested: the app is stopping")
		return
	}
	slog.Info("process restart requested")
	m.restartRequested.Store(true)
	m.stopMu.Unlock()
	m.httpServerMu.Lock()
	srv := m.httpServer
	m.httpServerMu.Unlock()
	if srv == nil {
		slog.Warn("no HTTP server running, cannot gracefully shut down before restart")
		return
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := m.shutdownServer(shutdownCtx, srv); err != nil {
		slog.Error("error during graceful shutdown before restart", "err", err)
	}
}

// skipStartupDiscoveryEnv marks a process image spawned by ExecRestart so the
// new instance skips the automatic startup file discovery walk.
const skipStartupDiscoveryEnv = "SEPG_SKIP_STARTUP_DISCOVERY"

// setEnvValue returns env with key set to value, replacing an existing entry.
func setEnvValue(env []string, key, value string) []string {
	out := make([]string, 0, len(env)+1)
	prefix := key + "="
	found := false
	for _, kv := range env {
		if strings.HasPrefix(kv, prefix) {
			out = append(out, prefix+value)
			found = true
			continue
		}
		out = append(out, kv)
	}
	if !found {
		out = append(out, prefix+value)
	}
	return out
}

// environWithSkipStartupDiscovery returns env with skipStartupDiscoveryEnv set
// to "1", replacing an existing value (including "0") instead of appending.
func environWithSkipStartupDiscovery(env []string) []string {
	return setEnvValue(env, skipStartupDiscoveryEnv, "1")
}

// environForExecRestart returns the env for the replacement process after an
// in-app restart (exec on Unix, started child on Windows).
func environForExecRestart(env []string, logFile string) []string {
	env = environWithSkipStartupDiscovery(env)
	if logFile != "" {
		env = setEnvValue(env, log.ContinueLogFileEnv, logFile)
	}
	return env
}

// envTruthySkipStartupDiscovery reports whether env carries skipStartupDiscoveryEnv
// with the exact value "1". Missing keys and other values (e.g. "0") are false.
func envTruthySkipStartupDiscovery(env []string) bool {
	prefix := skipStartupDiscoveryEnv + "="
	return slices.Contains(env, prefix+"1")
}

// ExecRestart replaces the process with a fresh instance: it execs in place on
// Unix, and on Windows starts a replacement, waits for it, and exits with its
// exit code.
// logFile is the absolute path to append after restart; empty skips SEPG_LOG_FILE.
func (m *RuntimeManager) ExecRestart(logFile string) {
	exe, err := os.Executable()
	if m.testSeams.Executable != nil {
		exe, err = m.testSeams.Executable()
	}
	if err != nil {
		slog.Error("failed to get executable path", "err", err)
		m.exit(1)
		return
	}
	slog.Info("re-executing process", "exe", exe, "args", os.Args)
	execCmd := m.execCommand
	if m.testSeams.ExecCommand != nil {
		execCmd = m.testSeams.ExecCommand
	}
	if execCmd == nil {
		execCmd = execReplacement
	}
	if err := execCmd(exe, os.Args, environForExecRestart(os.Environ(), logFile)); err != nil {
		slog.Error("failed to exec new process image", "err", err)
		m.exit(1)
		return
	}
	m.exit(0)
}

func (m *RuntimeManager) exit(code int) {
	if m.testSeams.Exit != nil {
		m.testSeams.Exit(code)
		return
	}
	osExit(code)
}

// ─── Gallery stats ──────────────────────────────────────────────────

// GalleryStats returns the live atomic-counter cache, never nil.
func (m *RuntimeManager) GalleryStats() *GalleryStats { return m.galleryStats }
