// SPDX-License-Identifier: Apache-2.0
package io.github.xjogger.fakekomga115.mihon

import io.github.xjogger.fakekomga115.offline.OfflineBatchPlanner
import io.github.xjogger.fakekomga115.offline.OfflineBatchPreset
import io.github.xjogger.fakekomga115.offline.OfflineDownloadStatus
import io.github.xjogger.fakekomga115.shell.LocalTestHttpServer
import io.github.xjogger.fakekomga115.shell.ServerOrigin
import kotlinx.coroutines.runBlocking
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.annotation.Config
import java.util.concurrent.CopyOnWriteArrayList

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34])
class StandardMihonVirtualPackAndDetailTest {

    @Test
    fun case1SingleMultiChapterPackClassifiesAndSlicesRanges() {
        val pack = MihonBook(
            id = "b-pack-1",
            seriesId = "s-1",
            name = "Full_1_125.cbz",
            title = "Full 1-125",
            isVirtualPack = true,
            virtualPackParseState = MihonBook.VIRTUAL_STATE_PARSED,
            virtualChapterCount = 125,
            virtualChaptersReadCount = 12,
            virtualResumeChapterId = "vc-013",
            virtualResumeChapterTitle = "第 13 话",
        )
        val layout = VirtualPackLayoutHelper.classifySeriesDetailLayout(listOf(pack), booksTotal = 1L)
        assertTrue(layout is SeriesDetailPackLayout.SingleMultiChapterPack)
        assertEquals("b-pack-1", (layout as SeriesDetailPackLayout.SingleMultiChapterPack).packBook.id)

        // When booksTotal > 1 (paginated large series), a single loaded pack must NOT misclassify as Case 1.
        val paginatedLayout = VirtualPackLayoutHelper.classifySeriesDetailLayout(listOf(pack), booksTotal = 5L)
        assertTrue(paginatedLayout is SeriesDetailPackLayout.MixedOrStandard)

        val slices = VirtualPackLayoutHelper.buildChapterRangeSlices(125, chunkSize = 50)
        assertEquals(3, slices.size)
        assertEquals(1 to 50, slices[0].displayStart to slices[0].displayEnd)
        assertEquals(51 to 100, slices[1].displayStart to slices[1].displayEnd)
        assertEquals(101 to 125, slices[2].displayStart to slices[2].displayEnd)
    }

    @Test
    fun case2MixedSeriesStaysMixedAndResolvesPackResumeTarget() {
        val vol198 = MihonBook(
            id = "b-198", seriesId = "s-2", name = "198.cbz", title = "198",
            virtualPackParseState = MihonBook.VIRTUAL_STATE_SINGLE, readCompleted = true,
        )
        val pack200 = MihonBook(
            id = "b-200-300", seriesId = "s-2", name = "200-300.zip", title = "200~300话",
            isVirtualPack = true, virtualPackParseState = MihonBook.VIRTUAL_STATE_PARSED,
            virtualChapterCount = 101, virtualChaptersReadCount = 5,
            virtualResumeChapterId = "vc-205", virtualResumeChapterTitle = "第 205 话",
        )
        val vol301 = MihonBook(
            id = "b-301", seriesId = "s-2", name = "301.cbz", title = "301",
            virtualPackParseState = MihonBook.VIRTUAL_STATE_UNPARSED,
        )
        val layout = VirtualPackLayoutHelper.classifySeriesDetailLayout(listOf(vol198, pack200, vol301))
        assertTrue(layout is SeriesDetailPackLayout.MixedOrStandard)
        assertTrue(pack200.isParsedVirtualPack)
        assertTrue(vol301.isUnparsedArchive)
        assertFalse(vol198.isUnparsedArchive)

        val chapters = listOf(
            MihonBook(id = "vc-204", seriesId = "s-2", name = "204", title = "第 204 话", virtualChapter = true, parentBookId = "b-200-300", readCompleted = true),
            MihonBook(id = "vc-205", seriesId = "s-2", name = "205", title = "第 205 话", virtualChapter = true, parentBookId = "b-200-300", readPage = 7, pagesCount = 20),
            MihonBook(id = "vc-206", seriesId = "s-2", name = "206", title = "第 206 话", virtualChapter = true, parentBookId = "b-200-300"),
        )
        val resume = VirtualPackLayoutHelper.resolvePackResumeChapter(chapters, pack200.virtualResumeChapterId)
        assertNotNull(resume)
        assertEquals("vc-205", resume!!.id)
        assertEquals(7, resume.resumePage)
    }

