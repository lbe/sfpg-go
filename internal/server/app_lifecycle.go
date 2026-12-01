package server

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"net/http"
	"runtime"
	"time"

	"github.com/lbe/sfpg-go/internal/dbconnpool"
	"github.com/lbe/sfpg-go/internal/profiler"
	"github.com/lbe/sfpg-go/internal/server/auth"
	"github.com/lbe/sfpg-go/internal/server/cachepreload"
	"github.com/lbe/sfpg-go/internal/server/config"
	"github.com/lbe/sfpg-go/internal/server/interfaces"
	"github.com/lbe/sfpg-go/internal/server/metrics"
	"github.com/lbe/sfpg-go/internal/server/session"
)

// Shutdown gracefully stops the application: drains the write batcher, cancels
// the main context, waits for background goroutines and the worker pool,
// closes database pools and the logger. Safe to call multiple times.
func (app *App) Shutdown() {
	app.RuntimeManager.shutdownOnce.Do(func() {
		app.LogProfileLocation()

		app.RuntimeManager.stop()
		if app.RuntimeManager.poolDone != nil {
			<-app.RuntimeManager.poolDone
		}
		app.RuntimeManager.wg.Wait()

		// A discovery run may still be draining or rebuilding; wait for it
		// before the pools close.
		if app.SubsystemManager.discovery != nil {
			app.SubsystemManager.discovery.Wait()
		}

		app.SubsystemManager.Shutdown()
		// Subsystem scheduler stops via RuntimeManager.stop above; Start waits for
		// active tasks before returning. Do not call scheduler.Shutdown here — it
		// returns ErrSchedulerRunning while Start is still in its run loop.

		app.shutdownWriteBatcher()

		// Run PRAGMA optimize before closing pools (after batcher is closed).
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		app.runShutdownPragmaOptimize(ctx)

		if app.InfrastructureService.testSeams.BeforeCloseDatabasePools != nil {
			app.InfrastructureService.testSeams.BeforeCloseDatabasePools()
		}
		app.closeDatabasePools()

		if app.logger != nil {
			if err := app.logger.Shutdown(); err != nil {
				slog.Error("error shutting down logger", "err", err)
			}
		}
	})
}

// LogProfileLocation logs the profile directory and stops the profiler if active.
// This should be called before shutdown to ensure profile location is logged to both console and file.
// Idempotent: safe to call multiple times.
func (app *App) LogProfileLocation() {
	stop := app.RuntimeManager.stopProfiler
	if stop == nil {
		return
	}
	app.RuntimeManager.stopProfiler = nil
	stop()
	// Log after stopping to ensure profile is flushed
	if dir := profiler.Dir(); dir != "" {
		slog.Info("Profile artifacts written", "dir", dir)
	}
}

// Forwarding methods keep the public App API stable while ownership lives in
// the named manager fields. These replace the previous anonymous-embedding
// promotion so callers do not depend on embedded-method resolution.

// EnsureSession creates the session store and manager if not already set.
func (app *App) EnsureSession(getOptionsConfig func() *session.OptionsConfig) {
	app.SessionAuthFacade.EnsureSession(getOptionsConfig)
}

// IsAuthenticated reports whether the request has a valid authenticated session.
func (app *App) IsAuthenticated(w http.ResponseWriter, r *http.Request) bool {
	return app.SessionAuthFacade.IsAuthenticated(w, r)
}

// GetEffectiveTheme returns the effective theme for a request.
func (app *App) GetEffectiveTheme(r *http.Request, getThemes func() []string, defaultTheme string) string {
	return app.SessionAuthFacade.GetEffectiveTheme(r, getThemes, defaultTheme)
}

// GetAdminUsername retrieves the administrator's username from the database.
func (app *App) GetAdminUsername(ctx context.Context, pool *dbconnpool.DbSQLConnPool) (string, error) {
	return app.SessionAuthFacade.GetAdminUsername(ctx, pool)
}

// Build creates all handler instances using ServerDeps.
func (app *App) Build(templateFS fs.FS, appDeps interfaces.ServerDeps, authSvc auth.AuthService, sm session.SessionManager, dbRoPool, dbRwPool *dbconnpool.DbSQLConnPool, ctx context.Context, configService config.ConfigService, getETagVersion func() string, metricsCollector *metrics.Collector) error {
	return app.HandlerManager.Build(templateFS, appDeps, authSvc, sm, dbRoPool, dbRwPool, ctx, configService, getETagVersion, metricsCollector)
}

// SetPreloadService wires the preload service into gallery handlers.
func (app *App) SetPreloadService(pm cachepreload.PreloadService) {
	app.HandlerManager.SetPreloadService(pm)
}

// Start creates all subsystems from config.
func (app *App) Start(ctx context.Context, cfg *config.Config, minPoolWorkers, maxPoolWorkers int, imagesDir, normalizedImagesDir string, removeImagesDirPrefixFn func(string, string) (string, error), getRouter func() http.Handler, getHandlerQueries func(*dbconnpool.CpConn) interfaces.HandlerQueries, getETagVersion func() string) error {
	stats := app.RuntimeManager.GalleryStats()
	return app.SubsystemManager.Start(ctx, cfg, minPoolWorkers, maxPoolWorkers, imagesDir, normalizedImagesDir, removeImagesDirPrefixFn, getRouter, getHandlerQueries, getETagVersion,
		func(d int) { stats.markRunning(int32(d)) }, stats.addFile)
}

