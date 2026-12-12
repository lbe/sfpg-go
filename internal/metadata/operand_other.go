//go:build !windows && !onlyExternalExifTool

package metadata

import (
	"fmt"
	"strings"
)

// wasmOperand returns the command-line operand that names the absolute path
// for a WASM ExifTool server. The guest's root directory is the host's root,
// so the operand is the path unchanged. A path under one of the guest's own
// mounts returns an error; see guestMountOf.
func wasmOperand(path string) (string, error) {
	if m := guestMountOf(path); m != "" {
		return "", fmt.Errorf("metadata: %s is under %s, which the WASM ExifTool serves from its own files; install exiftool %.2f or later on PATH",
			path, m, minNativeVersion)
	}
	return path, nil
}

// guestMountOf returns the guest mount that hides path from the host, or "" if
// none does. Outside Windows, go-exiftool-wasm serves /bin, /dev, /lib and
// /zeroperl/lib/5.16.3 from its own file systems, so the WASM ExifTool cannot
// open a host file under one of them. The guest matches these prefixes exactly,
// including case.
func guestMountOf(path string) string {
	for _, m := range [...]string{"/bin", "/dev", "/lib", "/zeroperl/lib/5.16.3"} {
		if path == m || strings.HasPrefix(path, m+"/") {
			return m
		}
	}
	return ""
}