    @Test
    fun batchDownloadPresetsSupportVirtualChaptersWithParentBookId() {
        val chapters = (1..8).map { idx ->
            MihonBook(
                id = "vc-00$idx",
                seriesId = "s-10",
                seriesTitle = "Pack Series",
                name = "Ch $idx",
                title = "第 $idx 话",
                number = idx.toString(),
                numberSort = idx.toDouble(),
                pagesCount = 18,
                readCompleted = idx <= 2,
                virtualChapter = true,
                parentBookId = "b-pack-10",
            )
        }
        val requests = chapters.mapIndexed { i, b ->
            VirtualPackLayoutHelper.toOfflineDownloadRequest(b, "Pack Series", i)
        }
        assertTrue(requests.all { it.parentBookId == "b-pack-10" })
        assertEquals(3.0, requests[2].bookNumberSort, 0.001)

        val existing = mapOf("vc-003" to OfflineDownloadStatus.COMPLETED)
        val allUnread = OfflineBatchPlanner.selectBooks(requests, OfflineBatchPreset.AllUnread, existing)
        assertEquals(listOf("vc-004", "vc-005", "vc-006", "vc-007", "vc-008"), allUnread.map { it.bookId })

        val next5 = OfflineBatchPlanner.selectBooks(requests, OfflineBatchPreset.Next5Unread, emptyMap())
        assertEquals(listOf("vc-003", "vc-004", "vc-005", "vc-006", "vc-007"), next5.map { it.bookId })

        val custom = OfflineBatchPlanner.selectBooks(
            requests,
            OfflineBatchPreset.CustomSelected(setOf("vc-001", "vc-006")),
            existing,
        )
        assertEquals(listOf("vc-001", "vc-006"), custom.map { it.bookId })
    }

