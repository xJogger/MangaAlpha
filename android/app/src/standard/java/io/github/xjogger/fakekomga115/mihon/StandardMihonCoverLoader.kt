// INVARIANT(§3.3, §6.12)
// SPDX-License-Identifier: Apache-2.0
package io.github.xjogger.fakekomga115.mihon

import android.content.Context
import android.graphics.Bitmap
import android.graphics.BitmapFactory
import android.util.LruCache
import androidx.compose.foundation.Image
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.size
import androidx.compose.material3.Icon
import androidx.compose.material3.MaterialTheme
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.asImageBitmap
import androidx.compose.ui.layout.ContentScale
import androidx.compose.ui.unit.dp
import io.github.xjogger.fakekomga115.shell.EndpointSession
import io.github.xjogger.fakekomga115.shell.ServerHttp
import io.github.xjogger.fakekomga115.shell.ServerOrigin
import io.github.xjogger.fakekomga115.shell.executeCancellable
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Dispatchers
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

enum class MihonCoverResource(
    val pathSegment: String,
    val supportsDefer: Boolean,
) {
    SERIES("series", true),
    BOOKS("books", true),
    COLLECTIONS("collections", false),
    READLISTS("readlists", false),
}

fun buildStandardCoverUrl(
    origin: ServerOrigin,
    resource: MihonCoverResource,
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
    if (defer && resource.supportsDefer) builder.addQueryParameter("defer", "1")
    builder.addQueryParameter("placeholder", "0")
    val cleanUser = userId.trim()
    if (cleanUser.isNotEmpty()) builder.addQueryParameter("u", cleanUser)
    val cleanVersion = version.trim()
    if (cleanVersion.isNotEmpty()) builder.addQueryParameter("v", cleanVersion)
    return builder.build().toString()
}

/**
 * Full-color cover & image loader for the Standard Mihon shell.
 * Enforces canonical cover URLs (§3.1), 503 warming backoff (§3.3), bounded concurrency,
 * cancellation-safe bitmap ownership (§6.11), and explicit pre-reader memory eviction.
 */
