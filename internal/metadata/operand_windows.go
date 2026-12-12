//go:build !onlyExternalExifTool

package metadata

// wasmOperand returns the command-line operand that names the absolute path
// for a WASM ExifTool server: the path unchanged. On Windows, go-exiftool-wasm
// accepts the same paths as native ExifTool, on any drive or UNC share.
func wasmOperand(path string) (string, error) { return path, nil }
