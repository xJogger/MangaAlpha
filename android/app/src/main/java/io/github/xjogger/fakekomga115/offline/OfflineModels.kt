// INVARIANT(§6.17)

package io.github.xjogger.fakekomga115.offline

import io.github.xjogger.fakekomga115.shell.ServerOrigin
import org.json.JSONArray
import org.json.JSONObject
import java.io.File
import java.nio.charset.StandardCharsets
import java.security.MessageDigest
import java.util.Locale

/**
 * Multi-tenant isolation scope for private offline comic storage.
 *
 * `scopeHash = sha256(normalizedServerOrigin + "|" + normalizedUserId)` (64-char lowercase hex).
 * Remote servers normalize via [ServerOrigin.parse]; local embedded mode normalizes to `"local"`
 * so ephemeral loopback ports never orphan downloaded volumes.
 */
data class OfflineScopeKey(
    val serverOrigin: String,
    val userId: String,
    val scopeHash: String,
    val isLocal: Boolean = false,
) {
    val isValid: Boolean
        get() = serverOrigin.isNotEmpty() && userId.isNotEmpty() && OfflinePathSafety.isValidScopeHash(scopeHash)

    companion object {
        private val HEX = charArrayOf(
            '0', '1', '2', '3', '4', '5', '6', '7',
            '8', '9', 'a', 'b', 'c', 'd', 'e', 'f',
        )

        @JvmStatic
        fun normalizeOrigin(rawOrigin: String, isLocal: Boolean = false): String {
            val trimmed = rawOrigin.trim().trimEnd('/')
            if (isLocal || trimmed.equals("local", ignoreCase = true)) {
                return "local"
            }
            if (trimmed.isEmpty()) return ""
            return runCatching { ServerOrigin.parse(trimmed).url }
                .getOrElse { trimmed.lowercase(Locale.ROOT) }
        }

        @JvmStatic
        fun computeScopeHash(normalizedOrigin: String, normalizedUserId: String): String {
            val payload = "$normalizedOrigin|$normalizedUserId"
            val digest = MessageDigest.getInstance("SHA-256")
                .digest(payload.toByteArray(StandardCharsets.UTF_8))
            val out = CharArray(digest.size * 2)
            for (i in digest.indices) {
                val b = digest[i].toInt() and 0xFF
                out[i * 2] = HEX[b ushr 4]
                out[i * 2 + 1] = HEX[b and 0x0F]
            }
            return String(out)
        }

        @JvmStatic
        @JvmOverloads
        fun from(rawOrigin: String, userId: String, isLocal: Boolean = false): OfflineScopeKey {
            val normOrigin = normalizeOrigin(rawOrigin, isLocal)
            val normUser = userId.trim()
            val hash = if (normOrigin.isNotEmpty() && normUser.isNotEmpty()) {
                computeScopeHash(normOrigin, normUser)
            } else {
                ""
            }
            return OfflineScopeKey(
                serverOrigin = normOrigin,
                userId = normUser,
                scopeHash = hash,
                isLocal = isLocal || normOrigin == "local",
            )
        }

        @JvmStatic
        fun from(origin: ServerOrigin, userId: String, isLocal: Boolean = false): OfflineScopeKey =
            from(origin.url, userId, isLocal)
    }
}

/** Path-traversal guards for scope hashes and book / virtual-chapter IDs. */
object OfflinePathSafety {
    private val SAFE_ID_REGEX = Regex("^[A-Za-z0-9_-]{1,128}$")
    private val SAFE_SCOPE_HASH_REGEX = Regex("^[0-9a-f]{32,64}$")
    private val SAFE_FILE_NAME_REGEX = Regex("^[A-Za-z0-9._-]{1,128}$")

    fun isValidId(id: String?): Boolean {
        if (id.isNullOrEmpty()) return false
        return SAFE_ID_REGEX.matches(id)
    }

    fun requireSafeId(id: String): String {
        if (!isValidId(id)) {
            throw IllegalArgumentException("Invalid offline identifier")
        }
        return id
    }

    fun isValidScopeHash(hash: String?): Boolean {
        if (hash.isNullOrEmpty()) return false
        return SAFE_SCOPE_HASH_REGEX.matches(hash)
    }

    fun requireSafeScopeHash(hash: String): String {
        if (!isValidScopeHash(hash)) {
            throw IllegalArgumentException("Invalid offline scope hash")
        }
        return hash
    }

