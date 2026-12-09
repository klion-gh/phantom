package main

import (
	"context"
	"encoding/json"
	"log"
	"sync"
	"sync/atomic"
	"time"

	"phantom/internal/chain"
	"phantom/internal/geoip"
	"phantom/internal/relaypath"
	"phantom/internal/routing"

	"github.com/wailsapp/wails/v2/pkg/runtime"
)

// How many times a network-change reconnect retries before finally giving up,
// and the gap between attempts on top of however long the failed dial itself
// took (its own timeout is StartWindows's 15s dial context - see tunnel_windows.go).
const (
	maxNetworkChangeRetries = 4
	networkChangeRetryDelay = 3 * time.Second
)

// App is the Wails-bound backend: every exported method here is directly
// callable from the frontend's JS (window.go.main.App.*).
type App struct {
	ctx context.Context

	mu             sync.Mutex
	tunnel         activeTunnel
	activeConfigID string
	entryDomain    string // entry server when entry and exit are split (internal/chain)
	// The config the user wants connected: set when any connect starts,
	// cleared only by a disconnect. Unlike activeConfigID it survives a
	// connect that failed - which is exactly when "Поддерживать соединение"
	// has to know what to bring back.
	wantedID string

	// Connects in flight, so the keep-alive guard never races one.
	connecting atomic.Int32
}

func NewApp() *App {
	return &App{}
}

func (a *App) startup(ctx context.Context) {
	a.ctx = ctx
	initLog()
	log.Println("App started")

	// The selector decides *which* config should be carrying traffic, but
	// connecting is the App's job - so it hands the decision back here rather
	// than reaching into the tunnel itself. Without this hook the selector
	// picks a server and nothing ever acts on it.
	onSelectorSwitch = func(configID string) { a.switchToConfig(configID) }
	selectorCurrentCheck = a.checkCurrentInTunnel
	removeSplitTunnelLeftovers()
	applyRoutingToEngine()
	// On Linux the tunnel lives in phantomd and can outlive this window (a
	// crash, a logout); pick it up rather than showing it as disconnected
	// while it still carries the machine's traffic. Never anything on Windows.
	if t, id := adoptRunningTunnel(); t != nil {
		a.mu.Lock()
		a.tunnel, a.activeConfigID, a.wantedID = t, id, id
		a.mu.Unlock()
		log.Printf("adopted the running tunnel for config %s", id)
	}
	syncSelector()
	go a.migrateLegacyPorts()
	a.syncKeepAlive()
	startBrowserBridgeIfEnabled(a)

	go checkAndSelfUpdate(ctx)
}

// switchToConfig connects to a saved config the smart selector has chosen.
// A no-op when that config is already the live one, so a re-pick of the
// current server doesn't tear down a working tunnel.
func (a *App) switchToConfig(configID string) {
	a.mu.Lock()
	alreadyLive := a.tunnel != nil && a.activeConfigID == configID
	a.mu.Unlock()
	if alreadyLive {
		return
	}

	configs, err := loadConfigs()
	if err != nil {
		log.Printf("[routing] auto-switch could not read configs: %v", err)
		return
	}
	for _, c := range configs {
		if c.ID != configID {
			continue
		}
		log.Printf("[routing] auto-selecting config %s", configID)
		if msg := a.Connect(c.ID, c.Yaml); msg != "" {
			log.Printf("[routing] auto-connect failed: %s", msg)
			return
		}
		// Nudge the UI instead of making it wait for the next Status() poll.
		runtime.EventsEmit(a.ctx, "routing:switched", configID)
		return
	}
	log.Printf("[routing] auto-selected config %s no longer exists", configID)
}

// ReconnectActive rebuilds the tunnel for whatever config is currently
// connected, re-applying routing settings from scratch. Returns "" on
// success, an error message on failure, or "" as a no-op if nothing is
// connected (there's nothing to reconnect).
//
// A brand new connection already honours an edited smart-VPN site list
// immediately - the netstack asks the shared engine fresh on every flow, no
// reconnect needed. This exists for the flow that ISN'T new: a browser tab
// already open to a site before it was added, sitting on a warm connection
// dialed under the old list. Nothing re-evaluates an established connection's
// routing on its own, so the only reliable way to make the browser open a
// fresh one is to make the tunnel disappear out from under it.
func (a *App) ReconnectActive() string {
	a.mu.Lock()
	connected := a.tunnel != nil
	configID := a.activeConfigID
	a.mu.Unlock()
	if !connected {
		return ""
	}

	configs, err := loadConfigs()
	if err != nil {
		return err.Error()
	}
	for _, c := range configs {
		if c.ID == configID {
			log.Printf("[routing] reconnecting %s to apply routing changes", configID)
			return a.Connect(c.ID, c.Yaml)
		}
	}
	return "active configuration no longer exists"
}

