package io.github.xjogger.fakekomga115.shell

import android.content.Context
import android.os.Looper
import android.os.SystemClock
import okhttp3.OkHttpClient
import org.json.JSONObject
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.Shadows.shadowOf
import org.robolectric.annotation.Config
import org.robolectric.shadows.ShadowSystemClock
import java.io.BufferedReader
import java.io.ByteArrayOutputStream
import java.io.File
import java.io.FileOutputStream
import java.io.StringReader
import java.nio.charset.StandardCharsets
import java.time.Duration
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicReference
import java.util.zip.ZipEntry
import java.util.zip.ZipOutputStream

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34])
class EinkDeviceProbeTest {
    @get:Rule
    val tempFolder = TemporaryFolder()

    private val app get() = RuntimeEnvironment.getApplication()

    @Before
    fun setUp() {
        EinkDeviceProbe.clearBaseline()
        ReaderPreferences.resetCachesForTest()
        PlatformCookieStore.clearAll()
        shadowOf(Looper.getMainLooper()).idle()
    }

    @After
    fun tearDown() {
        EinkDeviceProbe.clearBaseline()
        ReaderPreferences.setHttpClientForTest(null)
        ReaderPreferences.resetCachesForTest()
        PlatformCookieStore.clearAll()
        shadowOf(Looper.getMainLooper()).idle()
    }

    @Test
    fun privacyDoubleFilterBlocksAllSensitiveKeysAndKeepsWhitelistedEinkKeys() {
        val blocked = listOf(
            "device_name",
            "android_id",
            "bluetooth_name",
            "http_proxy",
            "wifi_on",
            "wifi_display_on",
            "wifi_screen_cast",
            "persist.eink.serial",
            "persist.eink.serialno",
            "eink_user_id",
            "display_device_name",
            "screen_bt_mac",
            "epd_account_email",
            "boox_phone_number",
            "hanvon_auth_token",
            "eink_passphrase",
            "screen_loc_provider",
            "bluetooth_a2dp_sink",
            "ro.build.display.id",
            "epd_imei_slot0",
            "epd_imsi_info",
            "unrelated_random_key",
            "ro.build.version.release",
        )
        for (key in blocked) {
            assertFalse("Sensitive or non-whitelisted key must be blocked: $key", EinkDeviceProbe.isAllowedKey(key))
        }

        val allowed = listOf(
            "sys.eink.mode",
            "eink_refresh_mode",
            "persist.vendor.epd.waveform",
            "ro.hanvon.epdc.ripple",
            "persist.sys.ebc.dither",
            "persist.boox.a2_mode",
            "water_ripple_speed",
            "hvpen_pressure",
            "screen_contrast_level",
            "ro.ireader.smartos.version",
            "persist.onyx.regal.mode",
            "ro.meebook.refresh_rate",
            "ro.bigme.wave_mode",
            "ro.viwoods.stylus_mode",
            "eink_override_mode",
        )
        for (key in allowed) {
            assertTrue("Whitelisted e-ink key must be retained: $key", EinkDeviceProbe.isAllowedKey(key))
        }
    }

    @Test
    fun veradroidTolinoOecAndEpdHintExpansionsPreservePrivacyDoubleFilterAndSizeCap() {
        // 1. New vendor classes registered
        assertTrue(EinkDeviceProbe.VENDOR_CLASSES.contains("android.eink.EpdHint"))
        assertTrue(EinkDeviceProbe.VENDOR_CLASSES.contains("android.eink.EinkConfig"))
        assertTrue(EinkDeviceProbe.VENDOR_CLASSES.contains("android.eink.OecConfig"))

        // 2. Whitelist accepts new keywords while blacklist still blocks sensitive variants
        val newAllowed = listOf(
            "persist.sys.epdhint.mode",
            "ro.oec.waveform_mode",
            "persist.tolino.frontlight",
            "ro.veradroid.epd.version",
        )
        for (key in newAllowed) {
            assertTrue("Expanded whitelist key must be allowed: $key", EinkDeviceProbe.isAllowedKey(key))
        }
        val sensitiveNewVariants = listOf(
            "persist.epdhint.serialno",
            "oec_android_id",
            "tolino_device_name",
            "veradroid_wifi_mac",
            "veradroid_auth_token",
            "tolino_account_email",
        )
        for (key in sensitiveNewVariants) {
            assertFalse("Sensitive key with expanded prefix must stay blocked: $key", EinkDeviceProbe.isAllowedKey(key))
        }

        // 3. Vendor package regex matches new vendor families
        assertTrue(EinkDeviceProbe.matchesVendorPackage("de.tolino.reader"))
        assertTrue(EinkDeviceProbe.matchesVendorPackage("org.veradroid.settings"))
        assertTrue(EinkDeviceProbe.matchesVendorPackage("com.vendor.oec.service"))
        assertTrue(EinkDeviceProbe.matchesVendorPackage("android.eink.epdhint"))

        // 4. Streaming binary symbol scanner captures new keywords and enforces 56 KiB cap
        val bin = tempFolder.newFile("libveradroid.so")
        FileOutputStream(bin).use { fos ->
            fos.write("android.eink.EpdHint".toByteArray(StandardCharsets.US_ASCII))
            fos.write(0)
            fos.write("oec_waveform_refresh".toByteArray(StandardCharsets.US_ASCII))
            fos.write(0)
            fos.write("tolino_epd_controller".toByteArray(StandardCharsets.US_ASCII))
            fos.write(0)
            fos.write("veradroid_full_hint_0x12".toByteArray(StandardCharsets.US_ASCII))
            fos.write(0)
            fos.write("token=secret_should_drop_epdhint".toByteArray(StandardCharsets.US_ASCII))
            fos.write(0)
        }
        val deadline = System.nanoTime() + TimeUnit.SECONDS.toNanos(5)
        val outcome = EinkDeviceProbe.scanFileStreaming(bin, deadline)
        assertTrue(outcome is EinkDeviceProbe.ScanOutcome.Scanned)
        val matches = (outcome as EinkDeviceProbe.ScanOutcome.Scanned).matches
        assertTrue(matches.contains("android.eink.EpdHint"))
        assertTrue(matches.contains("oec_waveform_refresh"))
        assertTrue(matches.contains("tolino_epd_controller"))
        assertTrue(matches.contains("veradroid_full_hint_0x12"))
        assertFalse(matches.any { it.contains("secret_should_drop") })

        val env = FakeProbeEnvironment(
            props = mutableMapOf(
                "ro.veradroid.epd.version" to "1.0",
                "tolino_device_name" to "MySecretTolino",
                "oec_auth_token" to "tok_secret_999",
            ),
            binaries = listOf(bin),
        )
        val report = EinkDeviceProbe.buildReport(app, env)
        assertTrue(report.contains("ro.veradroid.epd.version=1.0"))
        assertTrue(report.contains("veradroid_full_hint_0x12"))
        assertFalse(report.contains("MySecretTolino"))
        assertFalse(report.contains("tok_secret_999"))
        assertTrue(report.toByteArray(StandardCharsets.UTF_8).size <= EinkDeviceProbe.MAX_REPORT_BYTES)
    }

