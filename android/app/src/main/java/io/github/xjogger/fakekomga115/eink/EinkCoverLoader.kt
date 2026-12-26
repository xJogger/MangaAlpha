package io.github.xjogger.fakekomga115.eink

import android.content.Context
import android.graphics.Bitmap
import android.graphics.BitmapFactory
import android.graphics.Canvas
import android.graphics.Color
import android.util.LruCache
import io.github.xjogger.fakekomga115.shell.EndpointSession
import io.github.xjogger.fakekomga115.shell.ServerHttp
import io.github.xjogger.fakekomga115.shell.ServerOrigin
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.delay
import kotlinx.coroutines.sync.Semaphore
import kotlinx.coroutines.sync.withPermit
import kotlinx.coroutines.withContext
import okhttp3.HttpUrl.Companion.toHttpUrl
import okhttp3.OkHttpClient
import okhttp3.Request
import java.io.ByteArrayOutputStream
import java.io.File
import java.io.IOException
import java.nio.charset.StandardCharsets
import java.security.MessageDigest
import java.util.concurrent.atomic.AtomicInteger
import java.util.concurrent.atomic.AtomicReference
import kotlin.coroutines.coroutineContext

internal enum class EinkCoverResource(
    val pathSegment: String,
    val supportsDefer: Boolean,
) {
    SERIES("series", true),
    BOOKS("books", true),
    COLLECTIONS("collections", false),
    READLISTS("readlists", false),
}

/**
 * Single canonical cover URL builder aligned with docs/INVARIANTS.md §3.1 and `eink.js`.
 * Strictly avoids random query-parameter cache-busting pollution.
 */
internal fun buildCoverUrl(
    origin: ServerOrigin,
    resource: EinkCoverResource,
    itemId: String,
    userId: String = "",
    version: String = "",
    defer: Boolean = resource.supportsDefer,
): String {
    val builder = origin.url.toHttpUrl().newBuilder()
        .addPathSegment("api")
        .addPathSegment("v1")
        .addPathSegment(resource.pathSegment)
        .addPathSegment(itemId)
        .addPathSegment("thumbnail")
    if (defer && resource.supportsDefer) {
        builder.addQueryParameter("defer", "1")
    }
    builder.addQueryParameter("placeholder", "0")
    val cleanUser = userId.trim()
    if (cleanUser.isNotEmpty()) {
        builder.addQueryParameter("u", cleanUser)
    }
    val cleanVersion = version.trim()
    if (cleanVersion.isNotEmpty()) {
        builder.addQueryParameter("v", cleanVersion)
    }
    return builder.build().toString()
}

internal fun parseCoverRetryAfterMs(raw: String?, fallbackMs: Long): Long {
    val trimmed = raw?.trim().orEmpty()
    if (trimmed.isNotEmpty()) {
        val secs = trimmed.toDoubleOrNull()
        if (secs != null && secs.isFinite() && secs >= 0.0) {
            val ms = Math.round(secs * 1000.0)
            return maxOf(fallbackMs, minOf(10_000L, ms))
        }
    }
    return fallbackMs
}

