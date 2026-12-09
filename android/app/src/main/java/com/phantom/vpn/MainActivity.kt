package com.phantom.vpn

import androidx.compose.animation.AnimatedContent
import androidx.compose.ui.input.nestedscroll.NestedScrollConnection
import androidx.compose.ui.input.nestedscroll.NestedScrollSource
import androidx.compose.ui.input.nestedscroll.nestedScroll
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.draw.clipToBounds
import androidx.compose.ui.layout.layout
import androidx.compose.ui.unit.Constraints
import androidx.compose.ui.platform.LocalDensity
import kotlin.math.roundToInt
import androidx.compose.ui.unit.Dp
import dev.chrisbanes.haze.HazeState
import dev.chrisbanes.haze.HazeStyle
import dev.chrisbanes.haze.haze
import dev.chrisbanes.haze.hazeChild
import androidx.compose.ui.draw.shadow
import androidx.compose.animation.animateColorAsState
import androidx.compose.animation.core.RepeatMode
import androidx.compose.animation.core.animateFloat
import androidx.compose.animation.core.infiniteRepeatable
import androidx.compose.animation.core.rememberInfiniteTransition
import androidx.compose.animation.fadeIn
import androidx.compose.animation.fadeOut
import androidx.compose.animation.scaleIn
import androidx.compose.animation.slideInVertically
import androidx.compose.animation.slideOutVertically
import androidx.compose.animation.togetherWith
import androidx.compose.animation.core.animateDpAsState
import androidx.compose.animation.core.tween
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Brush
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.toArgb
import android.Manifest
import android.content.Intent
import android.content.pm.PackageManager
import android.net.VpnService
import android.os.Build
import android.os.Bundle
import android.widget.Toast
import androidx.activity.ComponentActivity
import androidx.activity.compose.setContent
import androidx.activity.enableEdgeToEdge
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.foundation.ExperimentalFoundationApi
import androidx.compose.foundation.Image
import androidx.compose.foundation.layout.*
import android.content.ClipData
import androidx.core.content.FileProvider
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.lazy.itemsIndexed
import androidx.compose.foundation.lazy.rememberLazyListState
import androidx.compose.foundation.pager.HorizontalPager
import androidx.compose.foundation.pager.PagerState
import androidx.compose.foundation.pager.rememberPagerState
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.foundation.text.selection.SelectionContainer
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.filled.Description
import androidx.compose.material3.IconButton
import androidx.compose.material3.*
import androidx.compose.ui.graphics.CompositingStrategy
import androidx.compose.ui.text.TextStyle
import androidx.compose.foundation.selection.toggleable
import androidx.compose.runtime.*
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.draw.alpha
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.blur
import androidx.compose.ui.draw.drawWithContent
import androidx.compose.ui.graphics.BlendMode
import androidx.compose.ui.graphics.ColorFilter
import androidx.compose.ui.graphics.graphicsLayer
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.LocalHapticFeedback
import androidx.compose.ui.hapticfeedback.HapticFeedbackType
import androidx.compose.ui.input.pointer.pointerInput
import androidx.compose.ui.zIndex
import androidx.compose.foundation.gestures.detectDragGesturesAfterLongPress
import androidx.compose.ui.platform.LocalLifecycleOwner
import androidx.compose.ui.res.painterResource
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.input.KeyboardType
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import androidx.compose.ui.window.Dialog
import androidx.compose.ui.window.DialogProperties
import androidx.core.content.ContextCompat
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.LifecycleEventObserver
import kotlinx.coroutines.delay
import mobile.Mobile
import kotlinx.coroutines.isActive
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import kotlinx.coroutines.Dispatchers

/**
 * No hard edge where a scrolling list starts: its first [fade] dissolve
 * instead of being cut off by a line as items scroll up past it.
 */
fun Modifier.fadeTopEdge(fade: Dp = 22.dp): Modifier = this
    .graphicsLayer(compositingStrategy = CompositingStrategy.Offscreen)
    .drawWithContent {
        drawContent()
        drawRect(
            brush = Brush.verticalGradient(
                0f to Color.Transparent,
                (fade.toPx() / size.height).coerceIn(0f, 1f) to Color.Black,
            ),
            blendMode = BlendMode.DstIn,
        )
    }

/**
 * The main screen's header behaves as the top of the page: scrolling the
 * list up first moves the header up and away (pre-scroll), and pulling down
 * only brings it back once the list itself is back at its top (post-scroll) -
 * exactly as if it were the list's first item, for whichever page is showing.
 */
class HeaderScroll : NestedScrollConnection {
    var height by mutableFloatStateOf(0f)
    var offset by mutableFloatStateOf(0f) // 0 (shown) .. -height (gone)
    val visibleHeight: Float get() = (height + offset).coerceAtLeast(0f)

    private fun move(dy: Float): Float {
        val next = (offset + dy).coerceIn(-height, 0f)
        val used = next - offset
        offset = next
        return used
    }

    override fun onPreScroll(available: Offset, source: NestedScrollSource): Offset =
        if (available.y < 0f) Offset(0f, move(available.y)) else Offset.Zero

    override fun onPostScroll(consumed: Offset, available: Offset, source: NestedScrollSource): Offset =
        if (available.y > 0f) Offset(0f, move(available.y)) else Offset.Zero
}

/** Lays [content] out at its full height but only shows what [state] says
 *  is still on screen, shifted up by the scrolled-away part. */
@Composable
fun CollapsingHeader(state: HeaderScroll, content: @Composable () -> Unit) {
    Box(
        modifier = Modifier
            .clipToBounds()
            .layout { measurable, constraints ->
                val placeable = measurable.measure(constraints.copy(minHeight = 0, maxHeight = Constraints.Infinity))
                val full = placeable.height.toFloat()
                if (state.height != full) {
                    state.height = full
                    state.offset = state.offset.coerceIn(-full, 0f)
                }
                val shown = (full + state.offset).roundToInt().coerceAtLeast(0)
                layout(placeable.width, shown) {
                    placeable.place(0, state.offset.roundToInt())
                }
            },
    ) {
        content()
    }
}

/** Room a page's list leaves at its end so the last item can scroll clear of
 *  the floating nav island (and the system nav bar under it). */
val IslandClearance = 120.dp

private enum class Screen { MAIN, SETTINGS, LOG, POPULAR_RESOURCES, APPS }

class MainActivity : ComponentActivity() {

    private var pendingConfig: SavedConfig? = null

    // Set only by ensureVpnPermission - the "just tell me if it's granted"
    // path used by the routing toggles below, as opposed to pendingConfig's
    // "grant it, then connect this specific config" path used by a manual
    // per-config toggle. Whichever one is non-null when the launcher's result
    // comes back is the request that's being answered.
    private var onVpnPermissionResult: ((Boolean) -> Unit)? = null

    private val vpnPrepareLauncher = registerForActivityResult(
        ActivityResultContracts.StartActivityForResult()
    ) { result ->
        val granted = result.resultCode == RESULT_OK
        val config = pendingConfig
        pendingConfig = null
        val callback = onVpnPermissionResult
        onVpnPermissionResult = null
        when {
            callback != null -> callback(granted)
            granted && config != null -> startVpn(config)
            else -> VpnStateHolder.update(ConnectionStatus.ERROR, "VPN permission denied")
        }
    }

    /**
     * Runs [onResult] with whether this app is allowed to establish a VPN,
     * requesting it first via the system's one-time consent dialog if it
     * isn't yet.
     *
     * The auto-selector behind "Умный VPN" and "Автоматически" (see
     * RoutingController) connects from a background service call with no
     * Activity in the picture - which works fine once permission has already
     * been granted (e.g. by an earlier manual per-config connect), but on a
     * fresh install where the user goes straight for one of these toggles,
     * there is no Activity around to show the consent dialog and
     * VpnService.Builder.establish() just silently returns null. Routing the
     * toggle through this first, from the one place that *can* show that
     * dialog, is what makes "turn Умный VPN on" work on its own instead of
     * requiring an unrelated manual connect to have happened first.
     */
    private fun ensureVpnPermission(onResult: (Boolean) -> Unit) {
        val prepareIntent = VpnService.prepare(this)
        if (prepareIntent == null) {
            onResult(true)
        } else {
            onVpnPermissionResult = onResult
            vpnPrepareLauncher.launch(prepareIntent)
        }
    }

    // Android 13+ requires runtime consent to post any notification at all - without
    // this, the persistent connect/disconnect notification silently never appears.
    private val notificationPermissionLauncher = registerForActivityResult(
        ActivityResultContracts.RequestPermission()
    ) { showPersistentNotification() }

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        FileLog.i("MainActivity.onCreate")

        // Without this, the system draws its default opaque status/nav bar
        // background instead of letting AnimatedBackground show through them -
        // visible as solid black strips top and bottom on gesture-nav phones,
        // since there's no bezel there to make it read as "chrome" instead of
        // "broken". WindowInsets.systemBars below (in setContent) keeps actual
        // content clear of the bars; only the background is meant to run
        // underneath them.
        enableEdgeToEdge()

        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU &&
            ContextCompat.checkSelfPermission(this, Manifest.permission.POST_NOTIFICATIONS)
            != PackageManager.PERMISSION_GRANTED
        ) {
            notificationPermissionLauncher.launch(Manifest.permission.POST_NOTIFICATIONS)
        } else {
            showPersistentNotification()
        }

        setContent {
            PhantomTheme {
                // Everything on screen is the source the nav island blurs -
                // the animated backdrop as much as the pages - so the island
                // is drawn outside it, on top (NavIslandHost).
                val hazeState = remember { HazeState() }
                Box(modifier = Modifier.fillMaxSize()) {
                Box(
                    modifier = Modifier
                        .fillMaxSize()
                        .haze(state = hazeState, style = HazeStyle(tint = Surface.copy(alpha = 0.5f), blurRadius = 12.dp)),
                ) {
                    // Deliberately outside the systemBars padding below - the
                    // backdrop is meant to run edge-to-edge, under the status/nav
                    // bars, not stop short of them.
                    AnimatedBackground(modifier = Modifier.fillMaxSize())
                    PhantomApp(
                        onConnect = { config -> requestConnect(config) },
                        onDisconnect = { stopVpn() },
                        onEnsureVpnPermission = { onResult -> ensureVpnPermission(onResult) },
                        // Sides only: the main screen runs under both system
                        // bars - its header scrolls away under the status bar
                        // and the lists run on under the nav bar, the island
                        // keeping itself clear of it. The other screens pad
                        // themselves (PhantomApp).
                        modifier = Modifier.windowInsetsPadding(
                            WindowInsets.systemBars.only(WindowInsetsSides.Horizontal),
                        ),
                    )
                }
                NavIslandHost(hazeState)
                }
            }
        }
    }

    private fun requestConnect(config: SavedConfig) {
        FileLog.i("requestConnect")
        val prepareIntent = VpnService.prepare(this)
        if (prepareIntent != null) {
            pendingConfig = config
            vpnPrepareLauncher.launch(prepareIntent)
        } else {
            startVpn(config)
        }
    }

    private fun startVpn(config: SavedConfig) {
        ConfigStore.saveLastActiveId(this, config.id)
        val intent = Intent(this, PhantomVpnService::class.java).apply {
            action = PhantomVpnService.ACTION_CONNECT
            putExtra(PhantomVpnService.EXTRA_CONFIG_ID, config.id)
            putExtra(PhantomVpnService.EXTRA_CONFIG_YAML, config.yaml)
        }
        startService(intent)
    }

    private fun stopVpn() {
        val intent = Intent(this, PhantomVpnService::class.java).apply {
            action = PhantomVpnService.ACTION_DISCONNECT
        }
        startService(intent)
    }

    // Posts the persistent connect/disconnect notification (a no-op if a connection is
    // already up - PhantomVpnService only touches state for actions it doesn't know yet).
    private fun showPersistentNotification() {
        startService(Intent(this, PhantomVpnService::class.java).apply {
            action = PhantomVpnService.ACTION_SHOW_STATUS
        })
    }
}