    @Test
    fun parseFilteredPropsDropsSensitiveKeysImmediately() {
        val raw = """
            [device_name]: [My Private Tablet]
            [android_id]: [deadbeef12345678]
            [bluetooth_name]: [Alice BT]
            [http_proxy]: [10.20.30.40:8080]
            [wifi_display_on]: [1]
            [sys.eink.mode]: [3]
            [persist.hanvon.waveform]: [4.2.1.0]
            [ro.hanvon.eink.version]: [4.38.23171]
            [ro.ireader.ripple]: [enabled]
        """.trimIndent()
        val parsed = EinkDeviceProbe.parseFilteredProps(BufferedReader(StringReader(raw)))
        assertEquals(
            mapOf(
                // Generic prop values run in strict mode so bare 4-octet 0..255 IPv4 values never escape with "v".
                "persist.hanvon.waveform" to "[redacted-ip]",
                "ro.hanvon.eink.version" to "4.38.23171",
                "ro.ireader.ripple" to "enabled",
                "sys.eink.mode" to "3",
            ),
            parsed,
        )
    }

    @Test
    fun baselineDiffIsPlacedAtTopAndNeverIncludesSensitiveKeysOrSecrets() {
        val env = FakeProbeEnvironment(
            fingerprint = linkedMapOf(
                "MANUFACTURER" to "Hanvon",
                "BRAND" to "Hanvon",
                "MODEL" to "N10 Pro",
                "RELEASE" to "11",
                "FINGERPRINT" to "Hanvon/N10Pro/N10Pro:11/4.2.1.0/20250101:user/release-keys",
            ),
            props = mutableMapOf(
                "sys.eink.mode" to "0",
                "device_name" to "SecretTabletName",
                "wifi_on" to "1",
            ),
            settings = mutableMapOf(
                "system:eink_ripple" to "0",
                "secure:android_id" to "secret-android-id-999",
                "global:http_proxy" to "172.16.0.5:8888",
                "global:bluetooth_name" to "MyBT",
            ),
            serviceGetters = mutableMapOf(
                "eink.getRefreshMode()" to "GC16",
            ),
        )

        assertFalse(EinkDeviceProbe.hasBaseline())
        assertTrue(EinkDeviceProbe.markBaseline(app, env))
        assertTrue(EinkDeviceProbe.hasBaseline())

        // Simulate switching to vendor reader and turning pages with water ripple.
        env.props["sys.eink.mode"] = "2"
        env.props["persist.hanvon.water_ripple"] = "1"
        env.props["device_name"] = "ChangedSecretTabletName"
        env.settings["system:eink_ripple"] = "1"
        env.settings["global:http_proxy"] = "10.0.0.8:3128"
        env.serviceGetters["eink.getRefreshMode()"] = "WATER_RIPPLE"
        // Inject forbidden tokens into a whitelisted prop value to ensure sanitization strips them.
        env.props["persist.eink.debug"] = "uid=999 token=abc123 session=xyz cookie=sid123 path=/data/app/secret.apk"

        val report = EinkDeviceProbe.buildReport(app, env)
        val diffPos = report.indexOf("[DIFF_A_TO_B]")
        val fpPos = report.indexOf("[DEVICE_FINGERPRINT]")
        assertTrue("DIFF section must appear at the top before DEVICE_FINGERPRINT", diffPos in 0 until fpPos)
        assertTrue(report.contains("baseline_marked=true"))
        assertTrue(report.contains("prop sys.eink.mode: 0 -> 2"))
        assertTrue(report.contains("prop persist.hanvon.water_ripple: <absent> -> 1"))
        assertTrue(report.contains("setting system:eink_ripple: 0 -> 1"))
        assertTrue(report.contains("service eink.getRefreshMode(): GC16 -> WATER_RIPPLE"))

        // 4-segment version in FINGERPRINT is escaped with 'v' so server reIPv4 won't redact it.
        assertTrue(report.contains("v4.2.1.0"))

        // Zero privacy leakage assertions.
        for (forbidden in listOf(
            "SecretTabletName", "ChangedSecretTabletName", "secret-android-id-999",
            "MyBT", "http_proxy", "wifi_on", "device_name", "android_id", "bluetooth_name",
            "uid=", "token=", "session=", "cookie=", "/data/app/", "172.16.0.5", "10.0.0.8",
        )) {
            assertFalse("Report must not contain '$forbidden'", report.contains(forbidden))
        }
        assertTrue(report.toByteArray(StandardCharsets.UTF_8).size <= EinkDeviceProbe.MAX_REPORT_BYTES)
    }

