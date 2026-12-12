//go:build !windows

package testutil

func symlinkPrivilegeMissing(error) bool { return false }