@OptIn(ExperimentalFoundationApi::class)
@Composable
private fun PhantomApp(
    onConnect: (SavedConfig) -> Unit,
    onDisconnect: () -> Unit,
    onEnsureVpnPermission: (onResult: (Boolean) -> Unit) -> Unit,
    modifier: Modifier = Modifier,
) {
    val context = LocalContext.current
    val coroutineScope = rememberCoroutineScope()
    var configs by remember { mutableStateOf(ConfigStore.loadAll(context)) }
    var resources by remember { mutableStateOf(ResourceStore.loadAll(context)) }
    var screen by remember { mutableStateOf(Screen.MAIN) }
    var editingId by remember { mutableStateOf<String?>(null) }
    var editingYaml by remember { mutableStateOf("") }
    // Add/edit config is a popup over Screen.MAIN now, not its own screen - see
    // ConfigDialog. Kept as its own flag rather than folded into editingId/
    // editingYaml being non-null, since "adding" (both null/empty) is a valid,
    // distinct open state too.
    var showConfigDialog by remember { mutableStateOf(false) }
    var showServerSetup by remember { mutableStateOf(false) }
    val configDialogBlur by animateDpAsState(if (showConfigDialog || showServerSetup) 20.dp else 0.dp, tween(300), label = "configDialogBlur")
    val state by VpnStateHolder.state.collectAsState()
    // Hoisted here rather than inside MainScreen: that composable is one branch
    // of the `when (screen)` below, so it gets torn down (and its remembered
    // state lost) whenever screen switches away to e.g. POPULAR_RESOURCES -
    // without hoisting, coming back from there would always reset the pager
    // to page 0 instead of wherever the user actually was.
    val pagerState = rememberPagerState(pageCount = { 3 })

    // Whether the Activity itself is resumed (visible, interactive) right now - both
    // pages' ping loops must stop the instant this goes false, not just once Android
    // gets around to actually stopping the process. An activity-lifecycle concern, so
    // it's tracked once here rather than per-page.
    var appInForeground by remember { mutableStateOf(true) }
    val lifecycleOwner = LocalLifecycleOwner.current
    DisposableEffect(lifecycleOwner) {
        val observer = LifecycleEventObserver { _, event ->
            when (event) {
                Lifecycle.Event.ON_RESUME -> appInForeground = true
                Lifecycle.Event.ON_PAUSE -> appInForeground = false
                else -> Unit
            }
        }
        lifecycleOwner.lifecycle.addObserver(observer)
        onDispose { lifecycleOwner.lifecycle.removeObserver(observer) }
    }

    // Checked once on launch - unlike the Windows app, actually installing it is
    // never automatic even after the user asks for it (see downloadAndInstallUpdate),
    // so there's no equivalent of the exe's silent relaunch to guard against here.
    var updateInfo by remember { mutableStateOf<UpdateInfo?>(null) }
    var isUpdating by remember { mutableStateOf(false) }
    // 0-100 while the APK streams to disk, null the rest of the time (including
    // while the download is already-on-disk/install-permission branches of
    // downloadAndInstallUpdate, which never call onProgress) - see MainScreen's
    // progress bar under the logo.
    var updateProgress by remember { mutableStateOf<Int?>(null) }
    // Keyed on the channel, not Unit: flipping "Скачивать beta-версии" re-runs
    // the check immediately on the new channel, so turning it on surfaces an
    // available beta right away rather than at the next app start.
    LaunchedEffect(Appearance.betaUpdates) {
        updateInfo = checkForUpdate(BuildConfig.VERSION_NAME, allowBeta = Appearance.betaUpdates)
    }

    // Live health of the configs the smart selector is watching, for the
    // Маршрутизация page's own rows. Polled rather than pushed: the selector
    // already probes on its own schedule, and mirroring every probe into
    // Compose state would just be a second copy of the same thing.
    var configHealth by remember { mutableStateOf<Map<String, ConfigHealth>>(emptyMap()) }
    LaunchedEffect(appInForeground) {
        while (appInForeground && isActive) {
            configHealth = RoutingController.health()
            delay(2000)
        }
    }

    fun applyUpdate() {
        val info = updateInfo ?: return
        if (isUpdating) return
        isUpdating = true
        updateProgress = 0
        coroutineScope.launch {
            val ok = downloadAndInstallUpdate(context, info) { pct -> updateProgress = pct }
            isUpdating = false
            updateProgress = null
            if (!ok) {
                Toast.makeText(context, I18n.t("download_failed"), Toast.LENGTH_LONG).show()
            }
        }
    }

    fun refreshConfigs() {
        configs = ConfigStore.loadAll(context)
    }

    fun refreshResources() {
        resources = ResourceStore.loadAll(context)
    }

    // Ids with an IP-resolution retry loop already running, so a config saved twice
    // (or saved and then backfilled on the next launch) doesn't accumulate loops.
    // remembered rather than a plain local: a recomposition would otherwise hand out
    // a fresh empty set and the guard would stop guarding.
    val geoJobs = remember { java.util.Collections.synchronizedSet(mutableSetOf<String>()) }

    // The operator's own country/country_code from the yaml, if present. No
    // network, so it cannot fail and is applied immediately - and it wins over
    // anything the lookup below would return. Reports whether the config spelled
    // it out.
    fun applyCountryFromYaml(id: String, yaml: String): Boolean {
        val country = parseYamlField(yaml, "country")
        val code = parseYamlField(yaml, "country_code")
        if (country.isNullOrBlank() && code.isNullOrBlank()) return false
        ConfigStore.setCountry(context, id, country, code)
        return true
    }

    // Resolves a tile's IP (a Ping to the operator's own server) and re-resolves
    // its country only if that comes back different from whatever IP is already
    // pinned for this config - not on every save. previousIP is captured once, up
    // front: a config being saved for the first time has none yet, which is what
    // makes a first resolution behave the same as a real IP change. Both the Ping
    // and (once a change is confirmed) the country lookup retry until they
    // succeed: a single attempt at save time meant "no connectivity right now"
    // turned into "no label on this tile, ever". Backs off to a minute so a long
    // outage costs nothing.
    //
    // The country lookup goes to a third-party geolocation service and so tells it
    // the address of the user's server - see internal/geoip. That is why it only
    // ever runs after a genuine IP change, never on a timer.
    fun resolveTileMetadataInBackground(id: String, yaml: String, hasExplicitCountry: Boolean) {
        if (!geoJobs.add(id)) return
        coroutineScope.launch {
            try {
                val previousIP = configs.find { it.id == id }?.ip
                var invalidated = false // stale IP/country already cleared for this run
                var backoffMs = 2_000L
                while (isActive) {
                    val ip = fetchPing(yaml)?.first
                    if (!ip.isNullOrBlank()) {
                        if (ip == previousIP) return@launch // same server as before - nothing to do
                        if (!invalidated) {
                            ConfigStore.setServerIP(context, id, ip)
                            ConfigStore.setCountry(context, id, null, null)
                            ConfigStore.setPlace(context, id, null, null)
                            refreshConfigs()
                            invalidated = true
                        }
                        if (hasExplicitCountry) return@launch
                        val geo = lookupPlace(ip)
                        if (geo != null) {
                            ConfigStore.setCountry(context, id, geo.country, geo.countryCode)
                            ConfigStore.setPlace(context, id, geo.city, geo.provider)
                            refreshConfigs()
                            return@launch
                        }
                    }
                    delay(backoffMs)
                    backoffMs = (backoffMs * 2).coerceAtMost(60_000L)
                }
            } finally {
                geoJobs.remove(id)
            }
        }
    }

    fun resolveGeoInBackground(id: String, yaml: String) {
        val explicit = applyCountryFromYaml(id, yaml)
        refreshConfigs()
        resolveTileMetadataInBackground(id, yaml, explicit)
    }

    // Backfill on launch, in two halves that fail independently.
    //
    // The country is re-applied for every config unconditionally: it is a field in
    // the yaml, costs nothing, and this is what repairs configs saved by an older
    // build that dropped the label whenever the Ping at save time failed.
    //
    // The IP costs a real handshake, so only configs still missing one are chased -
    // and that chase retries until it succeeds rather than giving up after a single
    // attempt on a launch that happened to have no connectivity.
    LaunchedEffect(Unit) {
        val explicit = configs.associate { it.id to applyCountryFromYaml(it.id, it.yaml) }
        refreshConfigs()
        configs
            .filter { it.ip == null || it.countryCode.isNullOrBlank() }
            .forEach { resolveTileMetadataInBackground(it.id, it.yaml, explicit[it.id] == true) }
        // Configs saved before tiles showed a city and provider have only the
        // country: look the rest up once per IP, skipping configs whose
        // country the yaml spells out - those are never looked up at all.
        for (cfg in configs) {
            val ip = cfg.ip ?: continue
            if (cfg.city != null || cfg.provider != null || explicit[cfg.id] == true) continue
            val geo = lookupPlace(ip) ?: continue
            ConfigStore.setPlace(context, cfg.id, geo.city, geo.provider)
        }
        refreshConfigs()
    }

    // Saved configs still on port 8443 move to 443 - only once the server has
    // answered a real handshake there (Mobile.migratePort returns "" otherwise:
    // a server someone set up themselves may listen on 8443 alone). Once per
    // launch, well after the burst of handshakes at start.
    LaunchedEffect(Unit) {
        delay(20_000)
        var moved = false
        for (cfg in ConfigStore.loadAll(context)) {
            if (!cfg.yaml.contains(":8443")) continue
            val next = withContext(Dispatchers.IO) { runCatching { Mobile.migratePort(cfg.yaml) }.getOrDefault("") }
            if (next.isBlank()) continue
            ConfigStore.update(context, cfg.id, next)
            moved = true
            delay(2_000)
        }
        if (moved) refreshConfigs()
    }

    Box(modifier = modifier.fillMaxSize()) {
        when (screen) {
            Screen.LOG -> Box(Modifier.systemBarsPadding()) { LogScreen(onClose = { screen = Screen.SETTINGS }) }
            Screen.POPULAR_RESOURCES -> Box(Modifier.systemBarsPadding()) { PopularResourcesScreen(
                onBack = { screen = Screen.MAIN },
                onToggle = { resource ->
                    RoutingStore.togglePopular(context, resource.domains)
                    PhantomVpnService.applyRoutingToActiveTunnel()
                    RoutingStore.markSitesDirty()
                },
            ) }
            Screen.APPS -> Box(Modifier.systemBarsPadding()) {
                // An excluded app is left out when the tunnel is built, so
                // picking several rebuilds it once, on the way back.
                val disallowedBefore = remember { RoutingStore.disallowedApps() }
                AppPickerScreen(
                    onBack = {
                        screen = Screen.MAIN
                        RoutingController.applyAppChange(context, disallowedBefore)
                    },
                    onToggle = { pkg ->
                        RoutingStore.toggleApp(context, pkg)
                        PhantomVpnService.applyRoutingToActiveTunnel()
                        PhantomVpnService.resetMisroutedFlows()
                    },
                )
            }
            Screen.SETTINGS -> Box(Modifier.systemBarsPadding()) {
                SettingsScreen(
                    onBack = { screen = Screen.MAIN },
                    onViewLog = { screen = Screen.LOG },
                )
            }
            Screen.MAIN -> MainScreen(
                // ConfigDialog is a popup over this screen now (see below),
                // not a screen of its own - blurred out from behind it while
                // open, animated by the same boolean that opens the dialog.
                modifier = Modifier.blur(configDialogBlur),
                pagerState = pagerState,
                status = state.status,
                message = state.message,
                activeConfigId = state.activeConfigId,
                configs = configs,
                resources = resources,
                appInForeground = appInForeground,
                hasUpdate = updateInfo != null,
                updateIsBeta = updateInfo?.prerelease == true,
                updateProgress = updateProgress,
                isUpdating = isUpdating,
                onUpdateClick = { applyUpdate() },
                configHealth = configHealth,
                onToggleAuto = { enabled ->
                    if (enabled) {
                        // The selector connects from a background service call
                        // with no Activity in the picture - see
                        // ensureVpnPermission's doc for why this has to happen
                        // here, before that call, rather than there.
                        onEnsureVpnPermission { granted ->
                            if (granted) {
                                RoutingStore.setAutoEnabled(context, true)
                                RoutingController.sync(context)
                            }
                        }
                    } else {
                        RoutingStore.setAutoEnabled(context, false)
                        RoutingController.sync(context)
                        // Whole-device routing is what was holding the tunnel
                        // up; with it off, hand control back rather than
                        // leaving a tunnel nobody asked for running.
                        onDisconnect()
                    }
                },
                onToggleSmart = { enabled ->
                    if (enabled) {
                        onEnsureVpnPermission { granted ->
                            if (granted) {
                                RoutingStore.setSmartEnabled(context, true)
                                RoutingController.sync(context)
                                PhantomVpnService.applyRoutingToActiveTunnel()
                            }
                        }
                    } else {
                        RoutingStore.setSmartEnabled(context, false)
                        RoutingController.sync(context)
                        // Умный VPN was what held the tunnel up; with it off,
                        // hand control back the same way "Выбирать лучшую"
                        // already does - applyRoutingToActiveTunnel alone
                        // only swaps the engine to full-tunnel mode, it
                        // doesn't disconnect, so without this the same
                        // connection would silently start carrying the whole
                        // device instead of stopping.
                        onDisconnect()
                    }
                },
                onAddSite = { pattern ->
                    RoutingStore.addSite(context, pattern)
                    PhantomVpnService.applyRoutingToActiveTunnel()
                    RoutingStore.markSitesDirty()
                },
                onRemoveResource = { resource ->
                    // Only when the whole service is listed does the tile
                    // exist, so togglePopular here always removes - every
                    // domain and range at once, the same as untapping it in
                    // the picker, with one routing re-apply instead of one
                    // per entry.
                    if (RoutingStore.hasAll(resource.domains)) {
                        RoutingStore.togglePopular(context, resource.domains)
                        PhantomVpnService.applyRoutingToActiveTunnel()
                        RoutingStore.markSitesDirty()
                    }
                },
                onRemoveSite = { pattern ->
                    RoutingStore.removeSite(context, pattern)
                    PhantomVpnService.applyRoutingToActiveTunnel()
                    RoutingStore.markSitesDirty()
                },
                onOpenPopular = { screen = Screen.POPULAR_RESOURCES },
                onOpenApps = { screen = Screen.APPS },
                onRemoveApp = { pkg ->
                    val before = RoutingStore.disallowedApps()
                    RoutingStore.toggleApp(context, pkg)
                    RoutingController.applyAppChange(context, before)
                },
                onSetSmartExclude = { exclude ->
                    if (exclude != RoutingStore.smartExclude) {
                        val before = RoutingStore.disallowedApps()
                        RoutingStore.setSmartExclude(context, exclude)
                        RoutingController.applyAppChange(context, before)
                    }
                },
                // Clearing sitesDirty happens once the reconnect actually
                // lands (PhantomVpnService.connect(), right after applying
                // routing to the fresh tunnel) - not here, so an edit made
                // while this reconnect is still in flight isn't silently
                // dropped from the flag.
                onApplySites = { RoutingController.reconnectActive(context) },
                onToggleSmartConfig = { id ->
                    // Selecting the first candidate is exactly the moment
                    // smart mode goes from "on but nothing to connect to" to
                    // "about to auto-connect" - the same first-connect gap
                    // ensureVpnPermission exists for (see its doc). Cheap to
                    // ask unconditionally: once granted, this is a same-frame
                    // no-op with no dialog.
                    onEnsureVpnPermission { granted ->
                        if (granted) {
                            RoutingStore.toggleSmartConfig(context, id)
                            RoutingController.sync(context)
                            // Unticking the last config while Умный VPN carries
                            // traffic leaves nothing to carry it through. (With
                            // others still ticked, the selector moves to one of
                            // them straight away - internal/routing.Selector.)
                            if (RoutingStore.smartConfigIds.isEmpty() &&
                                RoutingStore.smartEnabled && !RoutingStore.autoEnabled &&
                                state.status == ConnectionStatus.CONNECTED
                            ) {
                                onDisconnect()
                            }
                        }
                    }
                },
                onToggle = { config ->
                    when {
                        state.activeConfigId == config.id && state.status == ConnectionStatus.CONNECTED -> onDisconnect()
                        state.activeConfigId == config.id && state.status == ConnectionStatus.CONNECTING -> Unit
                        else -> onConnect(config)
                    }
                },
                onEditConfig = { config ->
                    editingId = config.id
                    editingYaml = config.yaml
                    showConfigDialog = true
                },
                onAddConfig = {
                    editingId = null
                    editingYaml = ""
                    showConfigDialog = true
                },
                // A drag reorders the in-memory list on every step past a
                // neighbour, and is written to storage once, on release.
                onMoveConfig = { from, to ->
                    if (from in configs.indices && to in configs.indices) {
                        configs = configs.toMutableList().apply { add(to, removeAt(from)) }
                    }
                },
                onMoveConfigDone = { ConfigStore.saveOrder(context, configs.map { it.id }) },
                onSetupServer = { showServerSetup = true },
                onAddResource = { name, url ->
                    ResourceStore.add(context, name, url)
                    refreshResources()
                },
                onDeleteResource = { id ->
                    ResourceStore.delete(context, id)
                    refreshResources()
                },
                onOpenSettings = { screen = Screen.SETTINGS },
            )
        }

        if (showServerSetup) {
            ServerSetupDialog(
                onDismiss = { showServerSetup = false },
                onConfig = { yaml ->
                    if (configs.any { it.yaml.trim() == yaml.trim() }) {
                        false
                    } else {
                        val added = ConfigStore.add(context, yaml)
                        refreshConfigs()
                        resolveGeoInBackground(added.id, yaml)
                        true
                    }
                },
            )
        }

        if (showConfigDialog) {
            ConfigDialog(
                yaml = editingYaml,
                isEditing = editingId != null,
                onYamlChange = { editingYaml = it },
                onSave = {
                    val id = editingId
                    val targetId = if (id != null) {
                        ConfigStore.update(context, id, editingYaml)
                        PingStore.forget(id) // the yaml may point somewhere else now
                        id
                    } else {
                        ConfigStore.add(context, editingYaml).id
                    }
                    refreshConfigs()
                    showConfigDialog = false
                    resolveGeoInBackground(targetId, editingYaml)
                },
                onDelete = {
                    val id = editingId
                    if (id != null) {
                        if (state.activeConfigId == id) onDisconnect()
                        ConfigStore.delete(context, id)
                        PingStore.forget(id)
                        // Drop it from the routing selections too, or the
                        // selector would keep probing a config that no longer
                        // exists and could still "choose" it.
                        RoutingStore.forgetConfig(context, id)
                        RoutingController.sync(context)
                        refreshConfigs()
                    }
                    showConfigDialog = false
                },
                onDismiss = { showConfigDialog = false },
            )
        }
    }
}