    @Test
    fun reportIsStrictlyTruncatedAtOrBelow56KiBUtf8EvenWithHeavyPayload() {
        val env = FakeProbeEnvironment(
            props = (1..180).associate { i ->
                "persist.hanvon.eink_prop_$i" to ("墨水屏波形参数_" + "A".repeat(120) + "_$i")
            }.toMutableMap(),
            vendorClasses = (1..900).map { i ->
                "class com.hanvon.eink.GeneratedClass$i method setWaterRippleWaveformMode$i(int,String):boolean"
            },
        )
        val report = EinkDeviceProbe.buildReport(app, env)
        val utf8Bytes = report.toByteArray(StandardCharsets.UTF_8)
        assertTrue(
            "Report UTF-8 size (${utf8Bytes.size}) must be <= ${EinkDeviceProbe.MAX_REPORT_BYTES}",
            utf8Bytes.size <= EinkDeviceProbe.MAX_REPORT_BYTES,
        )
        assertTrue(report.endsWith("...[truncated]\n"))
        assertTrue(report.contains("[DIFF_A_TO_B]"))
    }

    @Test
    fun streamingScannerExtractsSymbolsAcross64KiBBoundaryCapsAt80AndHandlesZipApk() {
        // 1. Raw binary file with a keyword straddling the exact 64 KiB boundary.
        val rawBin = tempFolder.newFile("libeink.so")
        FileOutputStream(rawBin).use { fos ->
            val prefixLen = EinkDeviceProbe.STREAM_BUFFER_BYTES - 10
            fos.write(ByteArray(prefixLen)) // zeros
            fos.write("hanvon_epdc_water_ripple_v2".toByteArray(StandardCharsets.US_ASCII))
            fos.write(0)
            // Write 120 distinct matching symbols to verify 80-item cap.
            for (i in 1..120) {
                fos.write("eink_waveform_symbol_$i".toByteArray(StandardCharsets.US_ASCII))
                fos.write(0)
            }
        }
        val deadline = System.nanoTime() + TimeUnit.SECONDS.toNanos(5)
        val rawOutcome = EinkDeviceProbe.scanFileStreaming(rawBin, deadline)
        assertTrue(rawOutcome is EinkDeviceProbe.ScanOutcome.Scanned)
        val scannedRaw = rawOutcome as EinkDeviceProbe.ScanOutcome.Scanned
        assertTrue(
            "Symbol straddling 64 KiB boundary must be extracted intact",
            scannedRaw.matches.contains("hanvon_epdc_water_ripple_v2"),
        )
        assertEquals(EinkDeviceProbe.MAX_MATCHES_PER_TARGET, scannedRaw.matches.size)

        // 2. System APK/JAR zip with classes.dex entry.
        val jarFile = tempFolder.newFile("framework.jar")
        ZipOutputStream(FileOutputStream(jarFile)).use { zos ->
            zos.putNextEntry(ZipEntry("classes.dex"))
            zos.write(ByteArray(32))
            zos.write("android.eink.HanvonRippleController".toByteArray(StandardCharsets.US_ASCII))
            zos.write(0)
            zos.write("epdc-force-next-post-mode".toByteArray(StandardCharsets.US_ASCII))
            zos.write(0)
            zos.closeEntry()
        }
        val jarOutcome = EinkDeviceProbe.scanFileStreaming(jarFile, deadline)
        assertTrue(jarOutcome is EinkDeviceProbe.ScanOutcome.Scanned)
        val scannedJar = jarOutcome as EinkDeviceProbe.ScanOutcome.Scanned
        assertTrue(scannedJar.matches.contains("android.eink.HanvonRippleController"))
        assertTrue(scannedJar.matches.contains("epdc-force-next-post-mode"))

        // 3. System path whitelist rejects /data/app and accepts /system, /product, /vendor.
        assertFalse(EinkDeviceProbe.isAllowedSystemPath("/data/app/~~abc/hanvon.apk"))
        assertTrue(EinkDeviceProbe.isAllowedSystemPath("/system/app/HvReader/HvReader.apk"))
        assertTrue(EinkDeviceProbe.isAllowedSystemPath("/product/priv-app/EinkSettings/EinkSettings.apk"))
        assertTrue(EinkDeviceProbe.isAllowedSystemPath("/vendor/lib64/libeink.so"))
    }

