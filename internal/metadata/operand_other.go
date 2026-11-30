//go:build !windows

package metadata

// wasmOperand returns the command-line operand that names the absolute path
// for the WASM ExifTool. The guest's root directory is the host's root, so the
// operand is the path unchanged.
func wasmOperand(path string) (string, error) { return path, nil }