/**
 * Three swipeable pages sharing one fixed header: configs (page 0, the default),
 * routing (page 1) and resource-reachability tiles (page 2). Config pings run only
 * when a tile's ping label is tapped (see PingStore); resource checks run only for
 * page 2 while it is on screen and [appInForeground] is true, via ResourceCard's
 * pingEnabled parameter.
 */
/** Side margin of the main screen's content - see MainScreen. */
private val screenGutter = 16.dp

@OptIn(ExperimentalFoundationApi::class)
@Composable
private fun MainScreen(
    modifier: Modifier = Modifier,
    pagerState: PagerState,
    status: ConnectionStatus,
    message: String,
    activeConfigId: String?,
    configs: List<SavedConfig>,
    resources: List<PingResource>,
    appInForeground: Boolean,
    hasUpdate: Boolean,
    updateIsBeta: Boolean,
    isUpdating: Boolean,
    updateProgress: Int?,
    onUpdateClick: () -> Unit,
    configHealth: Map<String, ConfigHealth>,
    onToggle: (SavedConfig) -> Unit,
    onToggleAuto: (Boolean) -> Unit,
    onToggleSmart: (Boolean) -> Unit,
    onAddSite: (String) -> Unit,
    onRemoveSite: (String) -> Unit,
    onRemoveResource: (PopularResource) -> Unit,
    onToggleSmartConfig: (String) -> Unit,
    onOpenPopular: () -> Unit,
    onOpenApps: () -> Unit,
    onRemoveApp: (String) -> Unit,
    onSetSmartExclude: (Boolean) -> Unit,
    onApplySites: () -> Unit,
    onEditConfig: (SavedConfig) -> Unit,
    onAddConfig: () -> Unit,
    onMoveConfig: (Int, Int) -> Unit,
    onMoveConfigDone: () -> Unit,
    onSetupServer: () -> Unit,
    onAddResource: (String, String) -> Unit,
    onDeleteResource: (String) -> Unit,
    onOpenSettings: () -> Unit,
) {
    val coroutineScope = rememberCoroutineScope()
    var showAddResourceDialog by remember { mutableStateOf(false) }
    // Same treatment as ConfigDialog's blur one level up (see PhantomApp) -
    // this one's local since AddResourceDialog's own open/closed state is.
    val addResourceBlur by animateDpAsState(if (showAddResourceDialog) 20.dp else 0.dp, tween(300), label = "addResourceBlur")

    // blur() has to wrap the full-size box, not the padded content inside it -
    // applied after .padding() here first, the blurred layer was only ever the
    // inset content rect, leaving an unblurred margin around the actual screen
    // edges instead of covering everything behind the dialog like ConfigDialog
    // (whose blur comes in via the modifier parameter, ahead of fillMaxSize)
    // already did correctly.
    // No side padding on the screen itself: the pager below would clip its
    // pages to the padded width, leaving 16dp strips at both edges where
    // nothing could draw - a tile lifted for dragging (scaled up) was cut off
    // in them, and so was the neighbouring page mid-swipe. The 16dp is now
    // applied by each part instead: the header and nav bar pad themselves, and
    // the pager insets its pages (contentPadding) while drawing edge to edge.
    // Top only: the pages run on to the screen's bottom edge, under the
    // floating nav island.
    // The header is the top of the page, not a bar over it: it scrolls away
    // with the list and comes back when the list is pulled back to its top
    // (see HeaderScroll) - no line where the page meets it.
    val headerScroll = remember { HeaderScroll() }
    val statusBarPx = WindowInsets.statusBars.getTop(LocalDensity.current).toFloat()
    Column(modifier = modifier.blur(addResourceBlur).fillMaxSize().nestedScroll(headerScroll)) {
        CollapsingHeader(headerScroll) {
        Column(modifier = Modifier.statusBarsPadding().padding(top = 24.dp)) {
        Row(
            verticalAlignment = Alignment.CenterVertically,
            modifier = Modifier.fillMaxWidth().padding(horizontal = screenGutter),
        ) {
            // The logo sits on its own radial glow rather than a plate/tile
            // background - the glow *is* the backing (see style.css's
            // .emblem-wrap on Windows for the same treatment).
            Box(modifier = Modifier.size(44.dp), contentAlignment = Alignment.Center) {
                Box(
                    modifier = Modifier
                        .size(64.dp)
                        .background(
                            Brush.radialGradient(listOf(Primary.copy(alpha = 0.34f), Primary.copy(alpha = 0f))),
                            CircleShape,
                        ),
                )
                Image(
                    painter = painterResource(R.drawable.ic_logo_emblem),
                    contentDescription = null,
                    modifier = Modifier.size(42.dp),
                )
            }
            Spacer(modifier = Modifier.width(10.dp))
            Text(
                "Phantom",
                color = TextPrimary,
                fontSize = 20.sp,
                fontWeight = FontWeight.SemiBold,
            )
            // Pushes everything after it (settings, and the update button when
            // present) to the row's right edge, instead of them trailing right
            // after the title.
            Spacer(modifier = Modifier.weight(1f))
            if (hasUpdate) {
                IconButton(onClick = onUpdateClick, enabled = !isUpdating) {
                    // Drawn like the nav bar's icons: the brand gradient while
                    // an update is on offer (the nav bar's "selected" look),
                    // muted while it downloads. A prerelease gets the flat
                    // accent instead - a test build shouldn't present itself
                    // exactly like a stable one.
                    NavStyleIcon(
                        R.drawable.ic_nav_update,
                        tint = when {
                            isUpdating -> TextSecondary
                            updateIsBeta -> Accent
                            else -> null
                        },
                    )
                }
            }
            IconButton(onClick = onOpenSettings) {
                Image(
                    painter = painterResource(R.drawable.ic_settings_gear),
                    contentDescription = null,
                    colorFilter = ColorFilter.tint(TextSecondary),
                    modifier = Modifier.size(22.dp),
                )
            }
        }

        // Update download progress, shown under the header/logo while
        // downloadAndInstallUpdate is streaming the APK to disk - see
        // applyUpdate's onProgress callback. Absent (not just empty) the rest
        // of the time, including the already-downloaded/needs-install-
        // permission branches, which never report progress.
        if (updateProgress != null) {
            Box(
                modifier = Modifier
                    .padding(horizontal = screenGutter)
                    .fillMaxWidth()
                    .padding(top = 8.dp)
                    .height(3.dp)
                    .clip(RoundedCornerShape(2.dp))
                    .background(SurfaceOutline),
            ) {
                Box(
                    modifier = Modifier
                        .fillMaxHeight()
                        .fillMaxWidth((updateProgress / 100f).coerceIn(0f, 1f))
                        .background(Brush.linearGradient(BrandGradient)),
                )
            }
        }

        Spacer(modifier = Modifier.height(20.dp))
        }
        }

        Box(modifier = Modifier.weight(1f).fillMaxWidth()) {
        // Once the header has gone, the page scrolls on under the status bar;
        // it fades out there so the clock and icons stay readable.
        val underStatusBar = with(LocalDensity.current) {
            (statusBarPx - headerScroll.visibleHeight).coerceAtLeast(0f).toDp()
        }
        HorizontalPager(
            state = pagerState,
            modifier = Modifier
                .fillMaxSize()
                .fadeTopEdge(underStatusBar),
            // Pages sit inset by the gutter but the pager spans the screen, so
            // nothing on a page is clipped short of the screen edge.
            contentPadding = PaddingValues(horizontal = screenGutter),
            // Default pageSpacing is 0 - with no gap, the outgoing and incoming
            // pages' tiles sit flush against each other mid-swipe. Kept wider
            // than the gutter so the neighbouring page never peeks in at rest.
            pageSpacing = 24.dp,
        ) { page ->
            when (page) {
                0 -> ConfigsPage(
                    status = status,
                    message = message,
                    activeConfigId = activeConfigId,
                    configs = configs,
                    autoEnabled = RoutingStore.autoEnabled,
                    onToggleAuto = onToggleAuto,
                    onToggle = onToggle,
                    onEditConfig = onEditConfig,
                    onAddConfig = onAddConfig,
                    onMoveConfig = onMoveConfig,
                    onMoveConfigDone = onMoveConfigDone,
                    onSetupServer = onSetupServer,
                )
                1 -> RoutingPage(
                    configs = configs,
                    autoEnabled = RoutingStore.autoEnabled,
                    connected = status == ConnectionStatus.CONNECTED,
                    health = configHealth,
                    onToggleSmart = onToggleSmart,
                    onAddSite = onAddSite,
                    onRemoveSite = onRemoveSite,
                    onRemoveResource = onRemoveResource,
                    onToggleConfig = onToggleSmartConfig,
                    onOpenPopular = onOpenPopular,
                    onApplySites = onApplySites,
                    onOpenApps = onOpenApps,
                    onRemoveApp = onRemoveApp,
                    onSetSmartExclude = onSetSmartExclude,
                )
                else -> ResourcesPage(
                    resources = resources,
                    pingEnabled = appInForeground && pagerState.currentPage == 2,
                    onAdd = { showAddResourceDialog = true },
                    onDelete = onDeleteResource,
                )
            }
        }

        }
        // The island itself is drawn at the root, over the blur source (see
        // NavIslandHost); this screen only says what it holds.
        val currentPage = pagerState.currentPage
        val onSelect: (Int) -> Unit = { page -> coroutineScope.launch { pagerState.animateScrollToPage(page) } }
        SideEffect { NavIsland.content = { NavIcons(currentPage, onSelect) } }
        DisposableEffect(Unit) { onDispose { NavIsland.content = null } }
    }

    if (showAddResourceDialog) {
        AddResourceDialog(
            onDismiss = { showAddResourceDialog = false },
            onSave = { name, url ->
                showAddResourceDialog = false
                onAddResource(name, url)
            },
        )
    }
}

