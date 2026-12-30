package io.github.xjogger.fakekomga115.shell

import android.Manifest
import android.app.Application
import android.content.ContentProvider
import android.content.ContentValues
import android.content.Context
import android.database.Cursor
import android.database.MatrixCursor
import android.net.Uri
import android.os.Environment
import android.os.ParcelFileDescriptor
import android.provider.MediaStore
import android.provider.OpenableColumns
import androidx.core.content.FileProvider
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.async
import kotlinx.coroutines.awaitAll
import kotlinx.coroutines.runBlocking
import org.junit.After
import org.junit.Assert.assertArrayEquals
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.Shadows.shadowOf
import org.robolectric.annotation.Config
import org.robolectric.shadows.ShadowContentResolver
import org.robolectric.shadows.ShadowEnvironment
import java.io.ByteArrayOutputStream
import java.io.File
import java.io.IOException
import java.io.OutputStream
import java.util.UUID

@RunWith(RobolectricTestRunner::class)
class PublicDownloadStoreTest {
    private val app: Application get() = RuntimeEnvironment.getApplication()
    private val cleanupFiles = mutableListOf<File>()

    @Before
    fun setUp() {
        resetFileProviderCache()
    }

    @After
    fun tearDown() {
        for (file in cleanupFiles) {
            file.deleteRecursively()
        }
        cleanupFiles.clear()
        resetFileProviderCache()
    }

    @Test
    @Config(sdk = [34])
    fun api34SavesViaMediaStorePendingTransitionAndReflectsResolvedDisplayName() = runBlocking {
        assertFalse(PublicDownloadStore.requiresLegacyStoragePermission(app))

        val mediaDir = createTempDir("mediastore-ok")
        val provider = FakeDownloadsProvider(
            appContext = app,
            rootDir = mediaDir,
            resolvedQueryName = "漫画-第01卷 (1).jpg",
        )
        ShadowContentResolver.registerProviderInternal(MediaStore.AUTHORITY, provider)

        val payload = "jpeg-binary-payload-1234567890".toByteArray()
        val source = File(createTempDir("src"), "input.part").apply { writeBytes(payload) }

        val saved = PublicDownloadStore.saveFile(app, source, "漫画-第01卷.jpg", "image/jpeg")

        assertEquals(Environment.DIRECTORY_DOWNLOADS + "/MangaAlpha", provider.lastRelativePath)
        assertEquals("image/jpeg", provider.lastMimeType)
        assertEquals(1, provider.insertedPendingFlag)
        assertEquals(0, provider.updatedPendingFlag)
        assertEquals(0, provider.deleteCount)
        assertEquals("漫画-第01卷 (1).jpg", saved.displayName)
        assertEquals("image/jpeg", saved.mimeType)
        assertEquals(payload.size.toLong(), saved.bytesWritten)
        assertEquals("Download/MangaAlpha", saved.relativePath)
        assertNotNull(saved.contentUri)
        assertEquals("content", saved.contentUri!!.scheme)
        assertArrayEquals(payload, requireNotNull(provider.lastWrittenFile).readBytes())
    }

    @Test
    @Config(sdk = [34])
    fun api34DeletesPendingMediaStoreEntryOnWriteOrPublishFailure() = runBlocking {
        val mediaDir = createTempDir("mediastore-fail-write")
        val failWriteProvider = FakeDownloadsProvider(
            appContext = app,
            rootDir = mediaDir,
            failOnWrite = true,
        )
        ShadowContentResolver.registerProviderInternal(MediaStore.AUTHORITY, failWriteProvider)

        val source = File(createTempDir("src-fail"), "input.part").apply { writeBytes("hello-world".toByteArray()) }
        val writeErr = runCatching {
            PublicDownloadStore.saveFile(app, source, "broken.sqlite", "application/vnd.sqlite3")
        }.exceptionOrNull()
        assertNotNull(writeErr)
        assertEquals(1, failWriteProvider.deleteCount)
        assertFalse(failWriteProvider.lastWrittenFile?.exists() == true)

        val failPublishProvider = FakeDownloadsProvider(
            appContext = app,
            rootDir = createTempDir("mediastore-fail-publish"),
            updateReturnCount = 0,
        )
        ShadowContentResolver.registerProviderInternal(MediaStore.AUTHORITY, failPublishProvider)
        val publishErr = runCatching {
            PublicDownloadStore.saveFile(app, source, "publish-fail.epub", "application/epub+zip")
        }.exceptionOrNull()
        assertTrue(publishErr is IOException)
        assertEquals(1, failPublishProvider.deleteCount)
        assertFalse(failPublishProvider.lastWrittenFile?.exists() == true)
    }

