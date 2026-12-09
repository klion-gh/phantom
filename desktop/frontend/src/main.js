import './style.css';
// Bundled locally (see package.json) rather than fetched from a CDN or drawn
// as an emoji: the app already tells nothing to a third party for this label
// (§9.2/PROTOCOL.md), and Windows' own emoji font has no flag glyphs anyway -
// confirmed directly in WebView2, not just assumed. flag-icons ships every
// ISO 3166-1 flag as an SVG plus one CSS file (`.fi.fi-xx`); Vite pulls every
// flag referenced by that CSS into the build regardless of which ones this
// install ever shows, so the app's own footprint grows by the whole set
// (~2.4MB) once, not per flag shown.
import 'flag-icons/css/flag-icons.min.css';
import { Connect, Disconnect, Status, ReadLog, ListConfigs, AddConfig, UpdateConfig, DeleteConfig, SetConfigGeo, SetConfigPlace, ClearConfigCountry, Ping, ListResources, AddResource, DeleteResource, ApplyUpdate, GetLanguage, SetLanguage, Version, LookupCountry, GetAppearance, SetAppearance, GetBetaUpdates, SetBetaUpdates, ReadFullLog, GetRoutingState, SetSmartEnabled, SetSmartSites, SetSmartConfigs, SetAutoEnabled, SetAutoConfigs, SetSmartApps, SetSmartExclude, ListRunningApps, PickAppExe, GetAdBlock, SetAdBlock, GetDomesticBypass, SetDomesticBypass, GetSplitEntry, SetSplitEntry, GetRelays, SetRelayEnabled, SelectRelay, AddRelay, UpdateRelay, DeleteRelay, SetRelayGeo, PingRelay, GetKeepAlive, SetKeepAlive, ReconnectActive, RoutingHealth, PopularResources, GetBrowserBridge, SetBrowserBridgeEnabled, RevokeBrowserClients, AnswerBrowserPairing, ProvisionServer, CancelProvision, ForgetServerKey } from '../wailsjs/go/main/App';
import { t, getLang, setLang, applyStaticTranslations } from './i18n.js';
import { BACKGROUNDS, initBackground, initMiniBackground } from './background.js';
import { PALETTES } from './palettes.js';
import { initScrollbars, relayoutScrollbars } from './scrollbar.js';
import { Cat, diag, diagOnChange, logEnvironment } from './diag.js';

// The WebView has no console the user can open, so an uncaught frontend error
// would otherwise be completely invisible - it goes to the app log instead,
// which is readable from the in-app log viewer.
window.addEventListener('error', (e) => {
  try { window.go.main.App.UILog('ERROR ' + e.message + ' @ ' + e.filename + ':' + e.lineno); } catch (_) {}
});
window.addEventListener('unhandledrejection', (e) => {
  try { window.go.main.App.UILog('REJECT ' + (e.reason && e.reason.message ? e.reason.message : String(e.reason))); } catch (_) {}
});


const screens = {
  main: document.getElementById('screen-main'),
  settings: document.getElementById('screen-settings'),
  log: document.getElementById('screen-log'),
  popular: document.getElementById('screen-popular'),
  apps: document.getElementById('screen-apps'),
};

function showScreen(name) {
  for (const key in screens) {
    screens[key].classList.toggle('hidden', key !== name);
  }
  // The palette grid's column count is computed off its own clientWidth
  // (relayoutPaletteGrid), which is 0 while the settings screen is
  // display:none - the ResizeObserver watching it picks this back up once
  // visible, but recomputing here too means it's never even briefly wrong.
  if (name === 'settings') relayoutPaletteGrid();
  // Same reasoning as the palette grid above: a scrollbar's geometry is
  // meaningless while its element is display:none, so recompute right as
  // this screen becomes the visible one rather than relying solely on the
  // ResizeObserver noticing the 0->real size jump.
  relayoutScrollbars(screens[name]);
}

// Add-config/add-resource/delete-confirm all sit on top of whatever screen is
// already showing rather than replacing it, so opening one doesn't need (and
// must not force) a screen change - only fade+blur the overlay itself in/out.
// .hidden is still what keeps a closed overlay out of layout and off the tab
// order; .visible is added a frame later (removed a transition-length later on
// the way out) purely to give the CSS transition something to animate between.
function showOverlay(el) {
  el.classList.remove('hidden');
  relayoutScrollbars(el);
  requestAnimationFrame(() => el.classList.add('visible'));
}
function hideOverlay(el) {
  el.classList.remove('visible');
  setTimeout(() => el.classList.add('hidden'), 260);
}

const configList = document.getElementById('config-list');
const emptyState = document.getElementById('empty-state');
const errorText = document.getElementById('error-text');
const configTextarea = document.getElementById('config-textarea');
const configScreenTitle = document.getElementById('config-screen-title');
const btnDelete = document.getElementById('btn-delete');
const configOverlay = document.getElementById('config-overlay');
const deleteConfirm = document.getElementById('delete-confirm');
const logText = document.getElementById('log-text');
const resourceList = document.getElementById('resource-list');
const updateBanner = document.getElementById('update-banner');
const updateProgress = document.getElementById('update-progress');
const updateProgressBar = document.getElementById('update-progress-bar');
const btnUpdate = document.getElementById('btn-update');
const addResourceOverlay = document.getElementById('add-resource-overlay');
const resourceNameInput = document.getElementById('resource-name-input');
const resourceUrlInput = document.getElementById('resource-url-input');

let configs = [];
let editingId = null;
let pendingConnectId = null; // id currently mid-Connect() call - drives the spinner state
let currentStatus = { connected: false, alive: false, stats: '{}', activeConfigId: '' };

const pingData = new Map(); // id -> { ip, latencyMs } - the last check's latency; country/flag
                             // come from the config's own cached fields (see SetConfigGeo)
const pingsInFlight = new Set(); // ids with a check running, so a second click doesn't stack one

let resources = [];
const resourceTimers = new Map(); // id -> interval handle

// The relays - see "Использовать ретранслятор" below.
let relayState = { enabled: false, selected: '', relays: [] };
const relayPing = new Map(); // relay id -> { ip, latencyMs, failed }, like pingData
const relayPingsInFlight = new Set();
let editingRelayId = null; // the relay the dialog edits; null adds one
let enableAfterAdd = false; // the switch was turned on with no relay to use yet
const relayOverlay = document.getElementById('relay-overlay');
const relayInput = document.getElementById('relay-input');
const relayError = document.getElementById('relay-error');
const relayPrefixInput = document.getElementById('relay-prefix-input');
const relayPrefixError = document.getElementById('relay-prefix-error');

function escapeHtml(text) {
  const div = document.createElement('div');
  div.textContent = text;
  return div.innerHTML;
}

function parseYamlField(yaml, key) {
  const quoted = new RegExp(`^\\s*${key}\\s*:\\s*"([^"]*)"\\s*$`, 'm').exec(yaml);
  if (quoted) return quoted[1].trim();
  const bare = new RegExp(`^\\s*${key}\\s*:\\s*(\\S+)\\s*$`, 'm').exec(yaml);
  return bare ? bare[1].trim() : '';
}

// A tile's IP and country label are resolved once per saved config and pinned -
// a server does not move, so there is nothing to refresh and no reason to poll.
//
// The country is looked up from the IP through a third-party geolocation service
// (internal/geoip), which necessarily tells that service the address of the
// user's server. That is a real cost and the reason an earlier version of this
// removed the feature; it is back deliberately, but only once per config rather
// than on the timer it used to run on. An operator who wants no third-party
// contact at all can put country/country_code in the config, and those win.

// Ids with a resolution already in flight, so saving a config twice doesn't start
// two loops racing each other.
const geoJobs = new Set();

// The operator's own country/country_code from the yaml, if present. No network,
// so this cannot fail and is stored immediately - and it takes precedence over
// anything the lookup would return.
async function applyCountryFromYaml(id, yaml) {
  const country = parseYamlField(yaml, 'country');
  const countryCode = parseYamlField(yaml, 'country_code');
  if (!country && !countryCode) return false;
  await SetConfigGeo(id, '', country, countryCode);
  return true;
}

// Resolves the server IP (a Ping to the operator's own server) and re-resolves
// the country only if that comes back different from whatever IP is already
// pinned for this config - not on every save. previousIP is captured once, up
// front: a config being saved for the first time has none yet, which is what
// makes a first resolution behave the same as a real IP change. Both the Ping
// and (once a change is confirmed) the country lookup retry until they
// succeed: a single attempt at save time meant "no connectivity right now"
// turned into "no label on this tile, ever".
async function resolveTileMetadata(id, yaml, hasExplicitCountry) {
  if (geoJobs.has(id)) return;
  geoJobs.add(id);
  try {
    const startConfig = configs.find((c) => c.id === id);
    const previousIP = startConfig ? startConfig.ip : '';
    let invalidated = false; // stale IP/country already cleared for this run
    let backoff = 2000;
    for (;;) {
      try {
        const ping = JSON.parse(await Ping(yaml));
        if (ping.ip) {
          if (ping.ip === previousIP) return; // same server as before - nothing to do
          if (!invalidated) {
            await SetConfigGeo(id, ping.ip, '', '');
            await ClearConfigCountry(id);
            await reloadConfigs();
            invalidated = true;
          }
          if (hasExplicitCountry) return;
          const raw = await LookupCountry(ping.ip);
          if (raw) {
            const geo = JSON.parse(raw);
            await SetConfigGeo(id, '', geo.country, geo.country_code);
            await SetConfigPlace(id, geo.city || '', geo.provider || '');
            await reloadConfigs();
            return;
          }
        }
      } catch (e) {
        console.error(e);
      }
      await new Promise((r) => setTimeout(r, backoff));
      backoff = Math.min(backoff * 2, 60000);
    }
  } finally {
    geoJobs.delete(id);
  }
}

async function resolveConfigGeo(id, yaml) {
  const explicit = await applyCountryFromYaml(id, yaml);
  await reloadConfigs();
  resolveTileMetadata(id, yaml, explicit);
}

// A ping is only ever taken when someone clicks a tile's ping label. Each one is
// a full TCP+TLS+handshake to the server; run on a timer for every saved config
// while the window was open, that came to hundreds of short sessions an hour to
// each server - more than any visitor of an ordinary site produces, and the
// kind of regularity traffic analysis looks for. On demand it is one handshake
// per click.
async function pingNow(config) {
  if (pingsInFlight.has(config.id)) return;
  pingsInFlight.add(config.id);
  updateTileMeta(config.id);
  const prev = pingData.get(config.id) || {};
  try {
    const json = JSON.parse(await Ping(config.yaml));
    pingData.set(config.id, json.ip ? { ip: json.ip, latencyMs: json.latency_ms, failed: false } : { ...prev, latencyMs: null, failed: true });
  } catch (e) {
    pingData.set(config.id, { ...prev, latencyMs: null, failed: true });
  } finally {
    pingsInFlight.delete(config.id);
  }
  updateTileMeta(config.id);
}

// What a ping result is shown as: a full handshake (TCP, TLS, the auth
// exchange), so a healthy server reads 80-250 ms. '' while there is none.
const PING_GOOD_MS = 250;
const PING_SLOW_MS = 600;
function pingTone(id) {
  if (pingsInFlight.has(id)) return '';
  const info = pingData.get(id) || {};
  if (info.failed) return 'bad';
  if (info.latencyMs == null) return '';
  if (info.latencyMs <= PING_GOOD_MS) return 'good';
  return info.latencyMs <= PING_SLOW_MS ? 'slow' : 'bad';
}