/**
 * iOS-style bottom tab bar: icon only, no label, the current page tinted with the
 * accent color and everything else muted - mirrors the pager's own two pages
 * (configs/mask, resources/signal bars) so tapping is just another way to switch
 * pages alongside swiping, not a separate navigation model.
 */
// Same tile language as the config/palette cards (18dp rounded, Surface fill,
// SurfaceOutline border) instead of floating bare over the background - reads
// as one more piece of the app's tile-based design system rather than a
// leftover plain icon row.
// Now a floating island rather than a framed bar: no border, the pages
// scrolling on underneath it, blurred through a translucent material (Haze -
// a real backdrop blur on Android 12+, the tint alone below that).
/** What the nav island shows - set by the main screen while it's up. */
private object NavIsland {
    var content by mutableStateOf<(@Composable () -> Unit)?>(null)
}

@Composable
private fun NavIslandHost(hazeState: HazeState) {
    val content = NavIsland.content ?: return
    val shape = RoundedCornerShape(24.dp)
    Box(
        contentAlignment = Alignment.BottomCenter,
        modifier = Modifier
            .fillMaxSize()
            .navigationBarsPadding()
            .padding(start = screenGutter, end = screenGutter, bottom = 14.dp),
    ) {
        Box(
            modifier = Modifier
                .fillMaxWidth()
                .shadow(18.dp, shape, ambientColor = Color.Black.copy(alpha = 0.35f), spotColor = Color.Black.copy(alpha = 0.35f))
                .clip(shape)
                .hazeChild(state = hazeState, shape = shape)
                // Below Android 12 there is no blur to show through - the
                // tint carries the material on its own there.
                .then(
                    if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S) Modifier
                    else Modifier.background(Surface.copy(alpha = 0.85f)),
                )
                // The same gradient outline a connected config tile wears,
                // in the active palette's colours - and while connecting, a
                // highlight running round it (navRing).
                .then(navRing(shape))
                .padding(horizontal = 6.dp, vertical = 4.dp),
        ) {
            content()
        }
    }
}

/**
 * The island's outline shows the connection. Steady brand gradient normally;
 * while the tunnel is connecting (or reconnecting) a bright stretch of the
 * gradient runs round a faint ring instead - the same idea as a spinner, on
 * something that is always on screen.
 */
@Composable
private fun navRing(shape: androidx.compose.ui.graphics.Shape): Modifier {
    val status by VpnStateHolder.state.collectAsState()
    when (status.status) {
        ConnectionStatus.CONNECTED ->
            return Modifier.border(1.dp, Brush.linearGradient(BrandGradient), shape)
        // Off (or failed): a quiet neutral gray, so colour means "on".
        ConnectionStatus.IDLE, ConnectionStatus.ERROR ->
            return Modifier.border(1.dp, Color.Gray.copy(alpha = 0.45f), shape)
        ConnectionStatus.CONNECTING -> Unit
    }
    val spin = rememberInfiniteTransition(label = "navRing")
    val angle by spin.animateFloat(
        initialValue = 0f,
        targetValue = 360f,
        animationSpec = infiniteRepeatable(tween(1400, easing = androidx.compose.animation.core.LinearEasing)),
        label = "navRingAngle",
    )
    val primary = Primary
    val accent = Accent
    val comet = remember(angle, primary, accent) {
        object : androidx.compose.ui.graphics.ShaderBrush() {
            override fun createShader(size: androidx.compose.ui.geometry.Size): android.graphics.Shader {
                val cx = size.width / 2f
                val cy = size.height / 2f
                val shader = android.graphics.SweepGradient(
                    cx, cy,
                    intArrayOf(
                        Color.Transparent.toArgb(),
                        primary.copy(alpha = 0.25f).toArgb(),
                        primary.toArgb(),
                        accent.toArgb(),
                        Color.Transparent.toArgb(),
                    ),
                    floatArrayOf(0f, 0.25f, 0.55f, 0.83f, 1f),
                )
                shader.setLocalMatrix(android.graphics.Matrix().apply { setRotate(angle, cx, cy) })
                return shader
            }
        }
    }
    return Modifier
        .border(1.dp, Brush.linearGradient(BrandGradient.map { it.copy(alpha = 0.25f) }), shape)
        .border(1.5.dp, comet, shape)
}

@Composable
private fun NavIcons(currentPage: Int, onSelect: (Int) -> Unit) {
    Row(modifier = Modifier.fillMaxWidth(), horizontalArrangement = Arrangement.SpaceEvenly) {
        NavBarItem(iconRes = R.drawable.ic_nav_lock, selected = currentPage == 0, onClick = { onSelect(0) })
        NavBarItem(iconRes = R.drawable.ic_nav_routing, selected = currentPage == 1, onClick = { onSelect(1) })
        NavBarItem(iconRes = R.drawable.ic_nav_globe, selected = currentPage == 2, onClick = { onSelect(2) })
    }
}

// iconRes is a solid black glyph on transparent - only its alpha channel is
// used. Unselected just tints it TextSecondary like any other icon; selected
// recolours it with the active palette's gradient (the same BrandGradient
// used for the connected-tile border and palette-card bar) via a
// draw-then-composite trick: paint the glyph normally, then paint the
// gradient over it with BlendMode.SrcAtop, which only lands where the glyph
// itself was opaque. graphicsLayer(alpha = 0.99f) is required for the
// blend mode to actually composite against this content instead of
// whatever's beneath it.
@Composable
private fun NavBarItem(
    iconRes: Int,
    selected: Boolean,
    onClick: () -> Unit,
) {
    IconButton(onClick = onClick) {
        NavStyleIcon(iconRes, tint = if (selected) null else TextSecondary)
    }
}

/**
 * The bottom nav bar's icon treatment, shared with the header's update button
 * so the two read as one icon set: a solid mask filled with the brand gradient
 * when it's the "active" thing ([tint] null), or flat-tinted otherwise.
 */
@Composable
private fun NavStyleIcon(iconRes: Int, tint: Color?) {
    if (tint == null) {
        val gradient = Brush.linearGradient(BrandGradient)
        Image(
            painter = painterResource(iconRes),
            contentDescription = null,
            modifier = Modifier
                .size(26.dp)
                .graphicsLayer(alpha = 0.99f)
                .drawWithContent {
                    drawContent()
                    drawRect(brush = gradient, blendMode = BlendMode.SrcAtop)
                },
        )
    } else {
        Image(
            painter = painterResource(iconRes),
            contentDescription = null,
            colorFilter = ColorFilter.tint(tint),
            modifier = Modifier.size(26.dp),
        )
    }
}

// "Подключиться к лучшей": the whole device goes through the VPN and Phantom
// keeps the tunnel on whichever of the user's configs is actually reachable -
// see internal/routing.Selector for when it considers a move worth making.
// Set as type alone, not a tile: small capitals, wide tracking, a hairline
// either side - muted while off, the brand gradient while on.
@Composable
private fun BestConnectButton(enabled: Boolean, connected: Boolean, onToggle: (Boolean) -> Unit) {
    val lineOff = TextMuted.copy(alpha = 0.7f)
    // Short enough that hairlines, pill and words fit a phone's width in one
    // line - the words wrapped onto two before, which also pushed the whole
    // row off centre.
    val lineWidth = if (enabled) 28.dp else 20.dp
    Row(
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.Center,
        modifier = Modifier.fillMaxWidth().padding(top = 4.dp, bottom = 18.dp),
    ) {
        Box(
            Modifier
                .width(lineWidth)
                .height(1.dp)
                .background(Brush.horizontalGradient(listOf(Color.Transparent, if (enabled) Primary else lineOff))),
        )
        // "Подключиться к лучшей" becomes "Подключено" once this mode has the
        // tunnel up: the new words rise into place as the old ones sink and
        // fade, and while connected the ring breathes slowly.
        val breathe = rememberInfiniteTransition(label = "bestBreathe")
        val glow by breathe.animateFloat(
            initialValue = 0.55f,
            targetValue = 1f,
            animationSpec = infiniteRepeatable(tween(1400), RepeatMode.Reverse),
            label = "bestGlow",
        )
        AnimatedContent(
            targetState = enabled && connected,
            transitionSpec = {
                (fadeIn(tween(380, delayMillis = 90)) + slideInVertically(tween(420)) { it / 2 } +
                    scaleIn(tween(420), initialScale = 0.92f)) togetherWith
                    (fadeOut(tween(200)) + slideOutVertically(tween(260)) { -it / 2 })
            },
            label = "bestLabel",
        ) { isConnected ->
        Text(
            I18n.t(if (isConnected) "best_connected" else "auto_config").uppercase(),
            maxLines = 1,
            softWrap = false,
            style = TextStyle(
                fontSize = 12.5.sp,
                fontWeight = if (enabled) FontWeight.SemiBold else FontWeight.Medium,
                letterSpacing = 2.sp,
                color = TextSecondary,
            ),
            // In a thin pill - the brand gradient ring while on. Its end padding
            // is short by the tracking after the last letter, so the words are
            // optically centred.
            modifier = Modifier
                .padding(horizontal = 8.dp)
                .clip(RoundedCornerShape(50))
                .background(Surface.copy(alpha = if (enabled) 1f else 0.55f))
                .border(
                    1.dp,
                    if (enabled) Brush.linearGradient(BrandGradient) else Brush.linearGradient(listOf(SurfaceOutline, SurfaceOutline)),
                    RoundedCornerShape(50),
                )
                .graphicsLayer(alpha = if (isConnected) glow.coerceAtLeast(0.8f) else 1f)
                .toggleable(value = enabled, role = Role.Switch, onValueChange = onToggle)
                .padding(start = 16.dp, end = 14.dp, top = 9.dp, bottom = 9.dp)
                // While on, the letters are painted with the brand gradient:
                // drawn, then the gradient laid over them keeping only where
                // they are (SrcAtop, on an offscreen layer).
                .then(
                    if (enabled) {
                        Modifier
                            .graphicsLayer(compositingStrategy = CompositingStrategy.Offscreen)
                            .drawWithContent {
                                drawContent()
                                drawRect(Brush.linearGradient(BrandGradient), blendMode = BlendMode.SrcAtop)
                            }
                    } else {
                        Modifier
                    },
                ),
        )
        }
        Box(
            Modifier
                .width(lineWidth)
                .height(1.dp)
                .background(Brush.horizontalGradient(listOf(if (enabled) Accent else lineOff, Color.Transparent))),
        )
    }
}