    @Test
    @Config(sdk = [26, 28])
    fun api26And28WriteAtomicallyDeduplicateNamesAndProduceValidFileProviderContentUri() = runBlocking {
        // Align Robolectric's external root and external public root to match real AOSP, where
        // getExternalStoragePublicDirectory("Download") is a child of getExternalStorageDirectory().
        val sharedExternalRoot = createTempDir("shared-external-root").toPath()
        ShadowEnvironment.setExternalStorageDirectory(sharedExternalRoot)
        ShadowEnvironment.setExternalStoragePublicDirectory(sharedExternalRoot)
        resetFileProviderCache()

        assertTrue(PublicDownloadStore.requiresLegacyStoragePermission(app))
        shadowOf(app).grantPermissions(Manifest.permission.WRITE_EXTERNAL_STORAGE)
        assertFalse(PublicDownloadStore.requiresLegacyStoragePermission(app))

        @Suppress("DEPRECATION")
        val publicDir = File(
            Environment.getExternalStoragePublicDirectory(Environment.DIRECTORY_DOWNLOADS),
            "MangaAlpha",
        )
        publicDir.deleteRecursively()
        cleanupFiles.add(publicDir)

        val srcDir = createTempDir("legacy-src")
        val src1 = File(srcDir, "one.part").apply { writeBytes("first-file-bytes".toByteArray()) }
        val src2 = File(srcDir, "two.part").apply { writeBytes("second-file-bytes".toByteArray()) }

        val saved1 = PublicDownloadStore.saveFile(app, src1, "单页收藏.png", "image/png")
        val saved2 = PublicDownloadStore.saveFile(app, src2, "单页收藏.png", "image/png")

        assertEquals("单页收藏.png", saved1.displayName)
        assertEquals("单页收藏 (1).png", saved2.displayName)
        assertEquals("Download/MangaAlpha", saved1.relativePath)
        assertEquals(src1.length(), saved1.bytesWritten)
        assertEquals(src2.length(), saved2.bytesWritten)

        val file1 = File(publicDir, "单页收藏.png")
        val file2 = File(publicDir, "单页收藏 (1).png")
        assertTrue("Expected file at ${file1.absolutePath}", file1.isFile)
        assertTrue("Expected deduplicated file at ${file2.absolutePath}", file2.isFile)
        assertArrayEquals("first-file-bytes".toByteArray(), file1.readBytes())
        assertArrayEquals("second-file-bytes".toByteArray(), file2.readBytes())

        // Verify zero residual .part files left behind in Download/MangaAlpha.
        val leftoverParts = publicDir.listFiles()?.filter { it.name.endsWith(".part") }.orEmpty()
        assertTrue("Found residual .part files: $leftoverParts", leftoverParts.isEmpty())

        // Verify file_paths.xml <external-path name="public_downloads" path="Download/MangaAlpha/" />
        // resolves directly via FileProvider without IllegalArgumentException.
        val directUri = FileProvider.getUriForFile(
            app,
            "${app.packageName}.fileprovider",
            file1,
            file1.name,
        )
        assertEquals("content", directUri.scheme)
        assertEquals("${app.packageName}.fileprovider", directUri.authority)
        assertNotNull(saved1.contentUri)
        assertEquals("content", saved1.contentUri!!.scheme)
        assertEquals("${app.packageName}.fileprovider", saved1.contentUri!!.authority)
        assertNotNull(saved2.contentUri)
        assertEquals("content", saved2.contentUri!!.scheme)

        // Concurrent saves with identical name must produce distinct non-colliding files.
        val concurrentSources = (1..6).map { idx ->
            File(srcDir, "concurrent-$idx.part").apply { writeBytes("payload-$idx".toByteArray()) }
        }
        val concurrentSaved = concurrentSources.map { src ->
            async(Dispatchers.IO) {
                PublicDownloadStore.saveFile(app, src, "并发保存.jpg", "image/jpeg")
            }
        }.awaitAll()
        assertEquals(6, concurrentSaved.map { it.displayName }.toSet().size)
        for (item in concurrentSaved) {
            assertNotNull(item.contentUri)
            assertEquals("content", item.contentUri!!.scheme)
            assertTrue(File(publicDir, item.displayName).isFile)
        }
    }