// The ping pill's text for a config tile.
function pingLabel(id) {
  if (pingsInFlight.has(id)) return `${t('ping')}: …`;
  const info = pingData.get(id) || {};
  if (info.latencyMs != null) return `${t('ping')}: ${info.latencyMs} ${t('ms')}`;
  return info.failed ? `${t('ping')}: ${t('no_answer')}` : `${t('ping')}: —`;
}

// A small flag with the country after it, for a line of text: "" when the
// config's country isn't known.
function flagHTML(item) {
  const code = /^[A-Za-z]{2}$/.test(item.countryCode || '') ? item.countryCode.toLowerCase() : '';
  if (!code) return '';
  const name = escapeHtml(item.country || item.countryCode);
  return ` <span class="routing-config-geo"><span class="geo-flag fi fi-${code}"></span>${name}</span>`;
}

// What follows the flag on a tile: "Moscow, Russia", or the country alone.
function placeLabel(item) {
  return [item.city, item.country || item.countryCode].filter(Boolean).join(', ');
}

// Configs saved before tiles showed a city and provider have only the
// country: look the rest up once per IP (the same one lookup per server the
// country took), skipping configs whose country the yaml spells out - those
// are never looked up at all.
async function backfillPlaces() {
  for (const config of configs) {
    if (!config.ip || config.city || config.provider) continue;
    if (parseYamlField(config.yaml, 'country') || parseYamlField(config.yaml, 'country_code')) continue;
    try {
      const raw = await LookupCountry(config.ip);
      if (!raw) continue;
      const geo = JSON.parse(raw);
      await SetConfigPlace(config.id, geo.city || '', geo.provider || '');
    } catch (e) {
      console.error(e);
    }
  }
  await reloadConfigs();
}

function updateTileMeta(id) {
  const card = configList.querySelector(`[data-id="${id}"]`);
  const config = configs.find((c) => c.id === id);
  if (!card || !config) return;

  const info = pingData.get(id) || {};
  card.querySelector('.ip-addr').textContent = info.ip || config.ip || parseYamlField(config.yaml, 'server') || '—';
  card.querySelector('.config-provider').textContent = config.provider || '';
  const pingBtn = card.querySelector('.ping-btn');
  pingBtn.textContent = pingLabel(id);
  pingBtn.disabled = pingsInFlight.has(id);
  pingBtn.classList.remove('tone-good', 'tone-slow', 'tone-bad');
  const tone = pingTone(id);
  if (tone) pingBtn.classList.add(`tone-${tone}`);

  // Country label comes from the operator-provided country/country_code in
  // the config, or a LookupCountry resolution keyed off the resolved IP (see
  // resolveConfigGeo/resolveTileMetadata). The flag itself is a bundled
  // flag-icons SVG, not the regional-indicator emoji Android uses - Windows'
  // own emoji font has no flag glyphs (confirmed directly in a WebView2 page,
  // not just assumed), so that would only ever show the bare two-letter code.
  const geoText = card.querySelector('.geo-text');
  geoText.textContent = placeLabel(config);

  const flagEl = card.querySelector('.geo-flag');
  const code = /^[A-Za-z]{2}$/.test(config.countryCode || '') ? config.countryCode.toLowerCase() : '';
  for (const cls of [...flagEl.classList]) {
    if (cls.startsWith('fi-')) flagEl.classList.remove(cls);
  }
  if (code) {
    flagEl.classList.add(`fi-${code}`);
    flagEl.classList.remove('hidden');
  } else {
    flagEl.classList.add('hidden');
  }
}

// Checks one resource tile via a plain fetch() from this page's own network
// stack - which goes through the OS's real routing table, so once the
// Phantom tunnel's 0.0.0.0/0 route is active, this request (like every
// other request on the machine) travels through it too. That's what makes
// "blocked site starts responding once connected" work with no special
// casing: mode:'no-cors' avoids CORS entirely since only success/failure
// and timing matter here, not the response body.
async function checkResource(resource) {
  const card = resourceList.querySelector(`[data-id="${resource.id}"]`);
  if (!card) return;
  const statusEl = card.querySelector('.resource-status');

  const start = performance.now();
  try {
    await fetch(resource.url, { mode: 'no-cors', signal: AbortSignal.timeout(5000) });
    const ms = Math.round(performance.now() - start);
    statusEl.textContent = `${t('available')}, ${ms} ${t('ms')}`;
    statusEl.className = 'resource-status reachable';
  } catch (e) {
    statusEl.textContent = t('unavailable');
    statusEl.className = 'resource-status unreachable';
  }
}

function startResourceLoop(resource) {
  checkResource(resource);
  resourceTimers.set(resource.id, setInterval(() => checkResource(resource), 8000));
}

function stopAllResourceLoops() {
  for (const handle of resourceTimers.values()) clearInterval(handle);
  resourceTimers.clear();
}

// Pausing on document.hidden (rather than only on renderResourceList's own
// stopAllResourceLoops) is what makes the resource checks skip
// minimized/backgrounded time - checking blocked sites every few seconds while
// nobody's looking at the window is just wasted traffic. document.hidden
// reflects the native window's occlusion/minimized state in WebView2, not just
// tab-switching, so this covers both a plain taskbar minimize and the tray-hide
// from App.beforeClose. Unlike stopAllResourceLoops (used when actually
// rebuilding the tile DOM), this never touches resources - the last-known
// values stay on screen instead of flashing to "—" every time the window is
// hidden and shown again. Config pings have no loop to pause: they run only on
// a click (see pingNow).
function pauseAllPolling() {
  for (const handle of resourceTimers.values()) clearInterval(handle);
  resourceTimers.clear();
}

function resumeAllPolling() {
  for (const resource of resources) startResourceLoop(resource);
}

document.addEventListener('visibilitychange', () => {
  if (document.hidden) {
    pauseAllPolling();
  } else {
    resumeAllPolling();
  }
});

function renderResourceList() {
  stopAllResourceLoops();
  resourceList.innerHTML = '';

  for (const resource of resources) {
    const card = document.createElement('div');
    card.className = 'resource-card';
    card.dataset.id = resource.id;
    // Same favicon source as the Android client's fetchFaviconBitmap - loaded
    // as a plain <img> (not fetch()), so it's not subject to CORS at all;
    // onerror just hides it, matching Android's "leave it off if the fetch
    // failed" behaviour instead of showing a broken-image glyph.
    const domain = (() => { try { return new URL(resource.url).hostname; } catch { return null; } })();
    const faviconImg = domain
      ? `<img class="resource-favicon" alt="" src="https://www.google.com/s2/favicons?domain=${encodeURIComponent(domain)}&sz=64" onerror="this.style.visibility='hidden'" />`
      : '';
    card.innerHTML = `
      <button class="resource-remove-btn" title="${t('remove')}">&times;</button>
      <div class="resource-main">
        ${faviconImg}
        <div class="resource-text">
          <div class="resource-name">${escapeHtml(resource.name)}</div>
          <div class="resource-status">${t('checking')}</div>
        </div>
      </div>
    `;
    card.querySelector('.resource-remove-btn').addEventListener('click', async () => {
      await DeleteResource(resource.id);
      await reloadResources();
    });
    resourceList.appendChild(card);
    startResourceLoop(resource);
  }
}

async function reloadResources() {
  try {
    resources = JSON.parse(await ListResources());
  } catch (e) {
    resources = [];
  }
  renderResourceList();
}

function renderConfigList() {
  // A rebuild keeps the last ping of every config that still exists - a ping
  // is now a deliberate click, and re-rendering after an unrelated edit must
  // not throw the answer away.
  for (const id of [...pingData.keys()]) {
    if (!configs.some((c) => c.id === id)) pingData.delete(id);
  }
  configList.innerHTML = '';
  emptyState.classList.toggle('hidden', configs.length > 0);

  for (const config of configs) {
    const domain = parseYamlField(config.yaml, 'domain') || parseYamlField(config.yaml, 'server') || '—';

    const card = document.createElement('div');
    card.className = 'config-card';
    card.dataset.id = config.id;
    card.innerHTML = `
      <div class="config-info">
        <div class="config-title">
          <span class="config-domain">${escapeHtml(domain)}</span>
        </div>
        <div class="config-ip"><span class="ip-addr"></span></div>
        <div class="config-provider"></div>
        <div class="config-meta">
          <button type="button" class="ping-btn" title="${t('check_ping')}">${t('ping')}: —</button>
          <span class="geo-flag fi hidden"></span>
          <span class="geo-text"></span>
        </div>
      </div>
      <button class="config-edit-btn icon-btn-gear" title="${t('edit')}"></button>
      <button class="toggle-switch config-toggle" title="${t('connect')}"><span class="toggle-switch-thumb"></span></button>
    `;

    card.querySelector('.config-edit-btn').addEventListener('click', () => openEditScreen(config));
    card.querySelector('.config-toggle').addEventListener('click', () => toggleConnection(config));
    card.querySelector('.ping-btn').addEventListener('click', () => pingNow(config));

    configList.appendChild(card);
    updateTileMeta(config.id);
  }

  refreshTileStatuses();
}

function refreshTileStatuses() {
  for (const config of configs) {
    const card = configList.querySelector(`[data-id="${config.id}"]`);
    if (!card) continue;
    const toggle = card.querySelector('.config-toggle');

    // Same idle/connecting/connected/error states as before; the toggle
    // itself only distinguishes on (connected or connecting, disabled while
    // connecting to prevent a double-tap) from off (idle or error) - the
    // Android client's ConnectSwitch doesn't give error its own look either,
    // and the card's own border gradient (.config-card.connected) still
    // shows which tile is active.
    //
    // Forced to idle while Умный VPN drives the tunnel: this config may well
    // be the one actually carrying traffic, but only for the sites in the
    // smart list, never for the whole device - showing it as "connected"
    // here would say the opposite, since this page is specifically about
    // whole-device connections.
    let cls = 'idle';
    if (smartDriving()) {
      cls = 'idle';
    } else if (pendingConnectId === config.id) {
      cls = 'connecting';
    } else if (currentStatus.activeConfigId === config.id && currentStatus.connected) {
      cls = currentStatus.alive === false ? 'error' : 'connected';
    }
    toggle.classList.toggle('active', cls === 'connected' || cls === 'connecting');
    toggle.disabled = cls === 'connecting';
    card.classList.toggle('connected', cls === 'connected');
  }
  renderNavRing();
}

// The nav island's outline follows the tunnel: running while connecting or
// reconnecting, a steady ring once connected, nothing when off.
let tunnelReconnecting = false;
function renderNavRing() {
  const nav = document.querySelector('.bottom-nav');
  if (!nav) return;
  const connecting = pendingConnectId !== null || (tunnelReconnecting && currentStatus.connected);
  nav.classList.toggle('connecting', connecting);
  nav.classList.toggle('connected', !connecting && currentStatus.connected && currentStatus.alive !== false);
}

// Go's own Connect() is bounded (dial/handshake deadlines - see
// internal/transport's dialAddr), but this is a second, independent backstop
// on the UI side: whatever the reason a call takes unexpectedly long, the
// power button must never stay disabled forever with no way to disconnect -
// that used to mean force-closing the app. 30s comfortably exceeds Go's own
// ~15s worst case, so it only ever fires as a last resort.
const CONNECT_TIMEOUT_MS = 30000;

function withTimeout(promise, ms, timeoutMessage) {
  return new Promise((resolve, reject) => {
    const timer = setTimeout(() => reject(new Error(timeoutMessage)), ms);
    promise.then(
      (v) => { clearTimeout(timer); resolve(v); },
      (e) => { clearTimeout(timer); reject(e); },
    );
  });
}