// "Использовать ретранслятор" and the relays it uses - see RelayStore. The
// switch has a tile of its own; the relays below it are a block of tiles
// like the configs', each picked with a dot (one is used at a time) and
// edited from its own gear. Switching on with no relay asks for one first.
@Composable
private fun RelaysSection() {
    val context = LocalContext.current
    // null: closed; "" : adding a relay; an id: editing that one.
    var dialogFor by remember { mutableStateOf<String?>(null) }
    var enableAfterAdd by remember { mutableStateOf(false) }

    RelaySwitchTile(
        enabled = RelayStore.enabled,
        onToggle = { on ->
            if (on && RelayStore.relays.isEmpty()) {
                enableAfterAdd = true
                dialogFor = ""
            } else {
                RelayStore.setEnabled(context, on)
            }
        },
    )
    KeepAliveTile()
    AdBlockTile()
    DomesticBypassTile()
    SplitEntryTile()

    run {
        Spacer(modifier = Modifier.height(12.dp))
        TileGroup {
            Row(
                verticalAlignment = Alignment.CenterVertically,
                modifier = Modifier.fillMaxWidth().padding(start = 10.dp),
            ) {
                Text(
                    I18n.t("relays"),
                    color = TextMuted,
                    fontSize = 12.5.sp,
                    fontWeight = FontWeight.SemiBold,
                    modifier = Modifier.weight(1f),
                )
                IconButton(onClick = { enableAfterAdd = false; dialogFor = "" }, modifier = Modifier.size(34.dp)) {
                    Text("+", color = TextSecondary, fontSize = 20.sp)
                }
            }
            if (RelayStore.relays.isEmpty()) {
                Text(
                    I18n.t("relay_empty"),
                    color = TextSecondary,
                    fontSize = 13.sp,
                    modifier = Modifier.padding(start = 10.dp, bottom = 8.dp),
                )
            }
            // Off: the relays stay in view - what turning it on would use - but faded.
            Column(
                verticalArrangement = Arrangement.spacedBy(8.dp),
                modifier = Modifier.alpha(if (RelayStore.enabled) 1f else 0.5f),
            ) {
                RelayStore.relays.forEach { relay ->
                    RelayCard(
                        relay = relay,
                        selected = relay.id == RelayStore.selectedId,
                        active = RelayStore.enabled,
                        onSelect = { RelayStore.select(context, relay.id) },
                        onEdit = { dialogFor = relay.id },
                    )
                }
            }
        }
    }

    val editing = dialogFor
    if (editing != null) {
        val relay = RelayStore.relays.firstOrNull { it.id == editing }
        RelayDialog(
            relay = relay,
            onDismiss = { dialogFor = null; enableAfterAdd = false },
            onSave = { addr, prefix ->
                val ok = if (relay != null) RelayStore.update(context, relay.id, addr, prefix) else RelayStore.add(context, addr, prefix)
                if (ok) {
                    if (relay == null && enableAfterAdd) RelayStore.setEnabled(context, true)
                    enableAfterAdd = false
                    dialogFor = null
                }
                ok
            },
            onDelete = { RelayStore.delete(context, editing); dialogFor = null },
        )
    }
}

// The switch as a bare row - no tile, no explanation: the relays block right
// under it says what it's about.
@Composable
private fun RelaySwitchTile(enabled: Boolean, onToggle: (Boolean) -> Unit) {
    Row(
        verticalAlignment = Alignment.CenterVertically,
        modifier = Modifier.fillMaxWidth().padding(start = 18.dp, end = 8.dp),
    ) {
        Text(
            I18n.t("relay"),
            color = TextPrimary,
            fontSize = 15.sp,
            fontWeight = FontWeight.SemiBold,
            modifier = Modifier.weight(1f),
        )
        GradientSwitch(checked = enabled, onCheckedChange = onToggle)
    }
}

// "Блокировать рекламу YouTube" - internal/routing/adblock.go. Live: the
// running tunnel picks it up on the next DNS query.
@Composable
private fun AdBlockTile() {
    val context = LocalContext.current
    Row(
        verticalAlignment = Alignment.CenterVertically,
        modifier = Modifier.fillMaxWidth().padding(start = 18.dp, end = 8.dp, top = 6.dp),
    ) {
        Column(modifier = Modifier.weight(1f)) {
            Text(
                I18n.t("adblock"),
                color = TextPrimary,
                fontSize = 15.sp,
                fontWeight = FontWeight.SemiBold,
            )
            Text(
                I18n.t("adblock_hint"),
                color = TextSecondary,
                fontSize = 12.5.sp,
                lineHeight = 16.sp,
            )
        }
        GradientSwitch(
            checked = RoutingStore.adBlock,
            onCheckedChange = {
                RoutingStore.setAdBlock(context, it)
                PhantomVpnService.applyRoutingToActiveTunnel()
            },
        )
    }
}

// "Разделять вход и выход" - internal/chain. Takes effect on the next
// connect; while a split tunnel is up the line under the title names the
// entry server.
@Composable
private fun SplitEntryTile() {
    val context = LocalContext.current
    val status by VpnStateHolder.state.collectAsState()
    val entry = RoutingStore.activeEntry
    Row(
        verticalAlignment = Alignment.CenterVertically,
        modifier = Modifier.fillMaxWidth().padding(start = 18.dp, end = 8.dp, top = 6.dp),
    ) {
        Column(modifier = Modifier.weight(1f)) {
            Text(
                I18n.t("split_entry"),
                color = TextPrimary,
                fontSize = 15.sp,
                fontWeight = FontWeight.SemiBold,
            )
            Text(
                if (status.status == ConnectionStatus.CONNECTED && entry.isNotEmpty()) {
                    I18n.t("split_entry_via").format(entry)
                } else {
                    I18n.t("split_entry_hint")
                },
                color = TextSecondary,
                fontSize = 12.5.sp,
                lineHeight = 16.sp,
            )
        }
        GradientSwitch(
            checked = RoutingStore.splitEntry,
            onCheckedChange = {
                RoutingStore.setSplitEntry(context, it)
                // Connected: reconnect so it takes effect now - through an
                // entry, or straight to the server - not at the next connect.
                RoutingController.reconnectActive(context)
            },
        )
    }
}

// "Российские сайты мимо VPN" - internal/routing/domestic.go. Live: the
// running tunnel picks it up on the next connection.
@Composable
private fun DomesticBypassTile() {
    val context = LocalContext.current
    Row(
        verticalAlignment = Alignment.CenterVertically,
        modifier = Modifier.fillMaxWidth().padding(start = 18.dp, end = 8.dp, top = 6.dp),
    ) {
        Column(modifier = Modifier.weight(1f)) {
            Text(
                I18n.t("domestic"),
                color = TextPrimary,
                fontSize = 15.sp,
                fontWeight = FontWeight.SemiBold,
            )
            Text(
                I18n.t("domestic_hint"),
                color = TextSecondary,
                fontSize = 12.5.sp,
                lineHeight = 16.sp,
            )
        }
        GradientSwitch(
            checked = RoutingStore.domesticBypass,
            onCheckedChange = {
                RoutingStore.setDomesticBypass(context, it)
                PhantomVpnService.applyRoutingToActiveTunnel()
                // Turned off: the Russian sites already open directly move
                // into the tunnel now, not when their connections end.
                PhantomVpnService.resetMisroutedFlows()
            },
        )
    }
}

// "Поддерживать соединение" - see KeepAliveController. The relay switch's
// bare-row look, with a line under the title saying what the guard currently
// makes of the connection.
@Composable
private fun KeepAliveTile() {
    val context = LocalContext.current
    var status by remember { mutableStateOf(KeepAliveController.status()) }
    LaunchedEffect(KeepAliveController.enabled) {
        while (isActive) {
            status = KeepAliveController.status()
            delay(2000)
        }
    }
    val (text, bad) = keepAliveLine(context, status)
    Row(
        verticalAlignment = Alignment.CenterVertically,
        modifier = Modifier.fillMaxWidth().padding(start = 18.dp, end = 8.dp, top = 6.dp),
    ) {
        Column(modifier = Modifier.weight(1f)) {
            Text(
                I18n.t("keepalive"),
                color = TextPrimary,
                fontSize = 15.sp,
                fontWeight = FontWeight.SemiBold,
            )
            Text(
                text,
                color = if (bad) Color(0xFFFF5C7A) else TextSecondary,
                fontSize = 12.5.sp,
                lineHeight = 16.sp,
            )
        }
        GradientSwitch(
            checked = KeepAliveController.enabled,
            onCheckedChange = { KeepAliveController.setEnabled(context, it) },
        )
    }
}

private fun keepAliveLine(context: android.content.Context, s: KeepAliveStatus): Pair<String, Boolean> {
    fun name(id: String?): String {
        val cfg = id?.let { i -> ConfigStore.loadAll(context).find { it.id == i } } ?: return "—"
        return parseYamlField(cfg.yaml, "domain") ?: parseYamlField(cfg.yaml, "server") ?: "—"
    }
    if (!KeepAliveController.enabled || s.state == "off") return I18n.t("keepalive_off") to false
    return when (s.state) {
        "idle" -> I18n.t("keepalive_idle") to false
        "checking" -> I18n.t("keepalive_checking") to false
        "no_network" -> I18n.t("keepalive_no_network") to true
        "reconnecting" -> I18n.t("keepalive_reconnecting") to true
        "searching" -> I18n.t("keepalive_searching") to true
        "switching" -> I18n.t("keepalive_switching").replace("{name}", name(s.configId)) to false
        "all_down" -> I18n.t("keepalive_all_down") to true
        else -> {
            val recent = s.switchedAt > 0 && System.currentTimeMillis() - s.switchedAt * 1000 < 10 * 60 * 1000
            if (recent) {
                val time = java.text.SimpleDateFormat("HH:mm", java.util.Locale.getDefault())
                    .format(java.util.Date(s.switchedAt * 1000))
                I18n.t("keepalive_switched").replace("{name}", name(s.switchedTo)).replace("{time}", time) to false
            } else {
                I18n.t("keepalive_ok") to false
            }
        }
    }
}

/** A block of tiles - the relays, or the configs - on a faint panel of its
 * own, so the two kinds never read as one list. */
@Composable
private fun TileGroup(modifier: Modifier = Modifier, content: @Composable ColumnScope.() -> Unit) {
    val shape = RoundedCornerShape(24.dp)
    Column(
        verticalArrangement = Arrangement.spacedBy(8.dp),
        modifier = modifier
            .fillMaxWidth()
            .clip(shape)
            .background(TileGroupColor)
            .padding(8.dp),
        content = content,
    )
}

// A relay's tile: laid out like a config's - address, IP, ping, country - with
// a dot in place of the switch, since a relay is picked rather than switched on.
@Composable
private fun RelayCard(
    relay: SavedRelay,
    selected: Boolean,
    active: Boolean,
    onSelect: () -> Unit,
    onEdit: () -> Unit,
) {
    val context = LocalContext.current
    val scope = rememberCoroutineScope()
    val info = RelayPings[relay.id]
    val checking = RelayPings.isChecking(relay.id)
    val idle = SurfaceOutline.copy(alpha = 0.6f)
    Tile(
        modifier = Modifier.fillMaxWidth(),
        color = Surface,
        shape = RoundedCornerShape(18.dp),
        borderBrush = if (selected && active) Brush.linearGradient(BrandGradient) else Brush.linearGradient(listOf(idle, idle)),
    ) {
        Row(
            verticalAlignment = Alignment.CenterVertically,
            modifier = Modifier.fillMaxWidth().padding(horizontal = 14.dp, vertical = 12.dp),
        ) {
            Column(modifier = Modifier.weight(1f)) {
                TileHeading(
                    title = if (relay.prefix.isNotEmpty()) "${relay.address} · ${relay.prefix}.*" else relay.address,
                    ip = info?.ip ?: relay.ip ?: "—",
                    provider = relay.provider,
                )
                Spacer(Modifier.height(6.dp))
                Row(verticalAlignment = Alignment.CenterVertically) {
                    PingPill(
                        label = pingLabel(info, checking),
                        tone = relayPingTone(info, checking),
                        checking = checking,
                    ) { scope.launch { RelayPings.check(context, relay) } }
                    PlaceLabel(relay.countryCode, relay.country, relay.city, Modifier.padding(start = 8.dp))
                }
            }
            Spacer(Modifier.width(4.dp))
            IconButton(onClick = onEdit) {
                Image(
                    painter = painterResource(R.drawable.ic_settings_gear),
                    contentDescription = I18n.t("edit"),
                    colorFilter = ColorFilter.tint(TextSecondary),
                    modifier = Modifier.size(20.dp),
                )
            }
            RadioDot(selected = selected, onClick = onSelect)
        }
    }
}

