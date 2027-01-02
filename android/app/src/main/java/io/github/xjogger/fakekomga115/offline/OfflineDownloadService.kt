// INVARIANT(§6.12)

package io.github.xjogger.fakekomga115.offline

import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.app.Service
import android.content.Context
import android.content.Intent
import android.content.pm.ServiceInfo
import android.net.ConnectivityManager
import android.net.Network
import android.net.NetworkCapabilities
import android.net.NetworkRequest
import android.os.Build
import android.os.IBinder
import android.os.SystemClock
import androidx.core.app.NotificationCompat
import androidx.core.content.ContextCompat
import io.github.xjogger.fakekomga115.i18n.AppStrings
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.flow.collect
import kotlinx.coroutines.launch

/**
 * Foreground `dataSync` service keeping offline comic downloads alive across backgrounding
 * on Android 6.0 (API 23) through Android 15 (API 35).
 *
 * Enforces:
 * - Low-distraction notification updates throttled to `>= 400ms` (first + terminal frames always sent).
 * - API-version-guarded `NotificationChannel` (26+), `FOREGROUND_SERVICE_TYPE_DATA_SYNC` (29+),
 *   and Android 15 `onTimeout(startId, fgsType)` graceful pause (`FGS_TIMEOUT`) + `stopSelf()`.
 * - Live connectivity monitoring for Wi-Fi-only pause and automatic Wi-Fi resume.
 */
class OfflineDownloadService : Service() {
    private val serviceScope = CoroutineScope(SupervisorJob() + Dispatchers.Main.immediate)
    private var collectorJob: Job? = null
    private var networkCallback: ConnectivityManager.NetworkCallback? = null
    private var lastNotificationMs: Long = 0L
    private var foregroundStarted: Boolean = false
    private lateinit var manager: OfflineDownloadManager

