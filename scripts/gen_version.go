//go:build ignore

// gen_version.go — sole writer of version.go (invoked via go generate / air).
// Bumps the patch component of Version. Run from the repo root:
//
//	go run ./scripts/gen_version.go
package main

import (
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strconv"
)

const versionFile = "version.go"

var versionRE = regexp.MustCompile(`(?m)^const Version = "(\d+)\.(\d+)\.(\d+)"\r?$`)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "gen_version:", err)
		os.Exit(1)
	}
}

func run() error {
	unlock()
	defer lock()

	src, err := os.ReadFile(versionFile)
	if err != nil {
		return err
	}
	m := versionRE.FindSubmatch(src)
	if m == nil {
		return fmt.Errorf("no `const Version = \"X.Y.Z\"` line in %s", versionFile)
	}
	patch, err := strconv.Atoi(string(m[3]))
	if err != nil {
		return fmt.Errorf("bad patch number %q: %w", m[3], err)
	}
	newVersion := fmt.Sprintf("%s.%s.%d", m[1], m[2], patch+1)

	out := fmt.Sprintf(`package main

// Version is the application release version string.
const Version = %q
`, newVersion)
	return os.WriteFile(versionFile, []byte(out), 0o644)
}

// unlock and lock are best effort, matching the original shell script.
// On Windows, os.Chmod only toggles the read-only attribute, which is enough;
// chattr is used only where it exists (Linux).
func unlock() {
	if fi, err := os.Stat(versionFile); err == nil {
		_ = os.Chmod(versionFile, fi.Mode().Perm()|0o200)
	}
	if p, err := exec.LookPath("chattr"); err == nil {
		_ = exec.Command(p, "-i", versionFile).Run()
	}
}

func lock() {
	if fi, err := os.Stat(versionFile); err == nil {
		_ = os.Chmod(versionFile, fi.Mode().Perm()&^0o222)
	}
	if p, err := exec.LookPath("chattr"); err == nil {
		_ = exec.Command(p, "+i", versionFile).Run()
	}
}
