package mobile

import (
	"sync"

	"phantom/internal/chain"
)

// Entry and exit split ("Разделять вход и выход", internal/chain): the app
// hands over the configs that may serve as the entry before each Start - the
// user's other configs, or none to connect directly.

var (
	chainMu   sync.Mutex
	chainList []string
)

// SetChainEntries sets the configs Start may enter through: YAML documents
// separated by a "---" line. "" turns the split off.
func SetChainEntries(configs string) {
	list := chain.SplitConfigs(configs)
	chainMu.Lock()
	chainList = list
	chainMu.Unlock()
}

func chainEntries() []string {
	chainMu.Lock()
	defer chainMu.Unlock()
	return chainList
}
