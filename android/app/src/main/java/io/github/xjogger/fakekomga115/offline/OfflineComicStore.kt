// INVARIANT(§6.17)

package io.github.xjogger.fakekomga115.offline

import android.content.Context
import android.os.StatFs
import org.json.JSONObject
import java.io.File
import java.io.FileOutputStream
import java.io.IOException
import java.nio.charset.StandardCharsets

/**
 * Private-sandbox multi-tenant offline comic & EPUB store.
 *
 * All assets live strictly inside `context.filesDir/offline_comics/<scopeHash>/<bookId>/`
 * with a `.nomedia` sentinel at the sandbox root — NEVER in public `Download` or `MediaStore`.
 * Metadata files (`manifest.json`, `pages_index.json`) use atomic `.tmp` + `fsync` + rename.
 */
class OfflineComicStore(
    val rootDir: File,
    private val freeSpaceProvider: (File) -> Long = ::queryAvailableBytes,
    private val wallClockMs: () -> Long = System::currentTimeMillis,
) {
    constructor(context: Context) : this(
        rootDir = File((context.applicationContext ?: context).filesDir, OFFLINE_ROOT_DIR_NAME),
    )

    // Process-wide lock bucketed by canonical rootDir path so separate store instances targeting
    // the same sandbox directory never race on atomic `.tmp` writes or deletes.
    private val ioLock: Any = lockForRoot(rootDir)

    fun ensureRootReady(): File = synchronized(ioLock) {
        if (!rootDir.exists() && !rootDir.mkdirs() && !rootDir.isDirectory) {
            throw IOException("Failed to create offline sandbox directory")
        }
        val noMedia = File(rootDir, NO_MEDIA_FILE)
        if (!noMedia.exists()) {
            runCatching { noMedia.createNewFile() }
        }
        rootDir
    }

    fun scopeDir(scopeHash: String): File {
        val safeScope = OfflinePathSafety.requireSafeScopeHash(scopeHash)
        val root = ensureRootReady()
        return OfflinePathSafety.requireContainedChild(root, File(root, safeScope))
    }

    fun bookDir(scopeHash: String, bookId: String): File {
        val safeBookId = OfflinePathSafety.requireSafeId(bookId)
        val sDir = scopeDir(scopeHash)
        return OfflinePathSafety.requireContainedChild(sDir, File(sDir, safeBookId))
    }

    fun pagesDir(scopeHash: String, bookId: String): File =
        File(bookDir(scopeHash, bookId), PAGES_DIR_NAME)

    fun manifestFile(scopeHash: String, bookId: String): File =
        File(bookDir(scopeHash, bookId), MANIFEST_FILE_NAME)

    fun pagesIndexFile(scopeHash: String, bookId: String): File =
        File(bookDir(scopeHash, bookId), PAGES_INDEX_FILE_NAME)

    fun coverFile(scopeHash: String, bookId: String, fileName: String = OfflineBookManifest.DEFAULT_COVER_FILE): File {
        val safeName = if (OfflinePathSafety.isValidSimpleFileName(fileName)) {
            fileName
        } else {
            OfflineBookManifest.DEFAULT_COVER_FILE
        }
        val dir = bookDir(scopeHash, bookId)
        return OfflinePathSafety.requireContainedChild(dir, File(dir, safeName))
    }

    /** Zero-I/O validated cover path hint for main-thread Compose keys (never calls stat/canonicalFile). */
    fun coverFileHintNoIo(
        scopeHash: String,
        bookId: String,
        fileName: String = OfflineBookManifest.DEFAULT_COVER_FILE,
    ): File? {
        if (!OfflinePathSafety.isValidScopeHash(scopeHash) || !OfflinePathSafety.isValidId(bookId)) return null
        val safeName = if (OfflinePathSafety.isValidSimpleFileName(fileName)) {
            fileName
        } else {
            OfflineBookManifest.DEFAULT_COVER_FILE
        }
        return File(File(File(rootDir, scopeHash), bookId), safeName)
    }

    fun epubFile(scopeHash: String, bookId: String): File =
        File(bookDir(scopeHash, bookId), EPUB_FILE_NAME)

    fun pageFile(scopeHash: String, bookId: String, record: OfflinePageRecord): File {
        if (!OfflinePathSafety.isValidSimpleFileName(record.fileName)) {
            throw IllegalArgumentException("Invalid offline page file name")
        }
        val dir = pagesDir(scopeHash, bookId)
        return OfflinePathSafety.requireContainedChild(dir, File(dir, record.fileName))
    }

    fun readManifest(scopeHash: String, bookId: String): OfflineBookManifest? {
        if (!OfflinePathSafety.isValidScopeHash(scopeHash) || !OfflinePathSafety.isValidId(bookId)) return null
        return synchronized(ioLock) {
            readManifestLocked(manifestFile(scopeHash, bookId))
        }
    }

    fun writeManifest(manifest: OfflineBookManifest) {
        OfflinePathSafety.requireSafeScopeHash(manifest.scopeHash)
        OfflinePathSafety.requireSafeId(manifest.bookId)
        synchronized(ioLock) {
            val dir = bookDir(manifest.scopeHash, manifest.bookId)
            ensureDirLocked(dir)
            val target = File(dir, MANIFEST_FILE_NAME)
            writeAtomicUtf8Locked(target, manifest.toJson().toString())
        }
    }

    /**
     * Atomically reads, transforms, and persists an existing manifest under [ioLock].
     * Returns `null` without recreating deleted directories if the manifest no longer exists.
     */
    fun updateManifestIfExists(
        scopeHash: String,
        bookId: String,
        transform: (OfflineBookManifest) -> OfflineBookManifest,
    ): OfflineBookManifest? {
        if (!OfflinePathSafety.isValidScopeHash(scopeHash) || !OfflinePathSafety.isValidId(bookId)) return null
        return synchronized(ioLock) {
            val target = manifestFile(scopeHash, bookId)
            val existing = readManifestLocked(target) ?: return@synchronized null
            val updated = transform(existing)
            writeAtomicUtf8Locked(target, updated.toJson().toString())
            updated
        }
    }

    /**
     * Atomically reads, transforms, and persists a manifest only if it still exists and is
     * currently [OfflineDownloadStatus.DOWNLOADING] (guards against pause/delete races).
     */
    fun updateManifestIfDownloading(
        scopeHash: String,
        bookId: String,
        transform: (OfflineBookManifest) -> OfflineBookManifest,
    ): OfflineBookManifest? {
        if (!OfflinePathSafety.isValidScopeHash(scopeHash) || !OfflinePathSafety.isValidId(bookId)) return null
        return synchronized(ioLock) {
            val target = manifestFile(scopeHash, bookId)
            val existing = readManifestLocked(target) ?: return@synchronized null
            if (existing.status != OfflineDownloadStatus.DOWNLOADING) return@synchronized null
            val updated = transform(existing)
            writeAtomicUtf8Locked(target, updated.toJson().toString())
            updated
        }
    }

    fun readPagesIndex(scopeHash: String, bookId: String): OfflinePagesIndex? {
        if (!OfflinePathSafety.isValidScopeHash(scopeHash) || !OfflinePathSafety.isValidId(bookId)) return null
        return synchronized(ioLock) {
            val file = pagesIndexFile(scopeHash, bookId)
            if (!file.isFile || file.length() <= 0L) return@synchronized null
            runCatching {
                val raw = file.readText(StandardCharsets.UTF_8)
                OfflinePagesIndex.fromJson(JSONObject(raw))
            }.getOrNull()
        }
    }

    fun writePagesIndex(scopeHash: String, index: OfflinePagesIndex) {
        OfflinePathSafety.requireSafeScopeHash(scopeHash)
        OfflinePathSafety.requireSafeId(index.bookId)
        synchronized(ioLock) {
            val dir = bookDir(scopeHash, index.bookId)
            ensureDirLocked(dir)
            val target = File(dir, PAGES_INDEX_FILE_NAME)
            writeAtomicUtf8Locked(target, index.toJson().toString())
        }
    }

    fun writePagesIndexIfDownloading(scopeHash: String, index: OfflinePagesIndex): Boolean {
        OfflinePathSafety.requireSafeScopeHash(scopeHash)
        OfflinePathSafety.requireSafeId(index.bookId)
        return synchronized(ioLock) {
            val existing = readManifestLocked(manifestFile(scopeHash, index.bookId)) ?: return@synchronized false
            if (existing.status != OfflineDownloadStatus.DOWNLOADING) return@synchronized false
            val dir = bookDir(scopeHash, index.bookId)
            ensureDirLocked(dir)
            val target = File(dir, PAGES_INDEX_FILE_NAME)
            writeAtomicUtf8Locked(target, index.toJson().toString())
            true
        }
    }

    fun writeCoverBytes(scopeHash: String, bookId: String, bytes: ByteArray): File {
        if (bytes.isEmpty()) throw IOException("Empty offline cover bytes")
        return synchronized(ioLock) {
            val dir = bookDir(scopeHash, bookId)
            ensureDirLocked(dir)
            val target = File(dir, OfflineBookManifest.DEFAULT_COVER_FILE)
            writeAtomicBytesLocked(target, bytes)
            target
        }
    }

    fun writeCoverBytesIfExists(scopeHash: String, bookId: String, bytes: ByteArray): File? {
        if (bytes.isEmpty()) return null
        if (!OfflinePathSafety.isValidScopeHash(scopeHash) || !OfflinePathSafety.isValidId(bookId)) return null
        return synchronized(ioLock) {
            val existing = readManifestLocked(manifestFile(scopeHash, bookId)) ?: return@synchronized null
            if (existing.status != OfflineDownloadStatus.DOWNLOADING && existing.status != OfflineDownloadStatus.COMPLETED) {
                return@synchronized null
            }
            val dir = bookDir(scopeHash, bookId)
            ensureDirLocked(dir)
            val target = File(dir, OfflineBookManifest.DEFAULT_COVER_FILE)
            writeAtomicBytesLocked(target, bytes)
            target
        }
    }

    fun createPagePartFile(scopeHash: String, bookId: String, pageNumber: Int): File {
        require(pageNumber >= 1) { "pageNumber must be >= 1" }
        val pDir = synchronized(ioLock) {
            val dir = pagesDir(scopeHash, bookId)
            ensureDirLocked(dir)
            dir
        }
        val prefix = String.format(java.util.Locale.ROOT, "%05d", pageNumber)
        return File(pDir, "$prefix.part")
    }

    fun createPagePartFileIfDownloading(scopeHash: String, bookId: String, pageNumber: Int): File? {
        require(pageNumber >= 1) { "pageNumber must be >= 1" }
        return synchronized(ioLock) {
            val existing = readManifestLocked(manifestFile(scopeHash, bookId)) ?: return@synchronized null
            if (existing.status != OfflineDownloadStatus.DOWNLOADING) return@synchronized null
            val dir = pagesDir(scopeHash, bookId)
            ensureDirLocked(dir)
            val prefix = String.format(java.util.Locale.ROOT, "%05d", pageNumber)
            File(dir, "$prefix.part")
        }
    }

    fun commitPagePartFile(
        scopeHash: String,
        bookId: String,
        pageNumber: Int,
        extension: String,
        partFile: File,
    ): File = synchronized(ioLock) {
        val pDir = pagesDir(scopeHash, bookId)
        ensureDirLocked(pDir)
        val fileName = OfflineBatchPlanner.formatPageFileName(pageNumber, extension)
        val target = OfflinePathSafety.requireContainedChild(pDir, File(pDir, fileName))
        moveAtomicallyLocked(partFile, target)
        target
    }

    /**
     * Atomically verifies under [ioLock] that the book still exists and is `DOWNLOADING` before
     * committing [partFile] and monotonically advancing `downloadedPages` while preserving any
     * concurrent `lastReadPage` / `readCompleted` updates from the reader.
     */
    fun commitPageAndUpdateProgressIfDownloading(
        scopeHash: String,
        bookId: String,
        pageNumber: Int,
        extension: String,
        partFile: File,
        mediaType: String,
        width: Int,
        height: Int,
        writtenBytes: Long,
        nowMs: Long = wallClockMs(),
    ): Pair<OfflinePageRecord, OfflineBookManifest>? = synchronized(ioLock) {
        val mFile = manifestFile(scopeHash, bookId)
        val latest = readManifestLocked(mFile)
        if (latest == null || latest.status != OfflineDownloadStatus.DOWNLOADING) {
            runCatching { partFile.delete() }
            return@synchronized null
        }
        val pDir = pagesDir(scopeHash, bookId)
        ensureDirLocked(pDir)
        val fileName = OfflineBatchPlanner.formatPageFileName(pageNumber, extension)
        val target = OfflinePathSafety.requireContainedChild(pDir, File(pDir, fileName))
        moveAtomicallyLocked(partFile, target)
        val record = OfflinePageRecord(
            number = pageNumber,
            fileName = target.name,
            mediaType = mediaType,
            width = width,
            height = height,
            sizeBytes = writtenBytes,
        )
        val nextDone = (latest.downloadedPages + 1).let { count ->
            if (latest.totalPages > 0) count.coerceAtMost(latest.totalPages) else count
        }
        val updated = latest.copy(
            downloadedPages = maxOf(latest.downloadedPages, nextDone),
            bytesOnDisk = (latest.bytesOnDisk + writtenBytes).coerceAtLeast(0L),
            updatedAtMs = nowMs.coerceAtLeast(latest.updatedAtMs),
        )
        writeAtomicUtf8Locked(mFile, updated.toJson().toString())
        record to updated
    }

    fun createEpubPartFile(scopeHash: String, bookId: String): File = synchronized(ioLock) {
        val dir = bookDir(scopeHash, bookId)
        ensureDirLocked(dir)
        File(dir, "$EPUB_FILE_NAME.part")
    }

    fun createEpubPartFileIfDownloading(scopeHash: String, bookId: String): File? = synchronized(ioLock) {
        val existing = readManifestLocked(manifestFile(scopeHash, bookId)) ?: return@synchronized null
        if (existing.status != OfflineDownloadStatus.DOWNLOADING) return@synchronized null
        val dir = bookDir(scopeHash, bookId)
        ensureDirLocked(dir)
        File(dir, "$EPUB_FILE_NAME.part")
    }

    fun commitEpubPartFile(scopeHash: String, bookId: String, partFile: File): File = synchronized(ioLock) {
        val dir = bookDir(scopeHash, bookId)
        ensureDirLocked(dir)
        val target = File(dir, EPUB_FILE_NAME)
        moveAtomicallyLocked(partFile, target)
        target
    }

    fun commitEpubAndCompleteIfDownloading(
        scopeHash: String,
        bookId: String,
        partFile: File,
        epubFileName: String,
        nowMs: Long = wallClockMs(),
    ): OfflineBookManifest? = synchronized(ioLock) {
        val mFile = manifestFile(scopeHash, bookId)
        val latest = readManifestLocked(mFile)
        if (latest == null || latest.status != OfflineDownloadStatus.DOWNLOADING) {
            runCatching { partFile.delete() }
            return@synchronized null
        }
        val dir = bookDir(scopeHash, bookId)
        ensureDirLocked(dir)
        val target = File(dir, EPUB_FILE_NAME)
        moveAtomicallyLocked(partFile, target)
        val finalBytes = computeDirectoryBytes(dir)
        val updated = latest.copy(
            mediaKind = OfflineMediaKind.EPUB_REFLOW,
            totalPages = 1,
            downloadedPages = 1,
            bytesOnDisk = finalBytes,
            status = OfflineDownloadStatus.COMPLETED,
            pauseReason = OfflinePauseReason.NONE,
            errorMessage = "",
            epubFileName = epubFileName.ifBlank { "${bookId}.epub" },
            updatedAtMs = nowMs.coerceAtLeast(latest.updatedAtMs),
        )
        writeAtomicUtf8Locked(mFile, updated.toJson().toString())
        updated
    }

    /**
     * Scans `pages/` and `pages_index.json` for already-completed non-zero page files to support
     * resumable downloads after interruption; prunes leftover `.part` files cleanly.
     */
    fun scanExistingCompletedPages(scopeHash: String, bookId: String): Map<Int, OfflinePageRecord> =
        synchronized(ioLock) {
            val pDir = pagesDir(scopeHash, bookId)
            if (!pDir.isDirectory) return@synchronized emptyMap()
            val indexedByNum = LinkedHashMap<Int, OfflinePageRecord>()
            val existingIndex = readPagesIndex(scopeHash, bookId)
            if (existingIndex != null) {
                for (item in existingIndex.pages) {
                    indexedByNum[item.number] = item
                }
            }

            val out = LinkedHashMap<Int, OfflinePageRecord>()
            val listed = pDir.listFiles() ?: return@synchronized emptyMap()
            for (file in listed) {
                if (!file.isFile) continue
                if (file.name.endsWith(".part") || file.name.endsWith(".tmp")) {
                    runCatching { file.delete() }
                    continue
                }
                if (file.length() <= 0L) {
                    runCatching { file.delete() }
                    continue
                }
                val dotIdx = file.name.indexOf('.')
                val numPart = if (dotIdx > 0) file.name.substring(0, dotIdx) else continue
                val pageNum = numPart.toIntOrNull() ?: continue
                if (pageNum < 1) continue
                val prev = indexedByNum[pageNum]
                out[pageNum] = OfflinePageRecord(
                    number = pageNum,
                    fileName = file.name,
                    mediaType = prev?.mediaType ?: inferMimeFromExtension(file.name.substring(dotIdx + 1)),
                    width = prev?.width ?: 0,
                    height = prev?.height ?: 0,
                    sizeBytes = file.length(),
                )
            }
            out
        }

    fun resolveCompletedPageFile(scopeHash: String, bookId: String, pageNumber: Int): File? {
        if (!OfflinePathSafety.isValidScopeHash(scopeHash) || !OfflinePathSafety.isValidId(bookId) || pageNumber < 1) {
            return null
        }
        return synchronized(ioLock) {
            val idx = readPagesIndex(scopeHash, bookId)
            val record = idx?.pages?.firstOrNull { it.number == pageNumber }
            if (record != null) {
                val candidate = runCatching { pageFile(scopeHash, bookId, record) }.getOrNull()
                if (candidate != null && candidate.isFile && candidate.length() > 0L) {
                    return@synchronized candidate
                }
            }
            val pDir = pagesDir(scopeHash, bookId)
            if (!pDir.isDirectory) return@synchronized null
            val prefix = String.format(java.util.Locale.ROOT, "%05d.", pageNumber)
            val listed = pDir.listFiles() ?: return@synchronized null
            for (file in listed) {
                if (file.isFile && !file.name.endsWith(".part") && file.name.startsWith(prefix) && file.length() > 0L) {
                    return@synchronized file
                }
            }
            null
        }
    }

    /** Returns `true` iff the book is marked `COMPLETED` and its local payload files exist on disk. */
    fun isBookReadyOffline(scopeHash: String, bookId: String): Boolean {
        val manifest = readManifest(scopeHash, bookId) ?: return false
        if (manifest.status != OfflineDownloadStatus.COMPLETED) return false
        return when (manifest.mediaKind) {
            OfflineMediaKind.EPUB_REFLOW -> {
                val file = epubFile(scopeHash, bookId)
                file.isFile && file.length() > 0L
            }
            OfflineMediaKind.COMIC_PAGES -> {
                val index = readPagesIndex(scopeHash, bookId) ?: return false
                if (index.pages.isEmpty()) return false
                val expectedTotal = if (manifest.totalPages > 0) manifest.totalPages else index.pages.size
                if (index.pages.size < expectedTotal) return false
                for (rec in index.pages) {
                    val f = runCatching { pageFile(scopeHash, bookId, rec) }.getOrNull() ?: return false
                    if (!f.isFile || f.length() <= 0L) return false
                }
                true
            }
        }
    }

    fun recomputeBookBytesOnDisk(scopeHash: String, bookId: String): Long = synchronized(ioLock) {
        val dir = bookDir(scopeHash, bookId)
        computeDirectoryBytes(dir)
    }

    fun listManifests(scopeHash: String): List<OfflineBookManifest> {
        if (!OfflinePathSafety.isValidScopeHash(scopeHash)) return emptyList()
        return synchronized(ioLock) {
            val sDir = scopeDir(scopeHash)
            if (!sDir.isDirectory) return@synchronized emptyList()
            val dirs = sDir.listFiles() ?: return@synchronized emptyList()
            val out = ArrayList<OfflineBookManifest>(dirs.size)
            for (child in dirs) {
                if (!child.isDirectory) continue
                val manifest = readManifestLocked(File(child, MANIFEST_FILE_NAME)) ?: continue
                if (manifest.scopeHash == scopeHash) {
                    out.add(manifest)
                }
            }
            out.sortWith(
                compareBy<OfflineBookManifest> { it.seriesTitle.lowercase(java.util.Locale.ROOT) }
                    .thenBy { it.bookNumberSort }
                    .thenBy { it.bookTitle.lowercase(java.util.Locale.ROOT) }
                    .thenBy { it.bookId },
            )
            out
        }
    }

    fun listBooksForSeries(scopeHash: String, seriesId: String): List<OfflineBookManifest> {
        if (seriesId.isBlank()) return emptyList()
        return listManifests(scopeHash)
            .filter { it.seriesId == seriesId }
            .sortedWith(
                compareBy<OfflineBookManifest> { it.bookNumberSort }
                    .thenBy { it.bookTitle.lowercase(java.util.Locale.ROOT) }
                    .thenBy { it.bookId },
            )
    }

    fun listSeriesSummaries(scopeHash: String, completedOnly: Boolean = false): List<OfflineSeriesSummary> {
        val manifests = listManifests(scopeHash)
        return OfflineSeriesSummary.fromManifests(manifests, completedOnly) { item ->
            val candidate = coverFile(scopeHash, item.bookId, item.coverFile)
            candidate.takeIf { it.isFile && it.length() > 0L }
        }
    }

    fun updateReadingProgress(
        scopeHash: String,
        bookId: String,
        page: Int,
        completed: Boolean,
        nowMs: Long = wallClockMs(),
    ): OfflineBookManifest? {
        if (!OfflinePathSafety.isValidScopeHash(scopeHash) || !OfflinePathSafety.isValidId(bookId)) return null
        return synchronized(ioLock) {
            val file = manifestFile(scopeHash, bookId)
            val existing = readManifestLocked(file) ?: return@synchronized null
            val clampedPage = if (existing.totalPages > 0) {
                page.coerceIn(1, existing.totalPages)
            } else {
                page.coerceAtLeast(1)
            }
            val updated = existing.copy(
                lastReadPage = clampedPage,
                readCompleted = completed,
                updatedAtMs = nowMs.coerceAtLeast(existing.updatedAtMs),
            )
            writeAtomicUtf8Locked(file, updated.toJson().toString())
            updated
        }
    }

    fun deleteBook(scopeHash: String, bookId: String): Long {
        if (!OfflinePathSafety.isValidScopeHash(scopeHash) || !OfflinePathSafety.isValidId(bookId)) return 0L
        return synchronized(ioLock) {
            val dir = bookDir(scopeHash, bookId)
            if (!dir.exists()) return@synchronized 0L
            val bytes = computeDirectoryBytes(dir)
            dir.deleteRecursively()
            bytes
        }
    }

    fun deleteSeries(scopeHash: String, seriesId: String): OfflineCleanupResult {
        if (!OfflinePathSafety.isValidScopeHash(scopeHash) || seriesId.isBlank()) {
            return OfflineCleanupResult(0, 0L)
        }
        val books = listBooksForSeries(scopeHash, seriesId)
        var deleted = 0
        var freed = 0L
        for (book in books) {
            val bytes = deleteBook(scopeHash, book.bookId)
            deleted++
            freed += bytes
        }
        return OfflineCleanupResult(deleted, freed)
    }

    /** Deletes all books marked `readCompleted == true` within [scopeHash]. */
    fun deleteCompletedBooks(scopeHash: String): OfflineCleanupResult {
        if (!OfflinePathSafety.isValidScopeHash(scopeHash)) return OfflineCleanupResult(0, 0L)
        val manifests = listManifests(scopeHash)
        var deleted = 0
        var freed = 0L
        for (item in manifests) {
            if (item.readCompleted) {
                freed += deleteBook(scopeHash, item.bookId)
                deleted++
            }
        }
        return OfflineCleanupResult(deleted, freed)
    }

    /** Deletes all non-completed (queued/downloading/paused/failed) books within [scopeHash]. */
    fun deleteIncompleteBooks(scopeHash: String): OfflineCleanupResult {
        if (!OfflinePathSafety.isValidScopeHash(scopeHash)) return OfflineCleanupResult(0, 0L)
        val manifests = listManifests(scopeHash)
        var deleted = 0
        var freed = 0L
        for (item in manifests) {
            if (item.status != OfflineDownloadStatus.COMPLETED) {
                freed += deleteBook(scopeHash, item.bookId)
                deleted++
            }
        }
        return OfflineCleanupResult(deleted, freed)
    }

    /** Explicitly clears all offline downloads for [scopeHash] (opt-in on sign-out or settings). */
    fun clearScope(scopeHash: String): OfflineCleanupResult {
        if (!OfflinePathSafety.isValidScopeHash(scopeHash)) return OfflineCleanupResult(0, 0L)
        return synchronized(ioLock) {
            val sDir = scopeDir(scopeHash)
            if (!sDir.exists()) return@synchronized OfflineCleanupResult(0, 0L)
            val count = sDir.listFiles()?.count { it.isDirectory } ?: 0
            val bytes = computeDirectoryBytes(sDir)
            sDir.deleteRecursively()
            OfflineCleanupResult(count, bytes)
        }
    }

    fun clearAllScopes(): OfflineCleanupResult = synchronized(ioLock) {
        if (!rootDir.exists()) return@synchronized OfflineCleanupResult(0, 0L)
        val scopes = rootDir.listFiles() ?: return@synchronized OfflineCleanupResult(0, 0L)
        var deletedBooks = 0
        var freedBytes = 0L
        for (child in scopes) {
            if (!child.isDirectory) continue
            deletedBooks += child.listFiles()?.count { it.isDirectory } ?: 0
            freedBytes += computeDirectoryBytes(child)
            child.deleteRecursively()
        }
        OfflineCleanupResult(deletedBooks, freedBytes)
    }

    fun hasAnyOfflineBooks(scopeHash: String): Boolean =
        listManifests(scopeHash).any { it.status == OfflineDownloadStatus.COMPLETED }

    fun availableFreeStorageBytes(): Long {
        val dir = runCatching { ensureRootReady() }.getOrElse { rootDir }
        return runCatching { freeSpaceProvider(dir) }.getOrDefault(Long.MAX_VALUE)
    }

    fun getStorageStats(scopeHash: String): OfflineStorageStats =
        OfflineStorageStats.fromManifests(scopeHash, listManifests(scopeHash), availableFreeStorageBytes())

    private fun readManifestLocked(file: File): OfflineBookManifest? {
        if (!file.isFile || file.length() <= 0L) return null
        return runCatching {
            val raw = file.readText(StandardCharsets.UTF_8)
            OfflineBookManifest.fromJson(JSONObject(raw))
        }.getOrNull()
    }

    private fun ensureDirLocked(dir: File) {
        if (!dir.exists() && !dir.mkdirs() && !dir.isDirectory) {
            throw IOException("Failed to create offline directory: ${dir.name}")
        }
    }

    private fun writeAtomicUtf8Locked(target: File, content: String) {
        writeAtomicBytesLocked(target, content.toByteArray(StandardCharsets.UTF_8))
    }

    private fun writeAtomicBytesLocked(target: File, bytes: ByteArray) {
        val parent = target.parentFile ?: throw IOException("Missing parent directory")
        ensureDirLocked(parent)
        val tmp = File(parent, "${target.name}.tmp")
        try {
            FileOutputStream(tmp).use { out ->
                out.write(bytes)
                out.flush()
                runCatching { out.fd.sync() }
            }
            moveAtomicallyLocked(tmp, target)
        } catch (t: Throwable) {
            runCatching { tmp.delete() }
            throw t
        }
    }

    private fun moveAtomicallyLocked(source: File, target: File) {
        if (target.exists() && !source.renameTo(target)) {
            val backup = File(target.parentFile, "${target.name}.bak")
            runCatching { backup.delete() }
            val backedUp = target.renameTo(backup)
            if (source.renameTo(target)) {
                if (backedUp) runCatching { backup.delete() }
                return
            }
            // Fallback copy if filesystem rejects cross-rename
            try {
                source.inputStream().use { input ->
                    FileOutputStream(target).use { output ->
                        input.copyTo(output)
                        output.flush()
                        runCatching { output.fd.sync() }
                    }
                }
                runCatching { source.delete() }
                if (backedUp) runCatching { backup.delete() }
            } catch (t: Throwable) {
                if (backedUp && !target.exists()) {
                    runCatching { backup.renameTo(target) }
                }
                throw t
            }
            return
        }
        if (!target.exists() && !source.renameTo(target)) {
            source.inputStream().use { input ->
                FileOutputStream(target).use { output ->
                    input.copyTo(output)
                    output.flush()
                    runCatching { output.fd.sync() }
                }
            }
            runCatching { source.delete() }
        }
    }

    private fun computeDirectoryBytes(file: File): Long {
        if (!file.exists()) return 0L
        if (file.isFile) return file.length().coerceAtLeast(0L)
        val children = file.listFiles() ?: return 0L
        var sum = 0L
        for (child in children) {
            sum += computeDirectoryBytes(child)
        }
        return sum
    }

    private fun inferMimeFromExtension(ext: String): String = when (ext.lowercase(java.util.Locale.ROOT)) {
        "jpg", "jpeg" -> "image/jpeg"
        "png" -> "image/png"
        "webp" -> "image/webp"
        "gif" -> "image/gif"
        "avif" -> "image/avif"
        "heic", "heif" -> "image/heic"
        "bmp" -> "image/bmp"
        else -> "application/octet-stream"
    }

    companion object {
        const val OFFLINE_ROOT_DIR_NAME = "offline_comics"
        const val NO_MEDIA_FILE = ".nomedia"
        const val MANIFEST_FILE_NAME = "manifest.json"
        const val PAGES_INDEX_FILE_NAME = "pages_index.json"
        const val PAGES_DIR_NAME = "pages"
        const val EPUB_FILE_NAME = "book.epub"

        private val rootLocksGuard = Any()
        private val rootLocks = HashMap<String, Any>()

        internal fun lockForRoot(dir: File): Any {
            val key = runCatching { dir.canonicalFile.path }.getOrElse { dir.absolutePath }
            return synchronized(rootLocksGuard) {
                var existing = rootLocks[key]
                if (existing == null) {
                    existing = Any()
                    rootLocks[key] = existing
                }
                existing
            }
        }

        private fun queryAvailableBytes(dir: File): Long {
            val target = if (dir.exists()) dir else (dir.parentFile ?: dir)
            val stat = StatFs(target.path)
            if (stat.totalBytes > 0L) {
                return stat.availableBytes
            }
            return target.usableSpace.takeIf { it > 0L } ?: Long.MAX_VALUE
        }
    }
}
