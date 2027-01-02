// INVARIANT(§6.12)

package io.github.xjogger.fakekomga115.offline

import android.content.Context
import java.io.File
import java.io.IOException
import java.util.UUID

/** Complete local offline comic bundle resolved without any network calls. */
data class OfflineComicBundle(
    val manifest: OfflineBookManifest,
    val pagesIndex: OfflinePagesIndex,
    val pageFiles: Map<Int, File>,
)

/**
 * Zero-network local page & metadata data source backed by [OfflineComicStore] for a single
 * `(serverOrigin, userId)` [OfflineScopeKey].
 *
 * Shared by Android Standard (keeping AI bubble detection, free loupe, and color filters 100%
 * operational in airplane mode) and Android E-Ink (feeding undithered local pages directly to
 * `libmangaresample.so`).
 */
class OfflinePageDataSource(
    private val store: OfflineComicStore,
    val scopeKey: OfflineScopeKey,
) {
    private val readyBooksLock = Any()
    private val cachedBundles = LinkedHashMap<String, OfflineComicBundle>()

    fun isComicReady(bookId: String): Boolean {
        if (!scopeKey.isValid || !OfflinePathSafety.isValidId(bookId)) return false
        val manifest = store.readManifest(scopeKey.scopeHash, bookId) ?: return false
        if (manifest.mediaKind != OfflineMediaKind.COMIC_PAGES) return false
        return store.isBookReadyOffline(scopeKey.scopeHash, bookId)
    }

    fun loadComicBundle(bookId: String): OfflineComicBundle? {
        if (!scopeKey.isValid || !OfflinePathSafety.isValidId(bookId)) return null
        val manifest = store.readManifest(scopeKey.scopeHash, bookId) ?: return null
        if (manifest.status != OfflineDownloadStatus.COMPLETED || manifest.mediaKind != OfflineMediaKind.COMIC_PAGES) {
            return null
        }
        val index = store.readPagesIndex(scopeKey.scopeHash, bookId) ?: return null
        if (index.pages.isEmpty()) return null
        val expectedTotal = if (manifest.totalPages > 0) manifest.totalPages else index.pages.size
        if (index.pages.size < expectedTotal) return null

        val filesMap = LinkedHashMap<Int, File>(index.pages.size)
        for (record in index.pages) {
            val file = runCatching { store.pageFile(scopeKey.scopeHash, bookId, record) }.getOrNull() ?: return null
            if (!file.isFile || file.length() <= 0L) return null
            filesMap[record.number] = file
        }
        val bundle = OfflineComicBundle(manifest = manifest, pagesIndex = index, pageFiles = filesMap)
        synchronized(readyBooksLock) {
            cachedBundles[bookId] = bundle
            while (cachedBundles.size > MAX_CACHED_BUNDLES) {
                val oldest = cachedBundles.keys.firstOrNull() ?: break
                cachedBundles.remove(oldest)
            }
        }
        return bundle
    }

    /**
     * Resolves a local page image file for zero-copy streaming in `ReaderPageStore` (`open`,
     * `openWithOffload`, `openCachedOnly`, and `exportImage`). Returns `null` if the book is not
     * completely cached offline so online reading continues untouched.
     */
    fun resolvePageFile(bookId: String, pageNumber: Int): File? {
        if (!scopeKey.isValid || !OfflinePathSafety.isValidId(bookId) || pageNumber < 1) return null
        synchronized(readyBooksLock) {
            cachedBundles[bookId]?.pageFiles?.get(pageNumber)?.let { cached ->
                if (cached.isFile && cached.length() > 0L) return cached
            }
        }
        if (!isComicReady(bookId)) return null
        return store.resolveCompletedPageFile(scopeKey.scopeHash, bookId, pageNumber)
    }

    /** Finds the adjacent completed offline comic in the same series for airplane-mode navigation. */
    fun findSibling(seriesId: String, currentBookId: String, forward: Boolean): OfflineBookManifest? {
        if (!scopeKey.isValid || seriesId.isBlank()) return null
        val completed = store.listBooksForSeries(scopeKey.scopeHash, seriesId)
            .filter { it.status == OfflineDownloadStatus.COMPLETED && it.mediaKind == OfflineMediaKind.COMIC_PAGES }
        val idx = completed.indexOfFirst { it.bookId == currentBookId }
        if (idx < 0) return null
        val targetIdx = if (forward) idx + 1 else idx - 1
        return completed.getOrNull(targetIdx)
    }

    fun resolveOfflineEpub(bookId: String): Pair<OfflineBookManifest, File>? {
        if (!scopeKey.isValid || !OfflinePathSafety.isValidId(bookId)) return null
        val manifest = store.readManifest(scopeKey.scopeHash, bookId) ?: return null
        if (manifest.status != OfflineDownloadStatus.COMPLETED || manifest.mediaKind != OfflineMediaKind.EPUB_REFLOW) {
            return null
        }
        val epubFile = store.epubFile(scopeKey.scopeHash, bookId)
        if (!epubFile.isFile || epubFile.length() <= 0L) return null
        return manifest to epubFile
    }

    /**
     * Stages a transient copy of a private offline `book.epub` under `cacheDir/shared_books/shared-epubs/`
     * so `FileProvider` can grant read access to external EPUB readers without ever exposing
     * `filesDir/offline_comics/`.
     */
    fun prepareOfflineEpubForExternalViewer(context: Context, bookId: String): Pair<File, String>? {
        val (manifest, sourceFile) = resolveOfflineEpub(bookId) ?: return null
        val rawName = manifest.epubFileName.ifBlank {
            val base = manifest.bookTitle.ifBlank { manifest.bookId }.replace(Regex("[\\\\/:*?\"<>|]"), "_")
            if (base.endsWith(".epub", ignoreCase = true)) base else "$base.epub"
        }
        val dir = File(context.cacheDir, "shared_books/shared-epubs")
        if (!dir.exists() && !dir.mkdirs() && !dir.isDirectory) {
            throw IOException("Failed to prepare shared EPUB directory")
        }
        val staged = File(dir, "${UUID.randomUUID()}-$rawName")
        sourceFile.inputStream().use { input ->
            staged.outputStream().buffered().use { output ->
                input.copyTo(output)
                output.flush()
            }
        }
        return staged to rawName
    }

    fun invalidateCache(bookId: String) {
        synchronized(readyBooksLock) {
            cachedBundles.remove(bookId)
        }
    }

    companion object {
        private const val MAX_CACHED_BUNDLES = 8
    }
}
