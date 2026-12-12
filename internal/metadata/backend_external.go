//go:build onlyExternalExifTool

package metadata

import "fmt"

// withoutNative returns an error: a binary built with the onlyExternalExifTool
// tag has no embedded ExifTool. path and version are what detectNative found.
func withoutNative(path, version string) (backendChoice, error) {
	if path == "" {
		return backendChoice{}, fmt.Errorf("metadata: no exiftool on PATH; this build (onlyExternalExifTool) needs exiftool %.2f or later",
			minNativeVersion)
	}
	return backendChoice{}, fmt.Errorf("metadata: %s has version %q; this build (onlyExternalExifTool) needs exiftool %.2f or later",
		path, version, minNativeVersion)
}

// newServer starts a native ExifTool server, the only backend of this build.
//
//nolint:ireturn // R8: the server interface has two production implementations.
func newServer(backendChoice) (server, error) {
	return startNative()
}
