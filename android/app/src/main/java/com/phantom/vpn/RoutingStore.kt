package com.phantom.vpn

import android.content.Context
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import org.json.JSONArray

/**
 * One entry in the smart-VPN list: a site the user can't reach from where they
 * are, which should therefore be routed through the tunnel while everything
 * else keeps its normal path.
 *
 * [pattern] is whatever the user typed - a domain ("youtube.com", matching its
 * subdomains too), a literal IP, or a CIDR block. It is normalized on the Go
 * side (internal/routing), not here, so the two clients can't drift apart on
 * what an entry means.
 */
data class RoutedSite(val pattern: String)

/**
 * Everything the Маршрутизация section persists, as Compose state so the UI
 * reacts the moment any of it changes - the same mechanism [Appearance] and
 * [I18n] use.
 *
 * Kept in plain SharedPreferences rather than the encrypted store used for
 * configs: a list of sites the user wants unblocked is a preference, not a
 * credential, and the PSK/server address that *are* sensitive live in
 * ConfigStore.
 */
object RoutingStore {
    private const val PREFS = "phantom_settings"
    private const val SMART_ENABLED_KEY = "smart_vpn_enabled"
    private const val SITES_KEY = "smart_vpn_sites"
    private const val SMART_CONFIG_IDS_KEY = "smart_vpn_config_ids"
    private const val AUTO_ENABLED_KEY = "auto_config_enabled"
    private const val AUTO_CONFIG_IDS_KEY = "auto_config_ids"
    private const val APPS_KEY = "smart_vpn_apps"
    private const val AD_BLOCK_KEY = "youtube_adblock"
    private const val DOMESTIC_BYPASS_KEY = "domestic_bypass"
    private const val SPLIT_ENTRY_KEY = "split_entry_exit"
    // "Всё, кроме исключений" and its own lists - see [smartExclude].
    private const val SMART_EXCLUDE_KEY = "smart_vpn_exclude"
    private const val EXCLUDE_SITES_KEY = "smart_vpn_sites_exclude"
    private const val EXCLUDE_APPS_KEY = "smart_vpn_apps_exclude"

    /** A starting point, not a recommendation - trivially editable, and only
     *  ever used to seed the very first run so the list isn't an empty box
     *  with no hint of what belongs in it. */
    private val defaultSites = listOf(
        "youtube.com",
        "googlevideo.com", // YouTube's media hosts; without it video stalls
        "discord.com",
        "discordapp.com",
    )

    var smartEnabled by mutableStateOf(false)
        private set

    /**
     * What the lists mean: false (the default) - only the listed sites and
     * apps go through the VPN ("Только выбранное"); true - everything does
     * except them ("Всё, кроме исключений"). Each meaning keeps its own
     * lists, so switching back and forth loses nothing; [sites] and [apps]
     * are the lists of the meaning chosen now.
     */
    var smartExclude by mutableStateOf(false)
        private set

    private var includeSites by mutableStateOf<List<RoutedSite>>(emptyList())
    private var excludeSites by mutableStateOf<List<RoutedSite>>(emptyList())

    val sites: List<RoutedSite> get() = if (smartExclude) excludeSites else includeSites

    /** Configs the user picked for smart mode to choose between. */
    var smartConfigIds by mutableStateOf<Set<String>>(emptySet())
        private set

    /** "Автоматически" on the Конфигурации page: whole-device traffic, with
     *  the server picked (and re-picked) automatically. Outranks smart mode -
     *  see the doc on [autoEnabled]'s use in MainActivity. */
    var autoEnabled by mutableStateOf(false)
        private set

    var autoConfigIds by mutableStateOf<Set<String>>(emptySet())
        private set

    /** "Приложения под обход": package names whose every connection goes
     *  through the tunnel in smart mode - see [AppRouting]. */
    private var includeApps by mutableStateOf<Set<String>>(emptySet())

    /** "Приложения мимо VPN" (with [smartExclude]): left out of the VPN
     *  altogether - see PhantomVpnService's addDisallowedApplication. */
    private var excludeApps by mutableStateOf<Set<String>>(emptySet())

    val apps: Set<String> get() = if (smartExclude) excludeApps else includeApps

    /** Packages to leave out of the VPN interface: the exclusion list while
     *  Умный VPN excludes and drives the tunnel, nothing otherwise. */
    fun disallowedApps(): Set<String> =
        if (smartEnabled && !autoEnabled && smartExclude) excludeApps else emptySet()

