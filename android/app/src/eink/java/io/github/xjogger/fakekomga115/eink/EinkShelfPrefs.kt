package io.github.xjogger.fakekomga115.eink

import android.content.Context
import android.content.SharedPreferences
import io.github.xjogger.fakekomga115.shell.TofuCertStore
import java.nio.charset.StandardCharsets
import java.security.MessageDigest

internal enum class EinkGridDensity(val columns: Int, val label: String) {
    LARGE(2, "大图（2 列）"),
    STANDARD(3, "标准（3 列）"),
    COMPACT(4, "紧凑（4 列）");

    companion object {
        fun fromName(raw: String?): EinkGridDensity =
            entries.firstOrNull { it.name == raw } ?: STANDARD
    }
}

internal enum class EinkTextScale(val multiplier: Float, val label: String) {
    NORMAL(1.0f, "标准"),
    LARGE(1.15f, "大号"),
    EXTRA_LARGE(1.30f, "超大");

    companion object {
        fun fromName(raw: String?): EinkTextScale =
            entries.firstOrNull { it.name == raw } ?: NORMAL
    }
}

internal data class EinkShelfPrefs(
    val gridDensity: EinkGridDensity = EinkGridDensity.STANDARD,
    val textScale: EinkTextScale = EinkTextScale.NORMAL,
    val volumeKeysPageTurn: Boolean = true,
    val invertVolumeKeys: Boolean = false,
    val autoFullRefreshEveryPages: Int = DEFAULT_AUTO_FULL_REFRESH_PAGES,
    val mergeBangumi: Boolean = false,
    val pinnedUserId: String = "",
    val pinnedUsername: String = "",
) {
    fun sanitized(): EinkShelfPrefs = copy(
        autoFullRefreshEveryPages = autoFullRefreshEveryPages.coerceAtLeast(0),
        pinnedUserId = pinnedUserId.trim(),
        pinnedUsername = pinnedUsername.trim(),
    )

    companion object {
        const val PREFS_NAME = "eink_shelf_prefs"
        const val DEFAULT_AUTO_FULL_REFRESH_PAGES = 5

        private const val KEY_GRID_DENSITY = "grid_density"
        private const val KEY_TEXT_SCALE = "text_scale"
        private const val KEY_VOLUME_KEYS_PAGE_TURN = "volume_keys_page_turn"
        private const val KEY_INVERT_VOLUME_KEYS = "invert_volume_keys"
        private const val KEY_AUTO_FULL_REFRESH_PAGES = "auto_full_refresh_every_pages"
        private const val KEY_MERGE_BANGUMI = "merge_bangumi"
        private const val PREFIX_PINNED_USER_ID = "pinned_user_id_"
        private const val PREFIX_PINNED_USERNAME = "pinned_username_"

        fun prefs(context: Context): SharedPreferences {
            val appCtx = context.applicationContext ?: context
            return appCtx.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
        }

        fun load(context: Context, originUrl: String = ""): EinkShelfPrefs {
            val sp = prefs(context)
            val originSuffix = originKeySuffix(originUrl)
            val pinnedUserId = if (originSuffix != null) {
                sp.getString(PREFIX_PINNED_USER_ID + originSuffix, "").orEmpty()
            } else {
                ""
            }
            val pinnedUsername = if (originSuffix != null) {
                sp.getString(PREFIX_PINNED_USERNAME + originSuffix, "").orEmpty()
            } else {
                ""
            }
            return EinkShelfPrefs(
                gridDensity = EinkGridDensity.fromName(sp.getString(KEY_GRID_DENSITY, null)),
                textScale = EinkTextScale.fromName(sp.getString(KEY_TEXT_SCALE, null)),
                volumeKeysPageTurn = sp.getBoolean(KEY_VOLUME_KEYS_PAGE_TURN, true),
                invertVolumeKeys = sp.getBoolean(KEY_INVERT_VOLUME_KEYS, false),
                autoFullRefreshEveryPages = sp.getInt(
                    KEY_AUTO_FULL_REFRESH_PAGES,
                    DEFAULT_AUTO_FULL_REFRESH_PAGES,
                ).coerceAtLeast(0),
                mergeBangumi = sp.getBoolean(KEY_MERGE_BANGUMI, false),
                pinnedUserId = pinnedUserId,
                pinnedUsername = pinnedUsername,
            ).sanitized()
        }

        fun save(context: Context, value: EinkShelfPrefs, originUrl: String = "") {
            val clean = value.sanitized()
            val editor = prefs(context).edit()
                .putString(KEY_GRID_DENSITY, clean.gridDensity.name)
                .putString(KEY_TEXT_SCALE, clean.textScale.name)
                .putBoolean(KEY_VOLUME_KEYS_PAGE_TURN, clean.volumeKeysPageTurn)
                .putBoolean(KEY_INVERT_VOLUME_KEYS, clean.invertVolumeKeys)
                .putInt(KEY_AUTO_FULL_REFRESH_PAGES, clean.autoFullRefreshEveryPages)
                .putBoolean(KEY_MERGE_BANGUMI, clean.mergeBangumi)
            val originSuffix = originKeySuffix(originUrl)
            if (originSuffix != null) {
                editor.putString(PREFIX_PINNED_USER_ID + originSuffix, clean.pinnedUserId)
                editor.putString(PREFIX_PINNED_USERNAME + originSuffix, clean.pinnedUsername)
            }
            editor.apply()
        }

        fun savePinnedIdentity(
            context: Context,
            originUrl: String,
            userId: String,
            username: String,
        ) {
            val originSuffix = originKeySuffix(originUrl) ?: return
            prefs(context).edit()
                .putString(PREFIX_PINNED_USER_ID + originSuffix, userId.trim())
                .putString(PREFIX_PINNED_USERNAME + originSuffix, username.trim())
                .apply()
        }

        fun clearPinnedIdentity(context: Context, originUrl: String) {
            val originSuffix = originKeySuffix(originUrl) ?: return
            prefs(context).edit()
                .remove(PREFIX_PINNED_USER_ID + originSuffix)
                .remove(PREFIX_PINNED_USERNAME + originSuffix)
                .apply()
        }

        private fun originKeySuffix(originUrl: String): String? {
            val trimmed = originUrl.trim()
            if (trimmed.isEmpty()) return null
            val canonical = TofuCertStore.normalizeOrigin(trimmed) ?: trimmed
            val digest = MessageDigest.getInstance("SHA-256")
                .digest(canonical.toByteArray(StandardCharsets.UTF_8))
            val sb = StringBuilder(24)
            for (i in 0 until 12) {
                val b = digest[i].toInt() and 0xFF
                sb.append(HEX[b ushr 4])
                sb.append(HEX[b and 0x0F])
            }
            return sb.toString()
        }

        private val HEX = charArrayOf(
            '0', '1', '2', '3', '4', '5', '6', '7',
            '8', '9', 'a', 'b', 'c', 'd', 'e', 'f',
        )
    }
}