    fun isValidSimpleFileName(name: String?): Boolean {
        if (name.isNullOrEmpty() || name == "." || name == ".." || name.contains("..")) return false
        return SAFE_FILE_NAME_REGEX.matches(name)
    }

    fun requireContainedChild(parentDir: File, child: File): File {
        val parentCanonical = parentDir.canonicalFile
        val childCanonical = child.canonicalFile
        val prefix = parentCanonical.path.let { if (it.endsWith(File.separator)) it else it + File.separator }
        if (!childCanonical.path.startsWith(prefix)) {
            throw SecurityException("Path escapes offline sandbox")
        }
        return child
    }
}

enum class OfflineMediaKind {
    COMIC_PAGES,
    EPUB_REFLOW;

    companion object {
        fun fromName(raw: String?): OfflineMediaKind =
            entries.firstOrNull { it.name.equals(raw?.trim(), ignoreCase = true) } ?: COMIC_PAGES
    }
}

/**
 * Offline image quality profile (`3.1A`).
 * Both profiles fetch undithered images (`eink=1` is NEVER passed) so Android Standard keeps
 * full AI bubble/filter quality and Android E-Ink resamples cleanly via local `libmangaresample.so`.
 */
enum class OfflineQualityMode(
    val lowBwQueryValue: Int,
    val label: String,
) {
    ORIGINAL(0, "原图离线"),
    DATA_SAVER_1280(1, "省流离线（1280px）");

    companion object {
        fun fromName(raw: String?): OfflineQualityMode =
            entries.firstOrNull { it.name.equals(raw?.trim(), ignoreCase = true) } ?: ORIGINAL
    }
}

enum class OfflineDownloadStatus {
    QUEUED,
    DOWNLOADING,
    PAUSED,
    COMPLETED,
    FAILED;

    val isActiveOrPending: Boolean
        get() = this == QUEUED || this == DOWNLOADING

    companion object {
        fun fromName(raw: String?): OfflineDownloadStatus =
            entries.firstOrNull { it.name.equals(raw?.trim(), ignoreCase = true) } ?: QUEUED
    }
}

enum class OfflinePauseReason {
    NONE,
    USER,
    WIFI_ONLY,
    NETWORK_LOST,
    LOW_STORAGE,
    FGS_TIMEOUT;

    companion object {
        fun fromName(raw: String?): OfflinePauseReason =
            entries.firstOrNull { it.name.equals(raw?.trim(), ignoreCase = true) } ?: NONE
    }
}

/** Batch download presets (`3.2A`), seamlessly compatible with physical books and `#25` virtual chapters. */
sealed class OfflineBatchPreset {
    data object EntireSeries : OfflineBatchPreset()
    data object AllUnread : OfflineBatchPreset()
    data object Next5Unread : OfflineBatchPreset()
    data class CustomSelected(val bookIds: Set<String>) : OfflineBatchPreset()
}

/** Input descriptor used by E-Ink and Stage 3 Standard UI to enqueue offline downloads. */
data class OfflineDownloadRequest(
    val bookId: String,
    val seriesId: String,
    val seriesTitle: String,
    val bookTitle: String,
    val bookNumberLabel: String = "",
    val bookNumberSort: Double = 0.0,
    val mediaKind: OfflineMediaKind = OfflineMediaKind.COMIC_PAGES,
    val pagesCountHint: Int = 0,
    val readingDirection: String = "",
    val epubDownloadPath: String = "",
    val lastReadPage: Int = 0,
    val readCompleted: Boolean = false,
    val parentBookId: String = "",
)

/** Lightweight read-state snapshot pushed from online bookshelf queries into local manifests. */
data class OfflineRemoteBookReadState(
    val bookId: String,
    val lastReadPage: Int,
    val readCompleted: Boolean,
)

