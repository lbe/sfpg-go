package metadata

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	nativeexif "github.com/ncruces/go-exiftool"
)

// fakeExifTool makes PATH a directory holding only an exiftool that prints
// output as its version, and returns that exiftool's path. With output empty,
// the directory is empty and the path is "". It restores nativeexif.Exec,
// which New sets, when the test ends.
func fakeExifTool(t *testing.T, output string) string {
	t.Helper()
	prev := nativeexif.Exec
	t.Cleanup(func() { nativeexif.Exec = prev })
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	if output == "" {
		return ""
	}
	name, script := "exiftool", "#!/bin/sh\necho "+output+"\n"
	if runtime.GOOS == "windows" {
		name, script = "exiftool.bat", "@echo "+output+"\r\n"
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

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
			wantPath := fakeExifTool(t, tt.output)
			path, version, ok := detectNative()
			if path != wantPath || version != tt.wantVersion || ok != tt.wantOK {
				t.Errorf("detectNative() = %q, %q, %v; want %q, %q, %v",
					path, version, ok, wantPath, tt.wantVersion, tt.wantOK)
			}
		})
	}
}

// New uses a recent native exiftool in every build.
func TestNewUsesNativeExifTool(t *testing.T) {
	path := fakeExifTool(t, "13.55")
	e, err := New()
	if err != nil {
		t.Fatalf("New() = %v", err)
	}
	t.Cleanup(func() { _ = e.Close() })
	if !e.backend.native || nativeexif.Exec != path || e.WASMServers() != 0 {
		t.Errorf("New() runs native = %v, exiftool %q, %d WASM servers; want true, %q, 0",
			e.backend.native, nativeexif.Exec, e.WASMServers(), path)
	}
}

// Both backends run up to poolSize servers at once.
func TestExtractorRunsPoolSizeServers(t *testing.T) {
	n := int64(poolSize())
	for name, b := range map[string]backendChoice{"native": {native: true}, "wasm": {}} {
		t.Run(name, func(t *testing.T) {
			if !b.native && !embedsWASM {
				t.Skip("built with onlyExternalExifTool")
			}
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