    @Test
    fun apiParsesSeriesDetailVirtualPacksParsePostPageFavoritesAndEnforcesCsrfOrigin() = runBlocking {
        val writeOrigins = CopyOnWriteArrayList<String>()
        LocalTestHttpServer { req ->
            if (req.method in listOf("POST", "PUT", "PATCH", "DELETE")) {
                writeOrigins.add(req.header("Origin").orEmpty())
            }
            when {
                req.path == "/admin/api/series/s-100/detail" -> json(
                    200,
                    """{
                      "series":{
                        "id":"s-100","libraryId":"lib-1","name":"Test Manga","booksCount":2,"booksReadCount":1,
                        "bgmScore":8.7,"scrapeStatus":"matched",
                        "metadata":{"title":"测试漫画","summary":"精彩简介","status":"ONGOING","genres":["Action"],"tags":["Shounen"]},
                        "booksMetadata":{"authors":[{"name":"画师甲","role":"writer"}]}
                      },
                      "books":[
                        {"id":"b-pack","seriesId":"s-100","name":"Pack.cbz","size":"120 MB","metadata":{"title":"合集卷","number":"1","numberSort":1},"media":{"pagesCount":200,"mediaProfile":"DIVINA"},"isVirtualPack":true,"virtualPackParseState":"parsed","virtualChapterCount":20,"virtualChaptersReadCount":5,"virtualResumeChapterId":"vc-006","virtualResumeChapterTitle":"第 6 话"},
                        {"id":"b-raw","seriesId":"s-100","name":"Raw.cbz","size":"20 MB","metadata":{"title":"未解析卷","number":"2","numberSort":2},"media":{"pagesCount":24,"mediaProfile":"DIVINA"},"virtualPackParseState":"unparsed"}
                      ],
                      "totalSize":"140 MB",
                      "library":{"id":"lib-1","name":"本地漫画","providerType":"local"},
                      "startTarget":{"bookId":"b-pack","page":4,"virtualResumeChapterId":"vc-006","virtualResumeChapterTitle":"第 6 话"}
                    }""",
                )
                req.path == "/api/v1/books/b-pack/virtual-chapters" -> json(
                    200,
                    """[
                      {"id":"vc-005","seriesId":"s-100","name":"第 5 话","metadata":{"title":"第 5 话","number":"5","numberSort":5},"media":{"pagesCount":18},"readProgress":{"page":18,"completed":true},"virtualChapter":true,"parentBookId":"b-pack","packChapterIndex":5,"packChapterCount":20},
                      {"id":"vc-006","seriesId":"s-100","name":"第 6 话","metadata":{"title":"第 6 话","number":"6","numberSort":6},"media":{"pagesCount":22},"readProgress":{"page":4,"completed":false},"virtualChapter":true,"parentBookId":"b-pack","packChapterIndex":6,"packChapterCount":20}
                    ]""",
                )
                req.path == "/api/v1/books/b-raw/virtual-chapters/parse" && req.method == "POST" -> json(
                    200,
                    """{"bookId":"b-raw","state":"parsed","chapterCount":2,"chapters":[
                      {"id":"vc-r1","seriesId":"s-100","name":"Ch1","metadata":{"title":"Ch1","number":"1","numberSort":1},"media":{"pagesCount":10},"virtualChapter":true,"parentBookId":"b-raw"}
                    ]}""",
                )
                req.path == "/api/v1/page-favorites" -> json(
                    200,
                    """{"content":[{"id":"pf-1","bookId":"b-raw","seriesId":"s-100","pageNumber":9,"seriesTitle":"测试漫画","bookTitle":"未解析卷","bookNumberLabel":"2","isNsfw":false,"width":1000,"height":1400,"mimeType":"image/jpeg","sourceAvailable":true,"thumbnailUrl":"/api/v1/page-favorites/pf-1/thumbnail","imageUrl":"/api/v1/page-favorites/pf-1/image","downloadUrl":"/api/v1/page-favorites/pf-1/image?download=1","createdAt":"2027-01-01T00:00:00Z"}],"totalElements":1,"totalPages":1,"number":0,"size":48}""",
                )
                req.path == "/api/v1/page-favorites/pf-1" && req.method == "DELETE" ->
                    LocalTestHttpServer.Response(204, "No Content")
                else -> json(404, """{"code":"NOT_FOUND"}""")
            }
        }.use { server ->
            val origin = ServerOrigin.parse(server.url())
            val api = StandardMihonApi(origin = origin, userIdProvider = { "u-admin" })

            val detail = api.seriesDetail("s-100")
            assertEquals("测试漫画", detail.series.title)
            assertEquals(8.7, detail.series.bgmScore ?: 0.0, 0.001)
            assertEquals("画师甲", detail.series.authors.first().name)
            assertEquals("vc-006", detail.startTargetVirtualResumeChapterId)
            assertEquals(2, detail.books.size)
            assertTrue(detail.books[0].isParsedVirtualPack)
            assertTrue(detail.books[1].isUnparsedArchive)

            val vcs = api.bookVirtualChapters("b-pack")
            assertEquals(2, vcs.size)
            assertEquals("b-pack", vcs[1].parentBookId)
            assertEquals(4, vcs[1].readPage)

            val parsed = api.parseBookVirtualChapters("b-raw")
            assertEquals(1, parsed.size)
            assertEquals("vc-r1", parsed[0].id)

            val pageFavs = api.pageFavorites()
            assertEquals(1, pageFavs.content.size)
            assertEquals(9, pageFavs.content[0].pageNumber)
            assertTrue(pageFavs.content[0].sourceAvailable)

            api.deletePageFavorite("pf-1")
            assertEquals(listOf(origin.url, origin.url), writeOrigins)
        }
    }