// shutdown runs when the window is closed. Without this, closing the window
// while connected (instead of clicking Disconnect first) would leave the TUN
// adapter, routing table entries, and pooled connections dangling. In
// practice this now only fires on a real process exit (the tray's "Выход"
// calls Disconnect itself before os.Exit, which skips this hook entirely) -
// kept as a safety net for any other path that tears the app down.
func (a *App) shutdown(ctx context.Context) {
	a.Disconnect()
	bridge.stop()
}

// beforeClose runs when the user clicks the window's close button. Returning
// true cancels the default close-and-quit behavior; hiding the window
// instead is what makes the app "minimize to tray" - the process (and any
// active tunnel) keeps running until "Выход" is chosen from the tray menu.
func (a *App) beforeClose(ctx context.Context) (prevent bool) {
	if !trayShown {
		// No tray to bring a hidden window back from (a Linux desktop without
		// a StatusNotifierItem host) - minimise instead, so it stays in the
		// taskbar.
		runtime.WindowMinimise(ctx)
		return true
	}
	runtime.WindowHide(ctx)
	return true
}

// Connect blocks until the tunnel is either up or has definitively failed
// (StartWindows has its own internal dial timeout), returning an empty
// string on success or an error message otherwise. The frontend sets its own
// "connecting" UI state immediately after calling this, the same way the
// Android app's button does, rather than needing a separate polling step for
// this specific transition. Switching from one saved config to another reuses
// this same call - any existing tunnel is torn down first, which is also
// exactly what happens when the network-change watch below decides to
// reconnect from scratch.
func (a *App) Connect(configID string, configYAML string) string {
	a.connecting.Add(1)
	defer a.connecting.Add(-1)
	a.mu.Lock()
	a.wantedID = configID
	if a.tunnel != nil {
		a.tunnel.Stop()
		a.tunnel = nil
		a.activeConfigID = ""
		a.entryDomain = ""
	}
	a.mu.Unlock()

	log.Println("connect: establishing tunnel")
	connectStart := time.Now()
	diag(diagCatVPN, "connectStart",
		"configID", configID,
		"smartEnabled", loadSmartEnabled(),
		"autoEnabled", loadAutoEnabled(),
	)
	// Through the relay and directly, preferred path first - see
	// internal/relaypath: a server the relay can't reach (blocked by its IPv4
	// address) may still answer directly, over IPv6.
	directYAML := configYAML
	paths := relaypath.Order(directYAML, withRelaySetting(directYAML))
	var tun activeTunnel
	var err error
	entryDomain := ""
	// Entry and exit split (internal/chain): this config is the exit, one
	// of the others the entry. Failing that, directly - the address sites
	// see is this config's either way.
	if entries := a.chainEntries(configID, configYAML); len(entries) > 0 {
		tun, entryDomain, err = startChainedTunnel(configYAML, entries, func() {
			log.Println("underlying network changed, reconnecting")
			diag(diagCatVPN, "networkChanged", "configID", configID)
			runtime.EventsEmit(a.ctx, "tunnel:reconnecting")
			a.attemptReconnect(configID, configYAML, 1)
		})
		if err != nil {
			diag(diagCatVPN, "chainFallback", "configID", configID, "entries", len(entries), "err", err.Error())
		} else {
			diag(diagCatVPN, "chainUp", "configID", configID, "entry", entryDomain)
			paths = nil
		}
	}
	for i, y := range paths {
		used := y
		tun, err = startTunnel(configID, used, func() {
			log.Println("underlying network changed, reconnecting")
			diag(diagCatVPN, "networkChanged", "configID", configID)
			runtime.EventsEmit(a.ctx, "tunnel:reconnecting")
			// The config as saved, not the path that connected: Connect
			// works out the relay and the entry again from it, and a
			// relay-applied config there would read as a server behind the
			// relay - the only path tried, and a wrong exit for the split.
			a.attemptReconnect(configID, directYAML, 1)
		})
		if err == nil {
			relaypath.Report(directYAML, used)
			break
		}
		if i+1 < len(paths) {
			diag(diagCatVPN, "pathFallback", "configID", configID, "relayFirst", used != directYAML, "err", err.Error())
		}
	}
	if err != nil {
		log.Printf("connect failed: %v", err)
		diag(diagCatVPN, "connectFail",
			"configID", configID,
			"ms", time.Since(connectStart).Milliseconds(),
			"error", err.Error(),
		)
		return err.Error()
	}

	a.mu.Lock()
	a.tunnel = tun
	a.activeConfigID = configID
	a.entryDomain = entryDomain
	a.mu.Unlock()
	saveLastActiveID(configID)
	log.Println("connected")
	// Wall-clock cost of the whole connect path, the number to look at for
	// any "connecting feels slow" report - this is what made the DNS stall
	// measurable rather than a guess.
	diag(diagCatVPN, "connectOk",
		"configID", configID,
		"ms", time.Since(connectStart).Milliseconds(),
	)
	return ""
}

