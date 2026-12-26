package io.github.xjogger.fakekomga115.reader.data

import io.github.xjogger.fakekomga115.i18n.AppStrings
import kotlinx.coroutines.delay
import org.json.JSONObject
import java.util.Locale

internal data class BookLoadStatus(
    val active: Boolean = false,
    val bookId: String = "",
    val stage: String = "",
    val message: String = "",
    val provider: String = "",
    val pageNumber: Int = 0,
    val bytesLoaded: Long = 0,
    val bytesTotal: Long = 0,
    val pagesFound: Int = 0,
    val elapsedMs: Long = 0,
) {
    constructor(json: JSONObject) : this(
        json.optBoolean("active"), json.string("bookId"), json.string("stage"),
        json.string("message"), json.string("provider"), json.optInt("pageNumber"),
        json.optLong("bytesLoaded"), json.optLong("bytesTotal"), json.optInt("pagesFound"), json.optLong("elapsedMs"),
    )
}

private fun JSONObject.string(key: String): String = (opt(key) as? String).orEmpty()

internal data class PageTransfer(val bytesLoaded: Long, val bytesTotal: Long)

internal data class LoadProgressDisplay(
    val message: String,
    val provider: String?,
    val fraction: Float?,
    val bytes: String?,
    val context: String,
)

internal fun loadProviderLabel(provider: String?): String? = when (provider) {
    "115" -> "115 网盘串流"
    "webdav" -> "WebDAV 串流"
    "gdrive" -> "Google Drive"
    "remote_ma" -> "远端 MangaAlpha"
    "suwayomi" -> "Suwayomi"
    "local" -> "本地归档"
    "union" -> "联合书库"
    else -> null
}

internal fun loadProgressDisplay(
    fallback: String, status: BookLoadStatus?, elapsedMs: Long, transfer: PageTransfer? = null,
): LoadProgressDisplay {
    val active = status?.takeIf { it.active }
    val provider = loadProviderLabel(active?.provider)
    val stage = when (active?.stage) {
        "indexing" -> "正在解析归档目录索引…"
        "downloading" -> "正在从网络源拉取数据分块…"
        "decompressing" -> "正在解压漫画页面…"
        else -> fallback
    }
    val loaded = (transfer?.bytesLoaded ?: active?.bytesLoaded ?: 0).coerceAtLeast(0)
    val total = transfer?.bytesTotal ?: active?.bytesTotal ?: 0
    val fraction = if (total > 0) (loaded.toDouble() / total).coerceIn(0.0, 1.0).toFloat() else null
    val bytes = if (fraction != null) {
        val percent = (loaded.coerceAtMost(total).toDouble() * 100 / total).toInt()
        "${percent}% · ${formatLoadBytes(loaded)} / ${formatLoadBytes(total)}"
    } else if (loaded > 0) {
        formatLoadBytes(loaded)
    } else null
    val elapsed = "${maxOf(elapsedMs, active?.elapsedMs ?: 0, 0) / 1_000} 秒"
    val context = if (active != null && active.pagesFound > 0) "已发现 ${active.pagesFound} 页 · $elapsed" else elapsed
    return LoadProgressDisplay(
        when {
            transfer == null -> active?.message?.takeIf { it.isNotBlank() } ?: stage
            total > 0 && loaded >= total -> "正在绘制漫画页面…"
            else -> "正在接收漫画页面…"
        },
        provider, fraction, bytes, context,
    )
}

internal fun localizeLoadContext(
    raw: String,
    lang: String = AppStrings.currentLanguage(),
): String {
    if (raw.startsWith("已发现 ") && raw.endsWith(" 秒")) {
        val midIdx = raw.indexOf(" 页 · ")
        if (midIdx > 4) {
            val pages = raw.substring(4, midIdx).toIntOrNull()
            val secs = raw.substring(midIdx + 5, raw.length - 2).toLongOrNull()
            if (pages != null && secs != null) {
                return AppStrings.trfFor(lang, "已发现 %1\$d 页 · %2\$d 秒", pages, secs)
            }
        }
    }
    if (raw.endsWith(" 秒")) {
        val secs = raw.substring(0, raw.length - 2).toLongOrNull()
        if (secs != null) {
            return AppStrings.trfFor(lang, "%d 秒", secs)
        }
    }
    return AppStrings.tr(lang, raw)
}

internal fun LoadProgressDisplay.localized(
    lang: String = AppStrings.currentLanguage(),
): LoadProgressDisplay = copy(
    message = AppStrings.tr(lang, message),
    provider = provider?.let { AppStrings.tr(lang, it) },
    context = localizeLoadContext(context, lang),
)

private fun formatLoadBytes(bytes: Long): String =
    if (bytes >= 1024 * 1024) String.format(Locale.ROOT, "%.1f MiB", bytes / (1024.0 * 1024))
    else String.format(Locale.ROOT, "%.1f KiB", bytes / 1024.0)

internal suspend fun pollLoadStatus(request: suspend () -> BookLoadStatus?, update: (BookLoadStatus?) -> Unit) {
    delay(350)
    update(null)
    while (true) {
        update(request())
        delay(500)
    }
}

internal fun shouldOfferOneShotLowBandwidth(
    bytesHint: Long,
    elapsedMs: Long,
    alreadyLowBandwidth: Boolean,
    dismissedForBook: Boolean,
    isLocalEmbedded: Boolean,
): Boolean = !isLocalEmbedded && !alreadyLowBandwidth && !dismissedForBook &&
    bytesHint >= 1_572_864L && elapsedMs > 3_500L