    /** "Блокировать рекламу YouTube" - internal/routing/adblock.go. */
    var adBlock by mutableStateOf(false)
        private set

    /** "Российские сайты мимо VPN" - internal/routing/domestic.go. On by default. */
    var domesticBypass by mutableStateOf(true)
        private set

    /** "Разделять вход и выход" - internal/chain. On by default: the chosen
     *  config is what sites see, another of the user's configs is where the
     *  device connects. */
    var splitEntry by mutableStateOf(true)
        private set

    /** The entry server's domain while a split tunnel is up, "" otherwise. */
    var activeEntry by mutableStateOf("")

    /**
     * True once the routed-sites list has changed since the tunnel was last
     * (re)connected. Editing the list already reaches brand-new connections
     * right away - [applyToTunnel] swaps the live decision, no reconnect
     * needed - but a browser tab already open to a site before it was added
     * is very likely sitting on a warm connection dialed under the old list,
     * and nothing re-evaluates an established connection's routing on its
     * own. This is what drives the "Применить" prompt that offers to force
     * one (see [RoutingController.reconnectActive]).
     *
     * Not persisted: it only ever describes whether the *currently running*
     * tunnel is stale relative to the list, which has no meaning across a
     * process restart - a fresh connect always starts from the latest list.
     */
    var sitesDirty by mutableStateOf(false)
        private set

    fun markSitesDirty() { sitesDirty = true }

    fun clearSitesDirty() { sitesDirty = false }

    fun load(context: Context) {
        val p = context.getSharedPreferences(PREFS, Context.MODE_PRIVATE)
        smartEnabled = p.getBoolean(SMART_ENABLED_KEY, false)
        autoEnabled = p.getBoolean(AUTO_ENABLED_KEY, false)
        smartExclude = false // the include list is loaded and upgraded first
        includeSites = decodeList(p.getString(SITES_KEY, null))
            ?.map { RoutedSite(it) }
            ?: defaultSites.map { RoutedSite(it) }.also { saveSites(context, it) }
        // Catalogue services already on the list get the domains they gained
        // since (Discord's discord.media and address ranges, for one) - once,
        // saved back.
        val upgraded = runCatching { mobile.Mobile.upgradeSites(includeSites.joinToString("\n") { it.pattern }) }.getOrNull()
        if (!upgraded.isNullOrEmpty()) {
            saveSites(context, upgraded.split("\n").filter { it.isNotBlank() }.map { RoutedSite(it) })
        }
        excludeSites = decodeList(p.getString(EXCLUDE_SITES_KEY, null))?.map { RoutedSite(it) } ?: emptyList()
        excludeApps = decodeList(p.getString(EXCLUDE_APPS_KEY, null))?.toSet() ?: emptySet()
        smartExclude = p.getBoolean(SMART_EXCLUDE_KEY, false)
        smartConfigIds = decodeList(p.getString(SMART_CONFIG_IDS_KEY, null))?.toSet() ?: emptySet()
        autoConfigIds = decodeList(p.getString(AUTO_CONFIG_IDS_KEY, null))?.toSet() ?: emptySet()
        includeApps = decodeList(p.getString(APPS_KEY, null))?.toSet() ?: emptySet()
        adBlock = p.getBoolean(AD_BLOCK_KEY, false)
        domesticBypass = p.getBoolean(DOMESTIC_BYPASS_KEY, true)
        splitEntry = p.getBoolean(SPLIT_ENTRY_KEY, true)
    }

    fun toggleApp(context: Context, packageName: String) {
        val next = apps.toMutableSet().apply { if (!add(packageName)) remove(packageName) }
        if (smartExclude) {
            excludeApps = next
            prefs(context).edit().putString(EXCLUDE_APPS_KEY, encodeList(next)).apply()
        } else {
            includeApps = next
            prefs(context).edit().putString(APPS_KEY, encodeList(next)).apply()
        }
    }

    fun setSmartExclude(context: Context, value: Boolean) {
        smartExclude = value
        prefs(context).edit().putBoolean(SMART_EXCLUDE_KEY, value).apply()
    }

    fun setAdBlock(context: Context, value: Boolean) {
        adBlock = value
        prefs(context).edit().putBoolean(AD_BLOCK_KEY, value).apply()
    }

    fun setDomesticBypass(context: Context, value: Boolean) {
        domesticBypass = value
        prefs(context).edit().putBoolean(DOMESTIC_BYPASS_KEY, value).apply()
    }

