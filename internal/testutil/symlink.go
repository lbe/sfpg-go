package testutil

import (
	"os"
	"testing"
)

// Symlink creates newname as a symbolic link to oldname. It skips the test
// when the user lacks the privilege to create symlinks, as on Windows without
// Developer Mode or an elevated process. It fails the test on any other error.
func Symlink(t testing.TB, oldname, newname string) {
	t.Helper()
	err := os.Symlink(oldname, newname)
	if err == nil {
		return
	}
	if symlinkPrivilegeMissing(err) {
		t.Skipf("symlinks need a privilege this user lacks: %v", err)
	}
	t.Fatalf("symlink %s -> %s: %v", newname, oldname, err)
}
