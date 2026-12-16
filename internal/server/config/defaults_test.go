package config

import (
	"regexp"
	"testing"
	"time"
)

func TestRecoverFromCorruption_NilDefaultsLeavesConfigUnchanged(t *testing.T) {
	cfg := DefaultConfig()
	cfg.SiteName = "Preserved"
	cfg.RecoverFromCorruption(nil)
	if cfg.SiteName != "Preserved" {
		t.Errorf("SiteName = %q, want 'Preserved'", cfg.SiteName)
	}
}

// TestDefaultConfig verifies that DefaultConfig returns correct default values.
func TestDefaultConfig(t *testing.T) {
	cfg := DefaultConfig()

	// Server settings
	if cfg.ListenerAddress != "0.0.0.0" {
		t.Errorf("expected ListenerAddress to be '0.0.0.0', got %q", cfg.ListenerAddress)
	}
	if cfg.ListenerPort != 8081 {
		t.Errorf("expected ListenerPort to be 8081, got %d", cfg.ListenerPort)
	}

	// Log settings
	if cfg.LogLevel != "info" {
		t.Errorf("expected LogLevel to be 'info', got %q", cfg.LogLevel)
	}
	if cfg.LogRollover != "weekly" {
		t.Errorf("expected LogRollover to be 'weekly', got %q", cfg.LogRollover)
	}
	if cfg.LogRetentionCount != 7 {
		t.Errorf("expected LogRetentionCount to be 7, got %d", cfg.LogRetentionCount)
	}

	// Database settings
	if cfg.DBMaxPoolSize != 100 {
		t.Errorf("expected DBMaxPoolSize to be 100, got %d", cfg.DBMaxPoolSize)
	}
	if cfg.DBMinIdleConnections != 1 {
		t.Errorf("expected DBMinIdleConnections to be 1, got %d", cfg.DBMinIdleConnections)
	}
	if cfg.DBPoolMonitorInterval != 1*time.Minute {
		t.Errorf("expected DBPoolMonitorInterval to be 1m, got %v", cfg.DBPoolMonitorInterval)
	}

	// Cache settings
	if !cfg.EnableHTTPCache {
		t.Error("expected EnableHTTPCache to be true")
	}
	if cfg.CacheMaxSize != 500*1024*1024 {
		t.Errorf("expected CacheMaxSize to be 500MB, got %d", cfg.CacheMaxSize)
	}
	if cfg.CacheMaxEntrySize != 10*1024*1024 {
		t.Errorf("expected CacheMaxEntrySize to be 10MB, got %d", cfg.CacheMaxEntrySize)
	}
	if cfg.CacheMaxTime != 30*24*time.Hour {
		t.Errorf("expected CacheMaxTime to be 30 days, got %v", cfg.CacheMaxTime)
	}
	if cfg.HTTPCacheBodyCodec != "zstd-1" {
		t.Errorf("expected HTTPCacheBodyCodec to be 'zstd-1', got %q", cfg.HTTPCacheBodyCodec)
	}
	if !cfg.EnableCachePreload {
		t.Error("expected EnableCachePreload to be true")
	}
	if cfg.MaxHTTPCacheEntryInsertPerTransaction != 10 {
		t.Errorf("expected MaxHTTPCacheEntryInsertPerTransaction to be 10, got %d", cfg.MaxHTTPCacheEntryInsertPerTransaction)
	}
	if cfg.DQueMaxDiskBytes != 50<<30 {
		t.Errorf("expected DQueMaxDiskBytes to be 50<<30, got %d", cfg.DQueMaxDiskBytes)
	}
	if !regexp.MustCompile(`^\d{8}-\d{2}$`).MatchString(cfg.ETagVersion) {
		t.Errorf("ETagVersion = %q, want format YYYYMMDD-NN", cfg.ETagVersion)
	}

	// Worker pool settings
	if cfg.WorkerPoolMax != 0 { // 0 means auto-calculate
		t.Errorf("expected WorkerPoolMax to be 0 (auto), got %d", cfg.WorkerPoolMax)
	}
	if cfg.WorkerPoolMinIdle != 0 { // 0 means no idle workers
		t.Errorf("expected WorkerPoolMinIdle to be 0, got %d", cfg.WorkerPoolMinIdle)
	}

	// Discovery settings
	if !cfg.RunFileDiscovery {
		t.Error("expected RunFileDiscovery to be true")
	}
	if !cfg.RestartAfterDiscovery {
		t.Error("expected RestartAfterDiscovery to be true")
	}
}