class StandardMihonCoverLoader(
    private val diskCacheDir: File,
    private val httpClient: OkHttpClient = ServerHttp.client(),
    private val deviceId: String = "",
    private val isLocalProvider: () -> Boolean = { false },
    memoryCacheBytes: Int = DEFAULT_MEM_BYTES,
    private val diskCacheMaxBytes: Long = DEFAULT_DISK_BYTES,
) {
    constructor(
        context: Context,
        deviceId: String = "",
        isLocalProvider: () -> Boolean = { false },
    ) : this(
        diskCacheDir = File((context.applicationContext ?: context).cacheDir, CACHE_DIR_NAME),
        httpClient = ServerHttp.client(),
        deviceId = deviceId,
        isLocalProvider = isLocalProvider,
        memoryCacheBytes = computeMemoryBudget(),
    )

    internal interface UiSlot {
        fun clear()
    }

    private val semaphore = Semaphore(MAX_CONCURRENCY)
    private val diskLock = Any()
    private val memoryEpoch = AtomicInteger(0)
    private val slotsLock = Any()
    private val uiSlots = LinkedHashSet<UiSlot>()

    private val memoryCache = object : LruCache<String, Bitmap>(memoryCacheBytes.coerceAtLeast(4 * 1024 * 1024)) {
        override fun sizeOf(key: String, value: Bitmap): Int = value.byteCount.coerceAtLeast(1)
    }

    internal fun registerSlot(slot: UiSlot) = synchronized(slotsLock) { uiSlots.add(slot) }
    internal fun unregisterSlot(slot: UiSlot) = synchronized(slotsLock) { uiSlots.remove(slot) }

    fun evictMemoryForReader() {
        memoryEpoch.incrementAndGet()
        memoryCache.evictAll()
        val snapshot = synchronized(slotsLock) { ArrayList(uiSlots) }
        snapshot.forEach { it.clear() }
    }

    fun clearAll() {
        evictMemoryForReader()
        synchronized(diskLock) {
            diskCacheDir.listFiles()?.forEach { it.delete() }
        }
    }

    suspend fun loadCover(
        origin: ServerOrigin,
        resource: MihonCoverResource,
        itemId: String,
        userId: String,
        version: String = "",
        targetWidthPx: Int = 360,
        targetHeightPx: Int = 540,
    ): Bitmap? {
        if (itemId.isBlank()) return null
        val startEpoch = memoryEpoch.get()
        val diskKey = diskKeyFor(origin, resource, itemId, userId, version)
        val memKey = "$diskKey|${bucket(targetWidthPx)}x${bucket(targetHeightPx)}"
        memoryCache.get(memKey)?.takeIf { !it.isRecycled }?.let { return it }

        val diskBytes = withContext(Dispatchers.IO) { readDisk(diskKey) }
        if (diskBytes != null) {
            val decoded = decodeCancellable(diskBytes, targetWidthPx, targetHeightPx, startEpoch)
            if (decoded != null) {
                memoryCache.put(memKey, decoded)
                return decoded
            }
        }

        val fetched = fetchCoverWithBackoff(origin, resource, itemId, userId, version) ?: return null
        if (fetched.cacheable) {
            withContext(Dispatchers.IO) { writeDisk(diskKey, fetched.bytes) }
        }
        val decoded = decodeCancellable(fetched.bytes, targetWidthPx, targetHeightPx, startEpoch) ?: return null
        memoryCache.put(memKey, decoded)
        return decoded
    }

    suspend fun loadSameOriginImage(
        origin: ServerOrigin,
        relativePath: String,
        userId: String,
        targetWidthPx: Int = 720,
        targetHeightPx: Int = 1080,
        cacheKeySuffix: String = "",
    ): Bitmap? {
        if (relativePath.isBlank()) return null
        val resolved = origin.url.toHttpUrl().resolve(relativePath)?.toString() ?: return null
        if (!origin.contains(resolved)) return null
        val startEpoch = memoryEpoch.get()
        val diskKey = sha256Hex("$resolved|${userId.trim()}|$cacheKeySuffix")
        val memKey = "$diskKey|${bucket(targetWidthPx)}x${bucket(targetHeightPx)}"
        memoryCache.get(memKey)?.takeIf { !it.isRecycled }?.let { return it }

        val diskBytes = withContext(Dispatchers.IO) { readDisk(diskKey) }
        if (diskBytes != null) {
            val decoded = decodeCancellable(diskBytes, targetWidthPx, targetHeightPx, startEpoch)
            if (decoded != null) {
                memoryCache.put(memKey, decoded)
                return decoded
            }
        }
        val outcome = executeUnderPermit(origin, resolved, userId)
        val fetched = (outcome as? FetchOutcome.Success)?.result ?: return null
        if (fetched.cacheable) {
            withContext(Dispatchers.IO) { writeDisk(diskKey, fetched.bytes) }
        }
        val decoded = decodeCancellable(fetched.bytes, targetWidthPx, targetHeightPx, startEpoch) ?: return null
        memoryCache.put(memKey, decoded)
        return decoded
    }

    suspend fun loadLocalFile(file: File?, targetWidthPx: Int = 360, targetHeightPx: Int = 540): Bitmap? {
        if (file == null) return null
        val startEpoch = memoryEpoch.get()
        val memKey = "local|${file.absolutePath}|${bucket(targetWidthPx)}x${bucket(targetHeightPx)}"
        memoryCache.get(memKey)?.takeIf { !it.isRecycled }?.let { return it }
        val bytes = withContext(Dispatchers.IO) {
            if (!file.isFile || file.length() <= 0L || file.length() > MAX_IMAGE_BYTES) return@withContext null
            runCatching { file.readBytes() }.getOrNull()
        } ?: return null
        val decoded = decodeCancellable(bytes, targetWidthPx, targetHeightPx, startEpoch) ?: return null
        memoryCache.put(memKey, decoded)
        return decoded
    }

    private suspend fun decodeCancellable(
        bytes: ByteArray,
        targetW: Int,
        targetH: Int,
        startEpoch: Int,
    ): Bitmap? {
        if (memoryEpoch.get() != startEpoch) return null
        val pending = AtomicReference<Bitmap?>(null)
        return try {
            withContext(Dispatchers.Default) {
                val bmp = decodeSampledBitmap(bytes, targetW, targetH)
                if (bmp != null) pending.getAndSet(bmp)?.let { if (!it.isRecycled) it.recycle() }
            }
            if (memoryEpoch.get() != startEpoch) return null
            pending.getAndSet(null)
        } finally {
            pending.getAndSet(null)?.let { if (!it.isRecycled) it.recycle() }
        }
    }

    private data class FetchResult(val bytes: ByteArray, val cacheable: Boolean)
    private sealed interface FetchOutcome {
        data class Success(val result: FetchResult) : FetchOutcome
        data class Warming(val retryAfter: String?) : FetchOutcome
        data object Failed : FetchOutcome
    }

    private suspend fun fetchCoverWithBackoff(
        origin: ServerOrigin,
        resource: MihonCoverResource,
        itemId: String,
        userId: String,
        version: String,
    ): FetchResult? {
        val url = buildStandardCoverUrl(origin, resource, itemId, userId, version = version, defer = resource.supportsDefer)
        if (!resource.supportsDefer) {
            return (executeUnderPermit(origin, url, userId) as? FetchOutcome.Success)?.result
        }
        var attempt = 0
        while (true) {
            when (val outcome = executeUnderPermit(origin, url, userId)) {
                is FetchOutcome.Success -> return outcome.result
                FetchOutcome.Failed -> return null
                is FetchOutcome.Warming -> {
                    if (attempt >= RETRY_DELAYS_MS.size) {
                        val fallbackUrl = buildStandardCoverUrl(origin, resource, itemId, userId, version = version, defer = false)
                        return (executeUnderPermit(origin, fallbackUrl, userId) as? FetchOutcome.Success)?.result
                    }
                    val waitMs = parseRetryAfterMs(outcome.retryAfter, RETRY_DELAYS_MS[attempt])
                    attempt++
                    delay(waitMs)
                }
            }
        }
    }

    private suspend fun executeUnderPermit(origin: ServerOrigin, url: String, userId: String): FetchOutcome =
        semaphore.withPermit {
            withContext(Dispatchers.IO) {
                if (!origin.contains(url)) return@withContext FetchOutcome.Failed
                val builder = Request.Builder()
                    .url(url)
                    .header("Accept", "image/*")
                    .header("X-FK115-UI", "1")
                val endpoint = EndpointSession(origin, isLocalProvider())
                val cookie = ServerHttp.cookies(endpoint, url)
                if (cookie.isNotEmpty()) builder.header("Cookie", cookie)
                if (deviceId.isNotBlank()) builder.header(ServerHttp.DEVICE_ID_HEADER, deviceId.trim())
                if (userId.isNotBlank()) builder.header("X-FK115-User-Id", userId.trim())
                val call = httpClient.newCall(builder.build())
                try {
                    call.executeCancellable { resp ->
                        ServerHttp.acceptCookies(endpoint, url, resp.headers.toMultimap())
                        if (resp.code == 503) return@executeCancellable FetchOutcome.Warming(resp.header("Retry-After"))
                        if (resp.code != 200) return@executeCancellable FetchOutcome.Failed
                        val body = resp.body ?: return@executeCancellable FetchOutcome.Failed
                        val bytes = readBounded(body.byteStream(), MAX_IMAGE_BYTES)
                            ?: return@executeCancellable FetchOutcome.Failed
                        if (bytes.isEmpty()) return@executeCancellable FetchOutcome.Failed
                        val cc = resp.header("Cache-Control").orEmpty()
                        val cacheable = !cc.contains("no-store", ignoreCase = true)
                        FetchOutcome.Success(FetchResult(bytes, cacheable))
                    }
                } catch (ce: CancellationException) {
                    throw ce
                } catch (_: Exception) {
                    FetchOutcome.Failed
                }
            }
        }

    private fun readDisk(key: String): ByteArray? = synchronized(diskLock) {
        val file = File(diskCacheDir, "$key.img")
        if (!file.isFile || file.length() <= 0L) return null
        runCatching {
            file.setLastModified(System.currentTimeMillis())
            file.readBytes()
        }.getOrNull()
    }

    private fun writeDisk(key: String, bytes: ByteArray) {
        synchronized(diskLock) {
            if (!diskCacheDir.exists() && !diskCacheDir.mkdirs()) return
            val target = File(diskCacheDir, "$key.img")
            val tmp = File(diskCacheDir, ".$key.tmp")
            try {
                tmp.writeBytes(bytes)
                if (!tmp.renameTo(target)) {
                    target.writeBytes(bytes)
                    tmp.delete()
                }
                target.setLastModified(System.currentTimeMillis())
                pruneDiskLocked()
            } catch (_: IOException) {
                tmp.delete()
            }
        }
    }

    private fun pruneDiskLocked() {
        val files = diskCacheDir.listFiles() ?: return
        var total = 0L
        val valid = ArrayList<File>(files.size)
        for (f in files) {
            if (!f.isFile || f.name.startsWith(".")) continue
            valid.add(f)
            total += f.length()
        }
        if (total <= diskCacheMaxBytes) return
        val target = (diskCacheMaxBytes * 80L) / 100L
        valid.sortBy { it.lastModified() }
        for (f in valid) {
            if (total <= target) break
            val sz = f.length()
            if (f.delete()) total -= sz
        }
    }

    companion object {
        const val CACHE_DIR_NAME = "standard-mihon-covers"
        private const val MAX_CONCURRENCY = 6
        private const val DEFAULT_MEM_BYTES = 24 * 1024 * 1024
        private const val DEFAULT_DISK_BYTES = 96L * 1024L * 1024L
        private const val MAX_IMAGE_BYTES = 16 * 1024 * 1024
        private val RETRY_DELAYS_MS = longArrayOf(1000L, 2000L, 3500L, 4500L)
        private val HEX = charArrayOf('0', '1', '2', '3', '4', '5', '6', '7', '8', '9', 'a', 'b', 'c', 'd', 'e', 'f')

        private fun computeMemoryBudget(): Int {
            val maxMem = Runtime.getRuntime().maxMemory()
            return (maxMem / 8L).toInt().coerceIn(8 * 1024 * 1024, 32 * 1024 * 1024)
        }

        private fun bucket(px: Int): Int = ((px.coerceAtLeast(64) + 31) / 32) * 32

        private fun parseRetryAfterMs(raw: String?, fallback: Long): Long {
            val secs = raw?.trim()?.toDoubleOrNull() ?: return fallback
            if (!secs.isFinite() || secs < 0.0) return fallback
            return maxOf(fallback, minOf(10_000L, Math.round(secs * 1000.0)))
        }

        internal fun diskKeyFor(
            origin: ServerOrigin,
            resource: MihonCoverResource,
            itemId: String,
            userId: String,
            version: String = "",
        ): String = sha256Hex("${origin.url}|${resource.pathSegment}|$itemId|${userId.trim()}|${version.trim()}")

        private fun sha256Hex(raw: String): String {
            val digest = MessageDigest.getInstance("SHA-256").digest(raw.toByteArray(StandardCharsets.UTF_8))
            val out = CharArray(digest.size * 2)
            for (i in digest.indices) {
                val b = digest[i].toInt() and 0xFF
                out[i * 2] = HEX[b ushr 4]
                out[i * 2 + 1] = HEX[b and 0x0F]
            }
            return String(out)
        }

        private fun readBounded(input: java.io.InputStream, maxBytes: Int): ByteArray? = input.use { stream ->
            val out = ByteArrayOutputStream()
            val buf = ByteArray(8192)
            while (true) {
                val n = stream.read(buf)
                if (n == -1) break
                if (out.size() + n > maxBytes) return null
                out.write(buf, 0, n)
            }
            out.toByteArray()
        }

        internal fun decodeSampledBitmap(bytes: ByteArray, reqW: Int, reqH: Int): Bitmap? {
            if (bytes.isEmpty()) return null
            val bounds = BitmapFactory.Options().apply { inJustDecodeBounds = true }
            BitmapFactory.decodeByteArray(bytes, 0, bytes.size, bounds)
            val srcW = bounds.outWidth
            val srcH = bounds.outHeight
            if (srcW <= 0 || srcH <= 0) return null
            var sample = 1
            val w = reqW.coerceAtLeast(64)
            val h = reqH.coerceAtLeast(64)
            while ((srcW / 2) / sample >= w && (srcH / 2) / sample >= h) sample *= 2
            val opts = BitmapFactory.Options().apply {
                inSampleSize = sample
                inPreferredConfig = Bitmap.Config.ARGB_8888
            }
            return try {
                BitmapFactory.decodeByteArray(bytes, 0, bytes.size, opts)
            } catch (_: OutOfMemoryError) {
                null
            }
        }
    }
}

