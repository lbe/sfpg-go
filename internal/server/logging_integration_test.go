//go:build integration

package server

import (
	"context"
	"testing"

	"github.com/lbe/sfpg-go/internal/server/config"
)

// Bootstrap persistence tests: logging configuration in the database.

// TestBootstrapConfig_SavedToDatabaseOnInit verifies that bootstrap logging
// configuration is included in the database initialization process.
func TestBootstrapConfig_SavedToDatabaseOnInit(t *testing.T) {
	// Setup: Create temp directory and database
	tmpDir := t.TempDir()
	ctx := context.Background()

	// Create app with temp rootDir
	infra := NewInfrastructureService()
	app := &App{
		InfrastructureService: infra,
		ConfigManager:         config.NewConfigManager(),
		SessionAuthFacade:     NewSessionAuthFacade("test-secret-with-at-least-32-bytes-long"),
		RuntimeManager:        NewRuntimeManager(ctx),
		SubsystemManager:      NewSubsystemManager(infra),
		HandlerManager:        NewHandlerManager(),
	}
	app.rootDir = tmpDir

	// Initialize database
	app.setDB()
	t.Cleanup(app.closeDatabasePools)

	// Action: Call setConfigDefaults (which saves bootstrap config)
	app.setConfigDefaults()

	// Assert: Check that LogLevel was saved (always has a value)
	cpcRw, err := app.dbRwPool.Get()
	if err != nil {
		t.Fatalf("failed to get DB connection: %v", err)
	}
	defer app.dbRwPool.Put(cpcRw)

	var logLevelValue string
	err = cpcRw.Conn.QueryRowContext(ctx, "SELECT value FROM config WHERE key = ?", "log_level").Scan(&logLevelValue)
	if err != nil {
		t.Fatalf("LogLevel should be in database: %v", err)
	}
	if logLevelValue != "info" {
		t.Fatalf("LogLevel should be info (from bootstrap config), got %s", logLevelValue)
	}

	// Assert: Check that LogRollover was saved
	var logRolloverValue string
	err = cpcRw.Conn.QueryRowContext(ctx, "SELECT value FROM config WHERE key = ?", "log_rollover").Scan(&logRolloverValue)
	if err != nil {
		t.Fatalf("LogRollover should be in database: %v", err)
	}
	if logRolloverValue != "weekly" {
		t.Fatalf("LogRollover should be weekly (from bootstrap config), got %s", logRolloverValue)
	}

	// Assert: Check that LogRetentionCount was saved
	var logRetentionValue string
	err = cpcRw.Conn.QueryRowContext(ctx, "SELECT value FROM config WHERE key = ?", "log_retention_count").Scan(&logRetentionValue)
	if err != nil {
		t.Fatalf("LogRetentionCount should be in database: %v", err)
	}
	if logRetentionValue != "7" {
		t.Fatalf("LogRetentionCount should be 7 (from bootstrap config), got %s", logRetentionValue)
	}
}

func TestBootstrapConfig_NotReinsertedOnSecondInit(t *testing.T) {
	// Setup: Create temp directory and database
	tmpDir := t.TempDir()
	ctx := context.Background()

	infra := NewInfrastructureService()
	app := &App{
		InfrastructureService: infra,
		ConfigManager:         config.NewConfigManager(),
		SessionAuthFacade:     NewSessionAuthFacade("test-secret-with-at-least-32-bytes-long"),
		RuntimeManager:        NewRuntimeManager(ctx),
		SubsystemManager:      NewSubsystemManager(infra),
		HandlerManager:        NewHandlerManager(),
	}
	app.rootDir = tmpDir

	// Initialize database
	app.setDB()
	t.Cleanup(app.closeDatabasePools)

	// Call setConfigDefaults once
	app.setConfigDefaults()

	// Verify config was saved
	cpcRw, err := app.dbRwPool.Get()
	if err != nil {
		t.Fatalf("failed to get DB connection: %v", err)
	}

	var count int
	err = cpcRw.Conn.QueryRowContext(ctx, "SELECT COUNT(*) FROM config").Scan(&count)
	if err != nil {
		t.Fatalf("failed to count config: %v", err)
	}
	app.dbRwPool.Put(cpcRw)

	// Count should be > 0 after first setConfigDefaults call
	if count == 0 {
		t.Fatal("Database should have config values after setConfigDefaults")
	}

	// Action: Call setConfigDefaults again
	// This should NOT fail or reinitialize since count > 0
	app.setConfigDefaults()

	// Assert: Should still succeed and no panic
	// (Actual assertion is that we got here without panic)
}

func TestBootstrapConfig_UsedInLoadConfig(t *testing.T) {
	// Setup: Create temp directory and database with bootstrap config
	tmpDir := t.TempDir()
	ctx := context.Background()

	// Create fresh app to initialize database
	infra1 := NewInfrastructureService()
	app1 := &App{
		InfrastructureService: infra1,
		ConfigManager:         config.NewConfigManager(),
		SessionAuthFacade:     NewSessionAuthFacade("test-secret-with-at-least-32-bytes-long"),
		RuntimeManager:        NewRuntimeManager(ctx),
		SubsystemManager:      NewSubsystemManager(infra1),
		HandlerManager:        NewHandlerManager(),
	}
	app1.rootDir = tmpDir

	app1.setDB()
	t.Cleanup(app1.closeDatabasePools)
	app1.setConfigDefaults()

	// Verify bootstrap config was saved
	cpcRw, err := app1.dbRwPool.Get()
	if err != nil {
		t.Fatalf("failed to get DB connection: %v", err)
	}

	var savedLogDir string
	err = cpcRw.Conn.QueryRowContext(ctx, "SELECT value FROM config WHERE key = ?", "log_directory").Scan(&savedLogDir)
	if err != nil {
		t.Fatalf("failed to read saved LogDirectory: %v", err)
	}

	app1.dbRwPool.Put(cpcRw)

	// Create new app instance using same database
	// This simulates application restart
	infra2 := NewInfrastructureService()
	app2 := &App{
		InfrastructureService: infra2,
		ConfigManager:         config.NewConfigManager(),
		SessionAuthFacade:     NewSessionAuthFacade("test-secret-with-at-least-32-bytes-long"),
		RuntimeManager:        NewRuntimeManager(ctx),
		SubsystemManager:      NewSubsystemManager(infra2),
		HandlerManager:        NewHandlerManager(),
	}
	app2.rootDir = tmpDir
	app2.dbRwPool = app1.dbRwPool // Reuse the database
	app2.SetConfigService(config.NewService(app1.dbRwPool, app1.dbRoPool))

	// Action: Load config from database
	err = app2.loadConfig()
	if err != nil {
		t.Fatalf("loadConfig should not fail: %v", err)
	}

	// Assert: Check that config values from bootstrap were loaded
	app2.ConfigManager.ConfigMu.RLock()
	logDir := app2.ConfigManager.Config.LogDirectory
	logLevel := app2.ConfigManager.Config.LogLevel
	app2.ConfigManager.ConfigMu.RUnlock()

	// LogDirectory should match what was saved
	if logDir != savedLogDir {
		t.Fatalf("LogDirectory should be %s from database, got %s", savedLogDir, logDir)
	}

	if logLevel != "info" {
		t.Fatalf("LogLevel should be info, got %s", logLevel)
	}
}
