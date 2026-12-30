package io.github.xjogger.fakekomga115.shell

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder
import java.io.File

class DownloadFileNameResolverTest {
    @get:Rule
    val tempFolder = TemporaryFolder()

    @Test
    fun parsesRfc5987ChineseFilenameStarOverLegacyFilename() {
        val header =
            """attachment; filename="fallback_ascii.jpg"; filename*=UTF-8''%E8%BF%B7%E5%AE%AB%E9%A5%AD-%E7%AC%AC01%E5%8D%B7-P012.jpg"""
        assertEquals(
            "迷宫饭-第01卷-P012.jpg",
            DownloadFileNameResolver.parseContentDispositionFileName(header),
        )
        // Order independent: filename* before filename still wins.
        val reversed =
            """attachment; filename*=UTF-8''%E7%89%B9%E5%85%B8%E5%B0%8F%E8%AA%AC.epub; filename="plain.epub""""
        assertEquals(
            "特典小説.epub",
            DownloadFileNameResolver.parseContentDispositionFileName(reversed),
        )
        // Preserves literal '+' inside filename*.
        assertEquals(
            "Vol+01.kepub.epub",
            DownloadFileNameResolver.parseContentDispositionFileName(
                """attachment; filename="fallback.epub"; filename*=UTF-8''Vol+01.kepub.epub""",
            ),
        )
    }