@Composable
private fun RadioDot(selected: Boolean, onClick: () -> Unit) {
    Box(
        contentAlignment = Alignment.Center,
        modifier = Modifier
            .padding(start = 4.dp, end = 6.dp)
            .size(26.dp)
            .clip(CircleShape)
            .border(2.dp, if (selected) Primary else TextMuted, CircleShape)
            .clickable(role = Role.RadioButton, onClickLabel = I18n.t("relay_pick"), onClick = onClick),
    ) {
        if (selected) {
            Box(
                Modifier
                    .size(12.dp)
                    .clip(CircleShape)
                    .background(Brush.linearGradient(BrandGradient)),
            )
        }
    }
}

@Composable
private fun RelayDialog(
    relay: SavedRelay?,
    onDismiss: () -> Unit,
    onSave: (address: String, prefix: String) -> Boolean,
    onDelete: () -> Unit,
) {
    var address by remember { mutableStateOf(relay?.address.orEmpty()) }
    var prefix by remember { mutableStateOf(relay?.prefix.orEmpty()) }
    var bad by remember { mutableStateOf(false) }
    val fieldColors = OutlinedTextFieldDefaults.colors(
        focusedTextColor = TextPrimary,
        unfocusedTextColor = TextPrimary,
        focusedBorderColor = Primary,
        unfocusedBorderColor = TextSecondary.copy(alpha = 0.4f),
        cursorColor = Primary,
    )
    AlertDialog(
        onDismissRequest = onDismiss,
        shape = RoundedCornerShape(24.dp),
        title = {
            Text(
                I18n.t(if (relay != null) "relay_title" else "relay_new"),
                fontSize = 19.sp,
                fontWeight = FontWeight.SemiBold,
            )
        },
        text = {
            Column(verticalArrangement = Arrangement.spacedBy(10.dp)) {
                Text(I18n.t("relay_intro"), fontSize = 13.5.sp, lineHeight = 19.sp)
                OutlinedTextField(
                    value = address,
                    onValueChange = { address = it; bad = false },
                    placeholder = { Text("203.0.113.10:443", color = TextSecondary) },
                    singleLine = true,
                    isError = bad,
                    keyboardOptions = KeyboardOptions(keyboardType = KeyboardType.Uri),
                    colors = fieldColors,
                    modifier = Modifier.fillMaxWidth(),
                )
                if (bad) {
                    Text(I18n.t("relay_bad_address_or_prefix"), color = Danger, fontSize = 12.5.sp)
                }
                OutlinedTextField(
                    value = prefix,
                    onValueChange = { prefix = it; bad = false },
                    label = { Text(I18n.t("relay_prefix")) },
                    placeholder = { Text("msk", color = TextSecondary) },
                    singleLine = true,
                    keyboardOptions = KeyboardOptions(keyboardType = KeyboardType.Uri),
                    colors = fieldColors,
                    modifier = Modifier.fillMaxWidth(),
                )
                Text(I18n.t("relay_prefix_hint"), fontSize = 12.sp, lineHeight = 16.sp)
                Text(I18n.t("relay_install_hint"), fontSize = 12.5.sp)
                SelectionContainer {
                    Text(
                        RELAY_INSTALL_COMMAND,
                        color = TextPrimary,
                        fontSize = 11.sp,
                        lineHeight = 15.sp,
                        fontFamily = FontFamily.Monospace,
                        modifier = Modifier
                            .fillMaxWidth()
                            .clip(RoundedCornerShape(10.dp))
                            .background(Surface)
                            .padding(horizontal = 10.dp, vertical = 8.dp),
                    )
                }
                if (relay != null) {
                    TextButton(onClick = onDelete, contentPadding = PaddingValues(0.dp)) {
                        Text(I18n.t("delete"), color = Danger)
                    }
                }
            }
        },
        confirmButton = {
            TextButton(onClick = { if (!onSave(address, prefix)) bad = true }) {
                Text(I18n.t("save"), color = Primary)
            }
        },
        dismissButton = {
            TextButton(onClick = onDismiss) { Text(I18n.t("cancel")) }
        },
        containerColor = SurfaceHigh,
        titleContentColor = TextPrimary,
        textContentColor = TextSecondary,
    )
}

private const val RELAY_INSTALL_COMMAND =
    "curl -fsSL https://raw.githubusercontent.com/klion-gh/phantom/main/scripts/install-relay.sh | sh"

private const val HEADER_SMART_WARNING = "header:smart-warning"
private const val HEADER_AUTO = "header:auto"
private const val HEADER_RELAYS = "header:relays"
private const val HEADER_CONFIGS = "header:configs"
private val HEADER_KEYS = setOf(HEADER_SMART_WARNING, HEADER_AUTO, HEADER_RELAYS, HEADER_CONFIGS)

/** One config tile's slice of the configs block: the block's faint panel,
 * drawn tile by tile so the configs can stay items of the page's one list,
 * rounded at the block's top and bottom ends. */
@Composable
private fun ConfigGroupSegment(
    first: Boolean,
    last: Boolean,
    modifier: Modifier = Modifier,
    content: @Composable () -> Unit,
) {
    val r = 24.dp
    val shape = RoundedCornerShape(
        topStart = if (first) r else 0.dp,
        topEnd = if (first) r else 0.dp,
        bottomStart = if (last) r else 0.dp,
        bottomEnd = if (last) r else 0.dp,
    )
    Box(
        modifier = modifier
            .fillMaxWidth()
            .background(TileGroupColor, shape)
            .padding(start = 8.dp, end = 8.dp, top = if (first) 8.dp else 4.dp, bottom = if (last) 8.dp else 4.dp),
    ) { content() }
}

private val TileGroupColor: Color get() = Surface.copy(alpha = 0.45f)

@OptIn(ExperimentalFoundationApi::class)
@Composable
private fun ConfigsPage(
    status: ConnectionStatus,
    message: String,
    activeConfigId: String?,
    configs: List<SavedConfig>,
    autoEnabled: Boolean,
    onToggleAuto: (Boolean) -> Unit,
    onToggle: (SavedConfig) -> Unit,
    onEditConfig: (SavedConfig) -> Unit,
    onAddConfig: () -> Unit,
    onMoveConfig: (Int, Int) -> Unit,
    onMoveConfigDone: () -> Unit,
    onSetupServer: () -> Unit,
) {
    val listState = rememberLazyListState()
    val reorderScope = rememberCoroutineScope()
    val currentOnMove by rememberUpdatedState(onMoveConfig)
    // The configs follow the page's header items in the one list (see below):
    // their list index minus however many of those there are is their place.
    val currentHeaderItems by rememberUpdatedState(
        when {
            configs.isEmpty() -> 2
            RoutingStore.smartEnabled && !autoEnabled -> 4
            else -> 3
        },
    )
    val reorder = remember(listState) {
        ReorderState(listState, reorderScope, isMovable = { it !in HEADER_KEYS }) { from, to ->
            currentOnMove(from - currentHeaderItems, to - currentHeaderItems)
        }
    }
    val haptics = LocalHapticFeedback.current

    // Умный VPN never makes a config the whole-device VPN - it only ever
    // carries the listed sites through whichever one it picked. Showing that
    // config as "on" here would say the opposite: this page is specifically
    // about whole-device connections, and a toggle lit up on it means "your
    // whole device is going through this server", which isn't what's actually
    // happening. Auto is different - it genuinely is a whole-device
    // connection, just with the server picked automatically - so its config
    // is shown truthfully as on, only made non-interactive below.
    val smartDriving = RoutingStore.smartEnabled && !autoEnabled

    Column(modifier = Modifier.fillMaxSize()) {
        // Shown only when the Keystore refused to initialise and configs - which
        // hold the PSK and the server address - ended up in plain storage. It used
        // to happen silently; see ConfigStore.storageIsPlaintext.
        if (ConfigStore.storageIsPlaintext) {
            Spacer(modifier = Modifier.height(10.dp))
            Text(
                text = I18n.t("insecure_storage"),
                color = Danger,
                fontSize = 12.sp,
                modifier = Modifier.fillMaxWidth(),
            )
        }

        Spacer(modifier = Modifier.height(10.dp))

        run {
            // The whole page is one list: the mode tiles at the top move up
            // with the relays and configs below them rather than staying
            // pinned, so a long list gets the full height. The configs come
            // after the header items, which reordering maps back out (see
            // currentHeaderItems).
            LazyColumn(
                state = listState,
                modifier = Modifier.weight(1f).fillMaxWidth(),
                contentPadding = PaddingValues(top = 10.dp, bottom = IslandClearance),
            ) {
                // Explained before the tile it's about, not after - the user
                // should know why "Выбирать лучшую" is dimmed before they
                // reach it, not discover it's inert by tapping first.
                if (smartDriving && configs.isNotEmpty()) {
                    item(key = HEADER_SMART_WARNING) {
                        Text(
                            I18n.t("smart_vpn_configs_warning"),
                            color = Accent,
                            fontSize = 12.5.sp,
                            lineHeight = 17.sp,
                            modifier = Modifier.fillMaxWidth().padding(bottom = 14.dp),
                        )
                    }
                }

                // Whole-device routing with the server picked automatically.
                // Sits above the config tiles because it takes precedence over
                // them: while it's on, the per-config switches below are what
                // it drives, not what the user drives. Mutually exclusive with
                // Умный VPN, the same way Умный VPN's own switch already goes
                // inert while this is on (see SmartVpnHeaderTile's `overridden`
                // param) - each mode expresses a different idea of what the
                // tunnel is for, so only one gets to hold it at a time.
                if (configs.isNotEmpty()) {
                    item(key = HEADER_AUTO) {
                        InactiveOverlay(inactive = smartDriving) {
                            BestConnectButton(
                                enabled = autoEnabled && !smartDriving,
                                connected = status == ConnectionStatus.CONNECTED,
                                onToggle = onToggleAuto,
                            )
                        }
                    }
                }

                // Not under any overlay: the relay applies to every mode alike
                // - a config, "Выбирать лучшую" and Умный VPN all connect
                // through it.
                item(key = HEADER_RELAYS) {
                    Column(modifier = Modifier.padding(bottom = 12.dp)) { RelaysSection() }
                }

                // Connecting a config here means "make this the whole-device
                // VPN" - exactly what "Выбирать лучшую" or "Умный VPN" already
                // have the one shared tunnel doing, for a different reason,
                // whenever either is on. Without the overlay, the config that
                // mode is currently using shows up here as manually toggled on
                // too (there's only one tunnel to reflect), and switching it
                // off from here kills whatever mode was actually driving it.
                // Adding a config is unaffected: it doesn't touch the tunnel,
                // so the + in the header above stays outside the overlay.
                // The block's title rides at the top of its panel, the same
                // place "Ретрансляторы" has in theirs.
                item(key = HEADER_CONFIGS) {
                    ConfigGroupSegment(first = true, last = configs.isEmpty()) {
                        // Its + adds a config, as the relays block's adds a relay.
                        Row(verticalAlignment = Alignment.CenterVertically, modifier = Modifier.fillMaxWidth()) {
                            Text(
                                I18n.t("configs"),
                                color = TextMuted,
                                fontSize = 12.5.sp,
                                fontWeight = FontWeight.SemiBold,
                                modifier = Modifier.weight(1f).padding(start = 10.dp),
                            )
                            AddConfigButton(onPaste = onAddConfig, onServer = onSetupServer)
                        }
                    }
                }

                itemsIndexed(configs, key = { _, c -> c.id }) { index, config ->
                    val dragging = reorder.draggingKey == config.id
                    ConfigGroupSegment(
                        first = false,
                        last = index == configs.lastIndex,
                        modifier = if (dragging) Modifier.zIndex(1f) else Modifier.animateItemPlacement(),
                    ) {
                        InactiveOverlay(inactive = autoEnabled || RoutingStore.smartEnabled) {
                            val cardStatus = when {
                                smartDriving -> ConnectionStatus.IDLE
                                activeConfigId == config.id -> status
                                else -> ConnectionStatus.IDLE
                            }
                            // Long-press lifts the tile, dragging moves it past its
                            // neighbours (see ReorderState); the order is saved on
                            // release. Editing moved to the tile's gear.
                            ConfigInfoCard(
                                config = config,
                                status = cardStatus,
                                onToggle = { onToggle(config) },
                                onEdit = { onEditConfig(config) },
                                dragging = dragging,
                                modifier = Modifier
                                    .then(
                                        if (dragging) {
                                            Modifier.graphicsLayer {
                                                translationY = reorder.translationFor(config.id)
                                                scaleX = 1.02f
                                                scaleY = 1.02f
                                            }
                                        } else {
                                            Modifier
                                        },
                                    )
                                    .pointerInput(config.id) {
                                        detectDragGesturesAfterLongPress(
                                            onDragStart = {
                                                haptics.performHapticFeedback(HapticFeedbackType.LongPress)
                                                reorder.start(config.id)
                                            },
                                            onDrag = { change, amount ->
                                                change.consume()
                                                reorder.drag(amount.y)
                                            },
                                            onDragEnd = {
                                                reorder.end()
                                                onMoveConfigDone()
                                            },
                                            onDragCancel = {
                                                reorder.end()
                                                onMoveConfigDone()
                                            },
                                        )
                                    },
                            )
                        }
                    }
                }
                if (configs.isEmpty()) {
                    item(key = "empty") {
                        EmptyState(
                            modifier = Modifier.fillMaxWidth().padding(top = 32.dp),
                            title = I18n.t("no_configs"),
                            hint = I18n.t("no_configs_hint"),
                        )
                    }
                }
            }

            if (status == ConnectionStatus.ERROR && message.isNotBlank()) {
                Spacer(modifier = Modifier.height(12.dp))
                val bannerShape = RoundedCornerShape(12.dp)
                Text(
                    text = message,
                    color = Danger,
                    fontSize = 13.5.sp,
                    modifier = Modifier
                        .fillMaxWidth()
                        .clip(bannerShape)
                        .background(Danger.copy(alpha = 0.12f))
                        .border(1.dp, Danger.copy(alpha = 0.3f), bannerShape)
                        .padding(horizontal = 14.dp, vertical = 10.dp),
                )
            }
        }
    }
}

