// INVARIANT(§6.12, §6.16)

package io.github.xjogger.fakekomga115.i18n

import android.content.Context
import androidx.compose.runtime.Composable
import androidx.compose.runtime.compositionLocalOf
import io.github.xjogger.fakekomga115.shell.AppBootstrapPrefs
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow

/**
 * Active UI language code provided at Compose theme roots (`EinkMonoTheme`, `ReaderTheme`).
 * Subscribing via [ctr] / [ctrf] triggers immediate recomposition upon language change.
 */
val LocalAppLanguage = compositionLocalOf { AppLanguageRegistry.DEFAULT_CODE }

/**
 * Registry-driven string translation facade usable from Java, Kotlin, Services, and Compose.
 *
 * Contracts:
 * - Never calls [java.util.Locale.setDefault] or `AppCompatDelegate.setApplicationLocales`.
 * - Formats arguments using [AppLocaleDescriptor.numberLocale] for the resolved locale.
 * - Zero `android.webkit` / `mobile` references; safe across `standard` and `eink` editions (minSdk 23).
 */
object AppStrings {
    private val _languageFlow = MutableStateFlow(AppLanguageRegistry.DEFAULT_CODE)

    @JvmStatic
    val languageFlow: StateFlow<String> = _languageFlow.asStateFlow()

    @JvmStatic
    fun currentLanguage(): String = _languageFlow.value

    @JvmStatic
    fun init(context: Context?): String {
        val stored = if (context != null) {
            runCatching { AppBootstrapPrefs(context).uiLang() }
                .getOrDefault(AppLanguageRegistry.DEFAULT_CODE)
        } else {
            AppLanguageRegistry.DEFAULT_CODE
        }
        val normalized = AppLanguageRegistry.normalize(stored)
        _languageFlow.value = normalized
        return normalized
    }

    @JvmStatic
    fun setLanguage(context: Context?, rawCode: String?): String {
        val normalized = AppLanguageRegistry.normalize(rawCode)
        if (context != null) {
            runCatching { AppBootstrapPrefs(context).setUiLang(normalized) }
        }
        _languageFlow.value = normalized
        return normalized
    }

    @JvmStatic
    fun tr(key: String): String = tr(_languageFlow.value, key)

    @JvmStatic
    fun tr(lang: String?, key: String): String {
        val descriptor = AppLanguageRegistry.descriptorFor(lang)
        if (descriptor.isSourceLocale) return key
        return AppLanguageRegistry.dictionaryFor(descriptor.code)[key] ?: key
    }

    /**
     * Context-disambiguated translation using GNU gettext `\u0004` separator (`"<context>\u0004<key>"`),
     * falling back to plain [key] lookup so homographs (e.g. button "关闭" -> "Close" vs option "关闭" -> "Off")
     * resolve cleanly without changing source-locale text or branching on locale codes.
     */
    @JvmStatic
    fun trContext(context: String, key: String): String = trContext(_languageFlow.value, context, key)

    @JvmStatic
    fun trContext(lang: String?, context: String, key: String): String {
        val descriptor = AppLanguageRegistry.descriptorFor(lang)
        if (descriptor.isSourceLocale) return key
        val dict = AppLanguageRegistry.dictionaryFor(descriptor.code)
        return dict["$context\u0004$key"] ?: dict[key] ?: key
    }

    /**
     * Translates and formats [key] for the currently active language.
     *
     * To pass an explicit language code without colliding with `(String, String)` String-arg calls,
     * use [trfFor] or [trf] with [AppLocaleDescriptor].
     */
    @JvmStatic
    fun trf(key: String, vararg args: Any?): String = trfFor(_languageFlow.value, key, *args)

    @JvmStatic
    fun trf(locale: AppLocaleDescriptor, key: String, vararg args: Any?): String =
        formatWithDescriptor(locale, key, args)

    @JvmStatic
    fun trfFor(lang: String?, key: String, vararg args: Any?): String =
        formatWithDescriptor(AppLanguageRegistry.descriptorFor(lang), key, args)

    @JvmStatic
    fun resetForTest() {
        _languageFlow.value = AppLanguageRegistry.DEFAULT_CODE
    }

    private fun formatWithDescriptor(
        descriptor: AppLocaleDescriptor,
        key: String,
        args: Array<out Any?>,
    ): String {
        val pattern = if (descriptor.isSourceLocale) {
            key
        } else {
            AppLanguageRegistry.dictionaryFor(descriptor.code)[key] ?: key
        }
        if (args.isEmpty()) return pattern
        return runCatching {
            String.format(descriptor.numberLocale, pattern, *args)
        }.getOrElse {
            runCatching { String.format(descriptor.numberLocale, key, *args) }.getOrDefault(pattern)
        }
    }
}

@Composable
fun ctr(key: String): String = AppStrings.tr(LocalAppLanguage.current, key)

@Composable
fun ctrOption(key: String): String = AppStrings.trContext(LocalAppLanguage.current, "opt", key)

@Composable
fun ctrf(key: String, vararg args: Any?): String =
    AppStrings.trfFor(LocalAppLanguage.current, key, *args)