async function toggleConnection(config) {
  const isActive = currentStatus.activeConfigId === config.id && currentStatus.connected;

  if (isActive) {
    await Disconnect();
    currentStatus = { connected: false, alive: false, stats: '{}', activeConfigId: '' };
    refreshTileStatuses();
    refreshModeAvailability();
    return;
  }

  if (pendingConnectId) return; // already connecting a different tile

  pendingConnectId = config.id;
  refreshTileStatuses();
  try {
    const err = await withTimeout(Connect(config.id, config.yaml), CONNECT_TIMEOUT_MS, t('connect_timeout'));
    if (err) {
      errorText.textContent = err;
      errorText.classList.remove('hidden');
    } else {
      errorText.classList.add('hidden');
    }
  } catch (e) {
    errorText.textContent = String(e);
    errorText.classList.remove('hidden');
  }
  pendingConnectId = null;
  await refreshStatus();
}

async function refreshStatus() {
  try {
    currentStatus = JSON.parse(await Status());
    if (currentStatus.alive === true || !currentStatus.connected) tunnelReconnecting = false;
  } catch (e) {
    console.error(e);
  }
  // Written only when something in it changes: this runs on the 4s poll, and
  // a line per poll was most of the log while telling nothing new.
  diagOnChange('status', Cat.VPN, 'status', {
    connected: currentStatus.connected,
    alive: currentStatus.alive,
    activeConfigId: currentStatus.activeConfigId || 'none',
    smartEnabled: routingState.smartEnabled,
    autoEnabled: routingState.autoEnabled,
  });
  refreshTileStatuses();
  renderSitesApplyRow();
  refreshModeAvailability();
  renderKeepAlive();
  renderSplitEntry();
}

async function reloadConfigs() {
  try {
    configs = JSON.parse(await ListConfigs());
  } catch (e) {
    configs = [];
  }
  renderConfigList();
  // The Автоматически tile and the routing config picker are both driven by
  // this list, so they have to follow it rather than only being built once.
  renderRouting();
}

// --- TLS fingerprint picker (config dialog) ----------------------------------
//
// Why it exists: as of June 2026 TSPU freezes connections to datacenter IPs
// that present a Chrome/Safari ClientHello, while Firefox and Edge pass (see
// internal/transport/fingerprint.go) - and configs generated before this carry
// `fingerprint: "chrome133"`. The choice is written into the YAML itself (one
// `fingerprint:` line) rather than stored beside it, so the tunnel, pings and
// auto-select probes, which all read the YAML, follow it with no extra wiring,
// and the user sees exactly what changed. Same as Android's Fingerprint.kt.
const FINGERPRINT_LINE = /^[ \t]*fingerprint[ \t]*:.*$/m;

// Which tile the YAML currently names; null for a profile not offered here
// (360, qq, safari, an older chrome) - left as the operator wrote it. No line
// at all means "auto", the core's default.
function currentFingerprint(yaml) {
  const raw = (parseYamlField(yaml, 'fingerprint') || '').toLowerCase().trim();
  if (raw === '' || raw === 'auto') return 'auto';
  if (raw.startsWith('firefox')) return 'firefox';
  if (raw === 'edge') return 'edge';
  if (raw === 'chrome133' || raw === 'chrome') return 'chrome133';
  return null;
}

function setFingerprint(yaml, value) {
  const line = `fingerprint: "${value}"`;
  if (FINGERPRINT_LINE.test(yaml)) return yaml.replace(FINGERPRINT_LINE, line);
  const base = yaml.replace(/\s+$/, '');
  return base ? `${base}\n${line}` : line;
}

const fingerprintTiles = document.querySelectorAll('.fingerprint-tile');
function syncFingerprintTiles() {
  const current = currentFingerprint(configTextarea.value);
  for (const tile of fingerprintTiles) tile.classList.toggle('active', tile.dataset.fp === current);
}
for (const tile of fingerprintTiles) {
  tile.addEventListener('click', () => {
    configTextarea.value = setFingerprint(configTextarea.value, tile.dataset.fp);
    syncFingerprintTiles();
  });
}
configTextarea.addEventListener('input', syncFingerprintTiles);

function openEditScreen(config) {
  editingId = config.id;
  configTextarea.value = config.yaml;
  syncFingerprintTiles();
  configScreenTitle.textContent = t('edit_config_title');
  btnDelete.classList.remove('hidden');
  showOverlay(configOverlay);
}

function openPasteConfig() {
  editingId = null;
  configTextarea.value = '';
  syncFingerprintTiles();
  configScreenTitle.textContent = t('add_config');
  btnDelete.classList.add('hidden');
  showOverlay(configOverlay);
}

// "+" opens a small menu: paste a config you have, or set up your own server.
const addMenu = document.getElementById('add-menu');
function closeAddMenu() {
  if (addMenu.classList.contains('hidden')) return;
  addMenu.classList.remove('visible');
  setTimeout(() => addMenu.classList.add('hidden'), 160);
}
document.getElementById('btn-add').addEventListener('click', (e) => {
  e.stopPropagation();
  if (!addMenu.classList.contains('hidden')) { closeAddMenu(); return; }
  const r = e.currentTarget.getBoundingClientRect();
  addMenu.style.top = `${r.bottom + 6}px`;
  addMenu.style.right = `${Math.max(12, window.innerWidth - r.right)}px`;
  addMenu.classList.remove('hidden');
  requestAnimationFrame(() => addMenu.classList.add('visible'));
});
document.addEventListener('click', (e) => { if (!addMenu.contains(e.target)) closeAddMenu(); });
document.addEventListener('keydown', (e) => { if (e.key === 'Escape') closeAddMenu(); });
document.getElementById('btn-add-paste').addEventListener('click', () => { closeAddMenu(); openPasteConfig(); });
document.getElementById('btn-add-server').addEventListener('click', () => { closeAddMenu(); openServerSetup(); });

// --- "Подключить свой сервер" (provision.go / internal/provision) ----------

const serverOverlay = document.getElementById('server-overlay');
const serverForm = document.getElementById('server-form');
const serverProgress = document.getElementById('server-progress');
const serverLog = document.getElementById('server-log');
const serverResult = document.getElementById('server-result');
const srv = (id) => document.getElementById(id);
let serverRunning = false;
let lastServerRequest = null;

function openServerSetup() {
  srv('srv-password').value = '';
  srv('server-form-error').classList.add('hidden');
  serverForm.classList.remove('hidden');
  serverProgress.classList.add('hidden');
  showOverlay(serverOverlay);
  setTimeout(() => (srv('srv-host').value ? srv('srv-password') : srv('srv-host')).focus(), 60);
}

function serverRequestFromForm() {
  const num = (v) => (v.trim() ? parseInt(v.trim(), 10) : 0);
  return {
    host: srv('srv-host').value.trim(),
    user: srv('srv-user').value.trim(),
    password: srv('srv-password').value,
    domain: srv('srv-domain').value.trim(),
    port: num(srv('srv-port').value),
    sshPort: num(srv('srv-ssh-port').value),
  };
}

function setServerActions(state) {
  // state: running | ok | error | hostkey
  srv('btn-server-cancel').classList.toggle('hidden', state !== 'running');
  srv('btn-server-done').classList.toggle('hidden', state !== 'ok');
  srv('btn-server-edit').classList.toggle('hidden', state === 'running' || state === 'ok');
  srv('btn-server-retry').classList.toggle('hidden', state === 'running' || state === 'ok' || state === 'hostkey');
  srv('btn-server-trust').classList.toggle('hidden', state !== 'hostkey');
}

function provisionErrorText(res, req) {
  const fields = { host: t('server_host'), user: t('server_user'), password: t('server_password'), domain: t('server_domain'), port: t('server_port'), sshPort: t('server_ssh_port') };
  const key = 'prov_err_' + res.code;
  const text = t(key, { detail: res.detail || '', port: req.port || 443, field: fields[res.detail] || res.detail || '' });
  return text === key ? t('prov_err_failed') : text;
}

async function runServerSetup(req) {
  lastServerRequest = req;
  serverRunning = true;
  serverForm.classList.add('hidden');
  serverProgress.classList.remove('hidden');
  serverResult.className = 'server-result hidden';
  serverLog.textContent = '';
  for (const s of serverProgress.querySelectorAll('.server-step')) s.className = 'server-step';
  setServerActions('running');
  relayoutScrollbars(serverOverlay);
  diag(Cat.UI, 'provisionStart', {});

  let res;
  try {
    res = JSON.parse(await ProvisionServer(JSON.stringify(req)));
  } catch (e) {
    res = { ok: false, code: 'failed', detail: String(e) };
  }
  serverRunning = false;
  if (!serverOverlay.classList.contains('visible')) return;   // closed meanwhile

  if (res.ok) {
    const dup = configs.some((c) => c.yaml.trim() === res.yaml.trim());
    if (!dup) {
      const id = await AddConfig(res.yaml);
      await reloadConfigs();
      if (id) resolveConfigGeo(id, res.yaml);
    }
    serverResult.textContent = t(dup ? 'server_ok_dup' : (res.existing ? 'server_ok_existing' : 'server_ok_new'), { ms: res.latencyMs });
    serverResult.className = 'server-result ok';
    setServerActions('ok');
  } else {
    serverResult.textContent = provisionErrorText(res, req);
    serverResult.className = 'server-result err';
    setServerActions(res.code === 'host_key_changed' ? 'hostkey' : 'error');
  }
  relayoutScrollbars(serverOverlay);
}

srv('btn-server-start').addEventListener('click', () => {
  const req = serverRequestFromForm();
  const missing = [];
  if (!req.host) missing.push(t('server_host'));
  if (!req.password) missing.push(t('server_password'));
  if (!req.domain) missing.push(t('server_domain'));
  const err = srv('server-form-error');
  if (missing.length) {
    err.textContent = t('server_need', { fields: missing.join(', ') });
    err.classList.remove('hidden');
    return;
  }
  err.classList.add('hidden');
  runServerSetup(req);
});
for (const id of ['srv-host', 'srv-user', 'srv-password', 'srv-domain', 'srv-port', 'srv-ssh-port']) {
  srv(id).addEventListener('keydown', (e) => { if (e.key === 'Enter') srv('btn-server-start').click(); });
}
srv('btn-server-retry').addEventListener('click', () => { if (lastServerRequest) runServerSetup(lastServerRequest); });
srv('btn-server-trust').addEventListener('click', async () => {
  if (!lastServerRequest) return;
  await ForgetServerKey(lastServerRequest.host, lastServerRequest.sshPort || 22);
  runServerSetup(lastServerRequest);
});
srv('btn-server-edit').addEventListener('click', () => {
  serverProgress.classList.add('hidden');
  serverForm.classList.remove('hidden');
  relayoutScrollbars(serverOverlay);
});
srv('btn-server-done').addEventListener('click', () => hideOverlay(serverOverlay));
function closeServerSetup() {
  if (serverRunning) CancelProvision();
  hideOverlay(serverOverlay);
}
srv('btn-server-cancel').addEventListener('click', () => {
  if (serverRunning) CancelProvision();
});
srv('btn-back-server').addEventListener('click', closeServerSetup);

if (window.runtime) {
  window.runtime.EventsOn('provision:step', ({ step, state }) => {
    const row = serverProgress.querySelector(`.server-step[data-step="${step}"]`);
    if (row) row.className = `server-step ${state}`;
  });
  window.runtime.EventsOn('provision:log', (line) => {
    serverLog.textContent += (serverLog.textContent ? '\n' : '') + line;
    serverLog.scrollTop = serverLog.scrollHeight;
  });
}

document.getElementById('btn-back-config').addEventListener('click', () => hideOverlay(configOverlay));