// A ringed circle with an icon, a title and a hint - matches the Windows
// client's .empty-state exactly (see style.css).
@Composable
private fun EmptyState(modifier: Modifier = Modifier, title: String, hint: String) {
    Column(
        modifier = modifier.padding(horizontal = 48.dp),
        horizontalAlignment = Alignment.CenterHorizontally,
        verticalArrangement = Arrangement.Center,
    ) {
        Tile(
            modifier = Modifier.size(96.dp),
            color = Surface,
            shape = CircleShape,
            borderColor = SurfaceOutline,
            contentAlignment = Alignment.Center,
        ) {
            Icon(Icons.Filled.Description, contentDescription = null, tint = TextMuted, modifier = Modifier.size(42.dp))
        }
        Spacer(modifier = Modifier.height(24.dp))
        Text(text = title, color = TextPrimary, fontSize = 20.sp, fontWeight = FontWeight.SemiBold)
        Spacer(modifier = Modifier.height(8.dp))
        Text(
            text = hint, color = TextSecondary, fontSize = 14.5.sp,
            textAlign = TextAlign.Center, lineHeight = 21.75.sp,
        )
    }
}

@Composable
private fun ResourcesPage(
    resources: List<PingResource>,
    pingEnabled: Boolean,
    onAdd: () -> Unit,
    onDelete: (String) -> Unit,
) {
    val title: @Composable () -> Unit = {
        Column {
        Row(verticalAlignment = Alignment.CenterVertically, modifier = Modifier.fillMaxWidth()) {
            Text(
                I18n.t("resources"),
                color = TextSecondary,
                fontSize = 13.sp,
                fontWeight = FontWeight.SemiBold,
                modifier = Modifier.weight(1f),
            )
            IconButton(onClick = onAdd) {
                Text("+", fontSize = 22.sp, color = TextSecondary)
            }
        }

        Spacer(modifier = Modifier.height(10.dp))
        }
    }

    Column(modifier = Modifier.fillMaxSize()) {
        if (resources.isEmpty()) title()
        if (resources.isNotEmpty()) {
            LazyColumn(
                modifier = Modifier.weight(1f),
                verticalArrangement = Arrangement.spacedBy(14.dp),
                contentPadding = PaddingValues(bottom = IslandClearance),
            ) {
                // The title scrolls with the list - no fixed line above it.
                item(key = "resources-title") { title() }
                items(resources, key = { it.id }) { resource ->
                    ResourceCard(
                        resource = resource,
                        pingEnabled = pingEnabled,
                        onDelete = { onDelete(resource.id) },
                    )
                }
            }
        } else {
            EmptyState(
                modifier = Modifier.weight(1f).fillMaxWidth(),
                title = I18n.t("no_resources"),
                hint = I18n.t("no_resources_hint"),
            )
        }
    }
}

@Composable
private fun AddResourceDialog(
    onDismiss: () -> Unit,
    onSave: (String, String) -> Unit,
) {
    var name by remember { mutableStateOf("") }
    var url by remember { mutableStateOf("") }

    val fieldColors = OutlinedTextFieldDefaults.colors(
        focusedTextColor = TextPrimary,
        unfocusedTextColor = TextPrimary,
        focusedBorderColor = Primary,
        unfocusedBorderColor = TextSecondary.copy(alpha = 0.4f),
        cursorColor = Primary,
    )

    AlertDialog(
        onDismissRequest = onDismiss,
        shape = RoundedCornerShape(24.dp),
        title = { Text(I18n.t("add_resource"), fontSize = 19.sp, fontWeight = FontWeight.SemiBold) },
        text = {
            Column(verticalArrangement = Arrangement.spacedBy(10.dp)) {
                OutlinedTextField(
                    value = name,
                    onValueChange = { name = it },
                    placeholder = { Text(I18n.t("resource_name_ph"), color = TextSecondary) },
                    singleLine = true,
                    colors = fieldColors,
                    modifier = Modifier.fillMaxWidth(),
                )
                OutlinedTextField(
                    value = url,
                    onValueChange = { url = it },
                    placeholder = { Text("example.com", color = TextSecondary) },
                    singleLine = true,
                    keyboardOptions = KeyboardOptions(keyboardType = KeyboardType.Uri),
                    colors = fieldColors,
                    modifier = Modifier.fillMaxWidth(),
                )
            }
        },
        confirmButton = {
            TextButton(onClick = {
                val trimmedName = name.trim()
                val trimmedUrl = url.trim()
                if (trimmedName.isBlank() || trimmedUrl.isBlank()) return@TextButton
                val fullUrl = if (trimmedUrl.startsWith("http://") || trimmedUrl.startsWith("https://")) {
                    trimmedUrl
                } else {
                    "https://$trimmedUrl"
                }
                onSave(trimmedName, fullUrl)
            }) { Text(I18n.t("add"), color = Primary) }
        },
        dismissButton = {
            TextButton(onClick = onDismiss) { Text(I18n.t("cancel")) }
        },
        containerColor = SurfaceHigh,
        titleContentColor = TextPrimary,
        textContentColor = TextSecondary,
    )
}

// Popup over Screen.MAIN rather than a screen of its own (see PhantomApp,
// which blurs MAIN out from behind this while it's open) - same "everything
// behind it blurs" language as AddResourceDialog, just with this screen's own
// header/back-button layout instead of AlertDialog's title/text/buttons slots,
// since the YAML field and delete action don't fit that shape.
@Composable
private fun ConfigDialog(
    yaml: String,
    isEditing: Boolean,
    onYamlChange: (String) -> Unit,
    onSave: () -> Unit,
    onDelete: () -> Unit,
    onDismiss: () -> Unit,
) {
    var showDeleteConfirm by remember { mutableStateOf(false) }
    val shape = RoundedCornerShape(24.dp)

    Dialog(onDismissRequest = onDismiss, properties = DialogProperties(usePlatformDefaultWidth = false)) {
        Column(
            modifier = Modifier
                .fillMaxWidth(0.94f)
                // Wraps its content instead of a fixed screen fraction - the
                // YAML field's own height is already fixed at 280dp, so there
                // is nothing that grows to fill a taller box, only empty space
                // below the save button if one is imposed anyway.
                .clip(shape)
                .background(SurfaceHigh)
                .border(1.dp, SurfaceOutline.copy(alpha = 0.6f), shape)
                .padding(20.dp)
                .verticalScroll(rememberScrollState()),
            verticalArrangement = Arrangement.spacedBy(14.dp),
        ) {
            Row(verticalAlignment = Alignment.CenterVertically) {
                IconButton(onClick = onDismiss) {
                    Image(
                        painter = painterResource(R.drawable.ic_back_arrow),
                        contentDescription = null,
                        colorFilter = ColorFilter.tint(TextPrimary),
                        modifier = Modifier.size(20.dp),
                    )
                }
                Text(
                    if (isEditing) I18n.t("edit_config_title") else I18n.t("add_config_title"),
                    color = TextPrimary,
                    fontSize = 20.sp,
                    fontWeight = FontWeight.SemiBold,
                )
            }

            Text(
                I18n.t("paste_yaml"),
                color = TextSecondary,
                fontSize = 13.sp,
            )

            OutlinedTextField(
                value = yaml,
                onValueChange = onYamlChange,
                placeholder = { Text("server: \"1.2.3.4:443\"\ndomain: \"your-domain.com\"\n...", color = TextSecondary) },
                keyboardOptions = KeyboardOptions(keyboardType = KeyboardType.Text),
                textStyle = androidx.compose.ui.text.TextStyle(fontFamily = FontFamily.Monospace, fontSize = 13.sp),
                colors = OutlinedTextFieldDefaults.colors(
                    focusedTextColor = TextPrimary,
                    unfocusedTextColor = TextPrimary,
                    focusedBorderColor = Primary,
                    unfocusedBorderColor = TextSecondary.copy(alpha = 0.4f),
                    cursorColor = Primary,
                ),
                modifier = Modifier
                    .fillMaxWidth()
                    .height(280.dp),
            )

            FingerprintPicker(yaml = yaml, onYamlChange = onYamlChange)

            // Matches the app's other primary affordances (GradientSwitch's
            // active track, the update progress fill) instead of the flat
            // Material button this used to be - a solid colour read as a
            // generic system control next to the gradient-accented tiles
            // everywhere else in the app.
            Box(
                modifier = Modifier
                    .fillMaxWidth()
                    .height(54.dp)
                    .clip(RoundedCornerShape(18.dp))
                    .background(Brush.linearGradient(BrandGradient))
                    .clickable(onClick = onSave),
                contentAlignment = Alignment.Center,
            ) {
                Text(I18n.t("save"), color = Color.White, fontSize = 16.sp, fontWeight = FontWeight.SemiBold)
            }

            if (isEditing) {
                TextButton(
                    onClick = { showDeleteConfirm = true },
                    modifier = Modifier.fillMaxWidth(),
                ) {
                    Text(I18n.t("delete_config"), color = Danger, fontSize = 14.sp, fontWeight = FontWeight.Medium)
                }
            }
        }
    }

    if (showDeleteConfirm) {
        AlertDialog(
            onDismissRequest = { showDeleteConfirm = false },
            shape = RoundedCornerShape(24.dp),
            title = { Text(I18n.t("delete_config_q"), fontSize = 19.sp, fontWeight = FontWeight.SemiBold) },
            text = { Text(I18n.t("delete_config_text"), fontSize = 15.sp, lineHeight = 22.5.sp) },
            confirmButton = {
                TextButton(onClick = {
                    showDeleteConfirm = false
                    onDelete()
                }) { Text(I18n.t("delete"), color = Danger) }
            },
            dismissButton = {
                TextButton(onClick = { showDeleteConfirm = false }) { Text(I18n.t("cancel")) }
            },
            containerColor = SurfaceHigh,
            titleContentColor = TextPrimary,
            textContentColor = TextSecondary,
        )
    }
}

