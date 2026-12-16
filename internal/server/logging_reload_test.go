package server

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lbe/sfpg-go/internal/server/config"
)

// newBootstrapLoggingApp returns an App rooted in a temporary directory with
// bootstrap logging set up. The logger is shut down when the test ends.
func newBootstrapLoggingApp(t *testing.T) *App {
	t.Helper()
	infra := NewInfrastructureService()
	app := &App{
		InfrastructureService: infra,
		ConfigManager:         config.NewConfigManager(),
		SessionAuthFacade:     NewSessionAuthFacade("test-secret-with-at-least-32-bytes-long"),
		RuntimeManager:        NewRuntimeManager(context.Background()),
		SubsystemManager:      NewSubsystemManager(infra),
		HandlerManager:        NewHandlerManager(),
	}
	app.rootDir = t.TempDir()
	app.setupBootstrapLogging()
	t.Cleanup(func() {
		if app.logger != nil {
			_ = app.logger.Shutdown()
		}
	})
	return app
}

// setLoggingConfig replaces the app config with one carrying the given log settings.
func setLoggingConfig(app *App, logDirectory, logLevel string) {
	app.ConfigManager.ConfigMu.Lock()
	app.ConfigManager.Config = config.DefaultConfig()
	app.ConfigManager.Config.LogDirectory = logDirectory
	app.ConfigManager.Config.LogLevel = logLevel
	app.ConfigManager.ConfigMu.Unlock()
}

func TestBootstrapLogging_WritesJSONToBootstrapFile(t *testing.T) {
	app := newBootstrapLoggingApp(t)

	slog.Info("early bootstrap event")

	content, err := os.ReadFile(app.logger.FilePath())
	if err != nil {
		t.Fatalf("read bootstrap log: %v", err)
	}
	logContent := string(content)
	if !strings.Contains(logContent, "early bootstrap event") {
		t.Fatalf("expected 'early bootstrap event' in bootstrap log, got:\n%s", logContent)
	}
	if !strings.Contains(logContent, `"msg"`) {
		t.Fatalf("expected JSON formatted log, got:\n%s", logContent)
	}
}

// TestReloadLogging_SameDirectoryKeepsLogger verifies that reloading with the
// bootstrap directory, given as a relative or absolute path, keeps the logger
// and its file.
func TestReloadLogging_SameDirectoryKeepsLogger(t *testing.T) {
	tests := []struct {
		name   string
		logDir func(app *App) string
	}{
		{name: "relative", logDir: func(*App) string { return "logs" }},
		{name: "absolute", logDir: func(app *App) string { return app.logger.LogsDir() }},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			app := newBootstrapLoggingApp(t)
			originalLogger := app.logger
			originalLogFile := app.logger.File()

			setLoggingConfig(app, tt.logDir(app), "debug")
			if err := app.reloadLoggingFromConfig(); err != nil {
				t.Fatalf("reloadLoggingFromConfig: %v", err)
			}

			if app.logger != originalLogger {
				t.Fatal("logger should remain unchanged when directory is same")
			}
			if app.logger.File() != originalLogFile {
				t.Fatal("log file should remain unchanged when directory is same")
			}
		})
	}
}

func TestReloadLogging_SameDirectoryUpdatesLevel(t *testing.T) {
	app := newBootstrapLoggingApp(t)
	if app.logger.LogLevel() != slog.LevelDebug {
		t.Fatalf("bootstrap log level = %v, want debug", app.logger.LogLevel())
	}

	setLoggingConfig(app, app.logger.LogsDir(), "error")
	if err := app.reloadLoggingFromConfig(); err != nil {
		t.Fatalf("reloadLoggingFromConfig: %v", err)
	}

	if app.logger.LogLevel() != slog.LevelError {
		t.Fatalf("log level = %v, want error", app.logger.LogLevel())
	}
}

