package io.github.xjogger.fakekomga115.shell

import android.Manifest
import android.app.Application
import android.os.Environment
import androidx.core.content.FileProvider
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
import org.robolectric.shadows.ShadowEnvironment
import java.io.File
import java.util.UUID

/**
 * E-ink flavor minSdk 23 (Android 6.0) regression test for [PublicDownloadStore].
 * Lives under `testEink/` because `standard` flavor declares `minSdk 26`, which Android's
 * API 23 `PackageParser` rejects when loading the `standard` manifest under Robolectric.
 */
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [23])
class EinkPublicDownloadStoreApi23Test {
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
    fun api23SavesAtomicallyDeduplicatesAndResolvesFileProviderContentUri() = runBlocking {
        val sharedExternalRoot = createTempDir("api23-ext-root").toPath()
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

        val srcDir = createTempDir("api23-src")
        val src1 = File(srcDir, "a.part").apply { writeBytes("api23-first".toByteArray()) }
        val src2 = File(srcDir, "b.part").apply { writeBytes("api23-second".toByteArray()) }

        val saved1 = PublicDownloadStore.saveFile(app, src1, "电纸书导出.epub", "application/epub+zip")
        val saved2 = PublicDownloadStore.saveFile(app, src2, "电纸书导出.epub", "application/epub+zip")

        assertEquals("电纸书导出.epub", saved1.displayName)
        assertEquals("电纸书导出 (1).epub", saved2.displayName)
        assertNotNull(saved1.contentUri)
        assertEquals("content", saved1.contentUri!!.scheme)
        assertEquals("${app.packageName}.fileprovider", saved1.contentUri!!.authority)
        assertNotNull(saved2.contentUri)
        assertEquals("content", saved2.contentUri!!.scheme)

        val file1 = File(publicDir, "电纸书导出.epub")
        val file2 = File(publicDir, "电纸书导出 (1).epub")
        assertArrayEquals("api23-first".toByteArray(), file1.readBytes())
        assertArrayEquals("api23-second".toByteArray(), file2.readBytes())
        val leftoverParts = publicDir.listFiles()?.filter { it.name.endsWith(".part") }.orEmpty()
        assertTrue("Found residual .part files: $leftoverParts", leftoverParts.isEmpty())
    }

    @Test
    fun api23NeverExposesFileUriWhenOutsideFileProviderRoot() = runBlocking {
        val externalRoot = createTempDir("api23-root-a").toPath()
        val detachedPublicRoot = createTempDir("api23-detached").toPath()
        ShadowEnvironment.setExternalStorageDirectory(externalRoot)
        ShadowEnvironment.setExternalStoragePublicDirectory(detachedPublicRoot)
        resetFileProviderCache()
        shadowOf(app).grantPermissions(Manifest.permission.WRITE_EXTERNAL_STORAGE)

        val src = File(createTempDir("api23-detached-src"), "book.part").apply {
            writeBytes("api23-detached-bytes".toByteArray())
        }
        val saved = PublicDownloadStore.saveFile(app, src, "detached23.epub", "application/epub+zip")

        assertNull("Must return null instead of exposing file:// URI on API 23", saved.contentUri)
        assertEquals("detached23.epub", saved.displayName)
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
}
