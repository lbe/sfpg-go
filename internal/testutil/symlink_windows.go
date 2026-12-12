package testutil

import (
	"errors"
	"syscall"
)

func symlinkPrivilegeMissing(err error) bool {
	return errors.Is(err, syscall.ERROR_PRIVILEGE_NOT_HELD)
}
