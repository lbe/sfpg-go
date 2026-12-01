//go:build !windows && !onlyExternalExifTool

package metadata

// wasmOperand returns the command-line operand that names the absolute path
// for a WASM ExifTool server. The guest's root directory is the host's root,
// so the operand is the path unchanged. A path under one of the guest's own
// mounts returns an error; see guestMountOf.
func wasmOperand(path, _ string) (string, error) {
	if m := guestMountOf(path); m != "" {
		return "", errGuestMount(path, m)
	}
	return path, nil
}

// serverVolume returns "": paths have no volume outside Windows.
func serverVolume() string { return "" }