    @Test
    fun collectServiceGettersInvokesOnlyReadOnlyZeroArgNonSensitiveMethods() {
        class FakeEinkService {
            var mutatorCalled = false
            fun getRefreshMode(): String = "REGAL"
            fun isRippleEnabled(): Boolean = true
            fun hasHardwareDither(): Boolean = true
            fun getDeviceId(): String = "SECRET_SERIAL_123"
            fun getUserName(): String = "Alice"
            fun setRefreshMode(mode: Int) { mutatorCalled = true }
            fun resetDisplay() { mutatorCalled = true }
        }

        val service = FakeEinkService()
        val getters = EinkDeviceProbe.collectServiceGetters("eink", service)
        assertFalse("Mutator/non-getter methods must never be invoked", service.mutatorCalled)
        assertEquals("REGAL", getters["eink.getRefreshMode()"])
        assertEquals("true", getters["eink.isRippleEnabled()"])
        assertEquals("true", getters["eink.hasHardwareDither()"])
        assertFalse(getters.containsKey("eink.getDeviceId()"))
        assertFalse(getters.containsKey("eink.getUserName()"))
    }

    @Test
    fun zipFileRandomAccessSkipsLargeUnrelatedEntriesWithoutBurningBudgetAndScansManifestAndDex() {
        val apkFile = tempFolder.newFile("vendor-reader.apk")
        ZipOutputStream(FileOutputStream(apkFile)).use { zos ->
            // Write large unrelated entries totaling > 2 MiB that must NOT be decompressed or counted.
            zos.putNextEntry(ZipEntry("assets/huge_font_blob.bin"))
            val chunk = ByteArray(64 * 1024) { 0x41 }
            repeat(24) { zos.write(chunk) } // 1.5 MiB
            zos.closeEntry()

            zos.putNextEntry(ZipEntry("res/raw/big_resource.bin"))
            repeat(16) { zos.write(chunk) } // 1.0 MiB
            zos.closeEntry()

            zos.putNextEntry(ZipEntry("AndroidManifest.xml"))
            zos.write(ByteArray(8))
            zos.write("hanvon_epdc_manifest_feature".toByteArray(StandardCharsets.US_ASCII))
            zos.write(0)
            zos.closeEntry()

            zos.putNextEntry(ZipEntry("classes.dex"))
            zos.write(ByteArray(16))
            zos.write("android.eink.HanvonRippleController".toByteArray(StandardCharsets.US_ASCII))
            zos.write(0)
            zos.closeEntry()
        }

        val deadline = System.nanoTime() + TimeUnit.SECONDS.toNanos(5)
        // Use a tiny 64 KiB budget: ZipInputStream would have blown past it on the 2.5 MiB skipped entries.
        val outcome = EinkDeviceProbe.scanFileStreaming(apkFile, deadline, maxFileBytes = 64 * 1024L)
        assertTrue(outcome is EinkDeviceProbe.ScanOutcome.Scanned)
        val scanned = outcome as EinkDeviceProbe.ScanOutcome.Scanned
        assertTrue(
            "Only target .dex / AndroidManifest.xml bytes should be scanned, got ${scanned.bytesScanned}",
            scanned.bytesScanned < 4096L,
        )
        assertTrue(scanned.matches.contains("hanvon_epdc_manifest_feature"))
        assertTrue(scanned.matches.contains("android.eink.HanvonRippleController"))
        assertFalse(scanned.timedOut)

        // Already-expired deadline exits immediately without scanning bytes.
        val expiredOutcome = EinkDeviceProbe.scanFileStreaming(apkFile, System.nanoTime() - 1L)
        assertTrue(expiredOutcome is EinkDeviceProbe.ScanOutcome.Scanned)
        val expired = expiredOutcome as EinkDeviceProbe.ScanOutcome.Scanned
        assertTrue(expired.timedOut)
        assertEquals(0L, expired.bytesScanned)
    }