document.getElementById('btn-save').addEventListener('click', async () => {
  const yaml = configTextarea.value;
  let targetId = editingId;
  if (editingId) {
    await UpdateConfig(editingId, yaml);
    pingData.delete(editingId); // the yaml may point somewhere else now
  } else {
    targetId = await AddConfig(yaml);
  }
  await reloadConfigs();
  hideOverlay(configOverlay);

  // Resolve IP/country once in the background - the tile shows "—" for
  // location until this lands, then re-renders itself via reloadConfigs.
  if (targetId) {
    resolveConfigGeo(targetId, yaml);
  }
});

btnDelete.addEventListener('click', () => showOverlay(deleteConfirm));
document.getElementById('btn-delete-cancel').addEventListener('click', () => hideOverlay(deleteConfirm));
document.getElementById('btn-delete-confirm').addEventListener('click', async () => {
  hideOverlay(deleteConfirm);
  if (editingId) {
    await DeleteConfig(editingId);
    await reloadConfigs();
  }
  hideOverlay(configOverlay);
});

document.getElementById('btn-gear').addEventListener('click', () => {
  refreshBridgeSettings();
  showScreen('settings');
});
document.getElementById('btn-back-settings').addEventListener('click', () => showScreen('main'));

// applyLanguage re-labels everything for the given language: the static markup
// (data-i18n attributes) plus the dynamically-built lists whose strings are
// baked into innerHTML at render time. Cheap enough to just re-render them,
// since switching language is a rare, explicit action.
function applyLanguage(lang) {
  setLang(lang);
  applyStaticTranslations();
  renderConfigList();
  renderResourceList();
  retranslateAppearanceLabels();
  refreshTileStatuses();
  configScreenTitle.textContent = editingId ? t('edit_config_title') : t('add_config');
  document.getElementById('btn-lang-ru').classList.toggle('active', getLang() === 'ru');
  document.getElementById('btn-lang-en').classList.toggle('active', getLang() === 'en');
}

document.getElementById('btn-lang-ru').addEventListener('click', async () => {
  await SetLanguage('ru'); // persisted Go-side so the tray menu matches too
  applyLanguage('ru');
});
document.getElementById('btn-lang-en').addEventListener('click', async () => {
  await SetLanguage('en');
  applyLanguage('en');
});

document.getElementById('beta-updates-toggle').addEventListener('click', async () => {
  betaUpdates = !betaUpdates;
  document.getElementById('beta-updates-toggle').classList.toggle('active', betaUpdates);
  diag(Cat.UI, 'setBetaUpdates', { enabled: betaUpdates });
  // The Go side re-checks on the new channel as part of this call, so turning
  // the toggle on surfaces an available beta right away rather than at the
  // next app start - the "update:available" event does the rest.
  await SetBetaUpdates(betaUpdates);
});

// --- Browser extension (browserbridge.go) ----------------------------------

async function refreshBridgeSettings() {
  let state = { enabled: false, running: false, clients: 0 };
  try {
    state = JSON.parse(await GetBrowserBridge());
  } catch (e) {
    console.error(e);
  }
  document.getElementById('browser-bridge-toggle').classList.toggle('active', state.enabled);
  document.getElementById('browser-bridge-hint').textContent = !state.enabled
    ? t('browser_bridge_off')
    : state.running ? t('browser_bridge_hint') : t('browser_bridge_no_port');
  document.getElementById('browser-bridge-clients').classList.toggle('hidden', !state.enabled || state.clients === 0);
  document.getElementById('browser-bridge-count').textContent = t('bridge_clients', { n: state.clients });
}

document.getElementById('browser-bridge-toggle').addEventListener('click', async (e) => {
  const on = !e.currentTarget.classList.contains('active');
  diag(Cat.UI, 'setBrowserBridge', { enabled: on });
  await SetBrowserBridgeEnabled(on);
  refreshBridgeSettings();
});
document.getElementById('btn-bridge-revoke').addEventListener('click', async () => {
  await RevokeBrowserClients();
  refreshBridgeSettings();
});
document.getElementById('btn-bridge-get').addEventListener('click', () => {
  window.runtime.BrowserOpenURL('https://github.com/klion-gh/phantom/releases/latest');
});

// The pairing request currently on screen, if any.
let bridgePairId = '';
const bridgePairOverlay = document.getElementById('bridge-pair-overlay');

async function answerBridgePairing(approve) {
  const id = bridgePairId;
  bridgePairId = '';
  hideOverlay(bridgePairOverlay);
  if (id) await AnswerBrowserPairing(id, approve);
  refreshBridgeSettings();
}
document.getElementById('btn-bridge-allow').addEventListener('click', () => answerBridgePairing(true));
document.getElementById('btn-bridge-deny').addEventListener('click', () => answerBridgePairing(false));

if (window.runtime) {
  window.runtime.EventsOn('bridge:pair', (req) => {
    bridgePairId = req.id;
    document.getElementById('bridge-pair-text').textContent =
      t('bridge_pair_text', { client: req.client || 'browser' });
    document.getElementById('bridge-pair-code').textContent = req.code;
    showOverlay(bridgePairOverlay);
  });
  // Expired, or replaced by a newer request: the dialog no longer answers
  // anything.
  window.runtime.EventsOn('bridge:pairClosed', (id) => {
    if (id === bridgePairId) {
      bridgePairId = '';
      hideOverlay(bridgePairOverlay);
    }
  });
  // The extension changed the site list: show it.
  window.runtime.EventsOn('routing:changed', () => reloadRoutingState());
  // Saved configs were moved from port 8443 to 443 (portmigrate.go).
  window.runtime.EventsOn('configs:changed', () => reloadConfigs());
  // The extension asked to turn Умный VPN on or off: exactly what the toggle
  // does, including its refusal while another mode holds the tunnel.
  window.runtime.EventsOn('bridge:smart', (enabled) => {
    if (routingState.smartEnabled !== enabled) {
      document.getElementById('smart-toggle').click();
    }
  });
}

// --- Appearance -------------------------------------------------------------
//
// Both values live as attributes on <html>; every colour (see style.css's
// [data-palette=...] blocks) and the animated backdrop (background.js, keyed
// off data-background) are driven straight off them, so switching either is
// one attribute write - no re-render of any component is involved, which is
// why this doesn't touch renderConfigList and friends the way applyLanguage
// has to. Always dark: this design has no light variant to switch to.

let appearance = { palette: 'midnight', background: 'orbs' };

// Whether the updater also offers GitHub prereleases - off by default (see
// settings.go and updater.go's two-endpoint split).
let betaUpdates = false;

const paletteGridEl = document.getElementById('palette-grid');
const backgroundOptionsEl = document.getElementById('background-options');

// Each card is drawn in the colours of the palette it *represents*, not the
// active one - an honest "what would this look like" preview - via CSS
// custom properties scoped to that one card, referenced by the .palette-card
// rules in style.css.
function renderPaletteGrid() {
  paletteGridEl.innerHTML = PALETTES.map((p) => `
    <button class="palette-card" data-palette="${p.id}" style="
      --p-surface:${p.surface}; --p-outline:${p.surfaceOutline}; --p-primary:${p.primary};
      --p-accent:${p.accent}; --p-surface-high:${p.surfaceHigh}; --p-text-primary:${p.textPrimary};
    ">
      <div class="palette-card-top">
        <div class="palette-card-dots">
          <span class="palette-card-dot" style="background:${p.primary}"></span>
          <span class="palette-card-dot" style="background:${p.accent}"></span>
          <span class="palette-card-dot" style="background:${p.surfaceHigh}"></span>
        </div>
      </div>
      <div class="palette-card-spacer"></div>
      <div class="palette-card-name">${escapeHtml(t(p.name))}</div>
      <div class="palette-card-bar"></div>
    </button>
  `).join('');
  for (const card of paletteGridEl.querySelectorAll('.palette-card')) {
    card.addEventListener('click', () => setAppearance({ palette: card.dataset.palette }));
  }
}

// Re-applies just the translated text on the already-rendered palette/
// background tiles, rather than rebuilding them - a full renderBackgroundList
// would tear down and recreate each row's live canvas thumbnail, leaking its
// still-running animation loop (see startLoop in background.js, which has no
// teardown). Called on every language switch, so it has to stay cheap.
function retranslateAppearanceLabels() {
  for (const card of paletteGridEl.querySelectorAll('.palette-card')) {
    const p = PALETTES.find((x) => x.id === card.dataset.palette);
    if (p) card.querySelector('.palette-card-name').textContent = t(p.name);
  }
  for (const row of backgroundOptionsEl.querySelectorAll('.background-tile')) {
    const bg = BACKGROUNDS.find((x) => x.id === row.dataset.background);
    if (bg) {
      row.querySelector('.background-tile-name').textContent = t(bg.name);
      row.querySelector('.background-tile-desc').textContent = t(bg.desc);
    }
  }
}

// Flutter's SliverGridDelegateWithMaxCrossAxisExtent(maxCrossAxisExtent: 200)
// picks columns = ceil(width / 200); CSS's own auto-fill rounds down instead,
// which can land one column short at some widths - computed here to match
// exactly, and re-computed on resize since this is a resizable desktop window.
function relayoutPaletteGrid() {
  const width = paletteGridEl.clientWidth;
  const columns = Math.max(1, Math.ceil(width / 200));
  paletteGridEl.style.gridTemplateColumns = `repeat(${columns}, 1fr)`;
}
if (window.ResizeObserver) {
  new ResizeObserver(relayoutPaletteGrid).observe(paletteGridEl);
} else {
  window.addEventListener('resize', relayoutPaletteGrid);
}

// Each row gets its own live canvas thumbnail, actually running that
// variant's animation (not a static image) - initMiniBackground drives it
// independently of whichever background is actually active.
function renderBackgroundList() {
  backgroundOptionsEl.innerHTML = BACKGROUNDS.map((bg) => `
    <button class="background-tile" data-background="${bg.id}">
      <canvas class="background-thumb" data-background="${bg.id}"></canvas>
      <div class="background-tile-text">
        <div class="background-tile-name">${escapeHtml(t(bg.name))}</div>
        <div class="background-tile-desc">${escapeHtml(t(bg.desc))}</div>
      </div>
    </button>
  `).join('');
  for (const row of backgroundOptionsEl.querySelectorAll('.background-tile')) {
    row.addEventListener('click', () => setAppearance({ background: row.dataset.background }));
    const canvas = row.querySelector('.background-thumb');
    initMiniBackground(canvas, row.dataset.background);
  }
}

function applyAppearance() {
  document.documentElement.setAttribute('data-palette', appearance.palette);
  document.documentElement.setAttribute('data-background', appearance.background);
  for (const card of document.querySelectorAll('.palette-card')) {
    card.classList.toggle('active', card.dataset.palette === appearance.palette);
  }
  for (const row of document.querySelectorAll('.background-tile')) {
    row.classList.toggle('active', row.dataset.background === appearance.background);
  }
}

async function setAppearance(patch) {
  appearance = { ...appearance, ...patch };
  applyAppearance();
  await SetAppearance(appearance.palette, appearance.background);
}

renderPaletteGrid();
relayoutPaletteGrid();
renderBackgroundList();
initBackground(document.getElementById('bg-canvas'));

// The scrollable elements (.content/.config-list/.resource-list) exist in
// the static markup from the start, even while empty or hidden behind
// another screen - wrapping them now is safe; each fills in over time via
// its own MutationObserver as configs/resources/settings actually render.
initScrollbars();

document.getElementById('btn-view-log').addEventListener('click', async () => {
  logText.textContent = await ReadLog();
  showScreen('log');
});
document.getElementById('btn-back-log').addEventListener('click', () => showScreen('settings'));

