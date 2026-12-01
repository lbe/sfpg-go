//go:build !onlyExternalExifTool

package metadata

import "testing"

// embedsWASM reports whether the build has the WASM backend.
const embedsWASM = true

// Without a usable native exiftool, New falls back to the WASM backend.
func TestNewFallsBackToWASM(t *testing.T) {
	for name, output := range map[string]string{"missing": "", "old": "12.76", "not a number": "junk"} {
		t.Run(name, func(t *testing.T) {
			fakeExifTool(t, output)
			e, err := New()
			if err != nil {
				t.Fatalf("New() = %v", err)
			}
			t.Cleanup(func() { _ = e.Close() })
			if e.backend.native || e.WASMServers() != poolSize() {
				t.Errorf("New() runs native = %v, %d WASM servers; want false, %d",
					e.backend.native, e.WASMServers(), poolSize())
			}
		})
	}
}