/** Per-book persistent manifest stored atomically at `<scopeHash>/<bookId>/manifest.json`. */
data class OfflineBookManifest(
    val schemaVersion: Int = CURRENT_SCHEMA_VERSION,
    val scopeHash: String,
    val serverOrigin: String,
    val userId: String,
    val bookId: String,
    val seriesId: String,
    val seriesTitle: String,
    val bookTitle: String,
    val bookNumberLabel: String = "",
    val bookNumberSort: Double = 0.0,
    val mediaKind: OfflineMediaKind = OfflineMediaKind.COMIC_PAGES,
    val qualityMode: OfflineQualityMode = OfflineQualityMode.ORIGINAL,
    val totalPages: Int = 0,
    val downloadedPages: Int = 0,
    val bytesOnDisk: Long = 0L,
    val status: OfflineDownloadStatus = OfflineDownloadStatus.QUEUED,
    val pauseReason: OfflinePauseReason = OfflinePauseReason.NONE,
    val errorMessage: String = "",
    val coverFile: String = DEFAULT_COVER_FILE,
    val readingDirection: String = "",
    val lastReadPage: Int = 0,
    val readCompleted: Boolean = false,
    val updatedAtMs: Long = 0L,
    val epubFileName: String = "",
    val epubDownloadPath: String = "",
    val parentBookId: String = "",
) {
    val resumePage: Int
        get() = if (readCompleted) 1 else lastReadPage.coerceAtLeast(1)

    fun toJson(): JSONObject = JSONObject()
        .put("schemaVersion", schemaVersion)
        .put("scopeHash", scopeHash)
        .put("serverOrigin", serverOrigin)
        .put("userId", userId)
        .put("bookId", bookId)
        .put("seriesId", seriesId)
        .put("seriesTitle", seriesTitle)
        .put("bookTitle", bookTitle)
        .put("bookNumberLabel", bookNumberLabel)
        .put("bookNumberSort", if (bookNumberSort.isFinite()) bookNumberSort else 0.0)
        .put("mediaKind", mediaKind.name)
        .put("qualityMode", qualityMode.name)
        .put("totalPages", totalPages.coerceAtLeast(0))
        .put("downloadedPages", downloadedPages.coerceAtLeast(0))
        .put("bytesOnDisk", bytesOnDisk.coerceAtLeast(0L))
        .put("status", status.name)
        .put("pauseReason", pauseReason.name)
        .put("errorMessage", errorMessage)
        .put("coverFile", coverFile)
        .put("readingDirection", readingDirection)
        .put("lastReadPage", lastReadPage.coerceAtLeast(0))
        .put("readCompleted", readCompleted)
        .put("updatedAtMs", updatedAtMs.coerceAtLeast(0L))
        .put("epubFileName", epubFileName)
        .put("epubDownloadPath", epubDownloadPath)
        .put("parentBookId", parentBookId)

    companion object {
        const val CURRENT_SCHEMA_VERSION = 1
        const val DEFAULT_COVER_FILE = "cover.jpg"

        fun fromJson(obj: JSONObject): OfflineBookManifest? {
            val scopeHash = obj.optString("scopeHash").trim()
            val bookId = obj.optString("bookId").trim()
            val seriesId = obj.optString("seriesId").trim()
            if (!OfflinePathSafety.isValidScopeHash(scopeHash) || !OfflinePathSafety.isValidId(bookId) || seriesId.isEmpty()) {
                return null
            }
            val rawSort = obj.optDouble("bookNumberSort", 0.0)
            return OfflineBookManifest(
                schemaVersion = obj.optInt("schemaVersion", CURRENT_SCHEMA_VERSION),
                scopeHash = scopeHash,
                serverOrigin = obj.optString("serverOrigin").trim(),
                userId = obj.optString("userId").trim(),
                bookId = bookId,
                seriesId = seriesId,
                seriesTitle = obj.optString("seriesTitle").trim(),
                bookTitle = obj.optString("bookTitle").trim().ifEmpty { bookId },
                bookNumberLabel = obj.optString("bookNumberLabel").trim(),
                bookNumberSort = if (rawSort.isFinite()) rawSort else 0.0,
                mediaKind = OfflineMediaKind.fromName(obj.optString("mediaKind")),
                qualityMode = OfflineQualityMode.fromName(obj.optString("qualityMode")),
                totalPages = obj.optInt("totalPages", 0).coerceAtLeast(0),
                downloadedPages = obj.optInt("downloadedPages", 0).coerceAtLeast(0),
                bytesOnDisk = obj.optLong("bytesOnDisk", 0L).coerceAtLeast(0L),
                status = OfflineDownloadStatus.fromName(obj.optString("status")),
                pauseReason = OfflinePauseReason.fromName(obj.optString("pauseReason")),
                errorMessage = obj.optString("errorMessage").trim(),
                coverFile = obj.optString("coverFile").trim().ifEmpty { DEFAULT_COVER_FILE },
                readingDirection = obj.optString("readingDirection").trim(),
                lastReadPage = obj.optInt("lastReadPage", 0).coerceAtLeast(0),
                readCompleted = obj.optBoolean("readCompleted", false),
                updatedAtMs = obj.optLong("updatedAtMs", 0L).coerceAtLeast(0L),
                epubFileName = obj.optString("epubFileName").trim(),
                epubDownloadPath = obj.optString("epubDownloadPath").trim(),
                parentBookId = obj.optString("parentBookId").trim(),
            )
        }
    }
}

