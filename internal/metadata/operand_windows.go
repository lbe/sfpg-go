package metadata

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// wasmOperand returns the command-line operand that names the absolute path
// for the WASM ExifTool. On Windows, go-exiftool-wasm v0.7.1 mounts the volume
// of the working directory at the guest's "/", and the guest rejects ':' and
// '\'. The operand is therefore path without its volume, with '/' separators.
// A path on another volume returns an error, because the guest cannot reach
// it.
func wasmOperand(path string) (string, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("metadata: %w", err)
	}
	vol := filepath.VolumeName(path)
	if !strings.EqualFold(filepath.VolumeName(cwd), vol) {
		return "", fmt.Errorf("metadata: %s is outside the volume of the working directory %s, which the WASM ExifTool cannot read; install exiftool %.2f or later on PATH",
			path, cwd, minNativeVersion)
	}
	return filepath.ToSlash(path[len(vol):]), nil
}
