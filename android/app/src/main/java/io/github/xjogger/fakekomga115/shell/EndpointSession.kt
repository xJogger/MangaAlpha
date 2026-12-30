// INVARIANT(§6.4, §6.12)

package io.github.xjogger.fakekomga115.shell

import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineStart
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.awaitCancellation
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.launch
import okhttp3.Call
import okhttp3.Response
import java.net.URI
import java.util.concurrent.atomic.AtomicBoolean

/**
 * Immutable strongly typed endpoint descriptor pairing a canonical [ServerOrigin] with whether
 * it targets the embedded loopback server ([isLocalEmbedded]).
 *
 * Passing [EndpointSession] into [ServerHttp.cookies] and [ServerHttp.acceptCookies] prevents
 * local embedded requests from omitting `fk115_mobile_guard` while strictly preventing guard
 * cookie leakage to remote or cross-origin URLs.
 */
data class EndpointSession @JvmOverloads constructor(
    @JvmField val origin: ServerOrigin,
    @JvmField val isLocalEmbedded: Boolean = false,
) {
    fun resolveUrl(pathOrUrl: String): String {
        val trimmed = pathOrUrl.trim()
        if (trimmed.isEmpty()) return origin.url
        if (trimmed.startsWith("http://", ignoreCase = true) ||
            trimmed.startsWith("https://", ignoreCase = true)
        ) {
            return trimmed
        }
        return try {
            URI(origin.url + "/").resolve(trimmed).toString()
        } catch (_: Exception) {
            if (trimmed.startsWith("/")) origin.url + trimmed else "${origin.url}/$trimmed"
        }
    }

    companion object {
        @JvmStatic
        fun remote(origin: ServerOrigin): EndpointSession =
            EndpointSession(origin = origin, isLocalEmbedded = false)

        @JvmStatic
        fun localEmbedded(origin: ServerOrigin): EndpointSession =
            EndpointSession(origin = origin, isLocalEmbedded = true)
    }
}

/**
 * Executes a blocking OkHttp [Call] while observing coroutine cancellation immediately.
 *
 * `Job.invokeOnCompletion` only fires after a job completes, so it cannot interrupt a thread
 * blocked inside `call.execute()` or `source.read()`. Launching an `UNDISPATCHED` watcher on
 * `Dispatchers.IO` cancels the in-flight socket as soon as the parent coroutine enters the
 * cancelling state, releasing sockets and semaphore permits within milliseconds.
 */
internal suspend fun <T> Call.executeCancellable(
    block: suspend (Response) -> T,
): T = coroutineScope {
    val finished = AtomicBoolean(false)
    val watcher = launch(Dispatchers.IO, start = CoroutineStart.UNDISPATCHED) {
        try {
            awaitCancellation()
        } finally {
            if (!finished.get()) {
                cancel()
            }
        }
    }
    try {
        coroutineContext.ensureActive()
        execute().use { response ->
            block(response)
        }
    } catch (error: Throwable) {
        if (error is CancellationException) throw error
        coroutineContext.ensureActive()
        throw error
    } finally {
        finished.set(true)
        watcher.cancel()
    }
}
