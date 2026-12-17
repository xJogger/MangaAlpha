package io.github.xjogger.fakekomga115.shell

import okhttp3.Call
import okhttp3.Connection
import okhttp3.EventListener
import okhttp3.Handshake
import okhttp3.OkHttpClient
import okhttp3.Protocol
import java.io.IOException
import java.net.InetAddress
import java.net.InetSocketAddress
import java.net.Proxy
import java.net.Socket
import java.net.URI
import java.security.KeyStore
import java.security.cert.CertificateException
import java.security.cert.CertificateFactory
import java.security.cert.X509Certificate
import java.util.Locale
import javax.net.ssl.HostnameVerifier
import javax.net.ssl.SSLContext
import javax.net.ssl.SSLSession
import javax.net.ssl.SSLSocketFactory
import javax.net.ssl.TrustManager
import javax.net.ssl.TrustManagerFactory
import javax.net.ssl.X509TrustManager

/**
 * API 23-safe composite [X509TrustManager] (strictly implements API 1+ [X509TrustManager],
 * NEVER API 24+ `X509ExtendedTrustManager`) with a Conscrypt-compatible 3-arg
 * [checkServerTrusted] overload.
 *
 * Verification chain:
 * 1. System default CA store.
 * 2. Bundled official root CAs: Let's Encrypt ISRG Root X1 & X2 (trimming expired
 *    `DST Root CA X3` cross-signed tail certificates so Android 6.0 PKIX does not reject
 *    valid LE chains) and Google Trust Services GTS Root R1 & R4 (so Android 6/7 clients
 *    survive Cloudflare Pages CA issuer rotations between Let's Encrypt and GTS).
 * 3. Optional per-origin TOFU leaf SHA-256 pinning (ONLY when [allowTofu] is true;
 *    strictly disabled for [ServerHttp.publicHttpsClient]). INVARIANT(§6.12)
 */
