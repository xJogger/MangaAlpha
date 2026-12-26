// INVARIANT(§6.12, §6.16)

package io.github.xjogger.fakekomga115.i18n

import java.util.Collections
import java.util.Locale

/**
 * Declarative descriptor for a registered Android UI locale.
 *
 * Adding a new language only requires providing a dictionary map and registering one
 * [AppLocaleDescriptor] via [AppLanguageRegistry.registerLocale] — zero caller branching.
 */
data class AppLocaleDescriptor(
    val code: String,
    val autonym: String,
    val numberLocale: Locale,
    val isSourceLocale: Boolean = false,
    val dictProvider: () -> Map<String, String> = { emptyMap() },
)

/**
 * Pluggable, order-preserving UI locale registry shared by both `standard` and `eink` editions.
 *
 * Contracts:
 * - Default locale is strictly [DEFAULT_CODE] (`"zh-CN"`); never reads or mutates [Locale.getDefault].
 * - Zero `android.webkit` / `mobile` references and strictly API 23+ compatible.
 */
object AppLanguageRegistry {
    const val DEFAULT_CODE: String = "zh-CN"

    private val lock = Any()
    private val descriptors = LinkedHashMap<String, AppLocaleDescriptor>()
    private val dictionaryCache = HashMap<String, Map<String, String>>()

    init {
        registerBuiltInsLocked()
    }

    @JvmStatic
    fun supportedLocales(): List<AppLocaleDescriptor> = synchronized(lock) {
        Collections.unmodifiableList(ArrayList(descriptors.values))
    }

    @JvmStatic
    fun registerLocale(descriptor: AppLocaleDescriptor) {
        val code = descriptor.code.trim()
        require(code.isNotEmpty()) { "Locale code must not be blank" }
        val autonym = descriptor.autonym.trim()
        require(autonym.isNotEmpty()) { "Locale autonym must not be blank" }
        val clean = descriptor.copy(code = code, autonym = autonym)
        synchronized(lock) {
            descriptors[code] = clean
            dictionaryCache.remove(code)
        }
    }

    @JvmStatic
    fun isSupported(code: String?): Boolean = resolveCanonicalCode(code) != null

    @JvmStatic
    fun normalize(raw: String?): String = resolveCanonicalCode(raw) ?: DEFAULT_CODE

    @JvmStatic
    fun descriptorFor(code: String?): AppLocaleDescriptor = synchronized(lock) {
        val canonical = resolveCanonicalCodeLocked(code) ?: DEFAULT_CODE
        descriptors[canonical]
            ?: descriptors[DEFAULT_CODE]
            ?: throw IllegalStateException("Default locale $DEFAULT_CODE is not registered")
    }

    @JvmStatic
    fun dictionaryFor(code: String?): Map<String, String> = synchronized(lock) {
        val canonical = resolveCanonicalCodeLocked(code) ?: DEFAULT_CODE
        val descriptor = descriptors[canonical] ?: return emptyMap()
        if (descriptor.isSourceLocale) return emptyMap()
        val cached = dictionaryCache[canonical]
        if (cached != null) return cached
        val loaded = descriptor.dictProvider()
        dictionaryCache[canonical] = loaded
        return loaded
    }

    @JvmStatic
    fun resetToBuiltInsForTest() {
        synchronized(lock) {
            descriptors.clear()
            dictionaryCache.clear()
            registerBuiltInsLocked()
        }
    }

    private fun resolveCanonicalCode(raw: String?): String? = synchronized(lock) {
        resolveCanonicalCodeLocked(raw)
    }

    private fun resolveCanonicalCodeLocked(raw: String?): String? {
        val trimmed = raw?.trim()
        if (trimmed.isNullOrEmpty()) return null
        if (descriptors.containsKey(trimmed)) return trimmed
        for (registeredCode in descriptors.keys) {
            if (registeredCode.equals(trimmed, ignoreCase = true)) {
                return registeredCode
            }
        }
        return null
    }

    private fun registerBuiltInsLocked() {
        descriptors[DEFAULT_CODE] = AppLocaleDescriptor(
            code = DEFAULT_CODE,
            autonym = "简体中文",
            numberLocale = Locale.SIMPLIFIED_CHINESE,
            isSourceLocale = true,
            dictProvider = { emptyMap() },
        )
        descriptors["en"] = AppLocaleDescriptor(
            code = "en",
            autonym = "English",
            numberLocale = Locale.US,
            isSourceLocale = false,
            dictProvider = { AppStringsEn.entries },
        )
    }
}
