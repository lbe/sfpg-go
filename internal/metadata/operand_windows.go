//go:build !onlyExternalExifTool

package metadata

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// wasmOperand returns the command-line operand that names the absolute path
// for a WASM ExifTool server that mounted serverVol. On Windows,
// go-exiftool-wasm v0.7.1 mounts the volume of the working directory at the
// guest's "/" when the server starts, and the guest rejects ':' and '\'. The
// operand is therefore path without its volume, with '/' separators. A path
// on another volume, or under one of the guest's own mounts (see
// guestMountOf), returns an error, because the server cannot read it.
func wasmOperand(path, serverVol string) (string, error) {
	vol := filepath.VolumeName(path)
	if serverVol == "" || !strings.EqualFold(serverVol, vol) {
		return "", fmt.Errorf("metadata: %s is outside the volume %q that the WASM ExifTool mounts; install exiftool %.2f or later on PATH",
			path, serverVol, minNativeVersion)
	}
	guest := filepath.ToSlash(path[len(vol):])
	if m := guestMountOf(guest); m != "" {
		return "", errGuestMount(path, m)
	}
	return guest, nil
}

// serverVolume returns the volume of the working directory, which a WASM
// ExifTool server started now mounts at its "/". It is "" if the working
// directory cannot be read.
func serverVolume() string {
	cwd, err := os.Getwd()
	if err != nil {
		return ""
	}
	return filepath.VolumeName(cwd)
}
