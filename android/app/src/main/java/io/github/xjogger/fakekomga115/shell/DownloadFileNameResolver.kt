package io.github.xjogger.fakekomga115.shell

import java.io.ByteArrayOutputStream
import java.io.File
import java.nio.charset.Charset
import java.nio.charset.StandardCharsets
import java.util.Locale
import java.util.UUID

/**
 * Shared RFC 5987 / RFC 6266 download filename parser, sanitizer, MIME extension resolver,
 * and collision-free filename generator for both `standard` and `eink` editions (minSdk 23).
 */
object DownloadFileNameResolver {
    private const val DEFAULT_STEM = "MangaAlpha"
    private const val MAX_STEM_UTF8_BYTES = 180
    private const val MAX_FALLBACK_FILENAME_UTF8_BYTES = 240
    private const val MAX_COLLISION_INDEX = 999
    private val FORBIDDEN_CHARS_REGEX = Regex("[\\\\/:*?\"<>|\\p{Cntrl}]")

    private val MULTI_PART_EXTENSIONS = listOf(
        ".kepub.epub",
        ".tar.gz",
        ".tar.xz",
        ".tar.bz2",
    )

    private val KNOWN_REPLACEABLE_EXTENSIONS = setOf(
        ".jpg", ".jpeg", ".png", ".webp", ".gif", ".bmp", ".avif",
        ".epub", ".kepub.epub", ".zip", ".cbz", ".cbr", ".rar", ".7z", ".pdf",
        ".txt", ".log", ".json", ".ndjson", ".jsonl", ".csv", ".md",
        ".sqlite", ".sqlite3", ".db",
        ".bin", ".dat", ".tmp", ".part", ".php", ".cgi", ".html", ".htm", ".apk",
    )

    /**
     * Parses `Content-Disposition` prioritizing RFC 5987 `filename*` (UTF-8 / ISO-8859-1
     * percent-encoded) over legacy `filename`. Preserves literal `+` characters.
     */
    @JvmStatic
    fun parseContentDispositionFileName(header: String?): String? {
        if (header.isNullOrBlank()) return null
        val params = splitHeaderParameters(header)
        var fallback: String? = null
        for (i in 1 until params.size) {
            val part = params[i]
            val eq = part.indexOf('=')
            if (eq <= 0) continue
            val key = part.substring(0, eq).trim().lowercase(Locale.ROOT)
            val rawValue = part.substring(eq + 1).trim()
            if (key == "filename*") {
                val decoded = parseExtValue(rawValue)
                if (!decoded.isNullOrBlank()) return decoded
            } else if (key == "filename" && fallback == null) {
                val unquoted = unquoteHeaderValue(rawValue).trim()
                if (unquoted.isNotBlank()) fallback = unquoted
            }
        }
        return fallback
    }

    /**
     * Resolves a safe display filename from `Content-Disposition`, explicit fallback name,
     * URL path segment, and MIME type, normalizing or appending an extension when appropriate.
     */
    @JvmStatic
    @JvmOverloads
    fun resolveFileName(
        contentDisposition: String?,
        fallbackName: String?,
        urlPath: String?,
        mimeType: String?,
        defaultStem: String = DEFAULT_STEM,
    ): String {
        val safeDefaultStem = sanitizeStem(defaultStem, DEFAULT_STEM)
        val candidate = parseContentDispositionFileName(contentDisposition)?.takeIf { it.isNotBlank() }
            ?: fallbackName?.takeIf { it.isNotBlank() }
            ?: extractFileNameFromUrlPath(urlPath)?.takeIf { it.isNotBlank() }
            ?: safeDefaultStem

        val sanitizedBase = sanitizeBaseName(candidate)
        val normalizedMime = normalizeMimeType(mimeType)
        val mimeExt = extensionForMimeType(normalizedMime)
        val (rawStem, existingExt) = splitStemAndExtension(sanitizedBase)

        val (finalRawStem, finalExt) = resolveStemAndExtension(
            fullBase = sanitizedBase,
            rawStem = rawStem,
            existingExt = existingExt,
            normalizedMime = normalizedMime,
            mimeExt = mimeExt,
        )

        val stem = sanitizeStem(finalRawStem, safeDefaultStem)
        return stem + finalExt
    }