@Composable
internal fun MihonCoverImage(
    loader: StandardMihonCoverLoader,
    origin: ServerOrigin?,
    resource: MihonCoverResource,
    itemId: String,
    userId: String,
    contentDescription: String?,
    modifier: Modifier = Modifier,
    version: String = "",
    contentScale: ContentScale = ContentScale.Crop,
    targetWidthPx: Int = 360,
    targetHeightPx: Int = 540,
) {
    var bitmap by remember(origin?.url, resource, itemId, userId, version) { mutableStateOf<Bitmap?>(null) }
    DisposableEffect(loader) {
        val slot = object : StandardMihonCoverLoader.UiSlot {
            override fun clear() { bitmap = null }
        }
        loader.registerSlot(slot)
        onDispose { loader.unregisterSlot(slot) }
    }
    LaunchedEffect(origin?.url, resource, itemId, userId, version, targetWidthPx, targetHeightPx) {
        if (origin != null && itemId.isNotBlank()) {
            bitmap = loader.loadCover(origin, resource, itemId, userId, version, targetWidthPx, targetHeightPx)
        }
    }
    MihonBitmapSurface(bitmap = bitmap, contentDescription = contentDescription, modifier = modifier, contentScale = contentScale)
}

@Composable
internal fun MihonSameOriginImage(
    loader: StandardMihonCoverLoader,
    origin: ServerOrigin?,
    relativePath: String,
    userId: String,
    contentDescription: String?,
    modifier: Modifier = Modifier,
    contentScale: ContentScale = ContentScale.Crop,
    targetWidthPx: Int = 480,
    targetHeightPx: Int = 720,
) {
    var bitmap by remember(origin?.url, relativePath, userId) { mutableStateOf<Bitmap?>(null) }
    DisposableEffect(loader) {
        val slot = object : StandardMihonCoverLoader.UiSlot {
            override fun clear() { bitmap = null }
        }
        loader.registerSlot(slot)
        onDispose { loader.unregisterSlot(slot) }
    }
    LaunchedEffect(origin?.url, relativePath, userId, targetWidthPx, targetHeightPx) {
        if (origin != null && relativePath.isNotBlank()) {
            bitmap = loader.loadSameOriginImage(origin, relativePath, userId, targetWidthPx, targetHeightPx)
        }
    }
    MihonBitmapSurface(bitmap = bitmap, contentDescription = contentDescription, modifier = modifier, contentScale = contentScale)
}

