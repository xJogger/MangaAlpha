package io.github.xjogger.fakekomga115.eink

import android.graphics.Bitmap
import android.graphics.Color
import io.github.xjogger.fakekomga115.shell.ServerOrigin
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.async
import kotlinx.coroutines.awaitAll
import kotlinx.coroutines.runBlocking
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.Protocol
import okhttp3.Response
import okhttp3.ResponseBody.Companion.toResponseBody
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.annotation.Config
import java.io.ByteArrayOutputStream
import java.io.File
import java.util.Collections
import java.util.UUID
import java.util.concurrent.atomic.AtomicInteger

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [23])
class EinkCoverLoaderTest {
    private val origin = ServerOrigin.parse("https://covers.example.com")
    private lateinit var tempCacheDir: File
    private lateinit var samplePngBytes: ByteArray

    @Before
    fun setUp() {
        tempCacheDir = File(System.getProperty("java.io.tmpdir"), "eink-cover-test-${UUID.randomUUID()}").apply { mkdirs() }
        val bmp = Bitmap.createBitmap(140, 200, Bitmap.Config.ARGB_8888)
        bmp.eraseColor(Color.WHITE)
        val out = ByteArrayOutputStream()
        bmp.compress(Bitmap.CompressFormat.PNG, 100, out)
        bmp.recycle()
        samplePngBytes = out.toByteArray()
    }

    @After
    fun tearDown() {
        tempCacheDir.deleteRecursively()
    }

    @Test
    fun buildCoverUrlProducesCanonicalUrlsWithoutCacheBustingRParam() {
        val seriesUrl = buildCoverUrl(
            origin = origin,
            resource = EinkCoverResource.SERIES,
            itemId = "s-100",
            userId = "u-5",
            version = "v42",
            defer = true,
        )
        assertEquals(
            "https://covers.example.com/api/v1/series/s-100/thumbnail?defer=1&placeholder=0&u=u-5&v=v42",
            seriesUrl,
        )
        assertFalse(seriesUrl.contains("_r="))

        val bookNoDefer = buildCoverUrl(
            origin = origin,
            resource = EinkCoverResource.BOOKS,
            itemId = "b-9",
            userId = "u-5",
            version = "v42",
            defer = false,
        )
        assertEquals(
            "https://covers.example.com/api/v1/books/b-9/thumbnail?placeholder=0&u=u-5&v=v42",
            bookNoDefer,
        )
        assertFalse(bookNoDefer.contains("defer="))
        assertFalse(bookNoDefer.contains("_r="))

        // Collections & readlists must NEVER attach defer=1 even if caller passes defer=true.
        val collectionUrl = buildCoverUrl(
            origin = origin,
            resource = EinkCoverResource.COLLECTIONS,
            itemId = "col-1",
            userId = "u-5",
            version = "v42",
            defer = true,
        )
        assertEquals(
            "https://covers.example.com/api/v1/collections/col-1/thumbnail?placeholder=0&u=u-5&v=v42",
            collectionUrl,
        )
        assertFalse(collectionUrl.contains("defer="))

        val readlistUrl = buildCoverUrl(
            origin = origin,
            resource = EinkCoverResource.READLISTS,
            itemId = "rl-2",
            userId = "u-5",
            version = "v42",
            defer = true,
        )
        assertEquals(
            "https://covers.example.com/api/v1/readlists/rl-2/thumbnail?placeholder=0&u=u-5&v=v42",
            readlistUrl,
        )
        assertFalse(readlistUrl.contains("defer="))
        assertFalse(readlistUrl.contains("_r="))
    }

