//go:build !windows && !onlyExternalExifTool

package metadata

import "testing"

func TestGuestMountOf(t *testing.T) {
	for _, tt := range []struct{ guestPath, want string }{
		{"/dev", "/dev"},
		{"/dev/photos/a.jpg", "/dev"},
		{"/bin/a.jpg", "/bin"},
		{"/lib/photos/a.jpg", "/lib"},
		{"/zeroperl/lib/5.16.3/a.jpg", "/zeroperl/lib/5.16.3"},
		// The guest matches mount points by exact, case-sensitive prefix.
		{"/Dev/photos/a.jpg", ""},
		{"/devices/a.jpg", ""},
		{"/library/a.jpg", ""},
		{"/photos/dev/a.jpg", ""},
		{"/zeroperl/photos/a.jpg", ""},
		{"/photos/a.jpg", ""},
	} {
		if got := guestMountOf(tt.guestPath); got != tt.want {
			t.Errorf("guestMountOf(%q) = %q, want %q", tt.guestPath, got, tt.want)
		}
	}
}

func TestWASMOperand(t *testing.T) {
	if got, err := wasmOperand("/photos/a.jpg"); err != nil || got != "/photos/a.jpg" {
		t.Errorf(`wasmOperand("/photos/a.jpg") = %q, %v; want "/photos/a.jpg", nil`, got, err)
	}
	if got, err := wasmOperand("/dev/photos/a.jpg"); err == nil {
		t.Errorf(`wasmOperand("/dev/photos/a.jpg") = %q, nil; want an error`, got)
	}
}