class CompositeX509TrustManager internal constructor(
    private val systemTrustManager: X509TrustManager,
    private val isrgTrustManager: X509TrustManager?,
    private val allowTofu: Boolean,
    private val tofuStore: TofuCertStore = TofuCertStore,
) : X509TrustManager {

    private val acceptedIssuersArray: Array<X509Certificate> by lazy {
        val list = ArrayList<X509Certificate>()
        list.addAll(systemTrustManager.acceptedIssuers)
        isrgTrustManager?.acceptedIssuers?.let { list.addAll(it) }
        list.toTypedArray()
    }

    @Throws(CertificateException::class)
    override fun checkClientTrusted(chain: Array<X509Certificate>, authType: String) {
        systemTrustManager.checkClientTrusted(chain, authType)
    }

    @Throws(CertificateException::class)
    override fun checkServerTrusted(chain: Array<X509Certificate>, authType: String) {
        verifyServerChain(chain, authType, host = null)
    }

    /**
     * Conscrypt / Android NetworkSecurityConfig reflective entrypoint (3-arg overload).
     */
    @Suppress("unused")
    @Throws(CertificateException::class)
    fun checkServerTrusted(
        chain: Array<X509Certificate>,
        authType: String,
        host: String,
    ): List<X509Certificate> = verifyServerChain(chain, authType, host = host)

    override fun getAcceptedIssuers(): Array<X509Certificate> = acceptedIssuersArray.clone()

    @Throws(CertificateException::class)
    private fun verifyServerChain(
        chain: Array<X509Certificate>,
        authType: String,
        host: String?,
    ): List<X509Certificate> {
        if (chain.isEmpty()) {
            throw CertificateException("Empty server certificate chain")
        }

        // 1. System default CAs
        val systemError = try {
            systemTrustManager.checkServerTrusted(chain, authType)
            return chain.toList()
        } catch (e: CertificateException) {
            e
        }

        // 2. Bundled official root CAs (ISRG Root X1/X2 + GTS Root R1/R4; trims expired DST Root CA X3 tail)
        val bundled = isrgTrustManager
        if (bundled != null) {
            val trimmed = trimDstCrossSignedTail(chain)
            val bundledOk = try {
                bundled.checkServerTrusted(trimmed, authType)
                true
            } catch (_: CertificateException) {
                if (trimmed !== chain) {
                    try {
                        bundled.checkServerTrusted(chain, authType)
                        true
                    } catch (_: CertificateException) {
                        false
                    }
                } else {
                    false
                }
            }
            if (bundledOk) {
                return trimmed.toList()
            }
        }

        // 3. Per-origin TOFU pinning (strictly disabled on public HTTPS client)
        if (!allowTofu) {
            throw systemError
        }

        val originUrl = resolveTargetOrigin(host)
            ?: throw systemError

        val leaf = chain[0]
        val actualSha256 = tofuStore.sha256Hex(leaf)
        val pinnedSha256 = tofuStore.getPinnedFingerprint(originUrl)
        if (pinnedSha256 != null && pinnedSha256.equals(actualSha256, ignoreCase = true)) {
            return chain.toList()
        }

        throw TofuCertificateUntrustedException(
            originUrl = originUrl,
            sha256Hex = actualSha256,
            subjectDn = leaf.subjectX500Principal?.name.orEmpty(),
            issuerDn = leaf.issuerX500Principal?.name.orEmpty(),
            notBeforeMs = leaf.notBefore?.time ?: 0L,
            notAfterMs = leaf.notAfter?.time ?: 0L,
            fingerprintChanged = pinnedSha256 != null,
            cause = systemError,
        )
    }

    private fun resolveTargetOrigin(host: String?): String? {
        val active = ACTIVE_TLS_ORIGIN.get()
        if (active != null && (host.isNullOrBlank() || originHostMatches(active, host))) {
            return active
        }
        if (!host.isNullOrBlank()) {
            return TofuCertStore.normalizeOrigin("https", host, -1)
        }
        return active
    }

    companion object {
        // INVARIANT(§6.12)
        // Bundled official roots cover Let's Encrypt (ISRG X1/X2) and Google Trust Services (GTS R1/R4)
        // for Android 6/7 TLS anti-rotation without relaxing publicHttpsClient allowTofu=false.
        private val BUNDLED_ROOT_RESOURCE_NAMES = listOf(
            "isrg_root_x1.pem",
            "isrg_root_x2.pem",
            "gts_root_r1.pem",
            "gts_root_r4.pem",
        )
        private val ACTIVE_TLS_ORIGIN = ThreadLocal<String?>()

        private val defaultHostnameVerifier: HostnameVerifier by lazy {
            OkHttpClient().hostnameVerifier
        }

        @JvmStatic
        fun create(allowTofu: Boolean): CompositeX509TrustManager =
            CompositeX509TrustManager(
                systemTrustManager = loadSystemTrustManager(),
                isrgTrustManager = loadBundledRootTrustManager(),
                allowTofu = allowTofu,
            )

        @JvmStatic
        fun configureBuilder(builder: OkHttpClient.Builder, allowTofu: Boolean): OkHttpClient.Builder {
            val trustManager = create(allowTofu)
            val sslContext = SSLContext.getInstance("TLS")
            sslContext.init(null, arrayOf<TrustManager>(trustManager), null)
            if (allowTofu) {
                val originTrackingFactory = OriginTrackingSSLSocketFactory(sslContext.socketFactory)
                builder
                    .sslSocketFactory(originTrackingFactory, trustManager)
                    .hostnameVerifier(CompositeHostnameVerifier(defaultHostnameVerifier, TofuCertStore))
                    .eventListenerFactory { OriginTlsEventListener() }
            } else {
                builder
                    .sslSocketFactory(sslContext.socketFactory, trustManager)
                    .hostnameVerifier(defaultHostnameVerifier)
            }
            return builder
        }

        internal fun loadBundledRootCertificates(): List<X509Certificate> {
            val cf = CertificateFactory.getInstance("X.509")
            val certs = ArrayList<X509Certificate>(BUNDLED_ROOT_RESOURCE_NAMES.size)
            for (name in BUNDLED_ROOT_RESOURCE_NAMES) {
                val stream = ServerHttp::class.java.getResourceAsStream(name)
                    ?: throw IllegalStateException("Missing bundled CA resource: $name")
                stream.use { input ->
                    val parsed = cf.generateCertificates(input)
                    for (cert in parsed) {
                        if (cert is X509Certificate) certs.add(cert)
                    }
                }
            }
            return certs
        }

        internal fun loadBundledRootTrustManager(): X509TrustManager {
            val certs = loadBundledRootCertificates()
            val keyStore = KeyStore.getInstance(KeyStore.getDefaultType()).apply { load(null, null) }
            certs.forEachIndexed { idx, cert ->
                keyStore.setCertificateEntry("bundled_root_$idx", cert)
            }
            return trustManagerFromKeyStore(keyStore)
        }

        internal fun loadBundledIsrgCertificates(): List<X509Certificate> =
            loadBundledRootCertificates()

        internal fun loadBundledIsrgTrustManager(): X509TrustManager =
            loadBundledRootTrustManager()

        internal fun loadSystemTrustManager(): X509TrustManager = trustManagerFromKeyStore(null)

        internal fun trustManagerFromKeyStore(keyStore: KeyStore?): X509TrustManager {
            val tmf = TrustManagerFactory.getInstance(TrustManagerFactory.getDefaultAlgorithm())
            tmf.init(keyStore)
            return tmf.trustManagers.filterIsInstance<X509TrustManager>().firstOrNull()
                ?: throw IllegalStateException("No X509TrustManager found")
        }

        /**
         * Strips trailing cross-signed `DST Root CA X3` certificates from a server-supplied
         * chain while always preserving the leaf certificate (`chain[0]`). This allows
         * Android 6.0 / PKIX validators to chain directly to the bundled self-signed
         * ISRG Root X1/X2 trust anchor instead of tripping on the expired DST Root CA X3.
         */
        internal fun trimDstCrossSignedTail(chain: Array<X509Certificate>): Array<X509Certificate> {
            if (chain.size <= 1) return chain
            var end = chain.size
            while (end > 1) {
                val cert = chain[end - 1]
                val subject = cert.subjectX500Principal?.name.orEmpty()
                val issuer = cert.issuerX500Principal?.name.orEmpty()
                val isDstCrossSign = issuer.contains("DST Root CA X3", ignoreCase = true) ||
                    subject.contains("DST Root CA X3", ignoreCase = true)
                if (isDstCrossSign) {
                    end--
                } else {
                    break
                }
            }
            return if (end == chain.size) chain else chain.sliceArray(0 until end)
        }

        internal fun setActiveTlsOriginForTest(originUrl: String?) {
            if (originUrl == null) ACTIVE_TLS_ORIGIN.remove() else ACTIVE_TLS_ORIGIN.set(originUrl)
        }

        internal fun originHostMatches(originUrl: String, host: String): Boolean {
            return try {
                val uriHost = URI(originUrl).host?.trim('[', ']')?.lowercase(Locale.ROOT) ?: return false
                val targetHost = host.trim().trim('[', ']').lowercase(Locale.ROOT)
                uriHost == targetHost
            } catch (_: Exception) {
                false
            }
        }
    }

    /**
     * Records the exact `(host, port)` of each outgoing TLS socket on the calling thread
     * WITHOUT wrapping the returned `SSLSocket`, preserving native Conscrypt SNI/ALPN/HTTP2.
     */
    private class OriginTrackingSSLSocketFactory(
        private val delegate: SSLSocketFactory,
    ) : SSLSocketFactory() {
        override fun getDefaultCipherSuites(): Array<String> = delegate.defaultCipherSuites
        override fun getSupportedCipherSuites(): Array<String> = delegate.supportedCipherSuites

        @Throws(IOException::class)
        override fun createSocket(s: Socket, host: String, port: Int, autoClose: Boolean): Socket {
            ACTIVE_TLS_ORIGIN.set(TofuCertStore.normalizeOrigin("https", host, port))
            return delegate.createSocket(s, host, port, autoClose)
        }

        @Throws(IOException::class)
        override fun createSocket(host: String, port: Int): Socket {
            ACTIVE_TLS_ORIGIN.set(TofuCertStore.normalizeOrigin("https", host, port))
            return delegate.createSocket(host, port)
        }

        @Throws(IOException::class)
        override fun createSocket(host: String, port: Int, localHost: InetAddress, localPort: Int): Socket {
            ACTIVE_TLS_ORIGIN.set(TofuCertStore.normalizeOrigin("https", host, port))
            return delegate.createSocket(host, port, localHost, localPort)
        }

        @Throws(IOException::class)
        override fun createSocket(host: InetAddress, port: Int): Socket {
            ACTIVE_TLS_ORIGIN.set(TofuCertStore.normalizeOrigin("https", host.hostAddress ?: "", port))
            return delegate.createSocket(host, port)
        }

        @Throws(IOException::class)
        override fun createSocket(
            address: InetAddress,
            port: Int,
            localAddress: InetAddress,
            localPort: Int,
        ): Socket {
            ACTIVE_TLS_ORIGIN.set(TofuCertStore.normalizeOrigin("https", address.hostAddress ?: "", port))
            return delegate.createSocket(address, port, localAddress, localPort)
        }
    }

    private class OriginTlsEventListener : EventListener() {
        override fun secureConnectStart(call: Call) {
            val url = call.request().url
            ACTIVE_TLS_ORIGIN.set(TofuCertStore.normalizeOrigin(url.scheme, url.host, url.port))
        }

        override fun secureConnectEnd(call: Call, handshake: Handshake?) {
            ACTIVE_TLS_ORIGIN.remove()
        }

        override fun connectFailed(
            call: Call,
            inetSocketAddress: InetSocketAddress,
            proxy: Proxy,
            protocol: Protocol?,
            ioe: IOException,
        ) {
            ACTIVE_TLS_ORIGIN.remove()
        }

        override fun callEnd(call: Call) {
            ACTIVE_TLS_ORIGIN.remove()
        }

        override fun callFailed(call: Call, ioe: IOException) {
            ACTIVE_TLS_ORIGIN.remove()
        }
    }
}