/** Single downloaded page metadata entry recorded in `pages_index.json`. */
data class OfflinePageRecord(
    val number: Int,
    val fileName: String,
    val mediaType: String = "image/jpeg",
    val width: Int = 0,
    val height: Int = 0,
    val sizeBytes: Long = 0L,
) {
    fun toJson(): JSONObject = JSONObject()
        .put("number", number)
        .put("fileName", fileName)
        .put("mediaType", mediaType)
        .put("width", width.coerceAtLeast(0))
        .put("height", height.coerceAtLeast(0))
        .put("sizeBytes", sizeBytes.coerceAtLeast(0L))

    companion object {
        fun fromJson(obj: JSONObject): OfflinePageRecord? {
            val number = obj.optInt("number", 0)
            val fileName = obj.optString("fileName").trim()
            if (number < 1 || !OfflinePathSafety.isValidSimpleFileName(fileName)) return null
            return OfflinePageRecord(
                number = number,
                fileName = fileName,
                mediaType = obj.optString("mediaType").trim().ifEmpty { "application/octet-stream" },
                width = obj.optInt("width", 0).coerceAtLeast(0),
                height = obj.optInt("height", 0).coerceAtLeast(0),
                sizeBytes = obj.optLong("sizeBytes", 0L).coerceAtLeast(0L),
            )
        }
    }
}

/** Ordered page table saved at `<scopeHash>/<bookId>/pages_index.json` for 0-network reading. */
data class OfflinePagesIndex(
    val bookId: String,
    val readingDirectionHint: String = "",
    val pages: List<OfflinePageRecord>,
) {
    fun toJson(): JSONObject {
        val arr = JSONArray()
        for (page in pages) {
            arr.put(page.toJson())
        }
        return JSONObject()
            .put("bookId", bookId)
            .put("readingDirectionHint", readingDirectionHint)
            .put("pages", arr)
    }

    companion object {
        fun fromJson(obj: JSONObject): OfflinePagesIndex? {
            val bookId = obj.optString("bookId").trim()
            if (!OfflinePathSafety.isValidId(bookId)) return null
            val arr = obj.optJSONArray("pages") ?: return null
            val out = ArrayList<OfflinePageRecord>(arr.length())
            for (i in 0 until arr.length()) {
                val item = arr.optJSONObject(i) ?: continue
                OfflinePageRecord.fromJson(item)?.let(out::add)
            }
            out.sortBy { it.number }
            return OfflinePagesIndex(
                bookId = bookId,
                readingDirectionHint = obj.optString("readingDirectionHint").trim(),
                pages = out,
            )
        }
    }
}

/** Series grouping built purely from local manifests for offline bookshelf rendering. */
data class OfflineSeriesSummary(
    val seriesId: String,
    val seriesTitle: String,
    val books: List<OfflineBookManifest>,
    val completedCount: Int,
    val totalCount: Int,
    val readCount: Int,
    val totalBytes: Long,
    val coverFile: File?,
    val latestUpdatedAtMs: Long,
) {
    companion object {
        /** Pure in-memory series grouping without disk I/O (safe on Compose main thread). */
        fun fromManifests(
            manifests: List<OfflineBookManifest>,
            completedOnly: Boolean = false,
            coverResolver: (OfflineBookManifest) -> File? = { null },
        ): List<OfflineSeriesSummary> {
            val filtered = if (completedOnly) {
                manifests.filter { it.status == OfflineDownloadStatus.COMPLETED }
            } else {
                manifests
            }
            if (filtered.isEmpty()) return emptyList()
            val grouped = LinkedHashMap<String, MutableList<OfflineBookManifest>>()
            for (m in filtered) {
                val bucket = grouped[m.seriesId]
                if (bucket != null) {
                    bucket.add(m)
                } else {
                    grouped[m.seriesId] = mutableListOf(m)
                }
            }
            val out = ArrayList<OfflineSeriesSummary>(grouped.size)
            for ((seriesId, list) in grouped) {
                list.sortWith(
                    compareBy<OfflineBookManifest> { it.bookNumberSort }
                        .thenBy { it.bookTitle.lowercase(Locale.ROOT) }
                        .thenBy { it.bookId },
                )
                val title = list.firstOrNull { it.seriesTitle.isNotBlank() }?.seriesTitle ?: seriesId
                var completed = 0
                var read = 0
                var bytes = 0L
                var latestTs = 0L
                var cover: File? = null
                for (item in list) {
                    if (item.status == OfflineDownloadStatus.COMPLETED) completed++
                    if (item.readCompleted) read++
                    bytes += item.bytesOnDisk
                    if (item.updatedAtMs > latestTs) latestTs = item.updatedAtMs
                    if (cover == null) {
                        cover = coverResolver(item)
                    }
                }
                out.add(
                    OfflineSeriesSummary(
                        seriesId = seriesId,
                        seriesTitle = title,
                        books = list,
                        completedCount = completed,
                        totalCount = list.size,
                        readCount = read,
                        totalBytes = bytes,
                        coverFile = cover,
                        latestUpdatedAtMs = latestTs,
                    ),
                )
            }
            out.sortByDescending { it.latestUpdatedAtMs }
            return out
        }
    }
}

