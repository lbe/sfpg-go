//go:build onlyExternalExifTool

package metadata

import "testing"

// embedsWASM reports whether the build has the WASM backend.
const embedsWASM = false

// Without a usable native exiftool, New fails: there is no WASM backend.
func TestNewNeedsNativeExifTool(t *testing.T) {
	for name, output := range map[string]string{"missing": "", "old": "12.76", "not a number": "junk"} {
		t.Run(name, func(t *testing.T) {
			fakeExifTool(t, output)
			e, err := New()
			if err == nil {
				_ = e.Close()
				t.Error("New() succeeded, want an error")
			}
		})
	}
}
