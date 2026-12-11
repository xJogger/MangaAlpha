package io.github.xjogger.fakekomga115.reader.data

import android.os.Looper
import io.github.xjogger.fakekomga115.shell.PlatformCookieStore
import io.github.xjogger.fakekomga115.shell.LocalTestHttpServer
import io.github.xjogger.fakekomga115.shell.ReaderPreferences
import io.github.xjogger.fakekomga115.shell.ServerOrigin
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.async
import kotlinx.coroutines.cancelAndJoin
import kotlinx.coroutines.launch
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withContext
import kotlinx.coroutines.withTimeout
import org.junit.After
import org.junit.Assert.assertArrayEquals
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.Shadows.shadowOf
import org.robolectric.annotation.Config
import java.util.UUID
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicInteger

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34])
class ReaderPageStoreHttpDeduplicationTest {
    @get:Rule val temporary = TemporaryFolder()

    private lateinit var server: LocalTestHttpServer
    private lateinit var origin: ServerOrigin

    @Before
    fun setUp() {
        PlatformCookieStore.clearAll()
        shadowOf(Looper.getMainLooper()).idle()
    }

    @After
    fun tearDown() {
        if (::server.isInitialized) server.close()
        PlatformCookieStore.clearAll()
        shadowOf(Looper.getMainLooper()).idle()
    }

    @Test
    fun concurrentOpenAndPrefetchSendStrictlyOneHttpRequestAndSurvivePrefetchCancel() = runBlocking {
        val pageHits = AtomicInteger(0)
        val firstRequestEntered = CountDownLatch(1)
        val releaseResponse = CountDownLatch(1)
        val payload = byteArrayOf(10, 20, 30, 40, 50)

        server = LocalTestHttpServer { req ->
            when {
                req.path == "/api/v1/users/me" -> LocalTestHttpServer.Response(200, "OK")
                    .setHeader("Content-Type", "application/json")
                    .body("""{"id":"user-dedup","roles":["USER"]}""")
                req.path == "/api/v1/books/book-1/pages/2" -> {
                    pageHits.incrementAndGet()
                    firstRequestEntered.countDown()
                    releaseResponse.await(5, TimeUnit.SECONDS)
                    LocalTestHttpServer.Response(200, "OK")
                        .setHeader("Content-Type", "image/jpeg")
                        .body(payload)
                }
                else -> LocalTestHttpServer.Response(404, "Not Found")
            }
        }
        origin = ServerOrigin.parse(server.url())
        PlatformCookieStore.setCookie(origin.url, "fk115_session=sess-${UUID.randomUUID()}; Path=/")
        shadowOf(Looper.getMainLooper()).idle()

        val api = ReaderApi(ReaderPreferences.Session(origin, false))
        api.identify()
        val store = ReaderPageStore(temporary.root, api)
        val book = ReaderBook("book-1", "series-1", "Vol 1", "1", 1)
        val coldPage = ReaderPage(2, null)
        try {
            val foreground = async(Dispatchers.IO) { store.open(book, coldPage).use { it.readBytes() } }
            assertTrue(withContext(Dispatchers.IO) { firstRequestEntered.await(5, TimeUnit.SECONDS) })
            val background = launch(Dispatchers.IO) { store.prefetch(book, coldPage) }
            withTimeout(5_000) { store.awaitBackgroundAttachedForTest(book, coldPage) }

            // Cancel background prefetch while HTTP request is in flight; foreground must succeed.
            background.cancelAndJoin()
            releaseResponse.countDown()

            val received = withTimeout(5_000) { foreground.await() }
            assertArrayEquals(payload, received)
            assertEquals("Mock HTTP server must receive strictly 1 request", 1, pageHits.get())
        } finally {
            releaseResponse.countDown()
            store.close()
        }
    }
}