// WireMetrics connects subsystem metrics to the collector.
func (app *App) WireMetrics(collector *metrics.Collector) {
	app.SubsystemManager.WireMetrics(collector)
}

// Forwarding methods for RuntimeManager-owned lifecycle operations.
// These keep the public App API stable while ownership lives in RuntimeManager.

// IsRestartRequested reports whether a process restart has been requested.
func (app *App) IsRestartRequested() bool {
	return app.RuntimeManager.IsRestartRequested()
}

// TriggerRestart gracefully shuts down the server so Serve returns.
func (app *App) TriggerRestart() {
	app.RuntimeManager.TriggerRestart()
	if app.testSeams.OnTriggerRestart != nil {
		app.testSeams.OnTriggerRestart()
	}
}

// ExecRestart replaces the current process image.
func (app *App) ExecRestart() {
	var logFile string
	if app.logger != nil {
		logFile = app.logger.FilePath()
	}
	app.RuntimeManager.ExecRestart(logFile)
}

// MemoryReclaimerConfig holds the configuration for the memory reclaimer.
type MemoryReclaimerConfig struct {
	InitialDelay  time.Duration
	CheckInterval time.Duration
	IdleThreshold time.Duration
	FreeMemFunc   func()
}

// memoryReclaimer is a background goroutine that periodically checks if the application is idle
// and, if so, triggers a garbage collection and releases unused memory back to the OS.
func (app *App) memoryReclaimer(cfg MemoryReclaimerConfig) {
	app.RuntimeManager.wg.Add(1)
	defer app.RuntimeManager.wg.Done()

	// Start checking after an initial delay.
	initialDelay := time.NewTimer(cfg.InitialDelay)
	ctx := app.getCtx()
	select {
	case <-initialDelay.C:
	case <-ctx.Done():
		initialDelay.Stop()
		return
	}

	ticker := time.NewTicker(cfg.CheckInterval)
	defer ticker.Stop()

	for {
		ctx := app.getCtx()
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			isQueueEmpty := app.SubsystemManager.discovery.QueueLen() == 0
			timeSinceLastCompletion := app.SubsystemManager.pool.TimeSinceLastCompletion()

			if isQueueEmpty && timeSinceLastCompletion > cfg.IdleThreshold {
				runtime.GC()      // 1. Trigger a GC
				cfg.FreeMemFunc() // 2. Release unused memory to the OS
			}
		}
	}
}

// stoppingCacheBatchLoad is the result of StartCacheBatchLoad once the app is
// stopping.
func stoppingCacheBatchLoad() interfaces.StartCacheBatchLoadResult {
	return interfaces.StartCacheBatchLoadResult{
		Blocked: true,
		Message: "Cache batch load not started: the server is stopping",
	}
}

// StartCacheBatchLoad attempts to start cache batch load. Returns blocked=true when
// discovery is active or the app is stopping (caller should return 409). Starts the
// run in a goroutine on success; Shutdown waits for it.
func (app *App) StartCacheBatchLoad() (interfaces.StartCacheBatchLoadResult, error) {
	ctx := app.getCtx()

	var active bool
	var err error
	if app.testSeams.ModuleStateActive != nil {
		active, err = app.testSeams.ModuleStateActive()
	} else if app.SubsystemManager.moduleStateService != nil {
		active, err = app.SubsystemManager.moduleStateService.IsActive(ctx, "discovery")
	}
	if err != nil {
		// Shutdown cancels ctx, which can fail the query; report the stop.
		if ctx.Err() != nil {
			return stoppingCacheBatchLoad(), nil
		}
		return interfaces.StartCacheBatchLoadResult{}, err
	}
	if active {
		return interfaces.StartCacheBatchLoadResult{
			Blocked: true,
			Message: "Cache batch load blocked: discovery active",
		}, nil
	}

	if app.SubsystemManager.batchLoadManager == nil && app.testSeams.BatchLoadManagerRun == nil {
		return interfaces.StartCacheBatchLoadResult{
			Blocked: false,
			Message: "Cache batch load not available",
		}, nil
	}

	// Shutdown cancels ctx and waits for the run to return, so the run gives
	// back its database connection before the pools close. stopMu orders the
	// registration against that cancel: a request that arrives once the app is
	// stopping does not start a run.
	app.RuntimeManager.stopMu.Lock()
	defer app.RuntimeManager.stopMu.Unlock()
	if ctx.Err() != nil {
		return stoppingCacheBatchLoad(), nil
	}
	app.RuntimeManager.wg.Go(func() {
		var err error
		if app.testSeams.BatchLoadManagerRun != nil {
			err = app.testSeams.BatchLoadManagerRun(ctx)
		} else {
			err = app.SubsystemManager.batchLoadManager.Run(ctx)
		}
		if err != nil && !errors.Is(err, context.Canceled) {
			slog.Warn("cache batch load run failed", "err", err)
		}
	})

	return interfaces.StartCacheBatchLoadResult{
		Blocked: false,
		Message: "Cache batch load started",
	}, nil
}