    @Test
    fun malformedNonUtf8ZipEntryAndCorruptDexEntryRecordSkippedErrWithoutFailingReport() {
        // 1. APK with non-UTF-8 raw bytes (0xFF 0xFE) in entry name -> ZipFile UTF-8 decode throws IllegalArgumentException/ZipException.
        val nonUtf8Apk = tempFolder.newFile("malformed-non-utf8.apk")
        val rawZip = ByteArrayOutputStream()
        ZipOutputStream(rawZip, StandardCharsets.ISO_8859_1).use { zos ->
            zos.putNextEntry(ZipEntry("bad_\u00FF\u00FE.dex"))
            zos.write("eink_bad_entry_symbol".toByteArray(StandardCharsets.US_ASCII))
            zos.closeEntry()
        }
        nonUtf8Apk.writeBytes(rawZip.toByteArray())

        val deadline = System.nanoTime() + TimeUnit.SECONDS.toNanos(5)
        val nonUtf8Outcome = EinkDeviceProbe.scanFileStreaming(nonUtf8Apk, deadline)
        assertTrue(
            "Non-UTF-8 malformed ZIP must be reported as SkippedErr instead of throwing, got $nonUtf8Outcome",
            nonUtf8Outcome is EinkDeviceProbe.ScanOutcome.SkippedErr,
        )

        // 2. APK with one valid classes.dex and one corrupted deflate entry classes2.dex.
        val partialCorruptApk = tempFolder.newFile("partial-corrupt.apk")
        val partialBytes = ByteArrayOutputStream()
        ZipOutputStream(partialBytes).use { zos ->
            zos.putNextEntry(ZipEntry("classes.dex"))
            zos.write("hanvon_epdc_valid_symbol".toByteArray(StandardCharsets.US_ASCII))
            zos.closeEntry()
            zos.putNextEntry(ZipEntry("classes2.dex"))
            val markerPayload = "CORRUPT_TARGET_PAYLOAD_".repeat(40).toByteArray(StandardCharsets.US_ASCII)
            zos.write(markerPayload)
            zos.closeEntry()
        }
        val corruptedArr = partialBytes.toByteArray()
        // Corrupt the compressed data of the second local file entry (classes2.dex) without corrupting the central directory.
        val classes2Marker = "classes2.dex".toByteArray(StandardCharsets.US_ASCII)
        var firstIdx = -1
        for (i in 0..(corruptedArr.size - classes2Marker.size)) {
            var match = true
            for (j in classes2Marker.indices) {
                if (corruptedArr[i + j] != classes2Marker[j]) {
                    match = false
                    break
                }
            }
            if (match) {
                firstIdx = i
                break
            }
        }
        assertTrue("Expected classes2.dex local header in zip", firstIdx > 0)
        val dataStart = firstIdx + classes2Marker.size
        for (k in 0 until 16) {
            if (dataStart + k < corruptedArr.size) {
                corruptedArr[dataStart + k] = (corruptedArr[dataStart + k].toInt() xor 0xFF).toByte()
            }
        }
        partialCorruptApk.writeBytes(corruptedArr)

        val partialOutcome = EinkDeviceProbe.scanFileStreaming(partialCorruptApk, deadline)
        assertTrue("Partial corrupt APK should still scan valid entries, got $partialOutcome", partialOutcome is EinkDeviceProbe.ScanOutcome.Scanned)
        val partialScanned = partialOutcome as EinkDeviceProbe.ScanOutcome.Scanned
        assertTrue(partialScanned.matches.contains("hanvon_epdc_valid_symbol"))
        assertTrue("Corrupt classes2.dex should increment entryErrors", partialScanned.entryErrors >= 1)

        // 3. Full buildReport with malformed ZIP + valid JAR succeeds and includes both skipped_err and valid symbols.
        val healthyJar = tempFolder.newFile("healthy-framework.jar")
        ZipOutputStream(FileOutputStream(healthyJar)).use { zos ->
            zos.putNextEntry(ZipEntry("classes.dex"))
            zos.write("ireader_epdc_healthy_symbol".toByteArray(StandardCharsets.US_ASCII))
            zos.closeEntry()
        }
        val env = FakeProbeEnvironment(
            binaries = listOf(nonUtf8Apk, partialCorruptApk, healthyJar),
        )
        val report = EinkDeviceProbe.buildReport(app, env)
        assertTrue("Report must record skipped_err for malformed APK:\n$report", report.contains(": skipped_err"))
        assertTrue("Report must record per-entry skipped_err count:\n$report", report.contains("skipped_err=1"))
        assertTrue("Report must still preserve valid symbols from healthy targets:\n$report", report.contains("ireader_epdc_healthy_symbol"))
        assertTrue("Report must preserve valid symbols from partial APK:\n$report", report.contains("hanvon_epdc_valid_symbol"))
    }

    @Test
    fun collectServiceGettersEnforcesElapsedRealtimeDeadlineBeforeEachInvocation() {
        class SlowFakeEinkService {
            var alphaCalled = false
            var betaCalled = false
            var gammaCalled = false

            fun getAlphaMode(): String {
                alphaCalled = true
                ShadowSystemClock.advanceBy(Duration.ofMillis(500))
                return "ALPHA"
            }

            fun getBetaMode(): String {
                betaCalled = true
                return "BETA"
            }

            fun getGammaMode(): String {
                gammaCalled = true
                return "GAMMA"
            }
        }

        val service = SlowFakeEinkService()
        val deadlineMs = SystemClock.elapsedRealtime() + 100L
        val getters = EinkDeviceProbe.collectServiceGetters("eink", service, deadlineMs = deadlineMs)
        assertTrue("First getter before deadline should run", service.alphaCalled)
        assertFalse("Subsequent getter after deadline must be skipped", service.betaCalled)
        assertFalse("Remaining getters after deadline must be skipped", service.gammaCalled)
        assertEquals("ALPHA", getters["eink.getAlphaMode()"])
        assertFalse(getters.containsKey("eink.getBetaMode()"))
        assertFalse(getters.containsKey("eink.getGammaMode()"))

        // Already-expired deadline invokes zero getters.
        val secondService = SlowFakeEinkService()
        val empty = EinkDeviceProbe.collectServiceGetters("eink", secondService, deadlineMs = SystemClock.elapsedRealtime())
        assertTrue(empty.isEmpty())
        assertFalse(secondService.alphaCalled)
    }