    @Test
    fun semaphoreLimitsConcurrentCoverFetchesToFourAndDecodesRgb565() = runBlocking {
        val active = AtomicInteger(0)
        val peak = AtomicInteger(0)
        val client = OkHttpClient.Builder()
            .addInterceptor { chain ->
                val cur = active.incrementAndGet()
                while (true) {
                    val prev = peak.get()
                    if (cur <= prev || peak.compareAndSet(prev, cur)) break
                }
                try {
                    Thread.sleep(45L)
                    Response.Builder()
                        .request(chain.request())
                        .protocol(Protocol.HTTP_1_1)
                        .code(200)
                        .message("OK")
                        .body(samplePngBytes.toResponseBody("image/png".toMediaType()))
                        .build()
                } finally {
                    active.decrementAndGet()
                }
            }
            .build()

        val loader = EinkCoverLoader(
            diskCacheDir = tempCacheDir,
            httpClient = client,
            sleepFn = {},
        )

        val jobs = (1..12).map { index ->
            async(Dispatchers.IO) {
                loader.loadCover(
                    origin = origin,
                    resource = EinkCoverResource.SERIES,
                    itemId = "series-$index",
                    userId = "u-1",
                    version = "1",
                    targetWidthPx = 140,
                    targetHeightPx = 200,
                )
            }
        }
        val bitmaps = jobs.awaitAll()
        assertEquals(12, bitmaps.size)
        for (bmp in bitmaps) {
            assertNotNull(bmp)
            assertEquals(Bitmap.Config.RGB_565, bmp!!.config)
        }
        assertTrue("Expected concurrent execution (>=2), got ${peak.get()}", peak.get() >= 2)
        assertTrue("Concurrency exceeded Semaphore(4): peak=${peak.get()}", peak.get() <= EinkCoverLoader.MAX_CONCURRENCY)
    }

    @Test
    fun http503RespectsRetryAfterAndFallbackBackoffWithCleanUrls() = runBlocking {
        val recordedDelays = Collections.synchronizedList(ArrayList<Long>())
        val recordedUrls = Collections.synchronizedList(ArrayList<String>())
        val attempt = AtomicInteger(0)

        val client = OkHttpClient.Builder()
            .addInterceptor { chain ->
                val url = chain.request().url.toString()
                recordedUrls.add(url)
                val n = attempt.incrementAndGet()
                when (n) {
                    1 -> Response.Builder()
                        .request(chain.request())
                        .protocol(Protocol.HTTP_1_1)
                        .code(503)
                        .message("Warming")
                        .header("Retry-After", "2")
                        .body(ByteArray(0).toResponseBody(null))
                        .build()
                    2 -> Response.Builder()
                        .request(chain.request())
                        .protocol(Protocol.HTTP_1_1)
                        .code(503)
                        .message("Warming")
                        .body(ByteArray(0).toResponseBody(null))
                        .build()
                    3 -> Response.Builder()
                        .request(chain.request())
                        .protocol(Protocol.HTTP_1_1)
                        .code(503)
                        .message("Warming")
                        .header("Retry-After", "4")
                        .body(ByteArray(0).toResponseBody(null))
                        .build()
                    else -> Response.Builder()
                        .request(chain.request())
                        .protocol(Protocol.HTTP_1_1)
                        .code(200)
                        .message("OK")
                        .body(samplePngBytes.toResponseBody("image/png".toMediaType()))
                        .build()
                }
            }
            .build()

        val loader = EinkCoverLoader(
            diskCacheDir = tempCacheDir,
            httpClient = client,
            sleepFn = { ms -> recordedDelays.add(ms) },
        )

        val bmp = loader.loadCover(
            origin = origin,
            resource = EinkCoverResource.SERIES,
            itemId = "warming-1",
            userId = "u-1",
            version = "1",
            targetWidthPx = 140,
            targetHeightPx = 200,
        )
        assertNotNull(bmp)
        assertEquals(Bitmap.Config.RGB_565, bmp!!.config)
        assertEquals(listOf(2000L, 2500L, 4000L), recordedDelays)
        assertEquals(4, recordedUrls.size)
        val firstUrl = recordedUrls[0]
        assertTrue(firstUrl.contains("defer=1"))
        for (u in recordedUrls) {
            assertEquals("All retry URLs must stay identical and clean", firstUrl, u)
            assertFalse(u.contains("_r="))
        }

        // Exhaust all 6 retries -> final non-deferred fallback probe
        val exhaustDelays = ArrayList<Long>()
        val exhaustUrls = ArrayList<String>()
        val exhaustCount = AtomicInteger(0)
        val exhaustClient = OkHttpClient.Builder()
            .addInterceptor { chain ->
                exhaustUrls.add(chain.request().url.toString())
                val n = exhaustCount.incrementAndGet()
                if (n <= 7) {
                    Response.Builder()
                        .request(chain.request())
                        .protocol(Protocol.HTTP_1_1)
                        .code(503)
                        .message("Warming")
                        .body(ByteArray(0).toResponseBody(null))
                        .build()
                } else {
                    Response.Builder()
                        .request(chain.request())
                        .protocol(Protocol.HTTP_1_1)
                        .code(200)
                        .message("OK")
                        .body(samplePngBytes.toResponseBody("image/png".toMediaType()))
                        .build()
                }
            }
            .build()
        val exhaustLoader = EinkCoverLoader(
            diskCacheDir = File(tempCacheDir, "exhaust"),
            httpClient = exhaustClient,
            sleepFn = { ms -> exhaustDelays.add(ms) },
        )
        val fallbackBmp = exhaustLoader.loadCover(
            origin = origin,
            resource = EinkCoverResource.BOOKS,
            itemId = "warming-exhaust",
            userId = "u-1",
            version = "1",
            targetWidthPx = 140,
            targetHeightPx = 200,
        )
        assertNotNull(fallbackBmp)
        assertEquals(listOf(1500L, 2500L, 3500L, 4500L, 5000L, 5000L), exhaustDelays)
        assertEquals(8, exhaustUrls.size)
        assertTrue(exhaustUrls[0].contains("defer=1"))
        assertFalse(exhaustUrls.last().contains("defer="))
        assertFalse(exhaustUrls.last().contains("_r="))
    }