// TestReloadLogging_NewDirectory verifies a reload to a different, not yet
// existing directory: the directory is created, the file name is kept, the
// bootstrap file stays in place, and later entries go only to the new file.
func TestReloadLogging_NewDirectory(t *testing.T) {
	app := newBootstrapLoggingApp(t)

	slog.Info("bootstrap phase message")
	bootstrapPath := app.logger.FilePath()
	bootstrapBefore, err := os.Stat(bootstrapPath)
	if err != nil {
		t.Fatalf("stat bootstrap log: %v", err)
	}

	newLogsDir := filepath.Join(app.rootDir, "nonexistent", "logs")
	if _, statErr := os.Stat(newLogsDir); !os.IsNotExist(statErr) {
		t.Fatalf("configured directory should not exist before reload: %v", statErr)
	}

	setLoggingConfig(app, newLogsDir, "debug")
	if err = app.reloadLoggingFromConfig(); err != nil {
		t.Fatalf("reloadLoggingFromConfig: %v", err)
	}

	slog.Info("config phase message")

	if app.logger.LogsDir() != newLogsDir {
		t.Errorf("LogsDir() = %q, want %q", app.logger.LogsDir(), newLogsDir)
	}
	newPath := app.logger.FilePath()
	if filepath.Dir(newPath) != newLogsDir {
		t.Errorf("new log file %q is not in %q", newPath, newLogsDir)
	}
	if filepath.Base(newPath) != filepath.Base(bootstrapPath) {
		t.Errorf("log file name = %q, want %q", filepath.Base(newPath), filepath.Base(bootstrapPath))
	}

	bootstrapAfter, err := os.Stat(bootstrapPath)
	if err != nil {
		t.Fatalf("bootstrap log should still exist: %v", err)
	}
	// Only the reload transition message may be added to the bootstrap file.
	if grown := bootstrapAfter.Size() - bootstrapBefore.Size(); grown < 0 || grown > 500 {
		t.Errorf("bootstrap log size changed by %d bytes, want 0..500", grown)
	}

	bootstrapContent, err := os.ReadFile(bootstrapPath)
	if err != nil {
		t.Fatalf("read bootstrap log: %v", err)
	}
	if strings.Contains(string(bootstrapContent), "config phase message") {
		t.Error("bootstrap log should not contain config phase message")
	}

	newContent, err := os.ReadFile(newPath)
	if err != nil {
		t.Fatalf("read new log: %v", err)
	}
	if !strings.Contains(string(newContent), "config phase message") {
		t.Errorf("new log should contain config phase message, got:\n%s", newContent)
	}
}

func TestReloadLogging_NewDirectorySetsLevel(t *testing.T) {
	levelTests := []struct {
		level    string
		expected slog.Level
	}{
		{"debug", slog.LevelDebug},
		{"info", slog.LevelInfo},
		{"warn", slog.LevelWarn},
		{"error", slog.LevelError},
	}

	for _, tt := range levelTests {
		t.Run(tt.level, func(t *testing.T) {
			app := newBootstrapLoggingApp(t)

			setLoggingConfig(app, filepath.Join(app.rootDir, "logs-"+tt.level), tt.level)
			if err := app.reloadLoggingFromConfig(); err != nil {
				t.Fatalf("reloadLoggingFromConfig: %v", err)
			}

			if app.logger.LogLevel() != tt.expected {
				t.Fatalf("level = %v, want %v", app.logger.LogLevel(), tt.expected)
			}
		})
	}
}

func TestReloadLogging_NoConfigReturnsError(t *testing.T) {
	app := newBootstrapLoggingApp(t)

	if err := app.reloadLoggingFromConfig(); err == nil {
		t.Fatal("reloadLoggingFromConfig should fail when config is not loaded")
	}
	if app.logger == nil {
		t.Fatal("logger should still exist after error")
	}
}

func TestReloadLogging_InvalidLevelKeepsLogger(t *testing.T) {
	app := newBootstrapLoggingApp(t)
	originalLogger := app.logger

	setLoggingConfig(app, filepath.Join(app.rootDir, "logs-new"), "invalid")
	if err := app.reloadLoggingFromConfig(); err == nil {
		t.Fatal("reloadLoggingFromConfig should fail with invalid log level")
	}

	if app.logger != originalLogger {
		t.Fatal("logger should be unchanged when reload fails")
	}
}