    @Test
    fun resumeTargetUsesPageZeroForVirtualChaptersAndExplicitPageForPageFavorites() {
        val pack = MihonBook(
            id = "b-pack-200", seriesId = "s-20", name = "200-300.cbz", title = "200-300",
            isVirtualPack = true, virtualPackParseState = MihonBook.VIRTUAL_STATE_PARSED,
            virtualChapterCount = 101, virtualChaptersReadCount = 10,
            virtualResumeChapterId = "vc-211", virtualResumeChapterTitle = "第 211 话",
        )
        val detail = MihonSeriesDetail(
            series = MihonSeries(id = "s-20", name = "Mixed", title = "Mixed"),
            books = listOf(pack),
            booksTotal = 3L,
            startTargetBookId = "b-pack-200",
            startTargetPage = 385,
            startTargetVirtualResumeChapterId = "vc-211",
            startTargetVirtualResumeChapterTitle = "第 211 话",
        )
        val resolved = VirtualPackLayoutHelper.resolveSeriesResumeTarget(detail)
        assertNotNull(resolved)
        assertEquals("vc-211", resolved!!.first.id)
        assertEquals("Virtual chapter resume must pass page=0, never parent absolute page 385", 0, resolved.second)
        assertEquals(0, resolved.first.readPage)

        val ctx = RuntimeEnvironment.getApplication()
        val origin = ServerOrigin.parse("https://manga.example.com")
        val regularIntent = StandardMihonLaunchHelpers.buildOnlineReaderIntent(
            context = ctx, origin = origin, isLocal = false, userId = "u-1",
            seriesId = "s-20", bookId = "vc-211", page = 0,
        )
        assertEquals("Regular launch must preserve page=0 for NativeReaderActivity resume", 0, regularIntent.getIntExtra("page", -1))

        val favJumpIntent = StandardMihonLaunchHelpers.buildOnlineReaderIntent(
            context = ctx, origin = origin, isLocal = false, userId = "u-1",
            seriesId = "s-20", bookId = "vc-211", page = 9,
        )
        assertEquals("Explicit page-favorite jump must preserve target page", 9, favJumpIntent.getIntExtra("page", -1))
    }

    @Test
    fun seriesDetailSendsBooksLimit200AndLoadsPaginatedBooksOnlySlices() = runBlocking {
        val seenQueries = CopyOnWriteArrayList<String>()
        LocalTestHttpServer { req ->
            seenQueries.add(req.target)
            when {
                req.path == "/admin/api/series/s-big/detail" && req.target.contains("booksOnly=1") -> json(
                    200,
                    """{"books":[{"id":"b-201","seriesId":"s-big","name":"201.cbz","lastModified":"2027-01-02T00:00:00Z","metadata":{"title":"Vol 201"},"media":{"pagesCount":20}}],"booksTotal":201,"booksOffset":200,"booksLimit":200,"hasMoreBooks":false}""",
                )
                req.path == "/admin/api/series/s-big/detail" -> json(
                    200,
                    """{"series":{"id":"s-big","name":"Big","lastModified":"2027-01-02T01:00:00Z","metadata":{"title":"Big Series"}},"books":[{"id":"b-001","seriesId":"s-big","name":"001.cbz","lastModified":"2027-01-01T00:00:00Z","metadata":{"title":"Vol 1"},"media":{"pagesCount":20}}],"booksTotal":201,"booksOffset":0,"booksLimit":200,"hasMoreBooks":true}""",
                )
                else -> json(404, "{}")
            }
        }.use { server ->
            val api = StandardMihonApi(ServerOrigin.parse(server.url()))
            val detail = api.seriesDetail("s-big")
            assertEquals(201L, detail.booksTotal)
            assertTrue(detail.hasMoreBooks)
            assertEquals("2027-01-02T01:00:00Z", detail.series.lastModified)
            assertEquals("2027-01-01T00:00:00Z", detail.books[0].lastModified)
            assertTrue(seenQueries[0].contains("booksLimit=200"))
            assertTrue(seenQueries[0].contains("booksOffset=0"))

            val slice = api.seriesDetailBooksSlice("s-big", booksOffset = 200)
            assertEquals(1, slice.books.size)
            assertEquals("b-201", slice.books[0].id)
            assertEquals(201L, slice.booksTotal)
            assertFalse(slice.hasMoreBooks)
            assertTrue(seenQueries[1].contains("booksOnly=1"))
            assertTrue(seenQueries[1].contains("booksOffset=200"))
        }
    }

    private fun json(status: Int, body: String): LocalTestHttpServer.Response =
        LocalTestHttpServer.Response(status, if (status == 200) "OK" else "Error")
            .setHeader("Content-Type", "application/json; charset=utf-8")
            .body(body)
}
