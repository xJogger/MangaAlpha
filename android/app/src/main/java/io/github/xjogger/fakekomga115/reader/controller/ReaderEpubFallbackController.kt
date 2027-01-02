// INVARIANT(§6.5, §6.12)

package io.github.xjogger.fakekomga115.reader.controller

import android.Manifest
import android.app.Activity
import android.content.pm.PackageManager
import android.os.Build
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.core.content.ContextCompat
import io.github.xjogger.fakekomga115.i18n.AppStrings
import io.github.xjogger.fakekomga115.reader.data.EpubUnsupportedInfo
import io.github.xjogger.fakekomga115.reader.data.ReaderApi
import io.github.xjogger.fakekomga115.reader.data.ReaderBook
import io.github.xjogger.fakekomga115.reader.data.ReaderHttpError
import io.github.xjogger.fakekomga115.reader.model.DownloadedEpub
import io.github.xjogger.fakekomga115.reader.model.EpubExportHelper
import io.github.xjogger.fakekomga115.reader.ui.EpubUnsupportedUiState
import io.github.xjogger.fakekomga115.reader.ui.ReaderStatus
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Job
import kotlinx.coroutines.launch

internal interface ReaderEpubFallbackHost {
    val activity: Activity
    val readerScope: CoroutineScope
    val api: ReaderApi
    val isOfflineMode: Boolean
    val isClosing: Boolean
    val openingBookId: String?
    var status: ReaderStatus?
    fun prepareForEpubUnsupported(targetBook: ReaderBook)
    fun hasOfflineEpub(bookId: String): Boolean
    suspend fun prepareOfflineEpub(bookId: String): DownloadedEpub?
    suspend fun findNextSibling(targetBook: ReaderBook): ReaderBook?
    fun onApplyAppearance()
    fun onNextBookResolved(nextVolume: ReaderBook?)
    fun openBook(bookId: String, requestedPage: Int)
    fun requestLegacyStoragePermission()
    fun errorText(error: Throwable): String
    fun toast(message: String)
}

/**
 * Handles reflowable / DRM-protected EPUB fallback presentation, streaming download into
 * share cache, external reader launch, and Downloads export for
 * [io.github.xjogger.fakekomga115.NativeReaderActivity].
 */