// attemptReconnect retries a network-change-triggered reconnect with a short
// backoff, up to maxNetworkChangeRetries times, before finally giving up.
//
// A single slow or failed TLS handshake right after a network change is far
// more often transient - the network is still settling, a DNS server hasn't
// updated yet - than it is terminal. Without this, the very first miss just
// leaves the tunnel down (Connect() already tore down any previous one before
// this dial even started) and nothing ever tries again: the user is left
// thinking the VPN is on when it silently isn't, until they notice and
// reconnect by hand.
func (a *App) attemptReconnect(configID, configYAML string, attempt int) {
	log.Printf("reconnecting after network change (attempt %d/%d)", attempt, maxNetworkChangeRetries)
	errMsg := a.Connect(configID, configYAML)
	if errMsg == "" {
		return
	}
	log.Printf("network-change reconnect attempt %d failed: %s", attempt, errMsg)
	if attempt >= maxNetworkChangeRetries {
		log.Printf("giving up reconnecting after %d attempts", maxNetworkChangeRetries)
		return
	}
	time.AfterFunc(networkChangeRetryDelay, func() {
		a.attemptReconnect(configID, configYAML, attempt+1)
	})
}

func (a *App) Disconnect() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.wantedID = ""
	if a.tunnel == nil {
		return
	}
	a.tunnel.Stop()
	a.tunnel = nil
	a.activeConfigID = ""
	a.entryDomain = ""
	log.Println("disconnected")
}

type statusResponse struct {
	Connected      bool   `json:"connected"`
	Alive          bool   `json:"alive"`
	Stats          string `json:"stats"`
	ActiveConfigID string `json:"activeConfigId"`
	// The entry server's domain when entry and exit are split, else "".
	Entry string `json:"entry"`
	// "Поддерживать соединение"'s state - see linkguard.Status.
	KeepAlive json.RawMessage `json:"keepAlive"`
}

// Status reports whether a tunnel is currently up, and which saved config it
// belongs to. The frontend polls this while "connected" to detect an
// unexpected drop (Alive=false while Connected=true means the session died
// without an explicit Disconnect).
func (a *App) Status() string {
	a.mu.Lock()
	defer a.mu.Unlock()

	resp := statusResponse{
		Connected:      a.tunnel != nil,
		ActiveConfigID: a.activeConfigID,
		Entry:          a.entryDomain,
		KeepAlive:      json.RawMessage(keepAliveStatusJSON()),
	}
	if a.tunnel != nil {
		resp.Alive = a.tunnel.IsAlive()
		resp.Stats = a.tunnel.Stats()
	}
	data, _ := json.Marshal(resp)
	return string(data)
}

// ReadLog returns the newest part of the log for the in-app viewer - see
// viewerTailBytes in log.go.
func (a *App) ReadLog() string {
	return readLog()
}

// ReadFullLog returns every retained line (the last day), for the viewer's
// copy button - a bug report needs the whole window, not just the tail.
func (a *App) ReadFullLog() string {
	return readFullLog()
}

// ListConfigs returns every saved config as a JSON array of {"id","yaml"}.
func (a *App) ListConfigs() string {
	configs, err := loadConfigs()
	if err != nil {
		return "[]"
	}
	data, err := json.Marshal(configs)
	if err != nil {
		return "[]"
	}
	return string(data)
}

// AddConfig saves configYAML as a brand new tile (never overwrites an
// existing one - that's UpdateConfig's job). Returns the new config's ID on
// success (unlike most other methods here, which return "" for success -
// the frontend needs the ID to attach a one-time geo lookup via
// SetConfigGeo right after saving) or "" on failure.
func (a *App) AddConfig(configYAML string) string {
	cfg, err := addConfig(configYAML)
	if err != nil {
		log.Printf("AddConfig failed: %v", err)
		return ""
	}
	return cfg.ID
}

