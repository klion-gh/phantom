package main

import (
	"log"
	"time"

	"github.com/wailsapp/wails/v2/pkg/runtime"

	"phantom/internal/config"
)

// migrateDelay keeps the port check out of the burst of handshakes right
// after start (pings, an auto-select round, reconnecting the tunnel).
var migrateDelay = 20 * time.Second

// migrateLegacyPorts moves saved configs from port 8443 to 443 - once the
// server has answered on 443 with a real handshake; one that only listens on
// 8443 keeps its config as it is (see internal/config/port.go). Runs once per
// start, one config at a time.
func (a *App) migrateLegacyPorts() {
	time.Sleep(migrateDelay)
	configs, err := loadConfigs()
	if err != nil {
		return
	}
	moved := 0
	for _, c := range configs {
		next, changed, err := config.WithPreferredPort(c.Yaml)
		if err != nil || !changed {
			continue
		}
		if _, err := pingConfig(next); err != nil {
			log.Printf("port: %s stays on 8443 - no answer on 443 (%v)", c.ID, err)
			continue
		}
		if err := updateConfig(c.ID, next); err != nil {
			log.Printf("port: could not save %s: %v", c.ID, err)
			continue
		}
		log.Printf("port: %s moved from 8443 to 443", c.ID)
		moved++
		time.Sleep(2 * time.Second)
	}
	if moved > 0 && a.ctx != nil {
		runtime.EventsEmit(a.ctx, "configs:changed")
	}
}