    override fun onCreate() {
        super.onCreate()
        AppStrings.init(this)
        manager = OfflineDownloadManager.getInstance(this)
        ensureNotificationChannel()
        registerNetworkMonitor()
        collectorJob = serviceScope.launch {
            manager.queueState.collect { snapshot ->
                handleSnapshotUpdate(snapshot)
            }
        }
    }

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        AppStrings.init(this)
        when (intent?.action) {
            ACTION_PAUSE_ALL -> {
                manager.pauseAll(reason = OfflinePauseReason.USER)
                stopForegroundCompat(removeNotification = false)
                stopSelf(startId)
                return START_NOT_STICKY
            }
            ACTION_CANCEL_ALL -> {
                manager.pauseAll(reason = OfflinePauseReason.USER)
                stopForegroundCompat(removeNotification = true)
                stopSelf(startId)
                return START_NOT_STICKY
            }
            else -> {
                val snapshot = manager.queueState.value
                promoteToForeground(buildNotification(snapshot))
                lastNotificationMs = SystemClock.elapsedRealtime()
                if (!snapshot.isRunning && snapshot.queuedCount == 0 && snapshot.downloadingCount == 0) {
                    stopForegroundCompat(removeNotification = true)
                    stopSelf(startId)
                    return START_NOT_STICKY
                }
            }
        }
        return START_NOT_STICKY
    }

    /**
     * Android 15 (API 35) `dataSync` foreground service time-limit callback.
     * Gracefully pauses active downloads with [OfflinePauseReason.FGS_TIMEOUT] and stops cleanly.
     */
    override fun onTimeout(startId: Int, fgsType: Int) {
        handleFgsTimeout(startId)
    }

    internal fun handleFgsTimeout(startId: Int = -1) {
        manager.pauseForFgsTimeout()
        val pausedNotification = buildNotification(manager.queueState.value)
        notifyCompat(pausedNotification)
        stopForegroundCompat(removeNotification = false)
        if (startId >= 0) {
            stopSelf(startId)
        } else {
            stopSelf()
        }
    }

    override fun onBind(intent: Intent?): IBinder? = null

    override fun onDestroy() {
        unregisterNetworkMonitor()
        collectorJob?.cancel()
        serviceScope.cancel()
        super.onDestroy()
    }

    private fun handleSnapshotUpdate(snapshot: OfflineQueueSnapshot) {
        val isTerminal = !snapshot.isRunning && snapshot.queuedCount == 0 && snapshot.downloadingCount == 0
        val now = SystemClock.elapsedRealtime()
        if (!foregroundStarted && !isTerminal) {
            promoteToForeground(buildNotification(snapshot))
            lastNotificationMs = now
            return
        }
        if (isTerminal) {
            if (foregroundStarted) {
                if (snapshot.pausedCount > 0 || snapshot.failedCount > 0 || snapshot.completedCount > 0) {
                    notifyCompat(buildNotification(snapshot))
                }
                stopForegroundCompat(removeNotification = snapshot.pausedCount == 0 && snapshot.failedCount == 0)
            }
            stopSelf()
            return
        }
        if (lastNotificationMs == 0L || (now - lastNotificationMs) >= NOTIFICATION_THROTTLE_MS) {
            lastNotificationMs = now
            notifyCompat(buildNotification(snapshot))
        }
    }

    private fun promoteToForeground(notification: Notification) {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
            startForeground(
                NOTIFICATION_ID,
                notification,
                ServiceInfo.FOREGROUND_SERVICE_TYPE_DATA_SYNC,
            )
        } else {
            startForeground(NOTIFICATION_ID, notification)
        }
        foregroundStarted = true
    }

    private fun stopForegroundCompat(removeNotification: Boolean) {
        if (!foregroundStarted) return
        foregroundStarted = false
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.N) {
            stopForeground(if (removeNotification) STOP_FOREGROUND_REMOVE else STOP_FOREGROUND_DETACH)
        } else {
            @Suppress("DEPRECATION")
            stopForeground(removeNotification)
        }
    }

    private fun ensureNotificationChannel() {
        if (Build.VERSION.SDK_INT < Build.VERSION_CODES.O) return
        val nm = getSystemService(Context.NOTIFICATION_SERVICE) as? NotificationManager ?: return
        val channel = NotificationChannel(
            CHANNEL_ID,
            AppStrings.tr("漫画离线下载"),
            NotificationManager.IMPORTANCE_LOW,
        ).apply {
            setShowBadge(false)
            enableVibration(false)
            setSound(null, null)
        }
        nm.createNotificationChannel(channel)
    }

    private fun buildNotification(snapshot: OfflineQueueSnapshot): Notification {
        val active = snapshot.activeBook
        val ongoing = snapshot.isRunning || snapshot.downloadingCount > 0 || snapshot.queuedCount > 0
        val title = when {
            active != null -> AppStrings.trf("正在离线缓存：%s", active.bookTitle)
            snapshot.pausedCount > 0 -> AppStrings.tr("离线缓存已暂停")
            snapshot.failedCount > 0 -> AppStrings.tr("部分离线缓存失败")
            else -> AppStrings.tr("离线缓存已完成")
        }
        val contentText = when {
            active != null && active.totalPages > 0 ->
                AppStrings.trf(
                    "第 %1\$d / %2\$d 页 · 队列剩余 %3\$d 卷",
                    active.downloadedPages,
                    active.totalPages,
                    snapshot.queuedCount + snapshot.downloadingCount,
                )
            active != null -> AppStrings.tr("正在准备离线页面…")
            snapshot.pausedCount > 0 -> {
                val pausedBook = snapshot.books.firstOrNull { it.status == OfflineDownloadStatus.PAUSED }
                when (pausedBook?.pauseReason) {
                    OfflinePauseReason.WIFI_ONLY -> AppStrings.tr("已等待 Wi-Fi 网络后继续下载")
                    OfflinePauseReason.LOW_STORAGE -> AppStrings.tr("设备剩余存储空间不足，已暂停离线缓存")
                    OfflinePauseReason.FGS_TIMEOUT -> AppStrings.tr("后台下载时长达上限，已保存进度并暂停")
                    else -> AppStrings.trf("已暂停 %d 卷，可随时继续", snapshot.pausedCount)
                }
            }
            else -> AppStrings.trf("已缓存 %d 卷", snapshot.completedCount)
        }

        val builder = NotificationCompat.Builder(this, CHANNEL_ID)
            .setSmallIcon(android.R.drawable.stat_sys_download)
            .setContentTitle(title)
            .setContentText(contentText)
            .setOnlyAlertOnce(true)
            .setOngoing(ongoing)
            .setSilent(true)
            .setPriority(NotificationCompat.PRIORITY_LOW)

        if (ongoing && active != null) {
            if (active.totalPages > 0) {
                builder.setProgress(active.totalPages, active.downloadedPages.coerceIn(0, active.totalPages), false)
            } else {
                builder.setProgress(0, 0, true)
            }
        } else {
            builder.setSmallIcon(android.R.drawable.stat_sys_download_done)
            builder.setProgress(0, 0, false)
        }

        if (ongoing) {
            builder.addAction(
                0,
                AppStrings.tr("暂停"),
                buildServiceActionPendingIntent(ACTION_PAUSE_ALL, REQUEST_CODE_PAUSE),
            )
            builder.addAction(
                0,
                AppStrings.tr("取消"),
                buildServiceActionPendingIntent(ACTION_CANCEL_ALL, REQUEST_CODE_CANCEL),
            )
        }
        return builder.build()
    }

    private fun buildServiceActionPendingIntent(action: String, requestCode: Int): PendingIntent {
        val intent = Intent(this, OfflineDownloadService::class.java).setAction(action)
        return PendingIntent.getService(
            this,
            requestCode,
            intent,
            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE,
        )
    }

    private fun notifyCompat(notification: Notification) {
        val nm = getSystemService(Context.NOTIFICATION_SERVICE) as? NotificationManager ?: return
        runCatching { nm.notify(NOTIFICATION_ID, notification) }
    }

    private fun registerNetworkMonitor() {
        val cm = getSystemService(Context.CONNECTIVITY_SERVICE) as? ConnectivityManager ?: return
        val callback = object : ConnectivityManager.NetworkCallback() {
            override fun onAvailable(network: Network) {
                manager.onNetworkStateChanged(OfflineDownloadManager.queryNetworkState(applicationContext))
            }

            override fun onLost(network: Network) {
                manager.onNetworkStateChanged(OfflineDownloadManager.queryNetworkState(applicationContext))
            }

            override fun onCapabilitiesChanged(network: Network, networkCapabilities: NetworkCapabilities) {
                manager.onNetworkStateChanged(OfflineDownloadManager.queryNetworkState(applicationContext))
            }
        }
        networkCallback = callback
        runCatching {
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.N) {
                cm.registerDefaultNetworkCallback(callback)
            } else {
                val request = NetworkRequest.Builder()
                    .addCapability(NetworkCapabilities.NET_CAPABILITY_INTERNET)
                    .build()
                cm.registerNetworkCallback(request, callback)
            }
        }
    }

    private fun unregisterNetworkMonitor() {
        val cb = networkCallback ?: return
        networkCallback = null
        val cm = getSystemService(Context.CONNECTIVITY_SERVICE) as? ConnectivityManager ?: return
        runCatching { cm.unregisterNetworkCallback(cb) }
    }

    companion object {
        const val CHANNEL_ID = "offline_comic_downloads"
        const val NOTIFICATION_ID = 4133
        const val ACTION_START = "io.github.xjogger.fakekomga115.offline.ACTION_START"
        const val ACTION_PAUSE_ALL = "io.github.xjogger.fakekomga115.offline.ACTION_PAUSE_ALL"
        const val ACTION_CANCEL_ALL = "io.github.xjogger.fakekomga115.offline.ACTION_CANCEL_ALL"
        const val NOTIFICATION_THROTTLE_MS = 400L
        private const val REQUEST_CODE_PAUSE = 41331
        private const val REQUEST_CODE_CANCEL = 41332

        @JvmStatic
        fun startIfNeeded(context: Context) {
            val appCtx = context.applicationContext ?: context
            val intent = Intent(appCtx, OfflineDownloadService::class.java).setAction(ACTION_START)
            runCatching {
                if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
                    ContextCompat.startForegroundService(appCtx, intent)
                } else {
                    appCtx.startService(intent)
                }
            }
        }
    }
}
