package onlinemenu.poc.p1

import android.content.Context
import android.net.ConnectivityManager
import android.net.LinkProperties
import android.net.Network
import android.net.NetworkCapabilities
import android.os.SystemClock
import java.net.Inet4Address

/**
 * Logs the TV's own network: when it goes down and comes back, its address, gateway and whether
 * Android could confirm internet access. P1.3: store networks reboot nightly (about 04:00), and the
 * log has to show what the TV saw. [back] is called (on NetWatch's callback thread) when a network with an
 * address and a gateway appears after none: the connections then retry within NETWORK_BACK_WINDOW_MS
 * instead of waiting out their backoff. Android's own internet check isn't waited for: a store network may
 * block Google's check while our server is reachable.
 */
class NetWatch(context: Context, private val log: (String) -> Unit, private val back: () -> Unit) {
    private val cm = context.getSystemService(ConnectivityManager::class.java)
    private var last: String? = null // the last state logged; the callbacks all run on one thread
    private var lostAt = 0L
    private var usable = true // false after "none at start" or a loss, until a usable network appears

    private val callback = object : ConnectivityManager.NetworkCallback() {
        override fun onLost(network: Network) {
            lostAt = SystemClock.elapsedRealtime()
            last = null
            usable = false
            log("Network: LOST")
        }

        override fun onCapabilitiesChanged(network: Network, caps: NetworkCapabilities) =
            report(caps, cm.getLinkProperties(network))

        override fun onLinkPropertiesChanged(network: Network, lp: LinkProperties) =
            report(cm.getNetworkCapabilities(network), lp)
    }

    fun start() {
        if (cm.activeNetwork == null) {
            usable = false
            log("Network: none at start")
        }
        cm.registerDefaultNetworkCallback(callback)
    }

    fun stop() {
        runCatching { cm.unregisterNetworkCallback(callback) }
    }

    /** Logs the network's state when it differs from the last one logged (signal changes alone don't count). */
    private fun report(caps: NetworkCapabilities?, lp: LinkProperties?) {
        if (caps == null || lp == null) return
        val transport = when {
            caps.hasTransport(NetworkCapabilities.TRANSPORT_WIFI) -> "Wi-Fi"
            caps.hasTransport(NetworkCapabilities.TRANSPORT_ETHERNET) -> "Ethernet"
            else -> "other"
        }
        val validated = if (caps.hasCapability(NetworkCapabilities.NET_CAPABILITY_VALIDATED)) "internet confirmed" else "internet NOT confirmed yet"
        val ip = lp.linkAddresses.filter { it.address is Inet4Address }.joinToString { "${it.address.hostAddress}/${it.prefixLength}" }.ifEmpty { "no IPv4 address" }
        val gateway = lp.routes.firstOrNull { it.isDefaultRoute && it.gateway is Inet4Address }?.gateway?.hostAddress ?: "none"
        if (!usable && ip != "no IPv4 address" && gateway != "none") {
            usable = true
            back()
        }
        val dns = lp.dnsServers.joinToString { it.hostAddress ?: "?" }
        val state = "$transport, $validated, IP $ip, gateway $gateway, DNS $dns"
        if (state == last) return
        last = state
        val signal = caps.signalStrength.takeIf { it != NetworkCapabilities.SIGNAL_STRENGTH_UNSPECIFIED }?.let { ", signal $it dBm" }.orEmpty()
        val back = if (lostAt != 0L) " (back after ${(SystemClock.elapsedRealtime() - lostAt) / 1000} s without a network)" else ""
        lostAt = 0
        log("Network: $state$signal$back")
    }
}