data class OfflineStorageStats(
    val scopeHash: String,
    val bookCount: Int,
    val completedBookCount: Int,
    val seriesCount: Int,
    val totalBytes: Long,
    val availableDiskBytes: Long,
) {
    companion object {
        /** Pure in-memory storage summary derived from cached queue manifests + async StatFs bytes. */
        fun fromManifests(
            scopeHash: String,
            manifests: List<OfflineBookManifest>,
            availableDiskBytes: Long,
        ): OfflineStorageStats {
            val seriesIds = HashSet<String>()
            var completed = 0
            var totalBytes = 0L
            for (m in manifests) {
                seriesIds.add(m.seriesId)
                if (m.status == OfflineDownloadStatus.COMPLETED) completed++
                totalBytes += m.bytesOnDisk
            }
            return OfflineStorageStats(
                scopeHash = scopeHash,
                bookCount = manifests.size,
                completedBookCount = completed,
                seriesCount = seriesIds.size,
                totalBytes = totalBytes,
                availableDiskBytes = availableDiskBytes,
            )
        }
    }
}

data class OfflineCleanupResult(
    val deletedBooks: Int,
    val freedBytes: Long,
)

data class OfflineQueueSnapshot(
    val scopeHash: String = "",
    val activeBookId: String? = null,
    val books: List<OfflineBookManifest> = emptyList(),
    val queuedCount: Int = 0,
    val downloadingCount: Int = 0,
    val pausedCount: Int = 0,
    val completedCount: Int = 0,
    val failedCount: Int = 0,
    val isRunning: Boolean = false,
    val updatedAtMs: Long = 0L,
) {
    val activeBook: OfflineBookManifest?
        get() = activeBookId?.let { id -> books.firstOrNull { it.bookId == id } }

    fun manifestByBookId(bookId: String): OfflineBookManifest? =
        books.firstOrNull { it.bookId == bookId }

    fun statusMap(): Map<String, OfflineBookManifest> {
        val map = LinkedHashMap<String, OfflineBookManifest>(books.size)
        for (item in books) {
            map[item.bookId] = item
        }
        return map
    }

    companion object {
        fun fromBooks(
            scopeHash: String,
            books: List<OfflineBookManifest>,
            activeBookId: String?,
            isRunning: Boolean,
            updatedAtMs: Long,
        ): OfflineQueueSnapshot {
            var queued = 0
            var downloading = 0
            var paused = 0
            var completed = 0
            var failed = 0
            for (item in books) {
                when (item.status) {
                    OfflineDownloadStatus.QUEUED -> queued++
                    OfflineDownloadStatus.DOWNLOADING -> downloading++
                    OfflineDownloadStatus.PAUSED -> paused++
                    OfflineDownloadStatus.COMPLETED -> completed++
                    OfflineDownloadStatus.FAILED -> failed++
                }
            }
            return OfflineQueueSnapshot(
                scopeHash = scopeHash,
                activeBookId = activeBookId,
                books = books,
                queuedCount = queued,
                downloadingCount = downloading,
                pausedCount = paused,
                completedCount = completed,
                failedCount = failed,
                isRunning = isRunning,
                updatedAtMs = updatedAtMs,
            )
        }
    }
}
