// INVARIANT(§6.17)

package io.github.xjogger.fakekomga115.offline

import android.content.Context
import android.net.ConnectivityManager
import android.net.Network
import android.net.NetworkCapabilities
import android.net.NetworkRequest
import android.os.Build
import io.github.xjogger.fakekomga115.shell.CellularNetworkGuard

enum class OfflineNetworkState {
    DISCONNECTED,
    METERED,
    UNMETERED_WIFI,
}

/**
 * Process-wide on-demand connectivity monitor hook owned by [OfflineDownloadManager].
 * Registered only while bound scopes have active downloads or `WIFI_ONLY`/`NETWORK_LOST` paused
 * items, and unregistered immediately once the queue settles to avoid background wake leaks.
 */
internal interface OfflineNetworkMonitorHook {
    fun setMonitoring(active: Boolean)
}

internal object OfflineNetworkMonitor {
    fun createAndroidMonitor(
        appContext: Context,
        onStateChanged: (OfflineNetworkState) -> Unit,
    ): OfflineNetworkMonitorHook = AndroidProcessNetworkMonitor(appContext, onStateChanged)

    fun queryState(context: Context): OfflineNetworkState {
        val appCtx = context.applicationContext ?: context
        val cm = appCtx.getSystemService(Context.CONNECTIVITY_SERVICE) as? ConnectivityManager
            ?: return OfflineNetworkState.UNMETERED_WIFI
        val network = cm.activeNetwork ?: return OfflineNetworkState.DISCONNECTED
        val caps = cm.getNetworkCapabilities(network) ?: return OfflineNetworkState.DISCONNECTED
        val hasInternet = caps.hasCapability(NetworkCapabilities.NET_CAPABILITY_INTERNET)
        if (!hasInternet) return OfflineNetworkState.DISCONNECTED
        val isMetered = CellularNetworkGuard.isMetered(appCtx)
        return if (isMetered) OfflineNetworkState.METERED else OfflineNetworkState.UNMETERED_WIFI
    }

    private class AndroidProcessNetworkMonitor(
        private val appCtx: Context,
        private val onState: (OfflineNetworkState) -> Unit,
    ) : OfflineNetworkMonitorHook {
        private val lock = Any()
        private var registeredCallback: ConnectivityManager.NetworkCallback? = null

        override fun setMonitoring(active: Boolean) {
            val cm = appCtx.getSystemService(Context.CONNECTIVITY_SERVICE) as? ConnectivityManager ?: return
            synchronized(lock) {
                if (active) {
                    if (registeredCallback != null) return
                    val cb = object : ConnectivityManager.NetworkCallback() {
                        override fun onAvailable(network: Network) {
                            onState(queryState(appCtx))
                        }

                        override fun onLost(network: Network) {
                            onState(queryState(appCtx))
                        }

                        override fun onCapabilitiesChanged(network: Network, networkCapabilities: NetworkCapabilities) {
                            onState(queryState(appCtx))
                        }
                    }
                    val ok = runCatching {
                        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.N) {
                            cm.registerDefaultNetworkCallback(cb)
                        } else {
                            val request = NetworkRequest.Builder()
                                .addCapability(NetworkCapabilities.NET_CAPABILITY_INTERNET)
                                .build()
                            cm.registerNetworkCallback(request, cb)
                        }
                        true
                    }.getOrDefault(false)
                    if (ok) {
                        registeredCallback = cb
                    }
                } else {
                    val cb = registeredCallback ?: return
                    registeredCallback = null
                    runCatching { cm.unregisterNetworkCallback(cb) }
                }
            }
        }
    }
}