    @Test
    @Config(sdk = [26, 28])
    fun api26And28NeverExposeFileUriWhenExternalPathIsOutsideFileProviderRoot() = runBlocking {
        val externalRoot = createTempDir("ext-root-a").toPath()
        val detachedPublicRoot = createTempDir("ext-public-detached").toPath()
        ShadowEnvironment.setExternalStorageDirectory(externalRoot)
        ShadowEnvironment.setExternalStoragePublicDirectory(detachedPublicRoot)
        resetFileProviderCache()
        shadowOf(app).grantPermissions(Manifest.permission.WRITE_EXTERNAL_STORAGE)

        val src = File(createTempDir("detached-src"), "book.part").apply { writeBytes("epub-data".toByteArray()) }
        val saved = PublicDownloadStore.saveFile(app, src, "detached.epub", "application/epub+zip")

        assertNull("Must return null rather than exposing a file:// URI", saved.contentUri)
        assertEquals("detached.epub", saved.displayName)
        assertEquals(src.length(), saved.bytesWritten)
        @Suppress("DEPRECATION")
        val targetFile = File(
            File(Environment.getExternalStoragePublicDirectory(Environment.DIRECTORY_DOWNLOADS), "MangaAlpha"),
            saved.displayName,
        )
        assertTrue(targetFile.isFile)
        assertArrayEquals("epub-data".toByteArray(), targetFile.readBytes())
    }

    private fun createTempDir(prefix: String): File =
        File(System.getProperty("java.io.tmpdir"), "$prefix-${UUID.randomUUID()}").apply {
            mkdirs()
            cleanupFiles.add(this)
        }

    private fun resetFileProviderCache() {
        val field = FileProvider::class.java.getDeclaredField("sCache")
        field.isAccessible = true
        (field.get(null) as? MutableMap<*, *>)?.clear()
    }

    private class FakeDownloadsProvider(
        private val appContext: Context,
        private val rootDir: File,
        private val resolvedQueryName: String? = null,
        private val failOnWrite: Boolean = false,
        private val updateReturnCount: Int = 1,
    ) : ContentProvider() {
        var lastDisplayName: String? = null
        var lastMimeType: String? = null
        var lastRelativePath: String? = null
        var insertedPendingFlag: Int? = null
        var updatedPendingFlag: Int? = null
        var lastWrittenFile: File? = null
        var deleteCount: Int = 0

        override fun onCreate(): Boolean = true

        override fun insert(uri: Uri, values: ContentValues?): Uri {
            val name = values?.getAsString(MediaStore.Downloads.DISPLAY_NAME).orEmpty().ifBlank { "file.bin" }
            lastDisplayName = name
            lastMimeType = values?.getAsString(MediaStore.Downloads.MIME_TYPE)
            lastRelativePath = values?.getAsString(MediaStore.Downloads.RELATIVE_PATH)
            insertedPendingFlag = values?.getAsInteger(MediaStore.Downloads.IS_PENDING)
            val target = File(rootDir, name)
            target.parentFile?.mkdirs()
            target.writeBytes(ByteArray(0))
            lastWrittenFile = target
            val returnedUri = Uri.withAppendedPath(uri, UUID.randomUUID().toString())
            val outStream: OutputStream = if (failOnWrite) {
                object : ByteArrayOutputStream() {
                    override fun write(b: ByteArray, off: Int, len: Int) {
                        throw IOException("simulated disk full")
                    }
                }
            } else {
                target.outputStream()
            }
            shadowOf(appContext.contentResolver).registerOutputStream(returnedUri, outStream)
            return returnedUri
        }

        override fun openFile(uri: Uri, mode: String): ParcelFileDescriptor {
            val target = requireNotNull(lastWrittenFile)
            return ParcelFileDescriptor.open(target, ParcelFileDescriptor.parseMode(mode))
        }

        override fun update(
            uri: Uri,
            values: ContentValues?,
            selection: String?,
            selectionArgs: Array<out String>?,
        ): Int {
            updatedPendingFlag = values?.getAsInteger(MediaStore.Downloads.IS_PENDING)
            return updateReturnCount
        }

        override fun delete(uri: Uri, selection: String?, selectionArgs: Array<out String>?): Int {
            deleteCount++
            lastWrittenFile?.delete()
            return 1
        }

        override fun query(
            uri: Uri,
            projection: Array<out String>?,
            selection: String?,
            selectionArgs: Array<out String>?,
            sortOrder: String?,
        ): Cursor? {
            val name = resolvedQueryName ?: return null
            return MatrixCursor(arrayOf(OpenableColumns.DISPLAY_NAME)).apply {
                addRow(arrayOf(name))
            }
        }

        override fun getType(uri: Uri): String = lastMimeType ?: "application/octet-stream"
    }
}
