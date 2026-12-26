// INVARIANT(§6.4, §6.12)

package io.github.xjogger.fakekomga115.shell

import java.net.URI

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