    @Test
    fun runPropsProcessWatchdogForciblyTerminatesHangingProcessToUnblockReadLine() {
        // 1. Normal fast command parses allowed props and filters sensitive keys.
        val fast = EinkDeviceProbe.runPropsProcess(
            listOf("/bin/sh", "-c", "printf '[sys.eink.mode]: [3]\\n[device_name]: [Private]\\n'"),
            timeoutMs = 1_000L,
        )
        assertEquals(mapOf("sys.eink.mode" to "3"), fast)

        // 2. Hanging process after partial output is forcibly terminated by watchdog without waiting for sleep.
        val startPartialNs = System.nanoTime()
        val partial = EinkDeviceProbe.runPropsProcess(
            listOf("/bin/sh", "-c", "printf '[sys.eink.mode]: [2]\\n'; exec sleep 10"),
            timeoutMs = 150L,
        )
        val partialElapsedMs = TimeUnit.NANOSECONDS.toMillis(System.nanoTime() - startPartialNs)
        assertTrue("Watchdog must unblock partial hanging process quickly, took ${partialElapsedMs}ms", partialElapsedMs < 2_000L)
        assertEquals("2", partial["sys.eink.mode"])

        // 3. Silent hanging process is forcibly terminated by watchdog.
        val startSilentNs = System.nanoTime()
        val silent = EinkDeviceProbe.runPropsProcess(
            listOf("/bin/sh", "-c", "exec sleep 10"),
            timeoutMs = 120L,
        )
        val silentElapsedMs = TimeUnit.NANOSECONDS.toMillis(System.nanoTime() - startSilentNs)
        assertTrue("Watchdog must unblock silent hanging process quickly, took ${silentElapsedMs}ms", silentElapsedMs < 2_000L)
        assertTrue(silent.isEmpty())
    }

