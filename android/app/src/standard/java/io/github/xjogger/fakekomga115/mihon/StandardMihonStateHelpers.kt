// INVARIANT(§6.12, §6.17)
// SPDX-License-Identifier: Apache-2.0
package io.github.xjogger.fakekomga115.mihon

import android.app.Activity
import android.content.Context
import android.content.Intent
import io.github.xjogger.fakekomga115.EinkBookshelfActivity
import io.github.xjogger.fakekomga115.NativeReaderActivity
import io.github.xjogger.fakekomga115.ReaderService
import io.github.xjogger.fakekomga115.offline.OfflineBookManifest
import io.github.xjogger.fakekomga115.offline.OfflineScopeKey
import io.github.xjogger.fakekomga115.shell.AppBootstrapPrefs
import io.github.xjogger.fakekomga115.shell.PublicDownloadStore
import io.github.xjogger.fakekomga115.shell.ReaderPreferences
import io.github.xjogger.fakekomga115.shell.SavedDownload
import io.github.xjogger.fakekomga115.shell.ServerHttp
import io.github.xjogger.fakekomga115.shell.ServerOrigin
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import java.io.File
import java.net.Inet4Address
import java.net.NetworkInterface
import java.util.Locale

/**
 * Pure intent builders, LAN address discovery, E-Ink mode switch helper, and page-favorite
 * public-export helper extracted from [StandardMihonActivity] to keep the activity concise and
 * unit-testable.
 */
object StandardMihonLaunchHelpers {
    const val REQUEST_NATIVE_READER = 41301

    fun buildOnlineReaderIntent(
        context: Context,
        origin: ServerOrigin,
        isLocal: Boolean,
        userId: String,
        seriesId: String,
        bookId: String,
        page: Int = 0,
    ): Intent {
        val sessionKey = ReaderPreferences.Session(origin, isLocal).key
        return Intent(context, NativeReaderActivity::class.java)
            .putExtra("origin", origin.url)
            .putExtra("local", isLocal)
            .putExtra("sessionKey", sessionKey)
            .putExtra("seriesId", seriesId)
            .putExtra("bookId", bookId)
            .putExtra("page", page.coerceAtLeast(0))
            .putExtra("incognito", false)
            .putExtra("einkMode", false)
            .apply {
                if (userId.isNotBlank()) putExtra("userId", userId)
            }
    }

    /**
     * Builds the offline launch Intent for `NativeReaderActivity` with `offlineMode = true`
     * and `einkMode = false`, keeping on-device AI bubble magnifier, sticker overlay, free
     * loupe, and manga filters 100% functional in airplane mode (`MA-P03`).
     */
    fun buildOfflineReaderIntent(
        context: Context,
        scopeKey: OfflineScopeKey,
        manifest: OfflineBookManifest,
        explicitOrigin: ServerOrigin? = null,
    ): Intent {
        val resolvedOrigin = explicitOrigin
            ?: runCatching { ServerOrigin.parse(scopeKey.serverOrigin) }.getOrNull()
        val originUrl = resolvedOrigin?.url
            ?: if (scopeKey.isLocal) ServerHttp.LOOPBACK else scopeKey.serverOrigin
        val sessionKey = if (resolvedOrigin != null) {
            ReaderPreferences.Session(resolvedOrigin, scopeKey.isLocal).key
        } else {
            "offline:${scopeKey.scopeHash}"
        }
        return Intent(context, NativeReaderActivity::class.java)
            .putExtra("origin", originUrl)
            .putExtra("local", scopeKey.isLocal)
            .putExtra("sessionKey", sessionKey)
            .putExtra("offlineUserId", scopeKey.userId)
            .putExtra("offlineMode", true)
            .putExtra("seriesId", manifest.seriesId)
            .putExtra("bookId", manifest.bookId)
            .putExtra("page", manifest.resumePage)
            .putExtra("incognito", false)
            .putExtra("einkMode", false)
    }

    /**
     * Persists `einkMode = true` (preserving REMOTE or LOCAL underlying mode per `UD-04`) and
     * returns the Intent targeting [EinkBookshelfActivity].
     */
    fun prepareEinkSwitchIntent(context: Context): Intent {
        val prefs = AppBootstrapPrefs(context)
        if (prefs.mode() != AppBootstrapPrefs.Mode.UNSET) {
            prefs.setEinkMode(true)
        }
        if (prefs.mode() == AppBootstrapPrefs.Mode.LOCAL) {
            runCatching { context.startForegroundService(Intent(context, ReaderService::class.java)) }
        }
        return Intent(context, EinkBookshelfActivity::class.java)
            .addFlags(Intent.FLAG_ACTIVITY_CLEAR_TOP or Intent.FLAG_ACTIVITY_SINGLE_TOP)
    }

    fun launchEinkModeAndFinish(activity: Activity) {
        val intent = prepareEinkSwitchIntent(activity)
        activity.startActivity(intent)
        activity.finish()
    }

    fun discoverLanUrls(port: Int): List<String> {
        if (port !in 1024..65535) return emptyList()
        val urls = LinkedHashSet<String>()
        runCatching {
            val interfaces = NetworkInterface.getNetworkInterfaces() ?: return@runCatching
            while (interfaces.hasMoreElements()) {
                val nif = interfaces.nextElement()
                if (!nif.isUp || nif.isLoopback) continue
                val addrs = nif.inetAddresses
                while (addrs.hasMoreElements()) {
                    val addr = addrs.nextElement()
                    if (addr is Inet4Address && !addr.isLoopbackAddress && !addr.isLinkLocalAddress) {
                        addr.hostAddress?.let { ip -> urls.add("http://$ip:$port") }
                    }
                }
            }
        }
        return urls.toList()
    }

    suspend fun savePageFavoriteOriginal(
        context: Context,
        api: StandardMihonApi,
        item: MihonPageFavorite,
    ): SavedDownload {
        val (bytes, mime) = api.downloadSameOriginBytes(item.imageUrl)
        val ext = when (mime.lowercase(Locale.ROOT)) {
            "image/png" -> "png"
            "image/webp" -> "webp"
            "image/gif" -> "gif"
            else -> "jpg"
        }
        val cleanSeries = item.seriesTitle.replace(Regex("[/\\\\:*?\"<>|]"), "_").trim().take(40)
        val namePrefix = if (cleanSeries.isNotEmpty()) "${cleanSeries}-p${item.pageNumber}" else "page-${item.id}-p${item.pageNumber}"
        val fileName = "$namePrefix.$ext"
        val tmpFile = withContext(Dispatchers.IO) {
            File.createTempFile("pagefav-", ".$ext", context.cacheDir).apply { writeBytes(bytes) }
        }
        return try {
            PublicDownloadStore.saveFile(context, tmpFile, fileName, mime)
        } finally {
            runCatching { tmpFile.delete() }
        }
    }
}
