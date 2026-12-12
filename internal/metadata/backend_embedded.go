//go:build !onlyExternalExifTool

package metadata

import (
	"log/slog"

	wasmexif "github.com/lbe/go-exiftool-wasm"
)

var _ server = wasmServer{}

// wasmServer is an embedded WASM ExifTool server.
type wasmServer struct {
	*wasmexif.Server
}

// operand returns the operand that names path; see wasmOperand.
func (wasmServer) operand(path string) (string, error) { return wasmOperand(path) }

// holdsPeak returns true: WASM memory grows and never shrinks.
func (wasmServer) holdsPeak() bool { return true }

// withoutNative chooses the WASM backend when no usable native exiftool is
// found, and logs the choice. path and version are what detectNative found.
func withoutNative(path, version string) (backendChoice, error) {
	slog.Info("metadata backend", "backend", "wasm", "exiftool", path, "version", version)
	if path != "" {
		slog.Info("metadata: native exiftool not used", "path", path, "version", version, "min", minNativeVersion)
	}
	return backendChoice{}, nil
}

// newServer starts an ExifTool server of the backend b.
//
//nolint:ireturn // R8: the server interface has two production implementations.
func newServer(b backendChoice) (server, error) {
	if b.native {
		return startNative()
	}
	s, err := wasmexif.NewServer()
	if err != nil {
		return nil, err
	}
	return wasmServer{s}, nil
}