@Composable
internal fun MihonLocalCoverImage(
    loader: StandardMihonCoverLoader,
    file: File?,
    contentDescription: String?,
    modifier: Modifier = Modifier,
    contentScale: ContentScale = ContentScale.Crop,
) {
    var bitmap by remember(file?.absolutePath) { mutableStateOf<Bitmap?>(null) }
    DisposableEffect(loader) {
        val slot = object : StandardMihonCoverLoader.UiSlot {
            override fun clear() { bitmap = null }
        }
        loader.registerSlot(slot)
        onDispose { loader.unregisterSlot(slot) }
    }
    LaunchedEffect(file?.absolutePath) {
        bitmap = loader.loadLocalFile(file)
    }
    MihonBitmapSurface(bitmap = bitmap, contentDescription = contentDescription, modifier = modifier, contentScale = contentScale)
}

@Composable
private fun MihonBitmapSurface(
    bitmap: Bitmap?,
    contentDescription: String?,
    modifier: Modifier,
    contentScale: ContentScale,
) {
    val active = bitmap?.takeIf { !it.isRecycled }
    Box(
        modifier = modifier.background(MaterialTheme.colorScheme.surfaceContainerHigh),
        contentAlignment = Alignment.Center,
    ) {
        if (active != null) {
            Image(
                bitmap = active.asImageBitmap(),
                contentDescription = contentDescription,
                contentScale = contentScale,
                modifier = Modifier.fillMaxSize(),
            )
        } else {
            Icon(
                imageVector = StandardMihonIcons.BookOpen,
                contentDescription = null,
                tint = MaterialTheme.colorScheme.onSurfaceVariant.copy(alpha = 0.4f),
                modifier = Modifier.size(28.dp),
            )
        }
    }
}