internal class EinkCoverLoader(
    private val diskCacheDir: File,
    private val httpClient: OkHttpClient = ServerHttp.client(),
    private val deviceId: String = "",
    memoryCacheBytes: Int = DEFAULT_MEMORY_CACHE_BYTES,
    private val diskCacheMaxBytes: Long = DEFAULT_DISK_CACHE_MAX_BYTES,
    private val sleepFn: suspend (Long) -> Unit = { delay(it) },
    private val isLocalProvider: () -> Boolean = { false },
) {
    constructor(
        context: Context,
        deviceId: String = "",
        isLocalProvider: () -> Boolean = { false },
    ) : this(
        diskCacheDir = File(context.cacheDir, COVER_CACHE_DIR_NAME),
        httpClient = ServerHttp.client(),
        deviceId = deviceId,
        memoryCacheBytes = computeDefaultMemoryBudget(),
        isLocalProvider = isLocalProvider,
    )

    private val semaphore = Semaphore(MAX_CONCURRENCY)
    private val diskLock = Any()
    private val memoryEpoch = AtomicInteger(0)
    private val uiBitmapSlotsLock = Any()
    private val uiBitmapSlots = LinkedHashSet<UiBitmapSlot>()

    internal interface UiBitmapSlot {
        val hasBitmap: Boolean
        fun clearBitmap()
    }

    internal fun registerUiBitmapSlot(slot: UiBitmapSlot) {
        synchronized(uiBitmapSlotsLock) {
            uiBitmapSlots.add(slot)
        }
    }

    internal fun unregisterUiBitmapSlot(slot: UiBitmapSlot) {
        synchronized(uiBitmapSlotsLock) {
            uiBitmapSlots.remove(slot)
        }
    }

    internal fun activeUiBitmapCount(): Int = synchronized(uiBitmapSlotsLock) {
        var count = 0
        for (slot in uiBitmapSlots) {
            if (slot.hasBitmap) count++
        }
        count
    }

    private val memoryCache = object : LruCache<String, Bitmap>(memoryCacheBytes.coerceAtLeast(1024 * 1024)) {
        override fun sizeOf(key: String, value: Bitmap): Int =
            value.byteCount.coerceAtLeast(1)
    }

    fun getMemoryCached(
        origin: ServerOrigin,
        resource: EinkCoverResource,
        itemId: String,
        userId: String = "",
        version: String = "",
        targetWidthPx: Int,
        targetHeightPx: Int,
        darkBackground: Boolean = false,
    ): Bitmap? {
        val diskKey = diskKeyFor(origin, resource, itemId, userId, version)
        val memKey = memoryKeyFor(diskKey, targetWidthPx, targetHeightPx, darkBackground)
        val cached = memoryCache.get(memKey)
        return if (cached != null && !cached.isRecycled) cached else null
    }

    suspend fun loadCover(
        origin: ServerOrigin,
        resource: EinkCoverResource,
        itemId: String,
        userId: String = "",
        version: String = "",
        targetWidthPx: Int,
        targetHeightPx: Int,
        darkBackground: Boolean = false,
    ): Bitmap? {
        if (itemId.isBlank()) return null
        val startEpoch = memoryEpoch.get()
        val diskKey = diskKeyFor(origin, resource, itemId, userId, version)
        val memKey = memoryKeyFor(diskKey, targetWidthPx, targetHeightPx, darkBackground)
        val flattenBg = if (darkBackground) Color.BLACK else Color.WHITE

        val memHit = memoryCache.get(memKey)
        if (memHit != null && !memHit.isRecycled) {
            return memHit
        }

        val diskHitBytes = withContext(Dispatchers.IO) { readDiskCache(diskKey) }
        if (diskHitBytes != null) {
            if (memoryEpoch.get() != startEpoch) return null
            val pendingDisk = AtomicReference<Bitmap?>(null)
            try {
                withContext(Dispatchers.Default) {
                    val bmp = decodeSampledRgb565(diskHitBytes, targetWidthPx, targetHeightPx, flattenBg)
                    if (bmp != null) {
                        pendingDisk.getAndSet(bmp)?.let { stale -> if (!stale.isRecycled) stale.recycle() }
                    }
                }
                if (memoryEpoch.get() != startEpoch) return null
                val decoded = pendingDisk.getAndSet(null)
                if (decoded != null) {
                    memoryCache.put(memKey, decoded)
                    return decoded
                }
            } finally {
                pendingDisk.getAndSet(null)?.let { leaked -> if (!leaked.isRecycled) leaked.recycle() }
            }
        }

        val fetched = fetchCoverWithBackoff(
            origin = origin,
            resource = resource,
            itemId = itemId,
            userId = userId,
            version = version,
        ) ?: return null

        if (fetched.cacheable) {
            withContext(Dispatchers.IO) { writeDiskCache(diskKey, fetched.bytes) }
        }
        if (memoryEpoch.get() != startEpoch) return null

        val pendingNet = AtomicReference<Bitmap?>(null)
        return try {
            withContext(Dispatchers.Default) {
                val bmp = decodeSampledRgb565(fetched.bytes, targetWidthPx, targetHeightPx, flattenBg)
                if (bmp != null) {
                    pendingNet.getAndSet(bmp)?.let { stale -> if (!stale.isRecycled) stale.recycle() }
                }
            }
            if (memoryEpoch.get() != startEpoch) return null
            val decoded = pendingNet.getAndSet(null) ?: return null
            memoryCache.put(memKey, decoded)
            decoded
        } finally {
            pendingNet.getAndSet(null)?.let { leaked -> if (!leaked.isRecycled) leaked.recycle() }
        }
    }

    /**
     * Releases decoded in-memory bitmaps (both LRU cache and live Compose UI slots) before
     * entering NativeReaderActivity to leave heap headroom for full-page manga decoding while
     * keeping the on-disk cache intact. INVARIANT(§6.12)
     */
    fun evictMemoryForReader() {
        memoryEpoch.incrementAndGet()
        memoryCache.evictAll()
        val snapshot = synchronized(uiBitmapSlotsLock) {
            ArrayList(uiBitmapSlots)
        }
        for (slot in snapshot) {
            slot.clearBitmap()
        }
    }

    fun clearAllCaches() {
        memoryEpoch.incrementAndGet()
        memoryCache.evictAll()
        synchronized(diskLock) {
            val files = diskCacheDir.listFiles() ?: return
            for (file in files) {
                file.delete()
            }
        }
    }

    private data class FetchResult(
        val bytes: ByteArray,
        val cacheable: Boolean,
    )

    private sealed interface ProbeOutcome {
        data class Success(val result: FetchResult) : ProbeOutcome
        data class Warming(val retryAfterHeader: String?) : ProbeOutcome
        data object Failed : ProbeOutcome
    }

    private suspend fun fetchCoverWithBackoff(
        origin: ServerOrigin,
        resource: EinkCoverResource,
        itemId: String,
        userId: String,
        version: String,
    ): FetchResult? {
        if (!resource.supportsDefer) {
            val directUrl = buildCoverUrl(
                origin = origin,
                resource = resource,
                itemId = itemId,
                userId = userId,
                version = version,
                defer = false,
            )
            return when (val outcome = executeUnderPermit(origin, directUrl, userId)) {
                is ProbeOutcome.Success -> outcome.result
                else -> null
            }
        }

        val deferredUrl = buildCoverUrl(
            origin = origin,
            resource = resource,
            itemId = itemId,
            userId = userId,
            version = version,
            defer = true,
        )
        var retryIndex = 0
        while (true) {
            when (val outcome = executeUnderPermit(origin, deferredUrl, userId)) {
                is ProbeOutcome.Success -> return outcome.result
                is ProbeOutcome.Failed -> return null
                is ProbeOutcome.Warming -> {
                    if (retryIndex >= RETRY_DELAYS_MS.size) {
                        val fallbackUrl = buildCoverUrl(
                            origin = origin,
                            resource = resource,
                            itemId = itemId,
                            userId = userId,
                            version = version,
                            defer = false,
                        )
                        return when (val finalOutcome = executeUnderPermit(origin, fallbackUrl, userId)) {
                            is ProbeOutcome.Success -> finalOutcome.result
                            else -> null
                        }
                    }
                    val waitMs = parseCoverRetryAfterMs(outcome.retryAfterHeader, RETRY_DELAYS_MS[retryIndex])
                    retryIndex++
                    sleepFn(waitMs)
                }
            }
        }
    }

    private suspend fun executeUnderPermit(
        origin: ServerOrigin,
        url: String,
        userId: String,
    ): ProbeOutcome = semaphore.withPermit {
        withContext(Dispatchers.IO) {
            if (!origin.contains(url)) return@withContext ProbeOutcome.Failed
            val builder = Request.Builder()
                .url(url)
                .header("Accept", "image/*")
                .header("X-FK115-UI", "1")
            val endpoint = EndpointSession(origin, isLocalProvider())
            val cookie = ServerHttp.cookies(endpoint, url)
            if (cookie.isNotEmpty()) {
                builder.header("Cookie", cookie)
            }
            val cleanDevice = deviceId.trim()
            if (cleanDevice.isNotEmpty()) {
                builder.header(ServerHttp.DEVICE_ID_HEADER, cleanDevice)
            }
            val cleanUser = userId.trim()
            if (cleanUser.isNotEmpty()) {
                builder.header("X-FK115-User-Id", cleanUser)
            }

            val call = httpClient.newCall(builder.build())
            val cancelHandle = coroutineContext[Job]?.invokeOnCompletion { cause ->
                if (cause != null) call.cancel()
            }
            try {
                call.execute().use { response ->
                    ServerHttp.acceptCookies(endpoint, url, response.headers.toMultimap())
                    val code = response.code
                    if (code == 503) {
                        return@withContext ProbeOutcome.Warming(response.header("Retry-After"))
                    }
                    if (code != 200) {
                        return@withContext ProbeOutcome.Failed
                    }
                    val body = response.body ?: return@withContext ProbeOutcome.Failed
                    val bytes = readBoundedBytes(body.byteStream(), MAX_COVER_BYTES)
                        ?: return@withContext ProbeOutcome.Failed
                    if (bytes.isEmpty()) {
                        return@withContext ProbeOutcome.Failed
                    }
                    val cacheControl = response.header("Cache-Control").orEmpty()
                    val cacheable = !cacheControl.contains("no-store", ignoreCase = true)
                    ProbeOutcome.Success(FetchResult(bytes = bytes, cacheable = cacheable))
                }
            } catch (ce: CancellationException) {
                throw ce
            } catch (_: IOException) {
                ProbeOutcome.Failed
            } catch (_: Exception) {
                ProbeOutcome.Failed
            } finally {
                cancelHandle?.dispose()
            }
        }
    }

    private fun readDiskCache(diskKey: String): ByteArray? = synchronized(diskLock) {
        val file = File(diskCacheDir, "$diskKey.img")
        if (!file.isFile || file.length() <= 0L) return null
        try {
            val bytes = file.readBytes()
            file.setLastModified(System.currentTimeMillis())
            bytes
        } catch (_: IOException) {
            null
        }
    }

    private fun writeDiskCache(diskKey: String, bytes: ByteArray) {
        synchronized(diskLock) {
            if (!diskCacheDir.exists() && !diskCacheDir.mkdirs()) return
            val target = File(diskCacheDir, "$diskKey.img")
            val tmp = File(diskCacheDir, ".$diskKey.tmp")
            try {
                tmp.writeBytes(bytes)
                if (!tmp.renameTo(target)) {
                    target.writeBytes(bytes)
                    tmp.delete()
                }
                target.setLastModified(System.currentTimeMillis())
                pruneDiskCacheLocked()
            } catch (_: IOException) {
                tmp.delete()
            }
        }
    }

    private fun pruneDiskCacheLocked() {
        val files = diskCacheDir.listFiles() ?: return
        var totalBytes = 0L
        val validFiles = ArrayList<File>(files.size)
        for (file in files) {
            if (!file.isFile || file.name.startsWith(".")) continue
            validFiles.add(file)
            totalBytes += file.length()
        }
        if (totalBytes <= diskCacheMaxBytes) return
        val targetBytes = (diskCacheMaxBytes * 80L) / 100L
        validFiles.sortBy { it.lastModified() }
        for (file in validFiles) {
            if (totalBytes <= targetBytes) break
            val size = file.length()
            if (file.delete()) {
                totalBytes -= size
            }
        }
    }

    private fun readBoundedBytes(input: java.io.InputStream, maxBytes: Int): ByteArray? {
        input.use { stream ->
            val out = ByteArrayOutputStream()
            val buffer = ByteArray(8192)
            while (true) {
                val read = stream.read(buffer)
                if (read == -1) break
                if (out.size() + read > maxBytes) return null
                out.write(buffer, 0, read)
            }
            return out.toByteArray()
        }
    }

    companion object {
        const val COVER_CACHE_DIR_NAME = "eink-covers"
        const val MAX_CONCURRENCY = 4
        const val DEFAULT_MEMORY_CACHE_BYTES = 8 * 1024 * 1024
        const val DEFAULT_DISK_CACHE_MAX_BYTES = 64L * 1024L * 1024L
        private const val MAX_COVER_BYTES = 8 * 1024 * 1024
        internal val RETRY_DELAYS_MS = longArrayOf(1500L, 2500L, 3500L, 4500L, 5000L, 5000L)

        private val HEX = charArrayOf(
            '0', '1', '2', '3', '4', '5', '6', '7',
            '8', '9', 'a', 'b', 'c', 'd', 'e', 'f',
        )

        private fun computeDefaultMemoryBudget(): Int {
            val maxMem = Runtime.getRuntime().maxMemory()
            val computed = (maxMem / 12L).toInt()
            return computed.coerceIn(4 * 1024 * 1024, 12 * 1024 * 1024)
        }

        internal fun diskKeyFor(
            origin: ServerOrigin,
            resource: EinkCoverResource,
            itemId: String,
            userId: String,
            version: String,
        ): String {
            val raw = "${origin.url}|${resource.pathSegment}|$itemId|${userId.trim()}|${version.trim()}"
            val digest = MessageDigest.getInstance("SHA-256")
                .digest(raw.toByteArray(StandardCharsets.UTF_8))
            val sb = StringBuilder(digest.size * 2)
            for (b in digest) {
                val v = b.toInt() and 0xFF
                sb.append(HEX[v ushr 4])
                sb.append(HEX[v and 0x0F])
            }
            return sb.toString()
        }

        internal fun memoryKeyFor(
            diskKey: String,
            targetWidthPx: Int,
            targetHeightPx: Int,
            darkBackground: Boolean = false,
        ): String {
            val bucketW = ((targetWidthPx.coerceAtLeast(32) + 15) / 16) * 16
            val bucketH = ((targetHeightPx.coerceAtLeast(32) + 15) / 16) * 16
            return if (darkBackground) "$diskKey|${bucketW}x$bucketH|dark" else "$diskKey|${bucketW}x$bucketH"
        }

        internal fun decodeSampledRgb565(
            bytes: ByteArray,
            targetWidthPx: Int,
            targetHeightPx: Int,
            backgroundColor: Int = Color.WHITE,
        ): Bitmap? {
            if (bytes.isEmpty()) return null
            val bounds = BitmapFactory.Options().apply {
                inJustDecodeBounds = true
            }
            BitmapFactory.decodeByteArray(bytes, 0, bytes.size, bounds)
            val srcW = bounds.outWidth
            val srcH = bounds.outHeight
            if (srcW <= 0 || srcH <= 0) return null

            val reqW = targetWidthPx.coerceAtLeast(32)
            val reqH = targetHeightPx.coerceAtLeast(32)
            var sampleSize = 1
            val halfW = srcW / 2
            val halfH = srcH / 2
            while ((halfW / sampleSize) >= reqW && (halfH / sampleSize) >= reqH) {
                sampleSize *= 2
            }

            val decodeOpts = BitmapFactory.Options().apply {
                inSampleSize = sampleSize
                inPreferredConfig = Bitmap.Config.RGB_565
                @Suppress("DEPRECATION")
                inDither = false
            }
            val decoded = try {
                BitmapFactory.decodeByteArray(bytes, 0, bytes.size, decodeOpts)
            } catch (_: OutOfMemoryError) {
                return null
            } ?: return null

            if (decoded.config == Bitmap.Config.RGB_565) {
                return decoded
            }
            return try {
                val rgb565 = Bitmap.createBitmap(decoded.width, decoded.height, Bitmap.Config.RGB_565)
                val canvas = Canvas(rgb565)
                canvas.drawColor(backgroundColor)
                canvas.drawBitmap(decoded, 0f, 0f, null)
                decoded.recycle()
                rgb565
            } catch (_: OutOfMemoryError) {
                decoded.recycle()
                null
            }
        }
    }
}