    @Test
    fun escapeVersionNumbersRedactsTailscalePublicLinkLocalAndPortsWithoutBypassingServerRegex() {
        // 1. Default strict mode (allowVersionEscape = false) redacts CGNAT/Tailscale, public IP+port,
        // bare public IPv4, link-local, full loopback 127.*, RFC1918, and underscore/letter-adjacent IPv4
        // while keeping non-IPv4 versions and already-escaped v-prefixed firmware versions intact.
        assertEquals("[redacted-ip]", EinkDeviceProbe.escapeVersionNumbers("100.64.0.10:25600"))
        assertEquals("[redacted-ip]", EinkDeviceProbe.escapeVersionNumbers("100.64.0.1"))
        assertEquals("[redacted-ip]", EinkDeviceProbe.escapeVersionNumbers("100.127.255.254"))
        assertEquals("[redacted-ip]", EinkDeviceProbe.escapeVersionNumbers("203.0.113.42:25600"))
        assertEquals("[redacted-ip]", EinkDeviceProbe.escapeVersionNumbers("203.0.113.42"))
        assertEquals("[redacted-ip]", EinkDeviceProbe.escapeVersionNumbers("169.254.1.2"))
        assertEquals("[redacted-ip]", EinkDeviceProbe.escapeVersionNumbers("127.0.0.1"))
        assertEquals("[redacted-ip]", EinkDeviceProbe.escapeVersionNumbers("127.99.88.77"))
        assertEquals("[redacted-ip]", EinkDeviceProbe.escapeVersionNumbers("10.0.0.8:3128"))
        assertEquals("[redacted-ip]", EinkDeviceProbe.escapeVersionNumbers("172.16.0.5:8888"))
        assertEquals("[redacted-ip]", EinkDeviceProbe.escapeVersionNumbers("172.31.255.1"))
        val rfc1918ClassC = "${192}.${168}.1.50:25600"
        val rfc1918ClassCBare = "${192}.${168}.0.1"
        val wlanRfc1918 = "wlan0_${192}.${168}.1.5"
        assertEquals("[redacted-ip]", EinkDeviceProbe.escapeVersionNumbers(rfc1918ClassC))
        assertEquals("wlan0_[redacted-ip]", EinkDeviceProbe.escapeVersionNumbers(wlanRfc1918))
        assertEquals("wlan0_[redacted-ip]", EinkDeviceProbe.sanitizeValue(wlanRfc1918))
        assertEquals("wlan0_[redacted-ip]_eth0", EinkDeviceProbe.escapeVersionNumbers("${wlanRfc1918}_eth0"))
        assertEquals("host_[redacted-ip]", EinkDeviceProbe.escapeVersionNumbers("host_100.64.0.10:25600"))
        assertEquals("ip[redacted-ip]", EinkDeviceProbe.escapeVersionNumbers("ip100.64.0.10:25600"))
        assertEquals("dev[redacted-ip]", EinkDeviceProbe.escapeVersionNumbers("dev203.0.113.42"))

        // 2. Even when allowVersionEscape = true (firmware fingerprint context), any :port or
        // reserved/local/CGNAT/link-local/RFC1918 IP is still strictly redacted.
        for (ip in listOf(
            "100.64.0.10:25600",
            "100.64.0.10",
            "203.0.113.42:25600",
            "169.254.1.2",
            "127.0.0.1",
            "127.4.5.6",
            "10.1.2.3",
            "172.20.1.5",
            rfc1918ClassCBare,
        )) {
            assertEquals(
                "allowVersionEscape=true must still redact $ip",
                "[redacted-ip]",
                EinkDeviceProbe.escapeVersionNumbers(ip, allowVersionEscape = true),
            )
        }
        assertEquals("wlan0_[redacted-ip]", EinkDeviceProbe.escapeVersionNumbers(wlanRfc1918, allowVersionEscape = true))
        assertEquals("host_[redacted-ip]", EinkDeviceProbe.escapeVersionNumbers("host_100.64.0.10:25600", allowVersionEscape = true))

        // 3. Firmware versions and digit-bounded / 5-part numbers are preserved:
        // - 3-part versions and >255 segments stay readable in both strict and version modes.
        // - 4-part 0..255 build numbers in Build.DISPLAY / FINGERPRINT escape with "v" when allowVersionEscape = true,
        //   and existing v-prefixed firmware versions are never re-escaped or redacted on a second pass.
        assertEquals("fw 4.38.23171", EinkDeviceProbe.sanitizeValue("fw 4.38.23171"))
        assertEquals("fw 4.38.12345.1", EinkDeviceProbe.sanitizeValue("fw 4.38.12345.1"))
        assertEquals("fw v4.38.999.1", EinkDeviceProbe.sanitizeValue("fw 4.38.999.1"))
        assertEquals("fw v4.38.999.1", EinkDeviceProbe.escapeVersionNumbers("fw v4.38.999.1"))
        assertEquals("Build v1.2.3.4", EinkDeviceProbe.sanitizeValue("Build 1.2.3.4", allowVersionEscape = true))
        assertEquals("Build v1.2.3.4", EinkDeviceProbe.escapeVersionNumbers("Build v1.2.3.4"))
        assertEquals("1234.1.2.3 1.2.3.4.5", EinkDeviceProbe.escapeVersionNumbers("1234.1.2.3 1.2.3.4.5"))

        // 4. End-to-end buildReport preserves Build.DISPLAY / FINGERPRINT versions while strictly redacting
        // CGNAT, public:port, link-local, and underscore-adjacent IPs across both fingerprint and generic props.
        val env = FakeProbeEnvironment(
            fingerprint = linkedMapOf(
                "MANUFACTURER" to "Hanvon",
                "MODEL" to "N10 Pro",
                "DISPLAY" to "Hanvon-1.2.3.4-4.38.23171",
                "FINGERPRINT" to "Hanvon/N10Pro:11/4.38.12345.1/20250101",
                "EXTRA_IP" to "100.64.0.10:25600 203.0.113.42:25600 169.254.1.2",
            ),
            props = mutableMapOf(
                "persist.eink.debug" to "ts=100.64.0.10:25600 host=host_100.64.0.10:25600 iface=$wlanRfc1918 pub=203.0.113.42:25600 bare=203.0.113.42 ll=169.254.1.2 fw=4.38.23171",
            ),
        )
        val report = EinkDeviceProbe.buildReport(app, env)
        assertTrue("Expected DISPLAY version preserved with v prefix:\n$report", report.contains("Hanvon-v1.2.3.4-4.38.23171"))
        assertTrue("Expected >255 4-part version preserved:\n$report", report.contains("4.38.12345.1"))
        assertTrue("Expected 3-part firmware version preserved:\n$report", report.contains("fw=4.38.23171"))
        assertTrue("Expected underscore-adjacent RFC1918 redacted cleanly:\n$report", report.contains("iface=wlan0_[redacted-ip]"))
        assertTrue("Expected underscore-adjacent CGNAT redacted cleanly:\n$report", report.contains("host=host_[redacted-ip]"))
        val leakedLanIp = "${192}.${168}.1.5"
        for (leaked in listOf(
            "100.64.0.10", "203.0.113.42", "169.254.1.2", ":25600", leakedLanIp,
            "v100.64.0.10", "v203.0.113.42", "v169.254.1.2",
        )) {
            assertFalse("Report must not leak '$leaked':\n$report", report.contains(leaked))
        }
    }

    @Test
    fun buildDesensitizedDeviceIdAndLabelExcludeSerialAndCleanCharacters() {
        assertEquals("hanvon-n10-pro", EinkDeviceProbe.buildDesensitizedDeviceId("Hanvon", "N10 Pro"))
        assertEquals("ireader-ocean-4-turbo", EinkDeviceProbe.buildDesensitizedDeviceId("iReader", "iReader Ocean 4 Turbo"))
        assertEquals("Hanvon N10 Pro", EinkDeviceProbe.buildDeviceLabel("Hanvon", "N10 Pro"))
    }

