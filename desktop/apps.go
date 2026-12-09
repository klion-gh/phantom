package main

import (
	"encoding/json"
	"path/filepath"
	"sort"
	"strings"

	"github.com/wailsapp/wails/v2/pkg/runtime"
)

// "Приложения под обход": programs whose every connection goes through the
// tunnel in Умный VPN, whatever site it is to - the per-app counterpart of the
// site list. The engine (internal/routing) asks the platform per flow whether
// it came from one of them (appOwnerLookup, apps_windows.go); here is the
// list itself and the bindings the UI edits it with.

const smartAppsFileName = "smart_vpn_apps"

// "Приложения мимо VPN" - the list for Умный VPN's "Всё, кроме исключений"
// (see smartExcludeFileName): programs that never ride the tunnel. Their UDP
// gets a cone (internal/netstack/bypass.go), which is what lets remote
// desktops and game streaming connect peer to peer.
const smartExcludeAppsFileName = "smart_vpn_apps_exclude"

// defaultExcludeApps is the list before the user has touched it: Parsec,
// which can't connect through a VPN (its peer-to-peer UDP needs the cone).
var defaultExcludeApps = []SmartApp{{Name: "parsecd", Path: "parsecd.exe"}}

func loadExcludeApps() []SmartApp {
	raw := readSettingFile(smartExcludeAppsFileName)
	if raw == "" {
		return append([]SmartApp(nil), defaultExcludeApps...)
	}
	out := []SmartApp{}
	if err := json.Unmarshal([]byte(raw), &out); err != nil || out == nil {
		return []SmartApp{}
	}
	return out
}

func saveExcludeApps(apps []SmartApp) {
	data, err := json.Marshal(apps)
	if err != nil {
		return
	}
	writeSettingFile(smartExcludeAppsFileName, string(data))
}

// SmartApp is one listed program. Matched by its exe's file name, not the
// whole path: apps such as Discord install every update into a new
// versioned folder, and a full-path match would silently stop working after
// the first one.
type SmartApp struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

func loadSmartApps() []SmartApp {
	out := []SmartApp{}
	raw := readSettingFile(smartAppsFileName)
	if raw == "" {
		return out
	}
	if err := json.Unmarshal([]byte(raw), &out); err != nil || out == nil {
		return []SmartApp{}
	}
	return out
}

func saveSmartApps(apps []SmartApp) {
	data, err := json.Marshal(apps)
	if err != nil {
		return
	}
	writeSettingFile(smartAppsFileName, string(data))
}

// exeKey is what a listed app and a running process are compared by.
func exeKey(path string) string {
	return strings.ToLower(filepath.Base(strings.ReplaceAll(path, "/", `\`)))
}

func smartAppKeys(apps []SmartApp) map[string]bool {
	keys := make(map[string]bool, len(apps))
	for _, a := range apps {
		if k := exeKey(a.Path); k != "" && k != "." {
			keys[k] = true
		}
	}
	return keys
}

// appDisplayName turns an exe path into a name for the list: the file name
// without ".exe".
func appDisplayName(path string) string {
	base := filepath.Base(strings.ReplaceAll(path, "/", `\`))
	if i := strings.LastIndexByte(base, '.'); i > 0 {
		base = base[:i]
	}
	return base
}

// SetSmartApps replaces the list (a JSON array of {name, path}) and puts it
// into effect: new connections right away, and the listed apps' already-open
// direct ones are closed so they reopen through the tunnel.
func (a *App) SetSmartApps(appsJSON string) {
	var apps []SmartApp
	if err := json.Unmarshal([]byte(appsJSON), &apps); err != nil {
		return
	}
	if apps == nil {
		apps = []SmartApp{}
	}
	if loadSmartExclude() {
		saveExcludeApps(apps)
	} else {
		saveSmartApps(apps)
	}
	applyAppsPlatform(apps)
	a.resetMisroutedFlows()
}

// GetAdBlock returns {"enabled":..,"supported":..} for the ad-blocking switch.
func (a *App) GetAdBlock() string {
	data, _ := json.Marshal(struct {
		Enabled   bool `json:"enabled"`
		Supported bool `json:"supported"`
	}{loadAdBlock(), adBlockSupported})
	return string(data)
}

// SetAdBlock turns "Блокировать рекламу YouTube" on or off - live, no
// reconnect: the next DNS query already sees it.
func (a *App) SetAdBlock(on bool) {
	saveAdBlock(on)
	applyAdBlockPlatform(on)
}

// GetDomesticBypass returns {"enabled":..,"supported":..} for the
// "Российские сайты мимо VPN" switch.
func (a *App) GetDomesticBypass() string {
	data, _ := json.Marshal(struct {
		Enabled   bool `json:"enabled"`
		Supported bool `json:"supported"`
	}{loadDomesticBypass(), domesticBypassSupported})
	return string(data)
}

// SetDomesticBypass turns "Российские сайты мимо VPN" on or off - live: the
// next connection already sees it.
func (a *App) SetDomesticBypass(on bool) {
	saveDomesticBypass(on)
	applyDomesticBypassPlatform(on)
	a.resetMisroutedFlows()
}

// ListRunningApps returns the programs running now, as a JSON array of
// {name, path} sorted by name - the picker's "from running processes" list.
// System processes (anything under the Windows folder) are left out.
func (a *App) ListRunningApps() string {
	apps := runningApps()
	sort.Slice(apps, func(i, j int) bool {
		return strings.ToLower(apps[i].Name) < strings.ToLower(apps[j].Name)
	})
	data, err := json.Marshal(apps)
	if err != nil {
		return "[]"
	}
	return string(data)
}

// PickAppExe opens a file dialog for an .exe and returns its path, or "".
func (a *App) PickAppExe() string {
	lang := getTrayLang()
	path, err := runtime.OpenFileDialog(a.ctx, runtime.OpenDialogOptions{
		Title: trayT(lang, "pick_app_title"),
		Filters: []runtime.FileFilter{
			{DisplayName: trayT(lang, "programs_filter"), Pattern: "*.exe"},
		},
	})
	if err != nil {
		return ""
	}
	return path
}