// UpdateConfig overwrites the yaml of an existing saved config in place,
// clearing any previously cached geo data (see updateConfig) since the
// edited yaml may point at a different server. Returns "" on success or an
// error message.
func (a *App) UpdateConfig(id string, configYAML string) string {
	if err := updateConfig(id, configYAML); err != nil {
		return err.Error()
	}
	return ""
}

// LookupCountry resolves which country a server IP sits in, for the location
// label on a saved-config tile. Returns a JSON blob
// {"country":"Netherlands","country_code":"NL"}, or an empty string on failure so
// the frontend can retry rather than pin a blank label.
//
// This asks a third-party geolocation service and so tells it the address of the
// user's server - see internal/geoip for the trade-off and the constraints:
// resolved once per saved config and pinned, never polled.
func (a *App) LookupCountry(ip string) string {
	place, err := geoip.LookupPlace(context.Background(), ip)
	if err != nil {
		log.Printf("country lookup for a saved config failed: %v", err)
		return ""
	}
	data, err := json.Marshal(place)
	if err != nil {
		return ""
	}
	return string(data)
}

// SetConfigPlace caches a saved config's city and hosting provider, from the
// same lookup as its country (LookupCountry).
func (a *App) SetConfigPlace(id string, city string, provider string) string {
	if err := setConfigPlace(id, city, provider); err != nil {
		return err.Error()
	}
	return ""
}

// Version is the running build's version string, shown at the bottom of the
// settings panel. Read from the same constant the updater compares against
// GitHub's latest release tag, so what the user is shown is exactly what decides
// whether an update is offered.
func (a *App) Version() string {
	return AppVersion
}

// SetConfigGeo persists a saved config's tile metadata. An empty argument means
// "leave that field alone", so the country (a field in the yaml, no network) and
// the IP (a Ping, needs connectivity) can be written independently - see
// setConfigGeo for why that separation matters.
func (a *App) SetConfigGeo(id string, ip string, country string, countryCode string) string {
	if err := setConfigGeo(id, ip, country, countryCode); err != nil {
		return err.Error()
	}
	return ""
}

// ClearConfigCountry blanks a saved config's cached country/country_code -
// the frontend calls this right before re-resolving them once it notices the
// config's dialed IP has changed (see resolveTileMetadata in main.js), so a
// label from the old server doesn't linger while the new one is being looked
// up. Returns "" on success or an error message.
func (a *App) ClearConfigCountry(id string) string {
	if err := clearConfigCountry(id); err != nil {
		return err.Error()
	}
	return ""
}

// DeleteConfig removes a saved config, disconnecting first if it's the one
// currently active (otherwise the tunnel would keep running with no tile
// left in the UI to represent or control it).
func (a *App) DeleteConfig(id string) string {
	a.mu.Lock()
	if a.activeConfigID == id && a.tunnel != nil {
		a.tunnel.Stop()
		a.tunnel = nil
		a.activeConfigID = ""
		a.entryDomain = ""
	}
	if a.wantedID == id {
		a.wantedID = ""
	}
	a.mu.Unlock()

	if err := deleteConfig(id); err != nil {
		return err.Error()
	}
	return ""
}

// Ping previews a saved config's server: one real disguised handshake (no
// tunnel built), returning {"ip":...,"latency_ms":...} - or "{}" on any
// failure (unreachable, bad config), which the frontend treats as "no data
// yet" rather than a hard error since this runs on a background timer.
func (a *App) Ping(configYAML string) string {
	result, err := pingConfig(configYAML)
	// How it answers from here is how good an entry it makes (chain.Order).
	chain.NotePing(configYAML, err == nil, result.LatencyMs)
	if err != nil {
		return "{}"
	}
	data, err := json.Marshal(struct {
		IP        string `json:"ip"`
		LatencyMs int64  `json:"latency_ms"`
	}{IP: result.IP, LatencyMs: result.LatencyMs})
	if err != nil {
		return "{}"
	}
	return string(data)
}

// ListResources returns every saved resource-reachability tile as a JSON
// array of {"id","name","url"} - seeded with a handful of well-known sites
// on first run. Actual reachability checks happen in the frontend (plain
// fetch(), subject to the real system routing table - see PingResource).
func (a *App) ListResources() string {
	resources, err := loadResources()
	if err != nil {
		return "[]"
	}
	data, err := json.Marshal(resources)
	if err != nil {
		return "[]"
	}
	return string(data)
}