internal class ReaderEpubFallbackController(
    private val host: ReaderEpubFallbackHost,
) {
    private data class EpubErrorContext(
        val book: ReaderBook,
        val info: EpubUnsupportedInfo,
        val downloadPath: String?,
        val cachedDownload: DownloadedEpub? = null,
    )

    private var downloadingEpub: Job? = null
    private var nextVolumeJob: Job? = null
    private var epubErrorContext: EpubErrorContext? = null
    var epubNextBook by mutableStateOf<ReaderBook?>(null)
        private set
    private var pendingEpubDownloadsSave: (() -> Unit)? = null

    fun showEpubUnsupported(targetBook: ReaderBook, info: EpubUnsupportedInfo) {
        reset()
        host.prepareForEpubUnsupported(targetBook)

        val downloadPath = info.fileDownloadPath ?: targetBook.fileDownloadPath
        val displayTitle = targetBook.title.ifBlank { targetBook.fileName }
        val hasLocalEpub = host.hasOfflineEpub(targetBook.id)
        epubErrorContext = EpubErrorContext(targetBook, info, downloadPath)
        epubNextBook = null
        host.status = ReaderStatus(
            message = info.code.wireCode,
            loading = false,
            retry = null,
            epubUnsupported = EpubUnsupportedUiState(
                code = info.code,
                bookTitle = displayTitle,
                canDownload = hasLocalEpub || (!host.isOfflineMode && downloadPath != null),
            ),
        )
        host.onApplyAppearance()

        nextVolumeJob = host.readerScope.launch {
            val nextVolume = try {
                host.findNextSibling(targetBook)
            } catch (cancel: CancellationException) {
                throw cancel
            } catch (_: Exception) {
                null
            }
            if (!host.isClosing && host.openingBookId == targetBook.id && epubErrorContext?.book?.id == targetBook.id) {
                host.onNextBookResolved(nextVolume)
                epubNextBook = nextVolume
                updateEpubUnsupportedUi(targetBook.id) { currentUi ->
                    currentUi.copy(nextBookTitle = nextVolume?.title?.ifBlank { nextVolume.fileName })
                }
            }
        }
    }

    private fun updateEpubUnsupportedUi(
        bookId: String,
        transform: (EpubUnsupportedUiState) -> EpubUnsupportedUiState,
    ) {
        if (host.isClosing || epubErrorContext?.book?.id != bookId) return
        val current = host.status ?: return
        val ui = current.epubUnsupported ?: return
        host.status = current.copy(epubUnsupported = transform(ui))
    }

    fun skipUnsupportedEpubToNext() {
        val nextVolume = epubNextBook ?: return
        if (host.isClosing || downloadingEpub?.isActive == true) return
        host.openBook(nextVolume.id, 1)
    }

    fun downloadOrOpenUnsupportedEpub() {
        val ctx = epubErrorContext ?: return
        if (host.isClosing || downloadingEpub?.isActive == true) return
        if (!host.isOfflineMode && !host.api.session.current()) return
        val cached = ctx.cachedDownload
        if (cached != null && cached.file.isFile && cached.file.length() > 0) {
            downloadingEpub = host.readerScope.launch {
                openOrSaveDownloadedEpub(ctx.book.id, cached)
            }
            return
        }
        downloadingEpub = host.readerScope.launch {
            try {
                // Fast zero-network path when an offline EPUB copy already exists in the sandbox.
                val localStaged = runCatching { host.prepareOfflineEpub(ctx.book.id) }.getOrNull()
                if (localStaged != null) {
                    if (host.isClosing || epubErrorContext?.book?.id != ctx.book.id) return@launch
                    epubErrorContext = ctx.copy(cachedDownload = localStaged)
                    openOrSaveDownloadedEpub(ctx.book.id, localStaged)
                    return@launch
                }
                if (host.isOfflineMode) {
                    host.toast(AppStrings.tr("未找到离线 EPUB 文件"))
                    return@launch
                }
                val downloadPath = ctx.downloadPath ?: return@launch
                updateEpubUnsupportedUi(ctx.book.id) {
                    it.copy(downloading = true, downloadProgress = "正在下载 EPUB…")
                }
                val fallbackName = ctx.book.fileName.ifBlank { ctx.book.title.ifBlank { ctx.book.id } }
                val downloaded = EpubExportHelper.downloadToShareCache(
                    host.activity,
                    host.api,
                    downloadPath,
                    fallbackName,
                ) { loaded, total ->
                    val label = EpubExportHelper.formatDownloadProgress(loaded, total)
                    host.readerScope.launch {
                        updateEpubUnsupportedUi(ctx.book.id) { currentUi ->
                            if (currentUi.downloading) currentUi.copy(downloadProgress = label) else currentUi
                        }
                    }
                }
                if (host.isClosing || !host.api.session.current() || epubErrorContext?.book?.id != ctx.book.id) {
                    if (!host.api.session.current()) downloaded.file.delete()
                    return@launch
                }
                epubErrorContext = ctx.copy(cachedDownload = downloaded)
                updateEpubUnsupportedUi(ctx.book.id) { it.copy(downloading = false, downloadProgress = null) }
                openOrSaveDownloadedEpub(ctx.book.id, downloaded)
            } catch (cancel: CancellationException) {
                throw cancel
            } catch (error: Exception) {
                host.toast(if (error is ReaderHttpError) host.errorText(error) else "下载 EPUB 失败，请重试。")
            } finally {
                updateEpubUnsupportedUi(ctx.book.id) { it.copy(downloading = false, downloadProgress = null) }
            }
        }
    }

    fun onStoragePermissionResult(granted: Boolean) {
        val save = pendingEpubDownloadsSave ?: return
        pendingEpubDownloadsSave = null
        if (granted) save()
        else host.toast("未检测到可打开 EPUB 的外部阅读器，需要存储权限才能保存到下载目录")
    }

    fun reset() {
        downloadingEpub?.cancel()
        downloadingEpub = null
        nextVolumeJob?.cancel()
        nextVolumeJob = null
        pendingEpubDownloadsSave = null
        epubErrorContext = null
        epubNextBook = null
    }

    fun cancel() {
        downloadingEpub?.cancel()
        downloadingEpub = null
        nextVolumeJob?.cancel()
        nextVolumeJob = null
        pendingEpubDownloadsSave = null
    }

    private suspend fun openOrSaveDownloadedEpub(bookId: String, downloaded: DownloadedEpub) {
        if (host.isClosing || (!host.isOfflineMode && !host.api.session.current()) || epubErrorContext?.book?.id != bookId) return
        if (EpubExportHelper.launchExternalViewer(host.activity, downloaded)) return
        if (Build.VERSION.SDK_INT <= Build.VERSION_CODES.P &&
            ContextCompat.checkSelfPermission(host.activity, Manifest.permission.WRITE_EXTERNAL_STORAGE) !=
                PackageManager.PERMISSION_GRANTED
        ) {
            pendingEpubDownloadsSave = {
                downloadingEpub = host.readerScope.launch {
                    saveDownloadedEpubToDownloads(bookId, downloaded)
                }
            }
            host.requestLegacyStoragePermission()
        } else {
            saveDownloadedEpubToDownloads(bookId, downloaded)
        }
    }

    private suspend fun saveDownloadedEpubToDownloads(bookId: String, downloaded: DownloadedEpub) {
        if (host.isClosing || (!host.isOfflineMode && !host.api.session.current()) || epubErrorContext?.book?.id != bookId) return
        try {
            EpubExportHelper.saveToDownloads(host.activity, downloaded)
            host.toast("未检测到电子书阅读器，已保存到「下载/MangaAlpha」")
        } catch (cancel: CancellationException) {
            throw cancel
        } catch (_: Exception) {
            host.toast("未检测到可打开 EPUB 的外部阅读器，请安装电子书阅读器或通过 Kobo 无线同步阅读")
        }
    }
}
