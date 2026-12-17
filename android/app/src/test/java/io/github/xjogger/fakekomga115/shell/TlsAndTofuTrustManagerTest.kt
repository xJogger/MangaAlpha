package io.github.xjogger.fakekomga115.shell

import android.content.Context
import io.github.xjogger.fakekomga115.BuildConfig
import io.github.xjogger.fakekomga115.updater.GitHubApkUpdater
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
import org.robolectric.RuntimeEnvironment
import org.robolectric.annotation.Config
import java.math.BigInteger
import java.security.KeyPairGenerator
import java.security.Principal
import java.security.PublicKey
import java.security.cert.CertificateException
import java.security.cert.X509Certificate
import java.util.Date
import javax.net.ssl.HostnameVerifier
import javax.net.ssl.SSLSession
import javax.net.ssl.SSLSessionContext
import javax.net.ssl.X509TrustManager
import javax.security.auth.x500.X500Principal

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [26])
class TlsAndTofuTrustManagerTest {
    private val app: Context get() = RuntimeEnvironment.getApplication()

    @Before
    fun setUp() {
        TofuCertStore.resetMemoryForTest()
        TofuCertStore.init(app)
        TofuCertStore.clearAll()
        CompositeX509TrustManager.setActiveTlsOriginForTest(null)
    }

    @After
    fun tearDown() {
        CompositeX509TrustManager.setActiveTlsOriginForTest(null)
        TofuCertStore.clearAll()
    }

    @Test
    fun loadsBundledIsrgAndGtsRootCertificatesWithoutContext() {
        val certs = CompositeX509TrustManager.loadBundledRootCertificates()
        assertEquals(4, certs.size)
        val subjects = certs.map { it.subjectX500Principal.name }
        assertTrue(subjects.any { it.contains("ISRG Root X1") })
        assertTrue(subjects.any { it.contains("ISRG Root X2") })
        assertTrue(subjects.any { it.contains("GTS Root R1") })
        assertTrue(subjects.any { it.contains("GTS Root R4") })

        val bundledTm = CompositeX509TrustManager.loadBundledRootTrustManager()
        assertNotNull(bundledTm)
        val acceptedSubjects = bundledTm.acceptedIssuers.map { it.subjectX500Principal.name }
        assertTrue(acceptedSubjects.any { it.contains("ISRG Root X1") })
        assertTrue(acceptedSubjects.any { it.contains("ISRG Root X2") })
        assertTrue(acceptedSubjects.any { it.contains("GTS Root R1") })
        assertTrue(acceptedSubjects.any { it.contains("GTS Root R4") })
        assertEquals(certs.size, CompositeX509TrustManager.loadBundledIsrgCertificates().size)
        assertNotNull(CompositeX509TrustManager.loadBundledIsrgTrustManager())
    }

    @Test
    fun publicHttpsTrustManagerBundlesOfficialRootsAndStrictlyDisablesTofu() {
        val publicTm = CompositeX509TrustManager.create(allowTofu = false)
        val acceptedSubjects = publicTm.acceptedIssuers.map { it.subjectX500Principal.name }
        assertTrue(acceptedSubjects.any { it.contains("ISRG Root X1") })
        assertTrue(acceptedSubjects.any { it.contains("ISRG Root X2") })
        assertTrue(acceptedSubjects.any { it.contains("GTS Root R1") })
        assertTrue(acceptedSubjects.any { it.contains("GTS Root R4") })

        val selfSigned = fakeCert("CN=malpha.cc", "CN=malpha.cc", byteArrayOf(0x21, 0x22, 0x23, 0x24))
        val originUrl = "https://malpha.cc"
        TofuCertStore.pin(originUrl, TofuCertStore.sha256Hex(selfSigned))
        CompositeX509TrustManager.setActiveTlsOriginForTest(originUrl)

        val err = runCatching {
            publicTm.checkServerTrusted(arrayOf(selfSigned), "RSA", "malpha.cc")
        }.exceptionOrNull()
        assertNotNull("publicHttpsClient trust manager MUST reject self-signed cert even when pinned in TOFU", err)
        assertNull(TofuCertificateUntrustedException.findInCauseChain(err))
    }

    @Test
    fun trimsExpiredDstRootCaX3CrossSignedTailWhilePreservingLeaf() {
        val leaf = fakeCert("CN=nas.example.com", "CN=R3, O=Let's Encrypt", byteArrayOf(1, 2, 3))
        val intermediate = fakeCert("CN=R3, O=Let's Encrypt", "CN=ISRG Root X1, O=Internet Security Research Group", byteArrayOf(4, 5, 6))
        val crossSigned = fakeCert("CN=ISRG Root X1, O=Internet Security Research Group", "CN=DST Root CA X3, O=Digital Signature Trust Co.", byteArrayOf(7, 8, 9))
        val dstRoot = fakeCert("CN=DST Root CA X3, O=Digital Signature Trust Co.", "CN=DST Root CA X3, O=Digital Signature Trust Co.", byteArrayOf(10, 11, 12))

        val trimmed = CompositeX509TrustManager.trimDstCrossSignedTail(arrayOf(leaf, intermediate, crossSigned, dstRoot))
        assertEquals(2, trimmed.size)
        assertEquals(leaf, trimmed[0])
        assertEquals(intermediate, trimmed[1])

        // Leaf alone is never trimmed even if issuer claims DST Root CA X3.
        val single = CompositeX509TrustManager.trimDstCrossSignedTail(arrayOf(crossSigned))
        assertEquals(1, single.size)
    }