@Composable
private fun SettingsScreen(
    onBack: () -> Unit,
    onViewLog: () -> Unit,
) {
    val context = LocalContext.current
    Column(modifier = Modifier.fillMaxSize()) {
        Row(
            verticalAlignment = Alignment.CenterVertically,
            modifier = Modifier.padding(start = 20.dp, top = 20.dp, end = 20.dp),
        ) {
            IconButton(onClick = onBack) {
                Image(
                    painter = painterResource(R.drawable.ic_back_arrow),
                    contentDescription = null,
                    colorFilter = ColorFilter.tint(TextPrimary),
                    modifier = Modifier.size(20.dp),
                )
            }
            Text(I18n.t("settings"), color = TextPrimary, fontSize = 20.sp, fontWeight = FontWeight.SemiBold)
        }

        // A single scrollable list, padded 20/8/20/32 (start/top/end/bottom) -
        // everything below the header lives in here.
        Column(
            modifier = Modifier
                .weight(1f)
                .verticalScroll(rememberScrollState())
                .padding(start = 20.dp, top = 8.dp, end = 20.dp, bottom = 32.dp),
        ) {
            // Opts into GitHub prereleases - see UpdateChecker.kt's two
            // endpoints. Flipping this re-runs the update check immediately on
            // the new channel (PhantomApp's LaunchedEffect is keyed on it), so
            // an available beta appears without waiting for a restart.
            Row(verticalAlignment = Alignment.CenterVertically) {
                Text(
                    I18n.t("beta_updates"),
                    color = TextPrimary,
                    fontSize = 15.sp,
                    fontWeight = FontWeight.Medium,
                    modifier = Modifier.weight(1f),
                )
                GradientSwitch(
                    checked = Appearance.betaUpdates,
                    onCheckedChange = { Appearance.setBetaUpdates(context, it) },
                )
            }
            Spacer(Modifier.height(6.dp))
            Text(
                I18n.t("beta_updates_hint"),
                color = TextSecondary,
                fontSize = 12.5.sp,
                lineHeight = 17.sp,
            )
            Spacer(Modifier.height(28.dp))

            // Language selector - reading I18n.lang here recomposes the whole
            // app (every screen goes through I18n.t) when it changes. Tiles
            // match the palette cards' visual language rather than the plain
            // text buttons used previously.
            SectionLabel(I18n.t("language"))
            Spacer(Modifier.height(14.dp))
            Row(horizontalArrangement = Arrangement.spacedBy(10.dp)) {
                LangTile("Русский", I18n.lang == Lang.RU, modifier = Modifier.weight(1f)) { setAppLanguage(context, Lang.RU) }
                LangTile("English", I18n.lang == Lang.EN, modifier = Modifier.weight(1f)) { setAppLanguage(context, Lang.EN) }
            }

            // Palette. Reading Appearance.palette repaints everything for the
            // same reason the language toggle does - every colour in Theme.kt
            // is a computed property over this state. Cards rather than
            // swatches: each is drawn in the colours of the palette it
            // represents (not the active one), an honest "what would this
            // look like" preview.
            Spacer(Modifier.height(28.dp))
            SectionLabel(I18n.t("palette"))
            Spacer(Modifier.height(14.dp))
            PaletteGrid(context)

            // Animated backdrop. Each row carries a live thumbnail actually
            // running that variant, not a static description - see
            // BackgroundThumbnail (AnimatedBackground.kt). 32px here, not the
            // page's ambient 28px, to set this section apart as a pair with
            // Палитра above it.
            Spacer(Modifier.height(32.dp))
            SectionLabel(I18n.t("background"))
            Spacer(Modifier.height(14.dp))
            BackgroundGrid(context)

            Spacer(Modifier.height(28.dp))
            LangTile(I18n.t("view_log"), selected = false, onClick = onViewLog)

            // Worth having somewhere visible: the app updates itself from
            // GitHub releases, so "which version am I actually running" is
            // the first thing anyone needs when an update does or doesn't
            // arrive. Comes from BuildConfig, so it is whatever the APK was
            // built as and cannot drift from it.
            Spacer(Modifier.height(16.dp))
            Text(
                text = "${I18n.t("version")} ${BuildConfig.VERSION_NAME}",
                color = TextSecondary,
                fontSize = 12.sp,
                modifier = Modifier.fillMaxWidth(),
                textAlign = TextAlign.Center,
            )
        }
    }
}

// Flutter's SliverGridDelegateWithMaxCrossAxisExtent(maxCrossAxisExtent: 200)
// picks columns = ceil(width / 200), stretching that many columns evenly to
// fill the row - not a lazy grid (only 6 items, and it lives inside the
// screen's own scrollable Column, where a nested lazy grid would fight it for
// scroll gestures), just chunked Rows sized off BoxWithConstraints.
@Composable
private fun PaletteGrid(context: android.content.Context) {
    BoxWithConstraints {
        val columns = kotlin.math.ceil(maxWidth.value / 200f).toInt().coerceAtLeast(1)
        Column(verticalArrangement = Arrangement.spacedBy(12.dp)) {
            Palette.entries.chunked(columns).forEach { rowPalettes ->
                Row(horizontalArrangement = Arrangement.spacedBy(12.dp)) {
                    rowPalettes.forEach { palette ->
                        PaletteCard(
                            palette = palette,
                            selected = Appearance.palette == palette,
                            onClick = { Appearance.setPalette(context, palette) },
                            modifier = Modifier.weight(1f),
                        )
                    }
                    // Pads an incomplete last row so its cards stay the same
                    // width as the full rows above instead of stretching wider.
                    repeat(columns - rowPalettes.size) { Spacer(modifier = Modifier.weight(1f)) }
                }
            }
        }
    }
}

// Drawn entirely in [palette]'s own colours, not the active theme's - every
// card is an honest preview of what selecting it looks like. Selection is a
// border colour + width change (1px outline -> 2px primary), animated so it
// reads as a response without changing the card's size.
@Composable
private fun PaletteCard(palette: Palette, selected: Boolean, onClick: () -> Unit, modifier: Modifier = Modifier) {
    val borderWidth by animateDpAsState(if (selected) 2.dp else 1.dp, animationSpec = tween(200), label = "paletteCardBorderWidth")
    val borderColor by animateColorAsState(if (selected) palette.primary else palette.surfaceOutline, animationSpec = tween(200), label = "paletteCardBorderColor")
    val shape = RoundedCornerShape(18.dp)
    Column(
        modifier = modifier
            .aspectRatio(1.55f)
            .clip(shape)
            .background(palette.surface)
            .border(borderWidth, borderColor, shape)
            .clickable(onClick = onClick)
            .padding(14.dp),
    ) {
        Row(horizontalArrangement = Arrangement.spacedBy(6.dp)) {
            Box(Modifier.size(16.dp).clip(CircleShape).background(palette.primary))
            Box(Modifier.size(16.dp).clip(CircleShape).background(palette.accent))
            Box(Modifier.size(16.dp).clip(CircleShape).background(palette.surfaceHigh))
        }
        Spacer(Modifier.weight(1f))
        Text(I18n.t(palette.nameKey), color = palette.textPrimary, fontSize = 15.sp, fontWeight = FontWeight.SemiBold)
        Spacer(Modifier.height(4.dp))
        Box(
            modifier = Modifier
                .fillMaxWidth()
                .height(6.dp)
                .clip(RoundedCornerShape(100.dp))
                .background(Brush.linearGradient(listOf(palette.primary, palette.accent))),
        )
    }
}

// Two per row (unlike the palette grid, not responsive to width - eight
// variants read better as a fixed 2-column block than a grid that reflows
// column count). The name sits directly on the live thumbnail rather than
// beside it, so each tile is the image - no description text, selection is
// the border alone, same as everywhere else in Settings now.
@Composable
private fun BackgroundGrid(context: android.content.Context) {
    Column(verticalArrangement = Arrangement.spacedBy(10.dp)) {
        BackgroundStyle.entries.toList().chunked(2).forEach { rowStyles ->
            Row(horizontalArrangement = Arrangement.spacedBy(10.dp)) {
                rowStyles.forEach { style ->
                    BackgroundTile(
                        style = style,
                        selected = Appearance.background == style,
                        onClick = { Appearance.setBackground(context, style) },
                        modifier = Modifier.weight(1f),
                    )
                }
                repeat(2 - rowStyles.size) { Spacer(modifier = Modifier.weight(1f)) }
            }
        }
    }
}

@Composable
private fun BackgroundTile(style: BackgroundStyle, selected: Boolean, onClick: () -> Unit, modifier: Modifier = Modifier) {
    val borderWidth by animateDpAsState(if (selected) 2.dp else 1.dp, animationSpec = tween(200), label = "bgTileBorderWidth")
    val borderColor by animateColorAsState(if (selected) Primary else SurfaceOutline, animationSpec = tween(200), label = "bgTileBorderColor")
    val shape = RoundedCornerShape(18.dp)
    Box(
        contentAlignment = Alignment.Center,
        modifier = modifier
            .aspectRatio(1.55f)
            .clip(shape)
            .border(borderWidth, borderColor, shape)
            .clickable(onClick = onClick),
    ) {
        BackgroundThumbnail(style = style, modifier = Modifier.matchParentSize())
        // A flat scrim, not a gradient - the name is centered, not anchored
        // to one edge, so it needs contrast behind it regardless of where a
        // given variant's brightest particles happen to land.
        Box(modifier = Modifier.matchParentSize().background(Color.Black.copy(alpha = 0.32f)))
        Text(
            I18n.t(style.labelKey),
            color = Color.White,
            fontSize = 14.sp,
            fontWeight = FontWeight.SemiBold,
        )
    }
}

// Section header: 13sp/600, +0.8sp tracking, muted - matches the Windows
// client's .settings-section-title exactly (see style.css).
@Composable
private fun SectionLabel(text: String) {
    Text(text, color = TextMuted, fontSize = 13.sp, fontWeight = FontWeight.SemiBold, letterSpacing = 0.8.sp)
}

// Same tile language as PaletteCard (18dp rounded, 1px/2px animated border,
// checkmark badge when selected) so the language switcher reads as part of
// the same design system rather than a leftover plain button pair.
@Composable
private fun LangTile(label: String, selected: Boolean, modifier: Modifier = Modifier, onClick: () -> Unit) {
    val borderWidth by animateDpAsState(if (selected) 2.dp else 1.dp, animationSpec = tween(200), label = "langTileBorderWidth")
    val borderColor by animateColorAsState(if (selected) Primary else SurfaceOutline, animationSpec = tween(200), label = "langTileBorderColor")
    val shape = RoundedCornerShape(18.dp)
    Tile(
        contentAlignment = Alignment.Center,
        modifier = modifier.height(52.dp).clickable(onClick = onClick),
        color = Surface,
        shape = shape,
        borderColor = borderColor,
        borderWidth = borderWidth,
    ) {
        Text(
            label,
            color = if (selected) TextPrimary else TextSecondary,
            fontSize = 14.sp,
            fontWeight = FontWeight.SemiBold,
            modifier = Modifier.padding(horizontal = 20.dp),
        )
    }
}

// setAppLanguage persists the choice and re-posts the persistent notification so
// its already-shown text/actions switch language immediately too, not just the
// Compose UI.
private fun setAppLanguage(context: android.content.Context, lang: Lang) {
    I18n.set(context, lang)
    context.startService(Intent(context, PhantomVpnService::class.java).apply {
        action = PhantomVpnService.ACTION_SHOW_STATUS
    })
}

// How much of the log the Лог screen shows: the newest part, which is what's
// being looked at. "Поделиться" sends the whole retained day as a file.
private const val LOG_VIEW_TAIL_CHARS = 300_000

@Composable
private fun LogScreen(onClose: () -> Unit) {
    val context = LocalContext.current
    val scope = rememberCoroutineScope()
    // Read off the main thread: a few hundred KB of file reads used to happen
    // inside composition, and the whole thing was then laid out as one Text.
    var lines by remember { mutableStateOf<List<String>>(emptyList()) }
    var sharing by remember { mutableStateOf(false) }
    val listState = rememberLazyListState()
    LaunchedEffect(Unit) {
        lines = withContext(Dispatchers.IO) { FileLog.readTail(LOG_VIEW_TAIL_CHARS).lines() }
        // Opens on the newest lines, which is where anything worth looking at is.
        if (lines.isNotEmpty()) listState.scrollToItem(lines.lastIndex)
    }

    Column(
        modifier = Modifier
            .fillMaxSize()
            .padding(20.dp),
        verticalArrangement = Arrangement.spacedBy(12.dp),
    ) {
        Row(verticalAlignment = Alignment.CenterVertically) {
            IconButton(onClick = onClose) {
                Image(
                    painter = painterResource(R.drawable.ic_back_arrow),
                    contentDescription = null,
                    colorFilter = ColorFilter.tint(TextPrimary),
                    modifier = Modifier.size(20.dp),
                )
            }
            Text(I18n.t("log_title", FileLog.path()), color = TextPrimary, fontSize = 15.sp)
        }

        // Lazy, one item per line: only what's on screen is ever laid out, so
        // the viewer stays responsive however much log there is.
        LazyColumn(
            state = listState,
            modifier = Modifier
                .weight(1f)
                .fillMaxWidth(),
        ) {
            items(lines) { line ->
                Text(
                    text = line,
                    color = TextSecondary,
                    fontFamily = FontFamily.Monospace,
                    fontSize = 11.sp,
                )
            }
        }

        // Same tile as the language switcher (see LangTile), stretched across
        // the screen. Its "selected" border doubles as the busy state while the
        // export file is being written.
        LangTile(
            label = I18n.t("share"),
            selected = sharing,
            modifier = Modifier.fillMaxWidth(),
        ) {
            if (sharing) return@LangTile
            sharing = true
            scope.launch {
                val file = withContext(Dispatchers.IO) {
                    runCatching { FileLog.exportForShare(context) }.getOrNull()
                }
                sharing = false
                if (file == null) return@launch
                // As an attachment, not intent text: a day of log is far past
                // the ~1 MB binder limit that text had to fit in.
                val uri = FileProvider.getUriForFile(context, "${context.packageName}.fileprovider", file)
                val shareIntent = Intent(Intent.ACTION_SEND).apply {
                    type = "text/plain"
                    putExtra(Intent.EXTRA_STREAM, uri)
                    putExtra(Intent.EXTRA_SUBJECT, file.name)
                    // ClipData as well as EXTRA_STREAM: the read grant only
                    // travels through the chooser to the picked app via ClipData.
                    clipData = ClipData.newRawUri(file.name, uri)
                    addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION)
                }
                context.startActivity(Intent.createChooser(shareIntent, I18n.t("share")))
            }
        }
    }
}