// AddResource saves a new user-defined resource tile. Returns "" on success
// or an error message.
func (a *App) AddResource(name string, url string) string {
	if _, err := addResource(name, url); err != nil {
		return err.Error()
	}
	return ""
}

// DeleteResource removes a resource tile (built-in or user-added).
func (a *App) DeleteResource(id string) string {
	if err := deleteResource(id); err != nil {
		return err.Error()
	}
	return ""
}

// GetLanguage returns the persisted UI language ("ru" or "en") - the frontend
// reads it once on load to pick the initial language.
func (a *App) GetLanguage() string {
	return loadLanguage()
}

// GetAppearance returns the persisted look as
// {"palette":"midnight","background":"orbs"}. Read once at startup and
// applied before the first paint, so the window doesn't flash the default
// palette on its way to the chosen one.
func (a *App) GetAppearance() string {
	data, _ := json.Marshal(struct {
		Palette    string `json:"palette"`
		Background string `json:"background"`
	}{Palette: loadPalette(), Background: loadBackground()})
	return string(data)
}

// SetAppearance persists the colour palette (see settings.go's palettes) and
// animated-backdrop variant (see backgrounds). Unrecognised values fall back
// to the defaults - see saveSetting.
func (a *App) SetAppearance(palette string, background string) {
	savePalette(palette)
	saveBackground(background)
}

// SetLanguage persists the chosen UI language and re-labels the tray menu to
// match (the WebView side re-renders itself). "ru" or "en"; anything else is
// stored as "ru".
func (a *App) SetLanguage(lang string) {
	saveLanguage(lang)
	setTrayLang(lang)
	refreshTrayLanguage()
}

// --- routing (Маршрутизация section) ---------------------------------------
//
// The decision logic is shared with Android (internal/routing); these are just
// the accessors the WebView calls. Every setter re-applies the settings to the
// live engine, so edits take effect on the next connection an app opens rather
// than needing a reconnect.

// GetRoutingState returns everything the Маршрутизация section renders from,
// as one JSON blob - a single round trip instead of six, and no chance of the
// UI seeing a half-updated mix of old and new values.
func (a *App) GetRoutingState() string {
	data, _ := json.Marshal(struct {
		SmartEnabled  bool       `json:"smartEnabled"`
		Sites         []string   `json:"sites"`
		SmartConfigs  []string   `json:"smartConfigs"`
		AutoEnabled   bool       `json:"autoEnabled"`
		AutoConfigs   []string   `json:"autoConfigs"`
		Apps          []SmartApp `json:"apps"`
		AppsSupported bool       `json:"appsSupported"`
		// Exclude: the lists are what stays out of the tunnel ("Всё, кроме
		// исключений"); Sites and Apps are then that meaning's lists.
		Exclude          bool `json:"exclude"`
		ExcludeSupported bool `json:"excludeSupported"`
	}{
		SmartEnabled:     loadSmartEnabled(),
		Sites:            activeSites(),
		SmartConfigs:     loadSmartConfigs(),
		AutoEnabled:      loadAutoEnabled(),
		AutoConfigs:      loadAutoConfigs(),
		Apps:             activeApps(),
		AppsSupported:    appsSupported,
		Exclude:          loadSmartExclude(),
		ExcludeSupported: smartExcludeSupported,
	})
	return string(data)
}

// SetSmartExclude picks what Умный VPN's lists mean - see
// smartExcludeFileName. Takes effect at once; direct connections the new
// meaning tunnels are closed so they reopen through it.
func (a *App) SetSmartExclude(on bool) {
	saveSmartExclude(on)
	seeded := applyRoutingToEngine()
	go func() {
		select {
		case <-seeded:
		case <-time.After(seedWaitLimit):
		}
		a.resetMisroutedFlows()
	}()
}

// SetSmartEnabled turns smart routing on or off.
func (a *App) SetSmartEnabled(enabled bool) {
	saveSmartEnabled(enabled)
	applyRoutingToEngine()
	syncSelector()
}

// SetSmartSites replaces the routed-site list. sites is newline-separated,
// matching the textarea the UI edits it in.
func (a *App) SetSmartSites(sites string) {
	applySiteList(a, splitSiteLines(sites))
}

// resetMisroutedFlows closes the live tunnel's direct connections that the
// current routing would now tunnel - see applySiteList.
func (a *App) resetMisroutedFlows() {
	a.mu.Lock()
	w := a.tunnel
	a.mu.Unlock()
	if w != nil {
		w.ResetMisroutedFlows()
	}
}