    @Test
    fun tofuTrustManagerEnforcesPinningChangedFingerprintAndDisablesTofuOnPublicClient() {
        val leaf1 = fakeCert("CN=home-nas.local", "CN=home-nas.local", byteArrayOf(0x11, 0x22, 0x33, 0x44))
        val leaf2 = fakeCert("CN=home-nas.local", "CN=home-nas.local", byteArrayOf(0x55, 0x66, 0x77, 0x88.toByte()))
        val sha1 = TofuCertStore.sha256Hex(leaf1)
        val sha2 = TofuCertStore.sha256Hex(leaf2)
        assertEquals(64, sha1.length)
        assertFalse(sha1 == sha2)

        val rejectingSystem = object : X509TrustManager {
            override fun checkClientTrusted(chain: Array<X509Certificate>, authType: String) = Unit
            override fun checkServerTrusted(chain: Array<X509Certificate>, authType: String) {
                throw CertificateException("untrusted self-signed")
            }
            override fun getAcceptedIssuers(): Array<X509Certificate> = emptyArray()
        }

        val tofuManager = CompositeX509TrustManager(
            systemTrustManager = rejectingSystem,
            isrgTrustManager = rejectingSystem,
            allowTofu = true,
        )
        val publicManager = CompositeX509TrustManager(
            systemTrustManager = rejectingSystem,
            isrgTrustManager = rejectingSystem,
            allowTofu = false,
        )

        val originUrl = "https://home-nas.local:25600"
        CompositeX509TrustManager.setActiveTlsOriginForTest(originUrl)

        // 1. First connection without pin -> throws TofuCertificateUntrustedException(fingerprintChanged = false)
        val firstErr = runCatching {
            tofuManager.checkServerTrusted(arrayOf(leaf1), "RSA", "home-nas.local")
        }.exceptionOrNull()
        val untrusted = TofuCertificateUntrustedException.findInCauseChain(firstErr)
        assertNotNull(untrusted)
        assertEquals(originUrl, untrusted!!.originUrl)
        assertEquals(sha1, untrusted.sha256Hex)
        assertFalse(untrusted.fingerprintChanged)

        // 2. Pin leaf1 and simulate persistence reload -> now succeeds on exact origin
        TofuCertStore.pin(originUrl, sha1)
        TofuCertStore.resetMemoryForTest()
        TofuCertStore.init(app)
        assertEquals(sha1, TofuCertStore.getPinnedFingerprint(originUrl))

        val verified = tofuManager.checkServerTrusted(arrayOf(leaf1), "RSA", "home-nas.local")
        assertEquals(1, verified.size)

        // 3. Public HTTPS manager MUST reject even when origin is pinned in TofuCertStore!
        val publicErr = runCatching {
            publicManager.checkServerTrusted(arrayOf(leaf1), "RSA", "home-nas.local")
        }.exceptionOrNull()
        assertNotNull(publicErr)
        assertNull(TofuCertificateUntrustedException.findInCauseChain(publicErr))

        // 4. Different port on same host MUST NOT reuse pin (cross-origin protection)
        CompositeX509TrustManager.setActiveTlsOriginForTest("https://home-nas.local:8443")
        val otherPortErr = runCatching {
            tofuManager.checkServerTrusted(arrayOf(leaf1), "RSA", "home-nas.local")
        }.exceptionOrNull()
        val otherPortTofu = TofuCertificateUntrustedException.findInCauseChain(otherPortErr)
        assertNotNull(otherPortTofu)
        assertEquals("https://home-nas.local:8443", otherPortTofu!!.originUrl)
        assertFalse(otherPortTofu.fingerprintChanged)

        // 5. Leaf rotation on pinned origin -> throws TofuCertificateUntrustedException(fingerprintChanged = true)
        CompositeX509TrustManager.setActiveTlsOriginForTest(originUrl)
        val rotatedErr = runCatching {
            tofuManager.checkServerTrusted(arrayOf(leaf2), "RSA", "home-nas.local")
        }.exceptionOrNull()
        val rotatedTofu = TofuCertificateUntrustedException.findInCauseChain(rotatedErr)
        assertNotNull(rotatedTofu)
        assertEquals(sha2, rotatedTofu!!.sha256Hex)
        assertTrue(rotatedTofu.fingerprintChanged)
    }