    /**
     * Resolves an EPUB / KePub display filename matching the legacy EPUB export contract.
     */
    @JvmStatic
    fun resolveEpubFileName(contentDisposition: String?, fallbackName: String): String {
        val candidate = parseContentDispositionFileName(contentDisposition)?.takeIf { it.isNotBlank() }
            ?: fallbackName
        val base = sanitizeBaseName(candidate)
        val lower = base.lowercase(Locale.ROOT)
        val suffix = if (lower.endsWith(".kepub.epub")) ".kepub.epub" else ".epub"
        val rawStem = when {
            lower.endsWith(".kepub.epub") -> base.dropLast(".kepub.epub".length)
            lower.endsWith(".epub") -> base.dropLast(".epub".length)
            else -> base
        }
        val stem = sanitizeStem(rawStem, DEFAULT_STEM)
        return stem + suffix
    }

    /**
     * Sanitizes [displayName] and bounds its stem to `<= 180` UTF-8 bytes on code-point
     * boundaries while preserving single or multi-part extensions (such as `.kepub.epub`).
     */
    @JvmStatic
    @JvmOverloads
    fun boundFileName(displayName: String, defaultStem: String = DEFAULT_STEM): String {
        val safeName = sanitizeBaseName(displayName).ifBlank { defaultStem }
        val (rawStem, suffix) = splitStemAndExtension(safeName)
        val cleanStem = sanitizeStem(rawStem, sanitizeStem(defaultStem, DEFAULT_STEM))
        return cleanStem + suffix
    }

    /**
     * Returns a non-existing file inside [directory], generating `stem (1).ext` .. `stem (999).ext`
     * (preserving double extensions such as `.kepub.epub`) so existing files are never overwritten.
     * Guarantees every generated filename stays well within the 255-byte ext4/f2fs limit.
     */
    @JvmStatic
    fun uniqueFile(directory: File, displayName: String): File {
        val safeName = sanitizeBaseName(displayName).ifBlank { DEFAULT_STEM }
        val (rawStem, suffix) = splitStemAndExtension(safeName)
        val cleanStem = sanitizeStem(rawStem, DEFAULT_STEM)
        val boundedName = cleanStem + suffix
        val initial = File(directory, boundedName)
        if (!initial.exists()) return initial
        for (index in 1..MAX_COLLISION_INDEX) {
            val candidate = File(directory, "$cleanStem ($index)$suffix")
            if (!candidate.exists()) return candidate
        }
        val uuidPrefix = "${UUID.randomUUID()}-"
        val suffixBytes = suffix.toByteArray(StandardCharsets.UTF_8).size
        val maxFallbackStemBytes =
            (MAX_FALLBACK_FILENAME_UTF8_BYTES - uuidPrefix.length - suffixBytes).coerceAtLeast(0)
        val fallbackStem = truncateUtf8Bytes(cleanStem, maxFallbackStemBytes).trim('.', ' ')
        val fallbackName = if (fallbackStem.isNotEmpty()) {
            "$uuidPrefix$fallbackStem$suffix"
        } else {
            "${UUID.randomUUID()}$suffix"
        }
        return File(directory, fallbackName)
    }

    private fun resolveStemAndExtension(
        fullBase: String,
        rawStem: String,
        existingExt: String,
        normalizedMime: String,
        mimeExt: String?,
    ): Pair<String, String> {
        if (normalizedMime == "application/octet-stream") {
            return if (existingExt.isNotEmpty()) {
                rawStem to existingExt
            } else {
                fullBase to ".bin"
            }
        }
        if (mimeExt == null) {
            return if (existingExt.isNotEmpty()) {
                rawStem to existingExt
            } else {
                fullBase to ""
            }
        }
        if (existingExt.isEmpty()) {
            return fullBase to mimeExt
        }
        val lowerExt = existingExt.lowercase(Locale.ROOT)
        if (isExtensionCompatibleWithMime(lowerExt, normalizedMime)) {
            return rawStem to existingExt
        }
        if (lowerExt in KNOWN_REPLACEABLE_EXTENSIONS) {
            return rawStem to mimeExt
        }
        return fullBase to mimeExt
    }

    private fun normalizeMimeType(mimeType: String?): String {
        if (mimeType.isNullOrBlank()) return ""
        return mimeType.substringBefore(';').trim().lowercase(Locale.ROOT)
    }