// Copies the whole retained log (the last day), not just the tail the viewer
// shows - a bug report needs the full window. The tile briefly takes its
// "selected" look as confirmation, since nothing else on screen changes.
const btnCopyLog = document.getElementById('btn-copy-log');
let copyFeedbackTimer = null;
btnCopyLog.addEventListener('click', async () => {
  try {
    await navigator.clipboard.writeText(await ReadFullLog());
    btnCopyLog.textContent = t('copied');
    btnCopyLog.classList.add('active');
    clearTimeout(copyFeedbackTimer);
    copyFeedbackTimer = setTimeout(() => {
      btnCopyLog.textContent = t('copy');
      btnCopyLog.classList.remove('active');
    }, 1500);
  } catch (e) {
    console.error(e);
  }
});

document.getElementById('btn-add-resource').addEventListener('click', () => {
  resourceNameInput.value = '';
  resourceUrlInput.value = '';
  showOverlay(addResourceOverlay);
});
document.getElementById('btn-resource-cancel').addEventListener('click', () => {
  hideOverlay(addResourceOverlay);
});
document.getElementById('btn-resource-save').addEventListener('click', async () => {
  const name = resourceNameInput.value.trim();
  let url = resourceUrlInput.value.trim();
  if (!name || !url) return;
  if (!/^https?:\/\//i.test(url)) url = 'https://' + url;
  await AddResource(name, url);
  hideOverlay(addResourceOverlay);
  await reloadResources();
});

btnUpdate.addEventListener('click', async () => {
  btnUpdate.disabled = true;
  // On success the process relaunches and exits - this call never actually
  // returns then, so there's nothing further to do here in that case. On
  // failure the 'update:failed' listener below shows why and re-enables the
  // button.
  await ApplyUpdate();
});

// The Go side (updater.go) checks GitHub for a newer release shortly after
// startup - it no longer installs it on its own, just remembers it and fires
// this, which is what shows the green update button next to the settings
// gear. Actually downloading/installing (and the app relaunching) only
// happens once the user clicks that button.
if (window.runtime) {
  window.runtime.EventsOn('update:available', (tag) => {
    btnUpdate.title = t('update_btn_title', { tag });
    btnUpdate.classList.remove('hidden');
    updateBanner.textContent = t('update_banner_available', { tag });
    updateBanner.classList.remove('hidden');
  });
  window.runtime.EventsOn('update:downloading', (tag) => {
    updateBanner.textContent = t('update_installing', { tag });
    updateBanner.classList.remove('hidden');
    updateProgressBar.style.width = '0%';
    updateProgress.classList.remove('hidden');
  });
  // Emitted repeatedly (throttled Go-side) while selfUpdate streams the new
  // exe to disk - see downloadProgress in updater.go. On success the process
  // relaunches and exits before there's ever a reason to hide this bar again;
  // 'update:failed' below is what hides it on the other branch.
  window.runtime.EventsOn('update:progress', (pct) => {
    updateProgressBar.style.width = `${pct}%`;
  });
  window.runtime.EventsOn('update:failed', (message) => {
    updateBanner.textContent = t('update_failed', { message });
    updateBanner.classList.remove('hidden');
    updateProgress.classList.add('hidden');
    btnUpdate.disabled = false;
  });
  // Fired by windows/networkwatch.go's native route-change callback (see
  // app.go's Connect) when the physical network changes out from under an
  // active tunnel - Status()'s own 4s poll already reflects the brief
  // disconnected-then-reconnected transition on the tile itself, this banner
  // just explains *why* rather than leaving it looking like a random drop.
  window.runtime.EventsOn('tunnel:reconnecting', () => {
    tunnelReconnecting = true;
    renderNavRing();
    updateBanner.textContent = t('reconnecting');
    updateBanner.classList.remove('hidden');
    setTimeout(() => updateBanner.classList.add('hidden'), 4000);
  });
}

setInterval(refreshStatus, 4000);

(async () => {
  // Load the persisted language before the first render so every dynamically
  // built string starts out in the right language, then translate the static
  // markup and mark the active language button.
  try {
    setLang(await GetLanguage());
  } catch (e) {
    // default (ru) stays if the Go call fails
  }
  // Before the first paint, so the window doesn't flash the default palette on
  // its way to the chosen one. Defaults (midnight/orbs) stay if the Go call fails.
  try {
    appearance = JSON.parse(await GetAppearance());
  } catch (e) {
    console.error(e);
  }
  try {
    betaUpdates = await GetBetaUpdates();
  } catch (e) {
    // default (stable channel only) stays if the Go call fails
  }
  document.getElementById('beta-updates-toggle').classList.toggle('active', betaUpdates);
  try {
    relayState = JSON.parse(await GetRelays());
  } catch (e) {
    // off stays if the Go call fails
  }
  try {
    keepAliveEnabled = await GetKeepAlive();
  } catch (e) {
    // off stays if the Go call fails
  }
  applyAppearance();
  applyStaticTranslations();
  document.getElementById('btn-lang-ru').classList.toggle('active', getLang() === 'ru');
  document.getElementById('btn-lang-en').classList.toggle('active', getLang() === 'en');

  // Environment + CSS capability probes - the baseline any "it renders wrong
  // here" report has to be read against.
  logEnvironment();
  diag(Cat.BG, 'startup', {
    palette: appearance.palette,
    background: appearance.background,
  });

  await reloadConfigs();
  await refreshStatus();
  await reloadResources();

  // Backfill on launch. Anything the config spells out is applied first (free,
  // cannot fail, and repairs entries stored by a build that dropped the label
  // when the Ping failed), then anything still missing is chased with retries.
  const explicit = new Map();
  for (const config of configs) {
    explicit.set(config.id, await applyCountryFromYaml(config.id, config.yaml));
  }
  await reloadConfigs();
  for (const config of configs) {
    if (!config.ip || !config.countryCode) {
      resolveTileMetadata(config.id, config.yaml, explicit.get(config.id));
    }
  }
  backfillPlaces();

  // Version at the bottom of the settings panel. The app updates itself from
  // GitHub releases, so "what am I actually running" is the first thing anyone
  // needs when an update does or doesn't arrive.
  try {
    document.getElementById('app-version').textContent = `${t('version')} ${await Version()}`;
  } catch (e) {
    console.error(e);
  }
})();

// --- Sections + routing -----------------------------------------------------
//
// The main screen is three sections switched by the bottom nav, mirroring the
// Android client's pager so both apps are navigated the same way.

const SECTIONS = ['configs', 'routing', 'resources'];
let routingState = {
  smartEnabled: false, sites: [],
  smartConfigs: [], autoEnabled: false, autoConfigs: [],
  apps: [], appsSupported: false,
  exclude: false, excludeSupported: false,
};
let popularCatalogue = [];
// True once the routed-sites list has been edited since the last apply - an
// already-open connection doesn't notice a list edit on its own (see
// ReconnectActive), so the UI has to offer a way to force one.
let sitesDirty = false;

function showSection(name) {
  for (const s of SECTIONS) {
    document.getElementById('section-' + s).classList.toggle('hidden', s !== name);
  }
  // The header rides at the top of whichever section is showing.
  const scroller = document.getElementById('section-' + name).querySelector('.config-list, .routing-scroll');
  const top = document.getElementById('main-top');
  if (scroller && top && top.parentElement !== scroller) {
    scroller.prepend(top);
    // scrollbar.js keeps whatever item was at the top in place across size
    // changes; re-anchor it on the header now, or it scrolls the header away.
    scroller.scrollTop = 0;
    scroller.dispatchEvent(new Event('scroll'));
  }
  for (const item of document.querySelectorAll('.nav-item')) {
    item.classList.toggle('active', item.dataset.section === name);
  }
  diag(Cat.UI, 'showSection', { name });
}

for (const item of document.querySelectorAll('.nav-item')) {
  item.addEventListener('click', () => showSection(item.dataset.section));
}
showSection('configs');

async function reloadRoutingState() {
  try {
    const parsed = JSON.parse(await GetRoutingState());
    // Coerced rather than trusted: an absent list arrives as JSON null, and
    // every consumer here calls .map()/.some() on it. One throw inside a
    // render is enough to take out everything downstream of it, so the shape
    // is normalised once, at the boundary.
    routingState = {
      smartEnabled: !!parsed.smartEnabled,
      autoEnabled: !!parsed.autoEnabled,
      sites: Array.isArray(parsed.sites) ? parsed.sites : [],
      smartConfigs: Array.isArray(parsed.smartConfigs) ? parsed.smartConfigs : [],
      autoConfigs: Array.isArray(parsed.autoConfigs) ? parsed.autoConfigs : [],
      apps: Array.isArray(parsed.apps) ? parsed.apps : [],
      appsSupported: !!parsed.appsSupported,
      exclude: !!parsed.exclude,
      excludeSupported: !!parsed.excludeSupported,
    };
  } catch (e) {
    console.error(e);
    try { window.go.main.App.UILog('routing state load failed: ' + e.message); } catch (_) {}
  }
  await ensurePopularCatalogue();
  renderRouting();
}

// Renders every part of the Routing section from routingState. Cheap enough to
// re-run wholesale after any edit, which keeps "what's on screen" in one place
// instead of spread across each individual handler.
// Whole-device automatic routing outranks Умный VPN - asked here rather than
// re-derived at every call site.
function overriddenByAuto() {
  return routingState.autoEnabled;
}

// Умный VPN is the one actually driving the tunnel right now - the only case
// where a config's own toggle would otherwise lie by showing "connected" for
// a whole-device reason that isn't true.
function smartDriving() {
  return routingState.smartEnabled && !routingState.autoEnabled;
}

// True exactly when neither mode is doing anything and the tunnel is still
// up - which can only mean the user picked this config by hand from the
// Конфигурации section. That's a real whole-device connection, so Умный VPN
// has to go inactive for the same reason it does under "Выбирать лучшую":
// with nothing else driving it, this manual one already has the tunnel.
function blockedByManualConfig() {
  return currentStatus.connected && !routingState.autoEnabled && !routingState.smartEnabled;
}

// Pulled out of renderRouting so it can also run from refreshStatus's 4s poll
// and right after a manual connect/disconnect - both change currentStatus,
// which is what blockedByManualConfig() depends on. Skipping this update
// after a manual disconnect is exactly what used to leave Умный VPN showing
// "blocked by a configuration" for a config that had already been
// disconnected, until switching routing modes happened to force a full
// re-render. Deliberately lighter than renderRouting() - no list rebuilds -
// so it's cheap enough to run unconditionally on every status poll.
function refreshModeAvailability() {
  // Two separate things can claim the tunnel instead of Умный VPN: "Выбирать
  // лучшую", or a config connected by hand. Either way this mode can't also
  // be driving it, so the whole toggle row (not just the settings below it)
  // goes inactive, the same treatment those other two get.
  const smartBlocked = overriddenByAuto() || blockedByManualConfig();
  const smartToggle = document.getElementById('smart-toggle');
  smartToggle.classList.toggle('active', routingState.smartEnabled && !smartBlocked);
  smartToggle.disabled = smartBlocked;
  document.getElementById('smart-toggle-row').classList.toggle('inactive', smartBlocked);
  document.getElementById('smart-hint').textContent = overriddenByAuto()
    ? t('auto_overrides_smart')
    : blockedByManualConfig()
      ? t('smart_vpn_blocked_by_config')
      : t(routingState.exclude ? 'smart_vpn_hint_except' : 'smart_vpn_hint');

  // Only "Выбирать лучшую" dims these - it genuinely overrides this whole
  // section. With Умный VPN merely switched off (or a config connected by
  // hand) they stay live, so the site list and configs can be set up before
  // turning the mode on rather than having to switch it on first just to be
  // allowed to edit.
  document.getElementById('smart-details')
    .classList.toggle('inactive', overriddenByAuto());

  document.getElementById('auto-tile').classList.toggle('inactive', smartDriving());
  renderBestLabel();
  document.getElementById('smart-configs-warning').classList.toggle('hidden', !smartDriving());

  // While either mode is on, the config tiles are driven by it rather than
  // the user - dimmed and inert beats silently swallowing clicks.
  configList.classList.toggle('locked', routingState.autoEnabled || smartDriving());
}

// "Подключиться к лучшей" reads "Подключено" once that mode has the tunnel
// up, with the words swapped by a short blur-and-rise rather than in a jump.
let bestLabelKey = 'auto_config';
function renderBestLabel() {
  const label = document.querySelector('#auto-toggle b');
  if (!label) return;
  const key = routingState.autoEnabled && currentStatus.connected ? 'best_connected' : 'auto_config';
  if (key === bestLabelKey) {
    label.textContent = t(key);
    return;
  }
  bestLabelKey = key;
  label.setAttribute('data-i18n', key);
  const btn = document.getElementById('auto-toggle');
  btn.classList.remove('label-swap');
  void btn.offsetWidth; // restart the animation
  label.textContent = t(key);
  btn.classList.add('label-swap');
  btn.classList.toggle('linked', key === 'best_connected');
}

function renderRouting() {
  refreshModeAvailability();

  document.getElementById('auto-tile').classList.toggle('hidden', configs.length === 0);
  document.getElementById('auto-toggle').classList.toggle('active', routingState.autoEnabled);
  renderRelay();

  renderSmartMode();
  renderSiteList();
  renderSitesApplyRow();
  renderAppList();
  renderRoutingConfigs();
}

// --- What Умный VPN's lists mean --------------------------------------------
// "Только выбранное" - only the listed sites and apps go through the VPN;
// "Всё, кроме исключений" - everything does but them. Each has its own lists
// (desktop/routing.go), so the titles below follow the choice.

function setI18n(el, key) {
  if (!el) return;
  el.setAttribute('data-i18n', key);
  el.textContent = t(key);
}

function renderSmartMode() {
  const tile = document.getElementById('smart-mode-tile');
  tile.classList.toggle('hidden', !routingState.excludeSupported);
  for (const btn of tile.querySelectorAll('.smart-mode-btn')) {
    btn.classList.toggle('active', (btn.dataset.exclude === '1') === routingState.exclude);
  }
  const ex = routingState.exclude;
  setI18n(document.getElementById('sites-title'), ex ? 'smart_vpn_sites_except' : 'smart_vpn_sites');
  setI18n(document.getElementById('apps-title'), ex ? 'smart_vpn_apps_except' : 'smart_vpn_apps');
  setI18n(document.getElementById('apps-hint'), ex ? 'smart_vpn_apps_except_hint' : 'smart_vpn_apps_hint');
}

for (const btn of document.querySelectorAll('.smart-mode-btn')) {
  btn.addEventListener('click', async () => {
    const exclude = btn.dataset.exclude === '1';
    if (exclude === routingState.exclude) return;
    await SetSmartExclude(exclude);
    sitesDirty = false;
    diag(Cat.UI, 'smartExclude', { on: exclude });
    await reloadRoutingState();
  });
}

// --- "Приложения под обход" ------------------------------------------------
// Matched by the exe's file name (desktop/apps.go), so that's what a second
// add of the same program is checked against.

function exeBase(path) {
  return String(path).replace(/\//g, '\\').split('\\').pop();
}

function appKey(path) {
  return exeBase(path).toLowerCase();
}

function appInitial(name) {
  return escapeHtml((String(name).trim()[0] || '?').toUpperCase());
}

function renderAppList() {
  const tile = document.getElementById('apps-tile');
  tile.classList.toggle('hidden', !routingState.appsSupported);
  if (!routingState.appsSupported) return;
  const el = document.getElementById('app-list');
  if (routingState.apps.length === 0) {
    el.innerHTML = '<div class="routing-empty">' + escapeHtml(t('smart_vpn_no_apps')) + '</div>';
    return;
  }
  el.innerHTML = routingState.apps.map((app, i) => `
    <div class="site-row app-row" title="${escapeHtml(app.path)}">
      <span class="app-avatar">${appInitial(app.name)}</span>
      <div class="site-row-name">${escapeHtml(app.name)}</div>
      <button class="site-remove-btn app-remove-btn" data-index="${i}" title="${t('remove')}">&times;</button>
    </div>
  `).join('');
  for (const btn of el.querySelectorAll('.app-remove-btn')) {
    btn.addEventListener('click', async () => {
      const i = Number(btn.dataset.index);
      routingState.apps = routingState.apps.filter((_, j) => j !== i);
      await SetSmartApps(JSON.stringify(routingState.apps));
      renderAppList();
    });
  }
}

async function toggleApp(app) {
  const key = appKey(app.path);
  if (routingState.apps.some((a) => appKey(a.path) === key)) {
    routingState.apps = routingState.apps.filter((a) => appKey(a.path) !== key);
  } else {
    routingState.apps = routingState.apps.concat([{ name: app.name, path: app.path }]);
  }
  await SetSmartApps(JSON.stringify(routingState.apps));
  renderAppList();
}

let runningApps = [];

function renderRunningApps() {
  const el = document.getElementById('running-app-list');
  const q = document.getElementById('apps-filter').value.trim().toLowerCase();
  const listed = new Set(routingState.apps.map((a) => appKey(a.path)));
  const shown = runningApps.filter((a) => !q || a.name.toLowerCase().includes(q) || a.path.toLowerCase().includes(q));
  if (shown.length === 0) {
    el.innerHTML = '<div class="routing-empty">' + escapeHtml(t('apps_none_running')) + '</div>';
    return;
  }
  el.innerHTML = shown.map((a) => {
    const on = listed.has(appKey(a.path));
    return `
    <button class="running-app${on ? ' active' : ''}" data-path="${escapeHtml(a.path)}">
      <span class="app-avatar">${appInitial(a.name)}</span>
      <span class="running-app-text">
        <span class="running-app-name">${escapeHtml(a.name)}</span>
        <span class="running-app-path">${escapeHtml(a.path)}</span>
      </span>
      <span class="running-app-check">${on ? '<svg viewBox="0 0 24 24"><path d="M5 12.5l4.5 4.5L19 7.5"/></svg>' : ''}</span>
    </button>`;
  }).join('');
  for (const row of el.querySelectorAll('.running-app')) {
    row.addEventListener('click', async () => {
      const app = runningApps.find((a) => a.path === row.dataset.path);
      if (!app) return;
      await toggleApp(app);
      renderRunningApps();
    });
  }
}

document.getElementById('btn-apps-running').addEventListener('click', async () => {
  document.getElementById('apps-filter').value = '';
  document.getElementById('running-app-list').innerHTML = '<div class="routing-empty">…</div>';
  showScreen('apps');
  try {
    runningApps = JSON.parse(await ListRunningApps()) || [];
  } catch (e) {
    runningApps = [];
  }
  renderRunningApps();
});
document.getElementById('apps-filter').addEventListener('input', renderRunningApps);
document.getElementById('btn-back-apps').addEventListener('click', () => showScreen('main'));

document.getElementById('btn-apps-path').addEventListener('click', async () => {
  const path = await PickAppExe();
  if (!path) return;
  if (routingState.apps.some((a) => appKey(a.path) === appKey(path))) return;
  await toggleApp({ name: exeBase(path).replace(/\.exe$/i, ''), path });
});


// Only worth showing while there's both a live tunnel (nothing to reconnect
// otherwise) and an actual unapplied edit.
function renderSitesApplyRow() {
  const row = document.getElementById('sites-apply-row');
  if (!row) return;
  row.classList.toggle('hidden', !sitesDirty || !currentStatus.connected);
}

// A service from the Популярные ресурсы catalogue whose every domain and
// address range is listed shows as one tile - logo at the left edge, name
// centred, × at the right - rather than a dozen rows (Telegram alone is
// fourteen ranges). Worked out from the list on every render, so there's no
// second copy of it to fall out of step, and services added before this
// existed group the same way. Anything not part of a complete service stays a
// plain row. Same as Android's ResourceGroupTile.
function renderSiteList() {
  const el = document.getElementById('site-list');
  if (routingState.sites.length === 0) {
    el.innerHTML = '<div class="routing-empty">' + escapeHtml(t('smart_vpn_no_sites_hint')) + '</div>';
    return;
  }
  const groups = popularCatalogue.filter((r) => hasAllDomains(r.domains));
  const grouped = new Set(groups.flatMap((r) => r.domains.map((d) => d.toLowerCase())));
  const loose = routingState.sites.filter((site) => !grouped.has(site.toLowerCase()));

  el.innerHTML = groups.map((r) => `
    <div class="site-group-tile">
      <img class="site-group-logo" alt=""
           src="https://www.google.com/s2/favicons?domain=${encodeURIComponent(r.icon)}&sz=64"
           onerror="this.style.visibility='hidden'" />
      <div class="site-group-name">${escapeHtml(r.name)}</div>
      <button class="site-remove-btn site-group-remove" data-resource="${escapeHtml(r.name)}" title="${t('remove')}">&times;</button>
    </div>
  `).join('') + loose.map((site) => `
    <div class="site-row">
      <div class="site-row-name">${escapeHtml(site)}</div>
      <button class="site-remove-btn" data-site="${escapeHtml(site)}" title="${t('remove')}">&times;</button>
    </div>
  `).join('');

  // Removing a service tile removes every domain and range it stands for,
  // exactly as untapping it in the picker does.
  for (const btn of el.querySelectorAll('.site-group-remove')) {
    btn.addEventListener('click', async () => {
      const resource = popularCatalogue.find((r) => r.name === btn.dataset.resource);
      if (!resource) return;
      const drop = resource.domains.map((d) => d.toLowerCase());
      routingState.sites = routingState.sites.filter((s) => !drop.includes(s.toLowerCase()));
      await SetSmartSites(routingState.sites.join('\n'));
      sitesDirty = true;
      renderRouting();
    });
  }
  for (const btn of el.querySelectorAll('.site-remove-btn:not(.site-group-remove)')) {
    btn.addEventListener('click', async () => {
      routingState.sites = routingState.sites.filter((s) => s !== btn.dataset.site);
      await SetSmartSites(routingState.sites.join('\n'));
      sitesDirty = true;
      renderRouting();
    });
  }
}

function renderRoutingConfigs() {
  const el = document.getElementById('routing-config-list');
  if (configs.length === 0) {
    el.innerHTML = '<div class="routing-empty">' + escapeHtml(t('no_configs_for_routing')) + '</div>';
    return;
  }
  el.innerHTML = configs.map((config) => {
    const domain = parseYamlField(config.yaml, 'domain') || parseYamlField(config.yaml, 'server') || '—';
    const on = routingState.smartConfigs.includes(config.id);
    return `
      <div class="routing-config-row${on ? ' active' : ''}" data-id="${config.id}">
        <div class="routing-config-text">
          <div class="routing-config-name">${escapeHtml(domain)}${flagHTML(config)}</div>
        </div>
      </div>`;
  }).join('');
  for (const row of el.querySelectorAll('.routing-config-row')) {
    row.addEventListener('click', async () => {
      const id = row.dataset.id;
      routingState.smartConfigs = routingState.smartConfigs.includes(id)
        ? routingState.smartConfigs.filter((x) => x !== id)
        : routingState.smartConfigs.concat([id]);
      await SetSmartConfigs(JSON.stringify(routingState.smartConfigs));
      renderRouting();
      // Unticking the config in use moves the tunnel (or disconnects it when
      // nothing is left ticked) - show that without waiting for the 4s poll.
      setTimeout(refreshStatus, 300);
      setTimeout(refreshStatus, 1500);
    });
  }
  refreshRoutingHealth();
}

// Which config the selector is carrying traffic through, shown as the bar on
// its row. Polled rather than pushed: the selector already probes on its own
// schedule.
async function refreshRoutingHealth() {
  let health = [];
  try {
    health = JSON.parse(await RoutingHealth());
  } catch (e) {
    return;
  }
  // Sampled (2.5s poll). This is the view that answers "why is auto-select
  // taking so long to decide" - probed=0 across the board means probes are
  // still in flight rather than having failed.
  diagOnChange('health', Cat.ROUTE, 'health', {
    configs: health.length,
    probed: health.filter((h) => h.probed).length,
    alive: health.filter((h) => h.alive).length,
    active: (health.find((h) => h.active) || {}).id || 'none',
    detail: health.map((h) => `${String(h.id).slice(0, 8)}:${h.probed ? 'p' : '-'}${h.alive ? 'a' : '-'}`).join(','),
  });
  for (const entry of health) {
    const row = document.querySelector(`.routing-config-row[data-id="${entry.id}"]`);
    if (!row) continue;
    // Only while the mode is on and this config is still ticked: with the
    // mode off the selector decides nothing, and a leftover "carrying traffic"
    // bar from before it was switched off would be misleading.
    const carrying = entry.active && routingState.smartEnabled && routingState.smartConfigs.includes(entry.id);
    const existingCheck = row.querySelector('.routing-config-check');
    if (carrying && !existingCheck) {
      const check = document.createElement('span');
      check.className = 'routing-config-check';
      check.innerHTML = '<svg viewBox="0 0 24 24"><path d="M5 12.5l4.5 4.5L19 7.5"/></svg>';
      row.appendChild(check);
    } else if (!carrying && existingCheck) {
      existingCheck.remove();
    }
  }
}
setInterval(() => {
  if (!document.getElementById('section-routing').classList.contains('hidden')) {
    refreshRoutingHealth();
  }
}, 2500);

document.getElementById('smart-toggle').addEventListener('click', async () => {
  if (routingState.autoEnabled || blockedByManualConfig()) return;
  routingState.smartEnabled = !routingState.smartEnabled;
  await SetSmartEnabled(routingState.smartEnabled);
  // Умный VPN was what held the tunnel up; with it off, hand control back
  // rather than leaving the connection running (SetSmartEnabled only swaps
  // the engine to ModeAll - it doesn't tear the tunnel down on its own, so
  // without this the same connection would silently start carrying every
  // whole-device flow instead of stopping, and the Конфигурации page would
  // go on showing that config as connected).
  if (!routingState.smartEnabled) {
    await Disconnect();
    currentStatus = { connected: false, alive: false, stats: '{}', activeConfigId: '' };
  }
  renderRouting();
});

document.getElementById('auto-toggle').addEventListener('click', async () => {
  if (smartDriving()) return;
  routingState.autoEnabled = !routingState.autoEnabled;
  await SetAutoEnabled(routingState.autoEnabled);
  // Whole-device routing was what held the tunnel up; with it off, hand
  // control back rather than leaving a tunnel nobody asked for running.
  if (!routingState.autoEnabled) {
    await Disconnect();
    currentStatus = { connected: false, alive: false, stats: '{}', activeConfigId: '' };
  }
  renderRouting();
});

// --- "Блокировать рекламу YouTube" ------------------------------------------

let adBlock = { enabled: false, supported: false };

function renderAdBlock() {
  document.getElementById('adblock-tile').classList.toggle('hidden', !adBlock.supported);
  document.getElementById('adblock-toggle').classList.toggle('active', adBlock.enabled);
}

(async () => {
  try {
    const parsed = JSON.parse(await GetAdBlock());
    adBlock = { enabled: !!parsed.enabled, supported: !!parsed.supported };
  } catch (e) {
    adBlock = { enabled: false, supported: false };
  }
  renderAdBlock();
})();

document.getElementById('adblock-toggle').addEventListener('click', async () => {
  adBlock.enabled = !adBlock.enabled;
  renderAdBlock();
  await SetAdBlock(adBlock.enabled);
  diag(Cat.UI, 'adBlock', { enabled: adBlock.enabled });
});

// --- "Российские сайты мимо VPN" -------------------------------------------

let domestic = { enabled: true, supported: false };

function renderDomestic() {
  document.getElementById('domestic-tile').classList.toggle('hidden', !domestic.supported);
  document.getElementById('domestic-toggle').classList.toggle('active', domestic.enabled);
}

(async () => {
  try {
    const parsed = JSON.parse(await GetDomesticBypass());
    domestic = { enabled: !!parsed.enabled, supported: !!parsed.supported };
  } catch (e) {
    domestic = { enabled: true, supported: false };
  }
  renderDomestic();
})();

document.getElementById('domestic-toggle').addEventListener('click', async () => {
  domestic.enabled = !domestic.enabled;
  renderDomestic();
  await SetDomesticBypass(domestic.enabled);
  diag(Cat.UI, 'domesticBypass', { enabled: domestic.enabled });
});

// --- "Разделять вход и выход" ---------------------------------------------

let splitEntry = { enabled: true, supported: false };

function renderSplitEntry() {
  document.getElementById('split-entry-tile').classList.toggle('hidden', !splitEntry.supported);
  document.getElementById('split-entry-toggle').classList.toggle('active', splitEntry.enabled);
  const entry = currentStatus && currentStatus.connected ? currentStatus.entry : '';
  document.getElementById('split-entry-status').textContent = entry
    ? t('split_entry_via').replace('%s', entry)
    : t('split_entry_hint');
}

(async () => {
  try {
    const parsed = JSON.parse(await GetSplitEntry());
    splitEntry = { enabled: !!parsed.enabled, supported: !!parsed.supported };
  } catch (e) {
    splitEntry = { enabled: true, supported: false };
  }
  renderSplitEntry();
})();

document.getElementById('split-entry-toggle').addEventListener('click', async () => {
  splitEntry.enabled = !splitEntry.enabled;
  renderSplitEntry();
  await SetSplitEntry(splitEntry.enabled);
  diag(Cat.UI, 'splitEntry', { enabled: splitEntry.enabled });
  // Connected: rebuild the tunnel so the switch takes effect now - through
  // an entry, or straight to the server - rather than at the next connect.
  if (currentStatus && currentStatus.connected) {
    tunnelReconnecting = true;
    renderNavRing();
    const err = await ReconnectActive();
    if (err) console.error('reconnect after the split switch failed:', err);
    await refreshStatus();
  }
});

// --- "Поддерживать соединение" -------------------------------------------
// desktop/keepalive.go: checks that internet gets through the connected
// config and, when it stops, reconnects it or moves to one that works. Its
// state rides on Status()'s 4s poll (currentStatus.keepAlive).

let keepAliveEnabled = false;

function configDisplayName(id) {
  const config = configs.find((c) => c.id === id);
  if (!config) return '—';
  return parseYamlField(config.yaml, 'domain') || parseYamlField(config.yaml, 'server') || '—';
}

// How long "switched to X" stays under the switch after it happened.
const KEEPALIVE_SWITCH_SHOWN_MS = 10 * 60 * 1000;

function keepAliveText(ka) {
  if (!keepAliveEnabled || ka.state === 'off') return [t('keepalive_off'), false];
  switch (ka.state) {
    case 'idle': return [t('keepalive_idle'), false];
    case 'checking': return [t('keepalive_checking'), false];
    case 'no_network': return [t('keepalive_no_network'), true];
    case 'reconnecting': return [t('keepalive_reconnecting'), true];
    case 'searching': return [t('keepalive_searching'), true];
    case 'switching': return [t('keepalive_switching', { name: configDisplayName(ka.configId) }), false];
    case 'all_down': return [t('keepalive_all_down'), true];
    default: break;
  }
  if (ka.switchedAt && Date.now() - ka.switchedAt * 1000 < KEEPALIVE_SWITCH_SHOWN_MS) {
    const time = new Date(ka.switchedAt * 1000).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' });
    return [t('keepalive_switched', { name: configDisplayName(ka.switchedTo), time }), false];
  }
  return [t('keepalive_ok'), false];
}

function renderKeepAlive() {
  document.getElementById('keepalive-toggle').classList.toggle('active', keepAliveEnabled);
  const ka = currentStatus.keepAlive || { state: 'off' };
  const [text, bad] = keepAliveText(ka);
  const line = document.getElementById('keepalive-status');
  line.textContent = text;
  line.classList.toggle('tone-bad', bad);
  diagOnChange('keepalive', Cat.VPN, 'keepAlive', { enabled: keepAliveEnabled, state: ka.state || 'off' });
}

document.getElementById('keepalive-toggle').addEventListener('click', async () => {
  keepAliveEnabled = !keepAliveEnabled;
  renderKeepAlive();
  try {
    await SetKeepAlive(keepAliveEnabled);
  } catch (e) {
    console.error(e);
  }
  await refreshStatus();
});

// --- "Использовать ретранслятор" -----------------------------------------
// Relays (desktop/relay.go) are a block of their own above the configs: each
// a tile like a config's - address, IP, ping, country - picked with a dot,
// since only one is used at a time, and edited from its own gear. The switch
// above them says whether they're used at all.

const relayList = document.getElementById('relay-list');

// What a relay ping is: one TCP connect, no handshake - so a healthy one
// reads far lower than a server's.
const RELAY_PING_GOOD_MS = 150;
const RELAY_PING_SLOW_MS = 400;

function relayPingTone(id) {
  if (relayPingsInFlight.has(id)) return '';
  const info = relayPing.get(id) || {};
  if (info.failed) return 'bad';
  if (info.latencyMs == null) return '';
  if (info.latencyMs <= RELAY_PING_GOOD_MS) return 'good';
  return info.latencyMs <= RELAY_PING_SLOW_MS ? 'slow' : 'bad';
}

function relayPingLabel(id) {
  if (relayPingsInFlight.has(id)) return `${t('ping')}: …`;
  const info = relayPing.get(id) || {};
  if (info.latencyMs != null) return `${t('ping')}: ${info.latencyMs} ${t('ms')}`;
  return info.failed ? `${t('ping')}: ${t('no_answer')}` : `${t('ping')}: —`;
}

function renderSmartRelayNote() {
  const note = document.getElementById('smart-relay-note');
  const active = relayState.enabled && relayState.relays.find((r) => r.id === relayState.selected);
  note.classList.toggle('hidden', !active);
  if (active) note.textContent = t('smart_vpn_relay', { address: active.address });
}

function renderRelay() {
  renderSmartRelayNote();
  const any = relayState.relays.length > 0;
  document.getElementById('relay-tile').classList.remove('hidden');
  document.getElementById('relay-toggle').classList.toggle('active', relayState.enabled);

  const group = document.getElementById('relay-group');
  group.classList.remove('hidden');
  group.classList.toggle('dimmed', !relayState.enabled);
  document.getElementById('relay-empty').classList.toggle('hidden', any);

  for (const id of [...relayPing.keys()]) {
    if (!relayState.relays.some((r) => r.id === id)) relayPing.delete(id);
  }
  relayList.innerHTML = '';
  for (const relay of relayState.relays) {
    const card = document.createElement('div');
    card.className = 'config-card relay-card';
    card.dataset.id = relay.id;
    card.innerHTML = `
      <div class="config-info">
        <div class="config-title">
          <span class="config-domain">${escapeHtml(relay.address)}</span>
          ${relay.prefix ? `<span class="relay-prefix-tag">${escapeHtml(relay.prefix)}.*</span>` : ''}
        </div>
        <div class="config-ip"><span class="ip-addr"></span></div>
        <div class="config-provider"></div>
        <div class="config-meta">
          <button type="button" class="ping-btn" title="${t('check_ping')}">${t('ping')}: —</button>
          <span class="geo-flag fi hidden"></span>
          <span class="geo-text"></span>
        </div>
      </div>
      <button class="config-edit-btn icon-btn-gear" title="${t('edit')}"></button>
      <button class="relay-radio" title="${t('relay_pick')}"><span class="relay-radio-dot"></span></button>
    `;
    card.querySelector('.config-edit-btn').addEventListener('click', () => openRelayDialog(relay));
    card.querySelector('.relay-radio').addEventListener('click', () => pickRelay(relay.id));
    card.querySelector('.ping-btn').addEventListener('click', () => pingRelayNow(relay));
    relayList.appendChild(card);
    updateRelayMeta(relay.id);
  }
}

function updateRelayMeta(id) {
  const card = relayList.querySelector(`[data-id="${id}"]`);
  const relay = relayState.relays.find((r) => r.id === id);
  if (!card || !relay) return;
  card.classList.toggle('selected', relayState.selected === id);

  const info = relayPing.get(id) || {};
  card.querySelector('.ip-addr').textContent = info.ip || relay.ip || '—';
  card.querySelector('.config-provider').textContent = relay.provider || '';
  const pingBtn = card.querySelector('.ping-btn');
  pingBtn.textContent = relayPingLabel(id);
  pingBtn.disabled = relayPingsInFlight.has(id);
  pingBtn.classList.remove('tone-good', 'tone-slow', 'tone-bad');
  const tone = relayPingTone(id);
  if (tone) pingBtn.classList.add(`tone-${tone}`);

  card.querySelector('.geo-text').textContent = placeLabel(relay);
  const flagEl = card.querySelector('.geo-flag');
  const code = /^[A-Za-z]{2}$/.test(relay.countryCode || '') ? relay.countryCode.toLowerCase() : '';
  for (const cls of [...flagEl.classList]) {
    if (cls.startsWith('fi-')) flagEl.classList.remove(cls);
  }
  flagEl.classList.toggle('hidden', !code);
  if (code) flagEl.classList.add(`fi-${code}`);
}

async function reloadRelays() {
  relayState = JSON.parse(await GetRelays());
  renderRelay();
}

// Whenever the path every config uses changes, their pings measured another
// one; a stale number next to the new setting would read as a measurement of it.
function forgetConfigPings() {
  pingData.clear();
  renderConfigList();
}

async function pickRelay(id) {
  if (relayState.selected === id) return;
  await SelectRelay(id);
  await reloadRelays();
  if (relayState.enabled) forgetConfigPings();
}

// A relay's ping also tells where it is: its IP, and from that once, its
// country (cached on the relay the same way a config's is).
async function pingRelayNow(relay) {
  if (relayPingsInFlight.has(relay.id)) return;
  relayPingsInFlight.add(relay.id);
  updateRelayMeta(relay.id);
  const prev = relayPing.get(relay.id) || {};
  let ip = '';
  try {
    const json = JSON.parse(await PingRelay(relay.address));
    ip = json.ip || '';
    relayPing.set(relay.id, ip ? { ip, latencyMs: json.latency_ms, failed: false } : { ...prev, latencyMs: null, failed: true });
  } catch (e) {
    relayPing.set(relay.id, { ...prev, latencyMs: null, failed: true });
  } finally {
    relayPingsInFlight.delete(relay.id);
  }
  updateRelayMeta(relay.id);
  if (ip && (ip !== relay.ip || !relay.countryCode || !relay.city)) {
    try {
      const raw = await LookupCountry(ip);
      const geo = raw ? JSON.parse(raw) : {};
      await SetRelayGeo(relay.id, ip, geo.country || '', geo.country_code || '', geo.city || '', geo.provider || '');
      await reloadRelays();
    } catch (e) {
      console.error(e);
    }
  }
}

function openRelayDialog(relay) {
  editingRelayId = relay ? relay.id : null;
  document.getElementById('relay-dialog-title').textContent = t(relay ? 'relay_title' : 'relay_new');
  document.getElementById('btn-relay-delete').classList.toggle('hidden', !relay);
  relayInput.value = relay ? relay.address : '';
  relayPrefixInput.value = relay ? relay.prefix || '' : '';
  relayError.classList.add('hidden');
  relayPrefixError.classList.add('hidden');
  showOverlay(relayOverlay);
  setTimeout(() => relayInput.focus(), 50);
}

document.getElementById('relay-toggle').addEventListener('click', async () => {
  if (!relayState.enabled && relayState.relays.length === 0) {
    enableAfterAdd = true;
    openRelayDialog(null);
    return;
  }
  await SetRelayEnabled(!relayState.enabled);
  await reloadRelays();
  forgetConfigPings();
});
document.getElementById('btn-add-relay').addEventListener('click', () => {
  enableAfterAdd = false;
  openRelayDialog(null);
});
document.getElementById('btn-relay-cancel').addEventListener('click', () => {
  enableAfterAdd = false;
  hideOverlay(relayOverlay);
});
document.getElementById('btn-relay-delete').addEventListener('click', async () => {
  if (!editingRelayId) return;
  const wasActive = relayState.enabled && relayState.selected === editingRelayId;
  await DeleteRelay(editingRelayId);
  hideOverlay(relayOverlay);
  await reloadRelays();
  if (wasActive) forgetConfigPings();
});

async function saveRelayFromDialog() {
  if (editingRelayId) {
    const wasActive = relayState.enabled && relayState.selected === editingRelayId;
    const err = await UpdateRelay(editingRelayId, relayInput.value, relayPrefixInput.value);
    if (err) {
      (err === 'bad_prefix' ? relayPrefixError : relayError).classList.remove('hidden');
      return;
    }
    relayPing.delete(editingRelayId);
    if (wasActive) forgetConfigPings();
  } else {
    const id = await AddRelay(relayInput.value, relayPrefixInput.value);
    if (id.startsWith('error:')) {
      (id === 'error:bad_prefix' ? relayPrefixError : relayError).classList.remove('hidden');
      return;
    }
    if (enableAfterAdd) {
      await SetRelayEnabled(true);
      forgetConfigPings();
    }
    enableAfterAdd = false;
  }
  hideOverlay(relayOverlay);
  await reloadRelays();
}
document.getElementById('btn-relay-save').addEventListener('click', saveRelayFromDialog);
relayInput.addEventListener('keydown', (e) => {
  if (e.key === 'Enter') saveRelayFromDialog();
  else relayError.classList.add('hidden');
});

async function addSiteFromInput() {
  const input = document.getElementById('site-input');
  const value = input.value.trim();
  if (!value) return;
  if (!routingState.sites.some((s) => s.toLowerCase() === value.toLowerCase())) {
    routingState.sites = routingState.sites.concat([value]);
    await SetSmartSites(routingState.sites.join('\n'));
    sitesDirty = true;
  }
  input.value = '';
  renderRouting();
}
document.getElementById('btn-add-site').addEventListener('click', addSiteFromInput);
document.getElementById('site-input').addEventListener('keydown', (e) => {
  if (e.key === 'Enter') addSiteFromInput();
});

document.getElementById('btn-apply-sites').addEventListener('click', async (e) => {
  const btn = e.currentTarget;
  const label = btn.textContent;
  const hint = document.getElementById('sites-apply-hint');
  const hintDefault = hint.textContent;
  btn.disabled = true;
  btn.textContent = t('applying_changes');
  try {
    const err = await ReconnectActive();
    if (err) {
      // Not errorText - that element lives in the Конфигурации section, which
      // isn't necessarily what's on screen when this button is clicked (the
      // user is looking at Маршрутизация). The hint text right next to the
      // button is guaranteed visible.
      console.error('reconnect to apply routing changes failed:', err);
      hint.textContent = err;
      hint.classList.add('sites-apply-error');
      // Left dirty on failure - nothing actually reconnected, so the banner
      // (and the chance to retry) should stay.
    } else {
      sitesDirty = false;
      hint.textContent = hintDefault;
      hint.classList.remove('sites-apply-error');
    }
  } finally {
    btn.disabled = false;
    btn.textContent = label;
    await refreshStatus();
    renderRouting();
  }
});

// --- Popular resources picker ----------------------------------------------

// Delegated off the routing section rather than bound to the button itself, so
// it survives anything re-rendering the block around it. The section element
// is always present.
// Loaded once, on the routing section's first load rather than the picker's
// first open: the site list needs it too, to group a fully-added service.
async function ensurePopularCatalogue() {
  if (popularCatalogue.length > 0) return;
  try {
    popularCatalogue = JSON.parse(await PopularResources());
  } catch (e) {
    console.error('popular resources unavailable', e);
    popularCatalogue = [];
  }
}

async function openPopularScreen() {
  await ensurePopularCatalogue();
  renderPopularGrid();
  showScreen('popular');
}

document.getElementById('section-routing').addEventListener('click', (e) => {
  if (e.target.closest('#btn-popular')) openPopularScreen();
});
document.getElementById('btn-back-popular').addEventListener('click', () => showScreen('main'));

// Selection is per *service*, not per domain: picking YouTube adds everything
// YouTube needs (its media hosts included), because a half-added service that
// loads its page but not its video is the failure this picker exists to avoid.
function hasAllDomains(domains) {
  const listed = routingState.sites.map((s) => s.toLowerCase());
  return domains.every((d) => listed.includes(d.toLowerCase()));
}

// The picker's sections, in display order (internal/routing.Categories).
const POPULAR_CATEGORIES = ['social', 'music', 'ai', 'video', 'other'];

function renderPopularGrid() {
  const el = document.getElementById('popular-grid');
  const tile = (r) => `
    <button class="popular-tile${hasAllDomains(r.domains) ? ' active' : ''}" data-name="${escapeHtml(r.name)}">
      <img class="popular-tile-logo" alt=""
           src="https://www.google.com/s2/favicons?domain=${encodeURIComponent(r.icon)}&sz=64"
           onerror="this.style.visibility='hidden'" />
      <span class="popular-tile-name">${escapeHtml(r.name)}</span>
    </button>`;
  el.innerHTML = POPULAR_CATEGORIES.map((category) => {
    const items = popularCatalogue.filter((r) => (r.category || 'other') === category);
    if (items.length === 0) return '';
    return `<div class="popular-section-title">${escapeHtml(t('category_' + category))}</div>` + items.map(tile).join('');
  }).join('');
  for (const tile of el.querySelectorAll('.popular-tile')) {
    tile.addEventListener('click', async () => {
      const resource = popularCatalogue.find((r) => r.name === tile.dataset.name);
      if (!resource) return;
      if (hasAllDomains(resource.domains)) {
        const drop = resource.domains.map((d) => d.toLowerCase());
        routingState.sites = routingState.sites.filter((s) => !drop.includes(s.toLowerCase()));
      } else {
        const listed = routingState.sites.map((s) => s.toLowerCase());
        routingState.sites = routingState.sites.concat(
          resource.domains.filter((d) => !listed.includes(d.toLowerCase()))
        );
      }
      await SetSmartSites(routingState.sites.join('\n'));
      sitesDirty = true;
      renderPopularGrid();
      renderRouting();
    });
  }
}

reloadRoutingState();
