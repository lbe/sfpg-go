package metadata

import (
	"context"
	"errors"
	"log/slog"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"time"

	nativeexif "github.com/ncruces/go-exiftool"
)

// server is one ExifTool process: the native exiftool, or the embedded WASM
// build unless the binary is built with the onlyExternalExifTool tag.
type server interface {
	Command(arg ...string) ([]byte, error)
	Shutdown() error
	// operand returns the command-line operand that names the absolute path
	// for this server.
	operand(path string) (string, error)
	// holdsPeak reports whether the server's memory grows to fit the largest
	// file or result it has handled and never shrinks.
	holdsPeak() bool
}

var _ server = nativeServer{}

// nativeServer is a native ExifTool server. Its Shutdown ignores the exit
// status: ExifTool exits with status 1 when its last command failed, and
// Extract has already returned that failure. Other errors are still returned.
type nativeServer struct {
	*nativeexif.Server
}

// Shutdown stops the server and returns any error other than an exit status.
func (s nativeServer) Shutdown() error {
	err := s.Server.Shutdown()
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return nil
	}
	return err
}

// operand returns path: the native ExifTool reads host paths.
func (nativeServer) operand(path string) (string, error) { return path, nil }

// holdsPeak returns false: a native server's memory is in its own process.
func (nativeServer) holdsPeak() bool { return false }

// startNative starts a native ExifTool server.
//
//nolint:ireturn // R8: the server interface has two production implementations.
func startNative() (server, error) {
	s, err := nativeexif.NewServer()
	if err != nil {
		return nil, err
	}
	return nativeServer{s}, nil
}

// minNativeVersion is the oldest native ExifTool that is used.
const minNativeVersion = 13.00

// backendChoice is the ExifTool backend an Extractor runs.
type backendChoice struct {
	native  bool
	path    string
	version string
}

// chooseBackend uses the native exiftool on PATH when it is recent enough, and
// logs the choice. Otherwise withoutNative decides.
func chooseBackend() (backendChoice, error) {
	path, version, ok := detectNative()
	if !ok {
		return withoutNative(path, version)
	}
	nativeexif.Exec = path
	slog.Info("metadata backend", "backend", "native", "exiftool", path, "version", version)
	return backendChoice{native: true, path: path, version: version}, nil
}

// detectNative finds the exiftool on PATH and reads its version. path is empty
// when there is none. version is empty when the version cannot be read. ok is
// set when the version is at least minNativeVersion.
func detectNative() (path string, version string, ok bool) {
	path, err := exec.LookPath("exiftool")
	if err != nil {
		return "", "", false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, path, "-ver").Output()
	if err != nil {
		return path, "", false
	}
	version = strings.TrimSpace(string(out))
	v, err := strconv.ParseFloat(version, 64)
	if err != nil {
		return path, version, false
	}
	return path, version, v >= minNativeVersion
}

// poolSize returns the most ExifTool servers, native or WASM, run at once:
// one per three CPUs, from 2 to 4.
func poolSize() int { return min(4, max(2, runtime.NumCPU()/3)) }
