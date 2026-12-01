//go:build !onlyExternalExifTool

package metadata

import "testing"

func TestGuestMountOf(t *testing.T) {
	for _, tt := range []struct{ guestPath, want string }{
		{"/dev", "/dev"},
		{"/dev/photos/a.jpg", "/dev"},
		{"/bin/a.jpg", "/bin"},
		{"/lib/photos/a.jpg", "/lib"},
		// The guest matches mount points by exact, case-sensitive prefix.
		{"/Dev/photos/a.jpg", ""},
		{"/devices/a.jpg", ""},
		{"/library/a.jpg", ""},
		{"/photos/dev/a.jpg", ""},
		{"/photos/a.jpg", ""},
	} {
		if got := guestMountOf(tt.guestPath); got != tt.want {
			t.Errorf("guestMountOf(%q) = %q, want %q", tt.guestPath, got, tt.want)
		}
	}
}
