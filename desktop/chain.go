package main

import (
	"encoding/json"

	"phantom/internal/chain"
)

// "Разделять вход и выход" - see internal/chain. On by default.
const splitEntryFileName = "split_entry_exit"

func loadSplitEntry() bool { return loadSetting(splitEntryFileName, "1", "1", "0") == "1" }

func saveSplitEntry(on bool) { saveSetting(splitEntryFileName, boolToSetting(on), "1", "1", "0") }

// GetSplitEntry returns {"enabled":..,"supported":..} for the switch.
func (a *App) GetSplitEntry() string {
	data, _ := json.Marshal(struct {
		Enabled   bool `json:"enabled"`
		Supported bool `json:"supported"`
	}{loadSplitEntry(), chainSupported})
	return string(data)
}

// SetSplitEntry turns entry and exit splitting on or off. Takes effect on
// the next connect.
func (a *App) SetSplitEntry(on bool) { saveSplitEntry(on) }

// chainEntries is the configs a connect to exitID may enter through, in the
// order to try them - none with the split off or unsupported here.
func (a *App) chainEntries(exitID, exitYAML string) []string {
	if !chainSupported || !loadSplitEntry() {
		return nil
	}
	configs, err := loadConfigs()
	if err != nil {
		return nil
	}
	var others []string
	for _, c := range configs {
		if c.ID != exitID {
			others = append(others, c.Yaml)
		}
	}
	return chain.Order(exitYAML, others)
}
