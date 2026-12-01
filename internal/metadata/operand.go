//go:build !onlyExternalExifTool

package metadata

import (
	"fmt"
	"strings"
)

// guestMountOf returns the guest mount that hides guestPath from the host, or
// "" if none does. go-exiftool-wasm v0.7.1 serves /bin, /dev and /lib from its
// own file systems, so the WASM ExifTool cannot open a host file whose guest
// path is under one of them. The guest matches these prefixes exactly,
// including case.
func guestMountOf(guestPath string) string {
	for _, m := range [...]string{"/bin", "/dev", "/lib"} {
		if guestPath == m || strings.HasPrefix(guestPath, m+"/") {
			return m
		}
	}
	return ""
}

// errGuestMount reports that the WASM ExifTool cannot read path because the
// guest mount m hides it.
func errGuestMount(path, m string) error {
	return fmt.Errorf("metadata: %s is under %s, which the WASM ExifTool serves from its own files; install exiftool %.2f or later on PATH",
		path, m, minNativeVersion)
}