    @Test
    fun diskCacheHitAvoidsNetworkAndEvictMemoryForReaderKeepsDiskCache() = runBlocking {
        val networkCalls = AtomicInteger(0)
        val client = OkHttpClient.Builder()
            .addInterceptor { chain ->
                networkCalls.incrementAndGet()
                Response.Builder()
                    .request(chain.request())
                    .protocol(Protocol.HTTP_1_1)
                    .code(200)
                    .message("OK")
                    .header("Cache-Control", "private, max-age=86400")
                    .body(samplePngBytes.toResponseBody("image/png".toMediaType()))
                    .build()
            }
            .build()

        val loader = EinkCoverLoader(
            diskCacheDir = tempCacheDir,
            httpClient = client,
            sleepFn = {},
        )

        val first = loader.loadCover(origin, EinkCoverResource.SERIES, "s-cache", "u-1", "1", 140, 200)
        assertNotNull(first)
        assertEquals(1, networkCalls.get())
        assertNotNull(loader.getMemoryCached(origin, EinkCoverResource.SERIES, "s-cache", "u-1", "1", 140, 200))

        // Memory hit -> 0 extra network calls
        val second = loader.loadCover(origin, EinkCoverResource.SERIES, "s-cache", "u-1", "1", 140, 200)
        assertNotNull(second)
        assertEquals(1, networkCalls.get())

        // Entering reader evicts RAM LRU but preserves disk cache
        loader.evictMemoryForReader()
        assertNull(loader.getMemoryCached(origin, EinkCoverResource.SERIES, "s-cache", "u-1", "1", 140, 200))

        // Returning to bookshelf hits disk cache -> still 0 extra network calls!
        val fromDisk = loader.loadCover(origin, EinkCoverResource.SERIES, "s-cache", "u-1", "1", 140, 200)
        assertNotNull(fromDisk)
        assertEquals(Bitmap.Config.RGB_565, fromDisk!!.config)
        assertEquals(1, networkCalls.get())

        // Full cache clear wipes both memory and disk
        loader.clearAllCaches()
        assertNull(loader.getMemoryCached(origin, EinkCoverResource.SERIES, "s-cache", "u-1", "1", 140, 200))
        val refetched = loader.loadCover(origin, EinkCoverResource.SERIES, "s-cache", "u-1", "1", 140, 200)
        assertNotNull(refetched)
        assertEquals(2, networkCalls.get())
    }
}
