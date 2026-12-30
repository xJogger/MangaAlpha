// INVARIANT(§6.8)

package io.github.xjogger.fakekomga115.shell

import android.Manifest
import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.content.ActivityNotFoundException
import android.content.ClipData
import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager
import android.os.Build
import android.os.Handler
import android.os.Looper
import android.widget.Toast
import androidx.core.content.ContextCompat
import io.github.xjogger.fakekomga115.i18n.AppStrings
import java.util.Locale
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.atomic.AtomicInteger

/**
 * Low-distraction notification & bilingual toast presenter for standard-edition WebView downloads.
 *
 * Uses silent `IMPORTANCE_LOW` channel [CHANNEL_ID], never requests `POST_NOTIFICATIONS` on
 * API 33+ (silently degrades to toasts), throttles progress to `<= 10 Hz` with guaranteed first
 * and final frames, and opens `SavedDownload.contentUri` via `ACTION_VIEW` +
 * `FLAG_GRANT_READ_URI_PERMISSION` (`FLAG_IMMUTABLE`) without ever exposing `file://` URIs.
 */
class DownloadNotificationPresenter @JvmOverloads constructor(
    context: Context,
    private val clockNanos: () -> Long = System::nanoTime,
    private val mainHandler: Handler = Handler(Looper.getMainLooper()),
    private val viewerChecker: ((Intent) -> Boolean)? = null,
) {
    private val appContext: Context = context.applicationContext ?: context
    private val notificationManager: NotificationManager? =
        appContext.getSystemService(NotificationManager::class.java)
    private val nextId = AtomicInteger(NOTIFICATION_ID_BASE)
    private val lastProgressNs = ConcurrentHashMap<Int, Long>()
    private val activeProgressIds = ConcurrentHashMap.newKeySet<Int>()

    fun nextDownloadId(): Int {
        val candidate = nextId.getAndIncrement()
        return if (candidate >= NOTIFICATION_ID_CEILING) {
            nextId.set(NOTIFICATION_ID_BASE)
            NOTIFICATION_ID_BASE
        } else {
            candidate
        }
    }

    fun canPostNotifications(): Boolean {
        val nm = notificationManager ?: return false
        if (!nm.areNotificationsEnabled()) return false
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
            val status = ContextCompat.checkSelfPermission(appContext, Manifest.permission.POST_NOTIFICATIONS)
            if (status != PackageManager.PERMISSION_GRANTED) return false
        }
        return true
    }

    fun onStart(downloadId: Int, displayLabel: String?) {
        val safeTitle = cleanTitle(displayLabel)
        if (!canPostNotifications()) {
            val msg = if (displayLabel.isNullOrBlank()) {
                AppStrings.tr("开始下载…")
            } else {
                AppStrings.trf("开始下载：%s", safeTitle)
            }
            showToast(msg, Toast.LENGTH_SHORT)
            return
        }
        activeProgressIds.add(downloadId)
        lastProgressNs.remove(downloadId)
        postNotification(
            downloadId,
            buildProgressNotification(safeTitle, AppStrings.tr("开始下载…"), max = 0, progress = 0, indeterminate = true),
        )
    }

    fun onProgress(downloadId: Int, displayLabel: String?, loadedBytes: Long, totalBytes: Long) {
        if (!canPostNotifications()) return
        val nowNs = clockNanos()
        val prevNs = lastProgressNs[downloadId]
        val isFinalFrame = totalBytes > 0L && loadedBytes >= totalBytes
        if (prevNs != null && !isFinalFrame && (nowNs - prevNs) < PROGRESS_MIN_INTERVAL_NS) return
        lastProgressNs[downloadId] = nowNs
        activeProgressIds.add(downloadId)

        val safeTitle = cleanTitle(displayLabel)
        val safeLoaded = loadedBytes.coerceAtLeast(0L)
        val notification = if (totalBytes > 0L) {
            val percent = ((safeLoaded * 100L) / totalBytes).coerceIn(0L, 100L).toInt()
            val text = AppStrings.trf(
                "正在下载：%1\$s / %2\$s (%3\$d%%)",
                formatBytes(safeLoaded),
                formatBytes(totalBytes),
                percent,
            )
            buildProgressNotification(safeTitle, text, max = 100, progress = percent, indeterminate = false)
        } else {
            val text = AppStrings.trf("正在下载：已接收 %s", formatBytes(safeLoaded))
            buildProgressNotification(safeTitle, text, max = 0, progress = 0, indeterminate = true)
        }
        postNotification(downloadId, notification)
    }

    fun onCompleted(downloadId: Int, saved: SavedDownload) {
        lastProgressNs.remove(downloadId)
        activeProgressIds.remove(downloadId)
        val toastText = AppStrings.trf("已保存到 Download/MangaAlpha/%s", saved.displayName)

        if (!canPostNotifications()) {
            cancelNotification(downloadId)
            showToast(toastText, Toast.LENGTH_LONG)
            return
        }
        val viewIntent = buildViewIntent(saved)
        val pendingIntent = if (viewIntent != null && hasExternalViewer(viewIntent)) {
            PendingIntent.getActivity(
                appContext,
                downloadId,
                viewIntent,
                PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE,
            )
        } else {
            null
        }
        val contentText = if (pendingIntent != null || saved.contentUri == null) {
            toastText
        } else {
            AppStrings.trf("已保存到 Download/MangaAlpha/%s（请在文件管理器中查看）", saved.displayName)
        }
        ensureChannel()
        val builder = Notification.Builder(appContext, CHANNEL_ID)
            .setSmallIcon(android.R.drawable.stat_sys_download_done)
            .setContentTitle(saved.displayName)
            .setContentText(contentText)
            .setAutoCancel(true)
            .setOngoing(false)
            .setOnlyAlertOnce(true)
        if (pendingIntent != null) builder.setContentIntent(pendingIntent)
        postNotification(downloadId, builder.build())
        showToast(toastText, Toast.LENGTH_LONG)
    }

    fun onFailed(downloadId: Int, error: Throwable) {
        lastProgressNs.remove(downloadId)
        activeProgressIds.remove(downloadId)
        cancelNotification(downloadId)
        showToast(formatFailureMessage(error), Toast.LENGTH_LONG)
    }

    fun onCancelled(downloadId: Int, notifyUser: Boolean = false) {
        lastProgressNs.remove(downloadId)
        activeProgressIds.remove(downloadId)
        cancelNotification(downloadId)
        if (notifyUser) showToast(AppStrings.tr("下载已取消"), Toast.LENGTH_SHORT)
    }

    fun cancelAllActive() {
        val ids = activeProgressIds.toList()
        activeProgressIds.clear()
        lastProgressNs.clear()
        for (id in ids) cancelNotification(id)
    }

    fun openSavedDownload(saved: SavedDownload): Boolean {
        val viewIntent = buildViewIntent(saved)
        if (viewIntent == null) {
            showToast(AppStrings.trf("已保存到 Download/MangaAlpha/%s", saved.displayName), Toast.LENGTH_LONG)
            return false
        }
        if (!hasExternalViewer(viewIntent)) {
            showNoViewerToast(saved.displayName)
            return false
        }
        return try {
            appContext.startActivity(viewIntent)
            true
        } catch (_: ActivityNotFoundException) {
            showNoViewerToast(saved.displayName)
            false
        } catch (_: SecurityException) {
            showNoViewerToast(saved.displayName)
            false
        }
    }

    fun showToast(message: String, duration: Int = Toast.LENGTH_LONG) {
        if (message.isBlank()) return
        runOnMain { runCatching { Toast.makeText(appContext, message, duration).show() } }
    }

    internal fun buildViewIntent(saved: SavedDownload): Intent? {
        val uri = saved.contentUri ?: return null
        if (!"content".equals(uri.scheme, ignoreCase = true)) return null
        val safeMime = saved.mimeType.substringBefore(';').trim().ifBlank { "*/*" }
        return Intent(Intent.ACTION_VIEW).apply {
            setDataAndType(uri, safeMime)
            clipData = ClipData.newUri(appContext.contentResolver, saved.displayName, uri)
            addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION or Intent.FLAG_ACTIVITY_NEW_TASK)
        }
    }

    private fun showNoViewerToast(displayName: String) {
        showToast(AppStrings.trf("未找到可打开此文件的应用，已保存到 Download/MangaAlpha/%s", displayName), Toast.LENGTH_LONG)
    }

    private fun hasExternalViewer(intent: Intent): Boolean {
        viewerChecker?.let { return it(intent) }
        val pm = appContext.packageManager ?: return false
        val resolved = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
            pm.queryIntentActivities(intent, PackageManager.ResolveInfoFlags.of(PackageManager.MATCH_DEFAULT_ONLY.toLong()))
        } else {
            @Suppress("DEPRECATION")
            pm.queryIntentActivities(intent, PackageManager.MATCH_DEFAULT_ONLY)
        }
        return resolved.any { it.activityInfo?.packageName != appContext.packageName }
    }

    private fun ensureChannel() {
        val nm = notificationManager ?: return
        val channel = NotificationChannel(CHANNEL_ID, AppStrings.tr("文件下载"), NotificationManager.IMPORTANCE_LOW).apply {
            setSound(null, null)
            enableVibration(false)
            setShowBadge(false)
        }
        runCatching { nm.createNotificationChannel(channel) }
    }

    private fun buildProgressNotification(
        title: String,
        text: String,
        max: Int,
        progress: Int,
        indeterminate: Boolean,
    ): Notification {
        ensureChannel()
        return Notification.Builder(appContext, CHANNEL_ID)
            .setSmallIcon(android.R.drawable.stat_sys_download)
            .setContentTitle(title)
            .setContentText(text)
            .setOngoing(true)
            .setOnlyAlertOnce(true)
            .setProgress(max, progress, indeterminate)
            .build()
    }

    private fun postNotification(downloadId: Int, notification: Notification) {
        runCatching { notificationManager?.notify(downloadId, notification) }
    }

    private fun cancelNotification(downloadId: Int) {
        runCatching { notificationManager?.cancel(downloadId) }
    }

    private fun formatFailureMessage(error: Throwable): String {
        if (error is DownloadHttpException) {
            val clean = DiagnosticsLog.sanitize(error.message)
            return clean.ifBlank { AppStrings.trf("下载失败（HTTP %d）", error.statusCode) }
        }
        if (error is TofuCertificateUntrustedException) {
            return AppStrings.tr("服务器证书尚未受信任，请重新连接后核对证书")
        }
        val detail = DiagnosticsLog.sanitize(error.message).ifBlank { AppStrings.tr("请检查网络连接后重试") }
        return AppStrings.trf("下载失败：%s", detail)
    }

    private fun cleanTitle(raw: String?): String =
        raw?.trim()?.takeIf { it.isNotEmpty() } ?: AppStrings.tr("正在下载文件")

    private fun runOnMain(block: () -> Unit) {
        if (Looper.myLooper() == Looper.getMainLooper()) block() else mainHandler.post(block)
    }

    companion object {
        const val CHANNEL_ID = "mangaalpha_downloads"
        const val PROGRESS_MIN_INTERVAL_NS = AppDownloadEngine.PROGRESS_MIN_INTERVAL_NS
        private const val NOTIFICATION_ID_BASE = 20_001
        private const val NOTIFICATION_ID_CEILING = 29_999

        internal fun formatBytes(bytes: Long): String {
            val safe = bytes.coerceAtLeast(0L)
            return when {
                safe < 1024L -> "$safe B"
                safe < 1024L * 1024L -> String.format(Locale.US, "%.1f KiB", safe / 1024.0)
                safe < 1024L * 1024L * 1024L -> String.format(Locale.US, "%.1f MiB", safe / (1024.0 * 1024.0))
                else -> String.format(Locale.US, "%.2f GiB", safe / (1024.0 * 1024.0 * 1024.0))
            }
        }
    }
}