    fun setSplitEntry(context: Context, value: Boolean) {
        splitEntry = value
        prefs(context).edit().putBoolean(SPLIT_ENTRY_KEY, value).apply()
    }

    /** The configs a connect to [exitId] may enter through, as
     *  mobile.SetChainEntries wants them - "" with the split off. */
    fun chainEntries(context: Context, exitId: String): String {
        if (!splitEntry) return ""
        return ConfigStore.loadAll(context)
            .filter { it.id != exitId }
            .joinToString("\n---\n") { it.yaml.trim() }
    }

    fun setSmartEnabled(context: Context, value: Boolean) {
        smartEnabled = value
        prefs(context).edit().putBoolean(SMART_ENABLED_KEY, value).apply()
    }

    fun setAutoEnabled(context: Context, value: Boolean) {
        autoEnabled = value
        prefs(context).edit().putBoolean(AUTO_ENABLED_KEY, value).apply()
    }

    fun addSite(context: Context, pattern: String) {
        val cleaned = pattern.trim()
        if (cleaned.isEmpty()) return
        // Compared case-insensitively because the Go side lowercases anyway -
        // letting both "YouTube.com" and "youtube.com" sit in the list would
        // just be two rows that behave as one.
        if (sites.any { it.pattern.equals(cleaned, ignoreCase = true) }) return
        saveSites(context, sites + RoutedSite(cleaned))
    }

    fun removeSite(context: Context, pattern: String) {
        saveSites(context, sites.filterNot { it.pattern == pattern })
    }

    /**
     * Whether every domain a catalogue entry needs is already listed. All of
     * them, not any: a service whose media host is missing looks "on" in the
     * picker while still not working, which is worse than looking off.
     */
    fun hasAll(domains: List<String>): Boolean =
        domains.all { d -> sites.any { it.pattern.equals(d, ignoreCase = true) } }

    /**
     * Adds or removes a catalogue entry wholesale - one tap in the picker is
     * one service, however many domains that service actually needs.
     */
    fun togglePopular(context: Context, domains: List<String>) {
        if (hasAll(domains)) {
            val drop = domains.map { it.lowercase() }.toSet()
            saveSites(context, sites.filterNot { it.pattern.lowercase() in drop })
        } else {
            val existing = sites.map { it.pattern.lowercase() }.toSet()
            val additions = domains.filterNot { it.lowercase() in existing }.map { RoutedSite(it) }
            saveSites(context, sites + additions)
        }
    }

    fun toggleSmartConfig(context: Context, id: String) {
        val next = smartConfigIds.toMutableSet().apply { if (!add(id)) remove(id) }
        smartConfigIds = next
        prefs(context).edit().putString(SMART_CONFIG_IDS_KEY, encodeList(next)).apply()
    }

    fun toggleAutoConfig(context: Context, id: String) {
        val next = autoConfigIds.toMutableSet().apply { if (!add(id)) remove(id) }
        autoConfigIds = next
        prefs(context).edit().putString(AUTO_CONFIG_IDS_KEY, encodeList(next)).apply()
    }

    /** Drops a deleted config from both selections, so a stale id can't keep
     *  being offered to the selector after the config itself is gone. */
    fun forgetConfig(context: Context, id: String) {
        if (id in smartConfigIds) toggleSmartConfig(context, id)
        if (id in autoConfigIds) toggleAutoConfig(context, id)
    }

    /** The site list in the newline-separated form the Go side expects. */
    fun sitesPayload(): String = sites.joinToString("\n") { it.pattern }

    private fun saveSites(context: Context, value: List<RoutedSite>) {
        if (smartExclude) {
            excludeSites = value
            prefs(context).edit().putString(EXCLUDE_SITES_KEY, encodeList(value.map { it.pattern })).apply()
        } else {
            includeSites = value
            prefs(context).edit().putString(SITES_KEY, encodeList(value.map { it.pattern })).apply()
        }
    }

    private fun prefs(context: Context) = context.getSharedPreferences(PREFS, Context.MODE_PRIVATE)

    private fun encodeList(values: Collection<String>): String =
        JSONArray().also { arr -> values.forEach { arr.put(it) } }.toString()

    private fun decodeList(raw: String?): List<String>? {
        if (raw == null) return null
        return runCatching {
            val arr = JSONArray(raw)
            (0 until arr.length()).map { arr.getString(it) }
        }.getOrNull()
    }
}
