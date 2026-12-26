// INVARIANT(§6.12, §6.16)

package io.github.xjogger.fakekomga115.i18n

import java.util.Locale

/**
 * Registry-aligned, locale-decoupled backend error code message lookup for Android clients.
 *
 * Mirrors `tests/contracts/error_codes/error_codes.json` without hardcoding two-locale branches:
 * additional locales register their own message map via [registerLocaleMessages].
 */
object AppErrorMessages {
    private val lock = Any()
    private val localeProviders = HashMap<String, () -> Map<String, String>>()
    private val localeCache = HashMap<String, Map<String, String>>()

    init {
        registerBuiltInsLocked()
    }

    @JvmStatic
    fun registerLocaleMessages(code: String, provider: () -> Map<String, String>) {
        val cleanCode = code.trim()
        require(cleanCode.isNotEmpty()) { "Locale code must not be blank" }
        synchronized(lock) {
            localeProviders[cleanCode] = provider
            localeCache.remove(cleanCode)
        }
    }

    @JvmStatic
    fun resolve(code: String?): String? = resolve(AppStrings.currentLanguage(), code, null)

    @JvmStatic
    fun resolve(code: String?, fallbackMessage: String?): String? =
        resolve(AppStrings.currentLanguage(), code, fallbackMessage)

    @JvmStatic
    fun resolve(lang: String?, code: String?, fallbackMessage: String?): String? {
        val normalizedCode = code?.trim()?.uppercase(Locale.ROOT)
        if (!normalizedCode.isNullOrEmpty()) {
            val normalizedLang = AppLanguageRegistry.normalize(lang)
            val localized = messagesFor(normalizedLang)[normalizedCode]
            if (!localized.isNullOrBlank()) return localized
            if (!fallbackMessage.isNullOrBlank()) return fallbackMessage
            if (normalizedLang != AppLanguageRegistry.DEFAULT_CODE) {
                val defaultMsg = messagesFor(AppLanguageRegistry.DEFAULT_CODE)[normalizedCode]
                if (!defaultMsg.isNullOrBlank()) return defaultMsg
            }
        }
        return fallbackMessage?.takeIf { it.isNotBlank() }
    }

    @JvmStatic
    fun resetToBuiltInsForTest() {
        synchronized(lock) {
            localeProviders.clear()
            localeCache.clear()
            registerBuiltInsLocked()
        }
    }

    private fun messagesFor(localeCode: String): Map<String, String> = synchronized(lock) {
        val cached = localeCache[localeCode]
        if (cached != null) return cached
        val provider = localeProviders[localeCode] ?: return emptyMap()
        val loaded = provider()
        localeCache[localeCode] = loaded
        return loaded
    }

    private fun registerBuiltInsLocked() {
        localeProviders[AppLanguageRegistry.DEFAULT_CODE] = { ZH_CN_MESSAGES }
        localeProviders["en"] = { EN_MESSAGES }
    }

    private val ZH_CN_MESSAGES: Map<String, String> = mapOf(
        "ADMIN_ONLY_LIBRARY_FORBIDDEN" to "仅管理员可见的远端挂载书库不可授权给普通用户。",
        "ARCHIVE_PASSWORD_INVALID" to "压缩包密码不正确，请核对后重新输入。",
        "ARCHIVE_PASSWORD_REQUIRED" to "该压缩包已加密，请输入密码解锁。",
        "AUTH_FAILED" to "身份认证失败，请检查账号凭据或授权状态。",
        "CELLULAR_CONFIRM_REQUIRED" to "当前处于移动网络环境，大流量传输需要您明确确认后继续。",
        "CSRF_REJECTED" to "跨站写请求被拒绝，请刷新页面后重试。",
        "DATABASE_ERROR" to "数据库操作失败，请稍后重试或查看诊断日志。",
        "DB_UNAVAILABLE" to "数据库服务暂不可用，请稍后重试。",
        "EMPTY_ARCHIVE" to "该漫画归档内未找到可阅读的图片页面。",
        "EPUB_DRM_UNSUPPORTED" to "该 EPUB 文件受 DRM 保护，无法在线阅读，请直接下载原文件。",
        "EPUB_REFLOW_UNSUPPORTED" to "流式文字排版 EPUB 不支持漫画分页阅读器，请下载原文件或使用 Kobo/OPDS 阅读。",
        "FORBIDDEN" to "您没有执行此操作的权限。",
        "INVALID_CREDENTIALS" to "用户名或密码不正确。",
        "NOT_FOUND" to "请求的资源不存在或您无权访问。",
        "RATE_LIMITED" to "上游服务触发限流，请稍后再试。",
        "REMOTE_MOUNT_DISABLED" to "上游实例未开启远端书库挂载功能。",
        "REMOTE_READ_FAILED" to "从远端存储读取内容失败，请检查网络连接后重试。",
        "SETUP_REQUIRED" to "服务端尚未完成初始化，请先设置主管理员密码。",
        "UNAUTHORIZED" to "登录状态已失效或未认证，请重新登录。",
        "USER_CONTEXT_MISMATCH" to "当前登录账号已切换，请刷新页面后再继续操作。",
    )

    private val EN_MESSAGES: Map<String, String> = mapOf(
        "ADMIN_ONLY_LIBRARY_FORBIDDEN" to "Admin-only remote mount libraries cannot be assigned to non-admin users.",
        "ARCHIVE_PASSWORD_INVALID" to "Incorrect archive password. Please verify and try again.",
        "ARCHIVE_PASSWORD_REQUIRED" to "This archive is encrypted. Enter a password to unlock it.",
        "AUTH_FAILED" to "Authentication failed. Check your credentials or authorization status.",
        "CELLULAR_CONFIRM_REQUIRED" to "Explicit confirmation is required before large transfers over a cellular connection.",
        "CSRF_REJECTED" to "Cross-origin write request was rejected by CSRF protection. Reload and retry.",
        "DATABASE_ERROR" to "A database error occurred. Please retry or check the diagnostics log.",
        "DB_UNAVAILABLE" to "The database service is temporarily unavailable.",
        "EMPTY_ARCHIVE" to "No readable image pages were found inside this archive.",
        "EPUB_DRM_UNSUPPORTED" to "This EPUB is DRM-protected and cannot be read online. Download the original file instead.",
        "EPUB_REFLOW_UNSUPPORTED" to "Reflowable text EPUB is not supported in the comic reader. Download the file or use Kobo/OPDS.",
        "FORBIDDEN" to "You do not have permission to perform this action.",
        "INVALID_CREDENTIALS" to "Invalid username or password.",
        "NOT_FOUND" to "The requested resource was not found or is not accessible.",
        "RATE_LIMITED" to "Rate limited by the upstream service. Please try again later.",
        "REMOTE_MOUNT_DISABLED" to "Downstream library mounting is disabled on the upstream server.",
        "REMOTE_READ_FAILED" to "Failed to read data from remote storage. Check connectivity and try again.",
        "SETUP_REQUIRED" to "Initial setup is required. Set the primary administrator password first.",
        "UNAUTHORIZED" to "Authentication required or session expired. Please sign in.",
        "USER_CONTEXT_MISMATCH" to "Active user context changed. Reload the page and try again.",
    )
}