    @Test
    fun compositeHostnameVerifierPreventsCrossOriginSpoofing() {
        val leaf = fakeCert("CN=other-host.local", "CN=other-host.local", byteArrayOf(0x01, 0x02, 0x03))
        val sha = TofuCertStore.sha256Hex(leaf)
        TofuCertStore.pin("https://nas.local:25600", sha)

        val rejectingDelegate = HostnameVerifier { _, _ -> false }
        val verifier = CompositeHostnameVerifier(rejectingDelegate, TofuCertStore)

        // Exact pinned origin (host + port) passes even when CN/SAN does not match.
        assertTrue(verifier.verify("nas.local", fakeSession(leaf, 25600)))
        // Different port on same host is rejected.
        assertFalse(verifier.verify("nas.local", fakeSession(leaf, 443)))
        // Different host presenting the same pinned certificate is rejected.
        assertFalse(verifier.verify("evil.local", fakeSession(leaf, 25600)))
    }

    @Test
    fun serverHttpClientsAreDistinctAndBuildConfigMatchesFlavor() {
        val mainClient = ServerHttp.client()
        val publicClient = ServerHttp.publicHttpsClient()
        assertNotNull(mainClient)
        assertNotNull(publicClient)
        assertFalse(mainClient === publicClient)
        val expectedAsset = if (BuildConfig.IS_EINK_EDITION) "mangaalpha-eink.apk" else "mangaalpha-arm64.apk"
        assertEquals(expectedAsset, BuildConfig.UPDATER_APK_ASSET)
    }

    private fun fakeSession(cert: X509Certificate, peerPort: Int): SSLSession = object : SSLSession {
        override fun getPeerCertificates() = arrayOf(cert)
        override fun getPeerPort() = peerPort
        override fun getPeerHost() = "nas.local"
        override fun getId() = ByteArray(0)
        override fun getSessionContext(): SSLSessionContext? = null
        override fun getCreationTime() = 0L
        override fun getLastAccessedTime() = 0L
        override fun invalidate() = Unit
        override fun isValid() = true
        override fun putValue(name: String?, value: Any?) = Unit
        override fun getValue(name: String?): Any? = null
        override fun removeValue(name: String?) = Unit
        override fun getValueNames() = emptyArray<String>()
        override fun getLocalCertificates() = null
        @Suppress("OVERRIDE_DEPRECATION", "DEPRECATION")
        override fun getPeerCertificateChain() = emptyArray<javax.security.cert.X509Certificate>()
        override fun getPeerPrincipal(): Principal = cert.subjectX500Principal
        override fun getLocalPrincipal(): Principal? = null
        override fun getCipherSuite() = "TLS_AES_128_GCM_SHA256"
        override fun getProtocol() = "TLSv1.3"
        override fun getPacketBufferSize() = 0
        override fun getApplicationBufferSize() = 0
    }

    private fun fakeCert(subject: String, issuer: String, encodedBytes: ByteArray): X509Certificate {
        val key = KeyPairGenerator.getInstance("RSA").apply { initialize(512) }.generateKeyPair().public
        val subj = X500Principal(subject)
        val iss = X500Principal(issuer)
        return object : X509Certificate() {
            override fun getEncoded(): ByteArray = encodedBytes.clone()
            override fun getSubjectX500Principal(): X500Principal = subj
            override fun getIssuerX500Principal(): X500Principal = iss
            override fun getNotBefore(): Date = Date(1_700_000_000_000L)
            override fun getNotAfter(): Date = Date(1_900_000_000_000L)
            override fun checkValidity() = Unit
            override fun checkValidity(date: Date?) = Unit
            override fun getVersion() = 3
            override fun getSerialNumber(): BigInteger = BigInteger.ONE
            @Suppress("OVERRIDE_DEPRECATION")
            override fun getIssuerDN(): Principal = iss
            @Suppress("OVERRIDE_DEPRECATION")
            override fun getSubjectDN(): Principal = subj
            override fun getTBSCertificate() = encodedBytes.clone()
            override fun getSignature() = ByteArray(0)
            override fun getSigAlgName() = "SHA256withRSA"
            override fun getSigAlgOID() = "1.2.840.113549.1.1.11"
            override fun getSigAlgParams() = null
            override fun getIssuerUniqueID() = null
            override fun getSubjectUniqueID() = null
            override fun getKeyUsage() = null
            override fun getBasicConstraints() = -1
            override fun verify(key: PublicKey?) = Unit
            override fun verify(key: PublicKey?, sigProvider: String?) = Unit
            override fun toString() = subject
            override fun getPublicKey(): PublicKey = key
            override fun hasUnsupportedCriticalExtension() = false
            override fun getCriticalExtensionOIDs() = emptySet<String>()
            override fun getNonCriticalExtensionOIDs() = emptySet<String>()
            override fun getExtensionValue(oid: String?) = null
        }
    }
}