    @Test
    fun uploadEinkProbePostsJsonWithSessionCookieCsrfHeadersAndHandlesServerStatuses() {
        ReaderPreferences.setHttpClientForTest(
            OkHttpClient.Builder().followRedirects(false).followSslRedirects(false).build(),
        )
        val capturedMethod = AtomicReference<String>()
        val capturedOrigin = AtomicReference<String>()
        val capturedUiHeader = AtomicReference<String>()
        val capturedUserId = AtomicReference<String>()
        val capturedDeviceHeader = AtomicReference<String>()
        val capturedBody = AtomicReference<String>()
        var nextProbeStatus = 200

        val server = LocalTestHttpServer { req ->
            when (req.path) {
                "/api/v1/users/me" -> LocalTestHttpServer.Response(200, "OK")
                    .setHeader("Content-Type", "application/json")
                    .body("""{"id":"u-eink","roles":["USER"]}""")
                "/api/v1/eink/probe" -> {
                    capturedMethod.set(req.method)
                    capturedOrigin.set(req.header("Origin"))
                    capturedUiHeader.set(req.header("X-FK115-UI"))
                    capturedUserId.set(req.header("X-FK115-User-Id"))
                    capturedDeviceHeader.set(req.header(ServerHttp.DEVICE_ID_HEADER))
                    capturedBody.set(String(req.body, StandardCharsets.UTF_8))
                    LocalTestHttpServer.Response(nextProbeStatus, "Status")
                        .setHeader("Content-Type", "application/json")
                        .body("{}")
                }
                else -> LocalTestHttpServer.Response(404, "Not Found")
            }
        }
        try {
            val origin = ServerOrigin.parse(server.url())
            PlatformCookieStore.setCookie(origin.url, "fk115_session=eink-session-1; Path=/")
            shadowOf(Looper.getMainLooper()).idle()
            val session = ReaderPreferences.Session(origin, false)

            val ok = ReaderPreferences.uploadEinkProbe(
                session, null, "app-dev-1", "hanvon-n10", "Hanvon N10", "probe-report-body",
            )
            assertTrue(ok.ok)
            assertEquals("已上报服务端，请在网页后台导出诊断日志", ok.message)
            assertEquals("POST", capturedMethod.get())
            assertEquals(origin.url, capturedOrigin.get())
            assertEquals("1", capturedUiHeader.get())
            assertEquals("u-eink", capturedUserId.get())
            assertEquals("app-dev-1", capturedDeviceHeader.get())
            val json = JSONObject(checkNotNull(capturedBody.get()))
            assertEquals("hanvon-n10", json.getString("deviceId"))
            assertEquals("Hanvon N10", json.getString("label"))
            assertEquals("probe-report-body", json.getString("report"))
            assertTrue(capturedBody.get()!!.toByteArray(StandardCharsets.UTF_8).size <= 64 * 1024)

            nextProbeStatus = 404
            val oldServer = ReaderPreferences.uploadEinkProbe(
                session, "u-eink", "app-dev-1", "hanvon-n10", "Hanvon N10", "body",
            )
            assertFalse(oldServer.ok)
            assertTrue(oldServer.message.contains("不支持"))

            nextProbeStatus = 401
            val unauthorized = ReaderPreferences.uploadEinkProbe(
                session, "u-eink", "app-dev-1", "hanvon-n10", "Hanvon N10", "body",
            )
            assertFalse(unauthorized.ok)
            assertTrue(unauthorized.message.contains("未登录"))
        } finally {
            server.close()
        }
    }

    private class FakeProbeEnvironment(
        private val fingerprint: Map<String, String> = mapOf("MANUFACTURER" to "Test", "MODEL" to "Eink1"),
        val props: MutableMap<String, String> = mutableMapOf(),
        val settings: MutableMap<String, String> = mutableMapOf(),
        val serviceGetters: MutableMap<String, String> = mutableMapOf(),
        private val vendorClasses: List<String> = emptyList(),
        private val viewMethods: List<String> = emptyList(),
        private val systemPackages: List<EinkDeviceProbe.SystemPackageInfo> = emptyList(),
        private val binaries: List<File> = emptyList(),
    ) : EinkDeviceProbe.ProbeEnvironment {
        override fun deviceFingerprint(): Map<String, String> = fingerprint
        override fun readFilteredProps(deadlineNs: Long): Map<String, String> =
            props.filterKeys(EinkDeviceProbe::isAllowedKey)
        override fun readFilteredSettings(context: Context, deadlineNs: Long): Map<String, String> =
            settings.filterKeys { EinkDeviceProbe.isAllowedKey(it.substringAfter(':', it)) }
        override fun readServiceGetters(context: Context, deadlineNs: Long): Pair<List<String>, Map<String, String>> =
            listOf("eink -> FakeEinkService") to serviceGetters.toMap()
        override fun inspectVendorClasses(deadlineNs: Long): List<String> = vendorClasses
        override fun inspectViewAndSurfaceControl(deadlineNs: Long): List<String> = viewMethods
        override fun listVendorSystemPackages(context: Context, deadlineNs: Long): List<EinkDeviceProbe.SystemPackageInfo> =
            systemPackages
        override fun fixedBinaryTargets(): List<File> = binaries
    }
}
