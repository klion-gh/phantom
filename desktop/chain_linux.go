package main

import "errors"

// The Linux tunnel is phantomd's, which doesn't take the entry list yet: the
// switch is hidden and every connect goes to the chosen server directly.
const chainSupported = false

func startChainedTunnel(string, []string, func()) (activeTunnel, string, error) {
	return nil, "", errors.New("entry and exit split is not supported here")
}
