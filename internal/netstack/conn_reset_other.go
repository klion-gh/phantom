//go:build !windows

package netstack

import (
	"errors"
	"syscall"
)

func isConnReset(err error) bool { return errors.Is(err, syscall.ECONNREFUSED) }
