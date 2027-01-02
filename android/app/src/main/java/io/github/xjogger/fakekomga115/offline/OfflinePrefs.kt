// INVARIANT(§6.17)

package io.github.xjogger.fakekomga115.offline

import android.content.Context
import android.content.SharedPreferences
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow

/** User-configurable offline cache preferences shared across Standard and E-Ink editions. */
data class OfflineSettings(
    val qualityMode: OfflineQualityMode = OfflineQualityMode.ORIGINAL,
    val wifiOnly: Boolean = true,
    val minFreeStorageMb: Int = DEFAULT_MIN_FREE_STORAGE_MB,
    val autoDeleteCompleted: Boolean = false,
) {
    val minFreeStorageBytes: Long
        get() = minFreeStorageMb.coerceIn(MIN_STORAGE_FLOOR_MB, MAX_STORAGE_FLOOR_MB).toLong() * BYTES_PER_MIB

    fun sanitized(): OfflineSettings = copy(
        minFreeStorageMb = minFreeStorageMb.coerceIn(MIN_STORAGE_FLOOR_MB, MAX_STORAGE_FLOOR_MB),
    )

    companion object {
        const val DEFAULT_MIN_FREE_STORAGE_MB = 512
        const val MIN_STORAGE_FLOOR_MB = 128
        const val MAX_STORAGE_FLOOR_MB = 8192
        const val BYTES_PER_MIB = 1024L * 1024L
        val PRESET_STORAGE_FLOOR_OPTIONS_MB = listOf(256, 512, 1024, 2048)
    }
}

/** Last authenticated scope cached locally so airplane-mode cold start can enter the user's offline shelf. */
data class OfflineLastScopeRecord(
    val originUrl: String,
    val isLocal: Boolean,
    val userId: String,
    val username: String,
) {
    fun toScopeKey(): OfflineScopeKey = OfflineScopeKey.from(originUrl, userId, isLocal)
}

/**
 * SharedPreferences-backed storage for [OfflineSettings] and last-active offline scope identity.
 */
class OfflinePrefs(private val prefs: SharedPreferences) {
    constructor(context: Context) : this(
        (context.applicationContext ?: context).getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE),
    )

    private val _settingsFlow = MutableStateFlow(load())
    val settingsFlow: StateFlow<OfflineSettings> = _settingsFlow.asStateFlow()

    fun load(): OfflineSettings = OfflineSettings(
        qualityMode = OfflineQualityMode.fromName(prefs.getString(KEY_QUALITY_MODE, null)),
        wifiOnly = prefs.getBoolean(KEY_WIFI_ONLY, true),
        minFreeStorageMb = prefs.getInt(KEY_MIN_FREE_STORAGE_MB, OfflineSettings.DEFAULT_MIN_FREE_STORAGE_MB),
        autoDeleteCompleted = prefs.getBoolean(KEY_AUTO_DELETE_COMPLETED, false),
    ).sanitized()

    fun save(settings: OfflineSettings): OfflineSettings {
        val clean = settings.sanitized()
        prefs.edit()
            .putString(KEY_QUALITY_MODE, clean.qualityMode.name)
            .putBoolean(KEY_WIFI_ONLY, clean.wifiOnly)
            .putInt(KEY_MIN_FREE_STORAGE_MB, clean.minFreeStorageMb)
            .putBoolean(KEY_AUTO_DELETE_COMPLETED, clean.autoDeleteCompleted)
            .apply()
        _settingsFlow.value = clean
        return clean
    }

    fun update(transform: (OfflineSettings) -> OfflineSettings): OfflineSettings =
        save(transform(load()))

    fun saveLastScope(originUrl: String, isLocal: Boolean, userId: String, username: String) {
        val cleanOrigin = originUrl.trim()
        val cleanUser = userId.trim()
        if (cleanOrigin.isEmpty() || cleanUser.isEmpty()) return
        prefs.edit()
            .putString(KEY_LAST_ORIGIN_URL, cleanOrigin)
            .putBoolean(KEY_LAST_IS_LOCAL, isLocal)
            .putString(KEY_LAST_USER_ID, cleanUser)
            .putString(KEY_LAST_USERNAME, username.trim())
            .apply()
    }

    fun loadLastScope(): OfflineLastScopeRecord? {
        val originUrl = prefs.getString(KEY_LAST_ORIGIN_URL, "").orEmpty().trim()
        val userId = prefs.getString(KEY_LAST_USER_ID, "").orEmpty().trim()
        if (originUrl.isEmpty() || userId.isEmpty()) return null
        return OfflineLastScopeRecord(
            originUrl = originUrl,
            isLocal = prefs.getBoolean(KEY_LAST_IS_LOCAL, false),
            userId = userId,
            username = prefs.getString(KEY_LAST_USERNAME, "").orEmpty().trim(),
        )
    }

    fun clearLastScope() {
        prefs.edit()
            .remove(KEY_LAST_ORIGIN_URL)
            .remove(KEY_LAST_IS_LOCAL)
            .remove(KEY_LAST_USER_ID)
            .remove(KEY_LAST_USERNAME)
            .apply()
    }

    companion object {
        const val PREFS_NAME = "offline_comics_prefs"
        private const val KEY_QUALITY_MODE = "quality_mode"
        private const val KEY_WIFI_ONLY = "wifi_only"
        private const val KEY_MIN_FREE_STORAGE_MB = "min_free_storage_mb"
        private const val KEY_AUTO_DELETE_COMPLETED = "auto_delete_completed"
        private const val KEY_LAST_ORIGIN_URL = "last_origin_url"
        private const val KEY_LAST_IS_LOCAL = "last_is_local"
        private const val KEY_LAST_USER_ID = "last_user_id"
        private const val KEY_LAST_USERNAME = "last_username"
    }
}
