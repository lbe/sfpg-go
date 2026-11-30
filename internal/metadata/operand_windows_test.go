package metadata

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWASMOperand(t *testing.T) {
	root := t.TempDir()
	cwd := filepath.Join(root, "cwd")
	if err := os.Mkdir(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(cwd)
	vol := filepath.VolumeName(cwd)

	for _, path := range []string{
		filepath.Join(cwd, "a.jpg"),
		filepath.Join(cwd, "sub", "-b.jpg"),
		filepath.Join(root, "other", "c.jpg"),
	} {
		want := filepath.ToSlash(path[len(vol):])
		got, err := wasmOperand(path)
		if err != nil || got != want {
			t.Errorf("wasmOperand(%q) = %q, %v; want %q, nil", path, got, err, want)
		}
	}

	other := `Z:\photos\d.jpg`
	if vol == "Z:" {
		other = `Y:\photos\d.jpg`
	}
	if got, err := wasmOperand(other); err == nil {
		t.Errorf("wasmOperand(%q) = %q, nil; want an error for another volume", other, got)
	}
}
