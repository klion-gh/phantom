package netstack

import (
	"errors"

	"golang.org/x/sys/windows"
)

// isConnReset: Windows reports an ICMP port unreachable for an earlier send
// on an unconnected UDP socket as WSAECONNRESET on the next read.
func isConnReset(err error) bool { return errors.Is(err, windows.WSAECONNRESET) }