// SetSmartConfigs replaces the configs smart mode may choose between.
func (a *App) SetSmartConfigs(idsJSON string) {
	var ids []string
	if err := json.Unmarshal([]byte(idsJSON), &ids); err != nil {
		return
	}
	saveSmartConfigs(ids)
	syncSelector()
	// Unticking the last config while Умный VPN carries traffic leaves it
	// nothing to carry it through: disconnect rather than keep a server the
	// user just deselected. (Unticking the current one with others left is
	// the selector's job - it moves to one of them straight away.)
	a.mu.Lock()
	connected := a.tunnel != nil
	a.mu.Unlock()
	if len(ids) == 0 && connected && loadSmartEnabled() && !loadAutoEnabled() {
		log.Printf("[routing] last smart config unticked - disconnecting")
		a.Disconnect()
	}
}

// SetAutoEnabled turns whole-device automatic routing on or off.
func (a *App) SetAutoEnabled(enabled bool) {
	saveAutoEnabled(enabled)
	applyRoutingToEngine()
	syncSelector()
}

// SetAutoConfigs narrows which configs "Автоматически" chooses between. An
// empty list means "all of them".
func (a *App) SetAutoConfigs(idsJSON string) {
	var ids []string
	if err := json.Unmarshal([]byte(idsJSON), &ids); err != nil {
		return
	}
	saveAutoConfigs(ids)
	syncSelector()
}

// RoutingHealth returns per-config health from the smart selector for the UI's
// own rows, as [{"id":..,"alive":..,"latency_ms":..,"probed":..,"active":..}].
func (a *App) RoutingHealth() string { return selectorHealthJSON() }

// PopularResources returns the built-in catalogue of commonly-blocked services
// for the picker. Shared with Android so both clients show the same list.
func (a *App) PopularResources() string { return routing.PopularResourcesJSON() }

// UILog lets the frontend put an uncaught error into the app log. The WebView
// has no console the user can open, so without this a JS failure is invisible
// to both them and anyone reading a bug report.
func (a *App) UILog(msg string) { log.Printf("[ui] %s", msg) }

// UIDiag is UILog's structured sibling: the frontend hands over an already
// formatted `k=v ...` field string (see diag.js), and it lands in phantom.log
// in the same `cat=X ev=Y ...` shape the Go side emits. That matters because
// everything the glass effect and the backdrop actually do lives in the
// WebView - without this, the most-reported half of the UI would be the only
// part with no trace in the log at all.
func (a *App) UIDiag(category, event, fields string) {
	if !diagEnabled {
		return
	}
	if fields == "" {
		log.Printf("cat=%s ev=%s", category, event)
		return
	}
	log.Printf("cat=%s ev=%s %s", category, event, fields)
}

// GetBetaUpdates returns whether the updater also offers releases GitHub has
// marked as prereleases - read once at startup, same as GetAppearance.
func (a *App) GetBetaUpdates() bool {
	return loadBetaUpdates()
}

// SetBetaUpdates persists the update-channel choice and immediately re-checks
// on the new channel, in its own goroutine so the toggle doesn't block on a
// network round-trip. Without the re-check, switching the toggle on would
// appear to do nothing until the next app start - which for a setting whose
// entire purpose is "show me the newer thing" is the wrong behaviour.
func (a *App) SetBetaUpdates(enabled bool) {
	saveBetaUpdates(enabled)
	diag(diagCatApp, "setBetaUpdates", "enabled", enabled)
	go checkAndSelfUpdate(a.ctx)
}

// ApplyUpdate downloads and installs whatever release checkAndSelfUpdate
// found (see the "update:available" event) - swapping in the new exe and
// relaunching. Only ever triggered by the user clicking the update button;
// the app no longer installs a found update on its own. Returns an error
// message on failure, or "" if there was nothing pending - on success this
// call never actually returns, since the process relaunches and exits.
func (a *App) ApplyUpdate() string {
	return applyPendingUpdate(a.ctx)
}

// checkCurrentInTunnel is the selector's in-tunnel check of the config
// carrying traffic: a page fetched through the tunnel up to it, no new
// handshake. ok is false when no tunnel goes to c.
func (a *App) checkCurrentInTunnel(c routing.Candidate) (bool, error) {
	a.mu.Lock()
	t, id := a.tunnel, a.activeConfigID
	a.mu.Unlock()
	if t == nil || id != c.ID {
		return false, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	return true, t.CheckInternet(ctx)
}