/**
 * Hostname verifier paired with [CompositeX509TrustManager] for TOFU-capable clients.
 *
 * 1. Always delegates to the standard RFC 2818/SAN verifier first.
 * 2. If standard hostname matching fails (e.g. a self-signed LAN/NAS cert without a matching
 *    IP/hostname SAN), accepts ONLY when the exact normalized `(https, hostname, port)` origin
 *    is explicitly pinned in [TofuCertStore] to the peer's exact leaf SHA-256 fingerprint,
 *    preventing cross-origin certificate spoofing.
 */
internal class CompositeHostnameVerifier(
    private val delegate: HostnameVerifier,
    private val tofuStore: TofuCertStore = TofuCertStore,
) : HostnameVerifier {
    override fun verify(hostname: String, session: SSLSession): Boolean {
        if (delegate.verify(hostname, session)) return true
        val peerCerts = try {
            session.peerCertificates
        } catch (_: Exception) {
            return false
        }
        val leaf = peerCerts.firstOrNull() as? X509Certificate ?: return false
        val port = session.peerPort
        val originUrl = TofuCertStore.normalizeOrigin("https", hostname, port) ?: return false
        val pinned = tofuStore.getPinnedFingerprint(originUrl) ?: return false
        return pinned.equals(tofuStore.sha256Hex(leaf), ignoreCase = true)
    }
}