    private fun extensionForMimeType(normalizedMime: String): String? = when (normalizedMime) {
        "image/jpeg", "image/jpg" -> ".jpg"
        "image/png" -> ".png"
        "image/webp" -> ".webp"
        "image/gif" -> ".gif"
        "application/epub+zip" -> ".epub"
        "application/zip", "application/x-zip-compressed" -> ".zip"
        "application/vnd.comicbook+zip" -> ".cbz"
        "application/vnd.comicbook-rar", "application/x-rar-compressed", "application/vnd.rar" -> ".cbr"
        "application/pdf" -> ".pdf"
        "text/plain" -> ".txt"
        "application/json" -> ".json"
        "application/x-ndjson", "application/ndjson" -> ".ndjson"
        "application/vnd.sqlite3", "application/x-sqlite3" -> ".sqlite"
        "application/vnd.android.package-archive" -> ".apk"
        "application/octet-stream" -> ".bin"
        else -> null
    }

    private fun isExtensionCompatibleWithMime(lowerExt: String, normalizedMime: String): Boolean = when (normalizedMime) {
        "image/jpeg", "image/jpg" -> lowerExt == ".jpg" || lowerExt == ".jpeg"
        "image/png" -> lowerExt == ".png"
        "image/webp" -> lowerExt == ".webp"
        "image/gif" -> lowerExt == ".gif"
        "application/epub+zip" -> lowerExt == ".epub" || lowerExt == ".kepub.epub"
        "application/zip", "application/x-zip-compressed" ->
            lowerExt == ".zip" || lowerExt == ".cbz" || lowerExt == ".epub" || lowerExt == ".kepub.epub" || lowerExt == ".apk"
        "application/vnd.comicbook+zip" -> lowerExt == ".cbz" || lowerExt == ".zip"
        "application/vnd.comicbook-rar", "application/x-rar-compressed", "application/vnd.rar" ->
            lowerExt == ".cbr" || lowerExt == ".rar"
        "application/pdf" -> lowerExt == ".pdf"
        "text/plain" ->
            lowerExt == ".txt" || lowerExt == ".log" || lowerExt == ".md" || lowerExt == ".csv" || lowerExt == ".ndjson" || lowerExt == ".json"
        "application/json" -> lowerExt == ".json"
        "application/x-ndjson", "application/ndjson" -> lowerExt == ".ndjson" || lowerExt == ".jsonl"
        "application/vnd.sqlite3", "application/x-sqlite3" ->
            lowerExt == ".sqlite" || lowerExt == ".sqlite3" || lowerExt == ".db"
        "application/vnd.android.package-archive" -> lowerExt == ".apk"
        else -> false
    }

    private fun splitStemAndExtension(name: String): Pair<String, String> {
        val lower = name.lowercase(Locale.ROOT)
        for (multi in MULTI_PART_EXTENSIONS) {
            if (lower.endsWith(multi) && name.length > multi.length) {
                return name.dropLast(multi.length) to name.takeLast(multi.length)
            }
        }
        val dot = name.lastIndexOf('.')
        if (dot > 0 && dot < name.length - 1) {
            val ext = name.substring(dot)
            val extBody = ext.substring(1)
            if (extBody.length in 1..10 && isLikelyFileExtension(extBody)) {
                return name.substring(0, dot) to ext
            }
        }
        return name to ""
    }

    private fun isLikelyFileExtension(extBody: String): Boolean {
        var hasLetter = false
        for (i in 0 until extBody.length) {
            val ch = extBody[i]
            val isLetter = (ch in 'a'..'z') || (ch in 'A'..'Z')
            val isDigit = ch in '0'..'9'
            if (!isLetter && !isDigit) return false
            if (isLetter) hasLetter = true
        }
        return hasLetter
    }

    private fun extractFileNameFromUrlPath(urlPath: String?): String? {
        if (urlPath.isNullOrBlank()) return null
        var trimmed = urlPath.trim()
        val hashIdx = trimmed.indexOf('#')
        if (hashIdx >= 0) trimmed = trimmed.substring(0, hashIdx)
        val queryIdx = trimmed.indexOf('?')
        if (queryIdx >= 0) trimmed = trimmed.substring(0, queryIdx)
        while (trimmed.endsWith("/")) {
            trimmed = trimmed.dropLast(1)
        }
        if (trimmed.isEmpty()) return null
        val segment = trimmed.substringAfterLast('/')
        if (segment.isEmpty() || segment == "." || segment == "..") return null
        val decoded = decodePercent(segment, StandardCharsets.UTF_8).trim()
        if (decoded.isEmpty() || decoded == "." || decoded == "..") return null
        return decoded
    }