    @Test
    fun parsesQuotedUnquotedAndSemicolonFilenameParameters() {
        assertEquals(
            "simple.cbz",
            DownloadFileNameResolver.parseContentDispositionFileName("""attachment; filename=simple.cbz"""),
        )
        assertEquals(
            "a;b.sqlite",
            DownloadFileNameResolver.parseContentDispositionFileName("""attachment; filename="a;b.sqlite""""),
        )
        assertNull(DownloadFileNameResolver.parseContentDispositionFileName(null))
        assertNull(DownloadFileNameResolver.parseContentDispositionFileName("   "))
        assertNull(DownloadFileNameResolver.parseContentDispositionFileName("inline"))
    }

    @Test
    fun sanitizesDangerousPathTraversalControlCharsAndLongStems() {
        assertEquals(
            "evil_name_.png",
            DownloadFileNameResolver.resolveFileName(
                contentDisposition = """attachment; filename="../../evil:name?.png"""",
                fallbackName = null,
                urlPath = null,
                mimeType = "image/png",
            ),
        )
        assertEquals(
            "safe_file.txt",
            DownloadFileNameResolver.resolveFileName(
                contentDisposition = null,
                fallbackName = "dir\\sub\\safe\u0000file.txt",
                urlPath = null,
                mimeType = "text/plain",
            ),
        )
        // Dot-only and blank names fall back to defaultStem.
        assertEquals(
            "MangaAlpha.jpg",
            DownloadFileNameResolver.resolveFileName(
                contentDisposition = """attachment; filename="..."""",
                fallbackName = null,
                urlPath = null,
                mimeType = "image/jpeg",
            ),
        )
        // Truncates stem to <= 80 characters without breaking extension.
        val longStem = "漫".repeat(120)
        val resolved = DownloadFileNameResolver.resolveFileName(
            contentDisposition = null,
            fallbackName = "$longStem.webp",
            urlPath = null,
            mimeType = "image/webp",
        )
        assertTrue(resolved.endsWith(".webp"))
        assertEquals(80, resolved.removeSuffix(".webp").length)
        assertFalse(resolved.contains('/'))
    }

    @Test
    fun resolvesAndCorrectsExtensionsAcrossSupportedMimeTypes() {
        assertEquals("page.jpg", DownloadFileNameResolver.resolveFileName(null, "page", null, "image/jpeg"))
        assertEquals("page.jpeg", DownloadFileNameResolver.resolveFileName(null, "page.jpeg", null, "image/jpeg"))
        assertEquals("page.jpg", DownloadFileNameResolver.resolveFileName(null, "page.png", null, "image/jpeg; charset=binary"))
        assertEquals("page.png", DownloadFileNameResolver.resolveFileName(null, "page", null, "image/png"))
        assertEquals("page.webp", DownloadFileNameResolver.resolveFileName(null, "page.bin", null, "image/webp"))
        assertEquals("anim.gif", DownloadFileNameResolver.resolveFileName(null, "anim", null, "image/gif"))
        assertEquals("novel.epub", DownloadFileNameResolver.resolveFileName(null, "novel", null, "application/epub+zip"))
        assertEquals("novel.kepub.epub", DownloadFileNameResolver.resolveFileName(null, "novel.kepub.epub", null, "application/epub+zip"))
        assertEquals("bundle.zip", DownloadFileNameResolver.resolveFileName(null, "bundle", null, "application/zip"))
        assertEquals("comic.cbz", DownloadFileNameResolver.resolveFileName(null, "comic.cbz", null, "application/zip"))
        assertEquals("notes.txt", DownloadFileNameResolver.resolveFileName(null, "notes", null, "text/plain; charset=utf-8"))
        assertEquals("diag.log", DownloadFileNameResolver.resolveFileName(null, "diag.log", null, "text/plain"))
        assertEquals("events.ndjson", DownloadFileNameResolver.resolveFileName(null, "events", null, "application/x-ndjson"))
        assertEquals("source.sqlite", DownloadFileNameResolver.resolveFileName(null, "source", null, "application/vnd.sqlite3"))
        assertEquals("source.sqlite", DownloadFileNameResolver.resolveFileName(null, "source.bin", null, "application/x-sqlite3"))
        assertEquals("source.db", DownloadFileNameResolver.resolveFileName(null, "source.db", null, "application/x-sqlite3"))
        // application/octet-stream preserves existing extension or appends .bin when absent.
        assertEquals("cpu.pprof", DownloadFileNameResolver.resolveFileName(null, "cpu.pprof", null, "application/octet-stream"))
        assertEquals("payload.bin", DownloadFileNameResolver.resolveFileName(null, "payload", null, "application/octet-stream"))
    }

    @Test
    fun fallsBackToUrlPathSegmentAndMatchesEpubResolution() {
        assertEquals(
            "漫画第1话.jpg",
            DownloadFileNameResolver.resolveFileName(
                contentDisposition = null,
                fallbackName = null,
                urlPath = "/api/v1/books/b1/%E6%BC%AB%E7%94%BB%E7%AC%AC1%E8%AF%9D?low_bw=1#p1",
                mimeType = "image/jpeg",
            ),
        )
        assertEquals(
            "Vol.1.epub",
            DownloadFileNameResolver.resolveFileName(
                contentDisposition = null,
                fallbackName = "Vol.1",
                urlPath = null,
                mimeType = "application/epub+zip",
            ),
        )
        assertEquals("第1卷.epub", DownloadFileNameResolver.resolveEpubFileName(null, "第1卷"))
        assertEquals(
            "Vol+01.kepub.epub",
            DownloadFileNameResolver.resolveEpubFileName(
                """attachment; filename="a.epub"; filename*=UTF-8''Vol+01.kepub.epub""",
                "ignored",
            ),
        )
    }

    @Test
    fun uniqueFileGeneratesNumberedSuffixesAndPreservesKepubDoubleExtension() {
        val dir = tempFolder.newFolder("downloads")
        val first = DownloadFileNameResolver.uniqueFile(dir, "cover.jpg")
        assertEquals("cover.jpg", first.name)
        first.writeText("1")

        val second = DownloadFileNameResolver.uniqueFile(dir, "cover.jpg")
        assertEquals("cover (1).jpg", second.name)
        second.writeText("2")

        val third = DownloadFileNameResolver.uniqueFile(dir, "cover.jpg")
        assertEquals("cover (2).jpg", third.name)

        // Preserves .kepub.epub double suffix on collision.
        val kepub1 = File(dir, "特典.kepub.epub").apply { writeText("k1") }
        assertTrue(kepub1.exists())
        val kepub2 = DownloadFileNameResolver.uniqueFile(dir, "特典.kepub.epub")
        assertEquals("特典 (1).kepub.epub", kepub2.name)

        // Handles extensionless filenames cleanly.
        File(dir, "README").writeText("r1")
        assertEquals("README (1)", DownloadFileNameResolver.uniqueFile(dir, "README").name)
    }
}
