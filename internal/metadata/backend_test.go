package metadata

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestDetectNative(t *testing.T) {
	tests := []struct {
		name        string
		output      string // what the exiftool script prints; empty means no exiftool
		wantVersion string
		wantOK      bool
	}{
		{name: "recent", output: "13.55", wantVersion: "13.55", wantOK: true},
		{name: "old", output: "12.76", wantVersion: "12.76"},
		{name: "not a number", output: "junk", wantVersion: "junk"},
		{name: "missing"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			var wantPath string
			if tt.output != "" {
				name, script := "exiftool", "#!/bin/sh\necho "+tt.output+"\n"
				if runtime.GOOS == "windows" {
					name, script = "exiftool.bat", "@echo "+tt.output+"\r\n"
				}
				wantPath = filepath.Join(dir, name)
				if err := os.WriteFile(wantPath, []byte(script), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("PATH", dir)

			path, version, ok := detectNative()
			if path != wantPath || version != tt.wantVersion || ok != tt.wantOK {
				t.Errorf("detectNative() = %q, %q, %v; want %q, %q, %v",
					path, version, ok, wantPath, tt.wantVersion, tt.wantOK)
			}
		})
	}
}

// Both backends run up to poolSize servers at once.
func TestExtractorRunsPoolSizeServers(t *testing.T) {
	n := int64(poolSize())
	for name, b := range map[string]backendChoice{"native": {native: true}, "wasm": {}} {
		t.Run(name, func(t *testing.T) {
			e := newExtractor(b)
			t.Cleanup(func() { _ = e.Close() })
			if !e.sem.TryAcquire(n) {
				t.Fatalf("%d extractions cannot run at once", n)
			}
			defer e.sem.Release(n)
			if e.sem.TryAcquire(1) {
				e.sem.Release(1)
				t.Errorf("more than %d extractions can run at once", n)
			}
		})
	}
}
