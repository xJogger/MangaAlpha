// SPDX-License-Identifier: Apache-2.0
package io.github.xjogger.fakekomga115.mihon

import android.content.Context
import android.content.SharedPreferences
import io.github.xjogger.fakekomga115.shell.ServerOrigin
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import org.json.JSONArray
import org.json.JSONObject
import java.util.Locale

enum class MihonThemeMode {
    SYSTEM,
    LIGHT,
    DARK;

    companion object {
        fun fromName(raw: String?): MihonThemeMode =
            entries.firstOrNull { it.name.equals(raw?.trim(), ignoreCase = true) } ?: SYSTEM
    }
}

enum class MihonGridDensity(
    val phoneColumns: Int,
    val tabletColumns: Int,
) {
    COMPACT(4, 6),
    STANDARD(3, 5),
    COMFORTABLE(2, 4);

    fun columnsForWidthDp(widthDp: Int): Int = when {
        widthDp >= 840 -> tabletColumns + 1
        widthDp >= 600 -> tabletColumns
        else -> phoneColumns
    }

    companion object {
        fun fromName(raw: String?): MihonGridDensity =
            entries.firstOrNull { it.name.equals(raw?.trim(), ignoreCase = true) } ?: STANDARD
    }
}

data class StandardMihonSettings(
    val themeMode: MihonThemeMode = MihonThemeMode.SYSTEM,
    val amoledPureBlack: Boolean = false,
    val gridDensity: MihonGridDensity = MihonGridDensity.STANDARD,
    val mergeBangumi: Boolean = false,
    val lastLibraryId: String = "",
    val safFolders: List<String> = emptyList(),
)

/**
 * Standard-edition persistent preferences for the Mihon 4-Tab native shell.
 * Stored privately in `standard_mihon_prefs` and never shared with the E-Ink edition.
 */
class StandardMihonPrefs(private val prefs: SharedPreferences) {
    constructor(context: Context) : this(
        (context.applicationContext ?: context).getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE),
    )

    private val _settingsFlow = MutableStateFlow(load())
    val settingsFlow: StateFlow<StandardMihonSettings> = _settingsFlow.asStateFlow()

    fun load(): StandardMihonSettings = StandardMihonSettings(
        themeMode = MihonThemeMode.fromName(prefs.getString(KEY_THEME_MODE, null)),
        amoledPureBlack = prefs.getBoolean(KEY_AMOLED_PURE_BLACK, false),
        gridDensity = MihonGridDensity.fromName(prefs.getString(KEY_GRID_DENSITY, null)),
        mergeBangumi = prefs.getBoolean(KEY_MERGE_BANGUMI, false),
        lastLibraryId = prefs.getString(KEY_LAST_LIBRARY_ID, "").orEmpty().trim(),
        safFolders = decodeStringList(prefs.getString(KEY_SAF_FOLDERS, null)),
    )

    fun save(settings: StandardMihonSettings): StandardMihonSettings {
        val cleanFolders = settings.safFolders.map { it.trim() }.filter { it.isNotEmpty() }.distinct().take(MAX_SAF_FOLDERS)
        val clean = settings.copy(
            lastLibraryId = settings.lastLibraryId.trim(),
            safFolders = cleanFolders,
        )
        prefs.edit()
            .putString(KEY_THEME_MODE, clean.themeMode.name)
            .putBoolean(KEY_AMOLED_PURE_BLACK, clean.amoledPureBlack)
            .putString(KEY_GRID_DENSITY, clean.gridDensity.name)
            .putBoolean(KEY_MERGE_BANGUMI, clean.mergeBangumi)
            .putString(KEY_LAST_LIBRARY_ID, clean.lastLibraryId)
            .putString(KEY_SAF_FOLDERS, encodeStringList(clean.safFolders))
            .apply()
        _settingsFlow.value = clean
        return clean
    }

    fun update(transform: (StandardMihonSettings) -> StandardMihonSettings): StandardMihonSettings =
        save(transform(load()))

    fun addSafFolder(treeUri: String): StandardMihonSettings {
        val trimmed = treeUri.trim()
        if (trimmed.isEmpty()) return load()
        return update { cur -> cur.copy(safFolders = (listOf(trimmed) + cur.safFolders).distinct().take(MAX_SAF_FOLDERS)) }
    }

    fun removeSafFolder(treeUri: String): StandardMihonSettings =
        update { cur -> cur.copy(safFolders = cur.safFolders.filterNot { it == treeUri }) }

    fun apiKeyForOrigin(originUrl: String): String {
        val norm = normalizeOriginKey(originUrl)
        if (norm.isEmpty()) return ""
        val map = decodeStringMap(prefs.getString(KEY_API_KEYS, null))
        return map[norm].orEmpty()
    }

    fun setApiKeyForOrigin(originUrl: String, rawApiKey: String) {
        val norm = normalizeOriginKey(originUrl)
        if (norm.isEmpty()) return
        val map = decodeStringMap(prefs.getString(KEY_API_KEYS, null)).toMutableMap()
        val trimmed = rawApiKey.trim()
        if (trimmed.isEmpty()) {
            map.remove(norm)
        } else {
            map[norm] = trimmed
        }
        prefs.edit().putString(KEY_API_KEYS, encodeStringMap(map)).apply()
    }

    fun clearApiKeyForOrigin(originUrl: String) = setApiKeyForOrigin(originUrl, "")

    private fun normalizeOriginKey(raw: String): String {
        val trimmed = raw.trim().trimEnd('/')
        if (trimmed.isEmpty()) return ""
        return runCatching { ServerOrigin.parse(trimmed).url }
            .getOrElse { trimmed.lowercase(Locale.ROOT) }
    }

    private fun decodeStringList(raw: String?): List<String> {
        if (raw.isNullOrBlank()) return emptyList()
        val arr = runCatching { JSONArray(raw) }.getOrNull() ?: return emptyList()
        val out = ArrayList<String>(arr.length())
        for (i in 0 until arr.length()) {
            val s = arr.optString(i, "").trim()
            if (s.isNotEmpty()) out.add(s)
        }
        return out
    }

    private fun encodeStringList(items: List<String>): String {
        val arr = JSONArray()
        for (item in items) arr.put(item)
        return arr.toString()
    }

    private fun decodeStringMap(raw: String?): Map<String, String> {
        if (raw.isNullOrBlank()) return emptyMap()
        val obj = runCatching { JSONObject(raw) }.getOrNull() ?: return emptyMap()
        val out = LinkedHashMap<String, String>()
        val keys = obj.keys()
        while (keys.hasNext()) {
            val k = keys.next()
            val v = obj.optString(k, "").trim()
            if (k.isNotBlank() && v.isNotEmpty()) out[k] = v
        }
        return out
    }

    private fun encodeStringMap(map: Map<String, String>): String {
        val obj = JSONObject()
        for ((k, v) in map) obj.put(k, v)
        return obj.toString()
    }

    companion object {
        const val PREFS_NAME = "standard_mihon_prefs"
        private const val KEY_THEME_MODE = "theme_mode"
        private const val KEY_AMOLED_PURE_BLACK = "amoled_pure_black"
        private const val KEY_GRID_DENSITY = "grid_density"
        private const val KEY_MERGE_BANGUMI = "merge_bangumi"
        private const val KEY_LAST_LIBRARY_ID = "last_library_id"
        private const val KEY_SAF_FOLDERS = "saf_folders"
        private const val KEY_API_KEYS = "origin_api_keys"
        private const val MAX_SAF_FOLDERS = 16
    }
}
