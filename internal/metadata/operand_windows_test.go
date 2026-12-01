//go:build !onlyExternalExifTool

package metadata

import (
	"path/filepath"
	"testing"
)

func TestWASMOperand(t *testing.T) {
	for _, tt := range []struct {
		path, serverVol, want string
	}{
		{`C:\Photos\a.jpg`, "C:", "/Photos/a.jpg"},
		{`C:\Photos\sub\-b.jpg`, "C:", "/Photos/sub/-b.jpg"},
		{`c:\Photos\a.jpg`, "C:", "/Photos/a.jpg"},
		// "/Dev" is not the guest's "/dev" mount: the guest matches case.
		{`C:\Dev\Photos\a.jpg`, "C:", "/Dev/Photos/a.jpg"},
		{`\\server\share\Photos\a.jpg`, `\\server\share`, "/Photos/a.jpg"},
	} {
		got, err := wasmOperand(tt.path, tt.serverVol)
		if err != nil || got != tt.want {
			t.Errorf("wasmOperand(%q, %q) = %q, %v; want %q, nil", tt.path, tt.serverVol, got, err, tt.want)
		}
	}

	for _, tt := range []struct {
		name, path, serverVol string
	}{
		// The check uses the volume the server mounted, not the current one.
		{"other volume", `D:\Photos\a.jpg`, "C:"},
		{"unknown server volume", `C:\Photos\a.jpg`, ""},
		{"gallery under dev mount", `C:\dev\photos\a.jpg`, "C:"},
		{"gallery under bin mount", `C:\bin\a.jpg`, "C:"},
		{"gallery under lib mount", `C:\lib\photos\a.jpg`, "C:"},
	} {
		if got, err := wasmOperand(tt.path, tt.serverVol); err == nil {
			t.Errorf("%s: wasmOperand(%q, %q) = %q, nil; want an error", tt.name, tt.path, tt.serverVol, got)
		}
	}
}

func TestServerVolume(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	if got, want := serverVolume(), filepath.VolumeName(dir); got != want {
		t.Errorf("serverVolume() = %q, want %q", got, want)
	}
}