    private fun sanitizeBaseName(raw: String): String {
        val afterSlash = raw.replace('\\', '/').substringAfterLast('/').trim()
        return FORBIDDEN_CHARS_REGEX.replace(afterSlash, "_")
    }

    private fun sanitizeStem(rawStem: String, fallback: String): String {
        val trimmed = rawStem.trim('.', ' ')
        val truncated = truncateUtf8Bytes(trimmed, MAX_STEM_UTF8_BYTES).trim('.', ' ')
        return truncated.ifBlank { fallback }
    }

    private fun utf8ByteLength(codePoint: Int): Int = when {
        codePoint <= 0x7F -> 1
        codePoint <= 0x7FF -> 2
        codePoint <= 0xFFFF -> 3
        else -> 4
    }

    private fun truncateUtf8Bytes(value: String, maxBytes: Int): String {
        if (maxBytes <= 0 || value.isEmpty()) return ""
        var bytes = 0
        var offset = 0
        while (offset < value.length) {
            val cp = value.codePointAt(offset)
            val charCount = Character.charCount(cp)
            val cpBytes = if (charCount == 1 && Character.isSurrogate(value[offset])) {
                1
            } else {
                utf8ByteLength(cp)
            }
            if (bytes + cpBytes > maxBytes) {
                break
            }
            bytes += cpBytes
            offset += charCount
        }
        return if (offset == value.length) value else value.substring(0, offset)
    }

    private fun splitHeaderParameters(header: String): List<String> {
        val result = ArrayList<String>(4)
        val current = StringBuilder()
        var inQuotes = false
        var escaped = false
        for (i in 0 until header.length) {
            val ch = header[i]
            if (escaped) {
                current.append(ch)
                escaped = false
                continue
            }
            if (inQuotes && ch == '\\') {
                current.append(ch)
                escaped = true
                continue
            }
            if (ch == '"') {
                inQuotes = !inQuotes
                current.append(ch)
                continue
            }
            if (ch == ';' && !inQuotes) {
                result.add(current.toString())
                current.setLength(0)
                continue
            }
            current.append(ch)
        }
        result.add(current.toString())
        return result
    }

    private fun parseExtValue(rawValue: String): String? {
        val unquoted = unquoteHeaderValue(rawValue).trim()
        val firstQuote = unquoted.indexOf('\'')
        val secondQuote = if (firstQuote >= 0) unquoted.indexOf('\'', firstQuote + 1) else -1
        if (secondQuote < 0) return null
        val charsetName = unquoted.substring(0, firstQuote).trim().uppercase(Locale.ROOT)
        val charset = if (charsetName == "ISO-8859-1" || charsetName == "LATIN1") {
            StandardCharsets.ISO_8859_1
        } else {
            StandardCharsets.UTF_8
        }
        val decoded = decodePercent(unquoted.substring(secondQuote + 1), charset).trim()
        return decoded.ifBlank { null }
    }

    private fun unquoteHeaderValue(rawValue: String): String {
        val trimmed = rawValue.trim()
        if (trimmed.length >= 2 && trimmed.startsWith("\"") && trimmed.endsWith("\"")) {
            val inner = trimmed.substring(1, trimmed.length - 1)
            val out = StringBuilder(inner.length)
            var i = 0
            while (i < inner.length) {
                val ch = inner[i]
                if (ch == '\\' && i + 1 < inner.length) {
                    out.append(inner[i + 1])
                    i += 2
                } else {
                    out.append(ch)
                    i++
                }
            }
            return out.toString()
        }
        return trimmed
    }

    private fun decodePercent(encoded: String, charset: Charset): String {
        val out = ByteArrayOutputStream(encoded.length)
        var i = 0
        while (i < encoded.length) {
            val ch = encoded[i]
            if (ch == '%' && i + 2 < encoded.length) {
                val hi = Character.digit(encoded[i + 1], 16)
                val lo = Character.digit(encoded[i + 2], 16)
                if (hi >= 0 && lo >= 0) {
                    out.write((hi shl 4) or lo)
                    i += 3
                    continue
                }
            }
            val bytes = ch.toString().toByteArray(charset)
            out.write(bytes)
            i++
        }
        return String(out.toByteArray(), charset)
    }
}
