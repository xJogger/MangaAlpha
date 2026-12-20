package io.github.xjogger.fakekomga115.shell

import android.content.Context
import android.content.Intent
import android.content.pm.ApplicationInfo
import android.content.pm.PackageManager
import android.net.Uri
import android.os.Build
import android.os.SystemClock
import android.provider.Settings
import android.view.View
import java.io.BufferedReader
import java.io.File
import java.io.FileInputStream
import java.io.FileNotFoundException
import java.io.IOException
import java.io.InputStream
import java.io.InputStreamReader
import java.lang.reflect.Modifier
import java.nio.charset.StandardCharsets
import java.util.Locale
import java.util.TreeMap
import java.util.concurrent.ScheduledExecutorService
import java.util.concurrent.ScheduledThreadPoolExecutor
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicBoolean
import java.util.zip.ZipFile

/**
 * Pure read-only, no-ADB / no-Root e-ink hardware probe with strict privacy double-filtering,
 * baseline A->B diffing, bounded ZipFile random-access symbol scanning (<= 16 MiB/file, 8s budget,
 * 1500ms getprop watchdog), and a hard <= 56 KiB UTF-8 report cap aligned with server/HTTP limits.
 * INVARIANT(§6.8)
 */
object EinkDeviceProbe {
    const val MAX_REPORT_BYTES = 56 * 1024
    const val DEFAULT_TIME_BUDGET_MS = 7_500L
    const val STREAM_BUFFER_BYTES = 64 * 1024
    const val MAX_SCAN_FILE_BYTES = 16L * 1024L * 1024L
    const val MAX_MATCHES_PER_TARGET = 80

    private const val MAX_PROPS_COUNT = 200
    private const val MAX_SETTINGS_COUNT = 200
    private const val MAX_SERVICE_GETTERS_PER_SERVICE = 30
    private const val MAX_SERVICE_GETTERS_TOTAL = 100
    private const val MAX_CLASS_METHODS = 60
    private const val MAX_CLASS_CONSTANTS = 30
    private const val MAX_SYSTEM_APKS = 6
    private const val MAX_VALUE_LEN = 160
    private const val MAX_SYMBOL_LEN = 128
    private const val MIN_SYMBOL_LEN = 6
    private const val GETPROP_MAX_TIMEOUT_MS = 1_500L
    private const val TRUNCATION_SUFFIX = "\n...[truncated]\n"

    private val processWatchdog: ScheduledExecutorService by lazy {
        ScheduledThreadPoolExecutor(1) { runnable ->
            Thread(runnable, "eink-probe-watchdog").apply { isDaemon = true }
        }.apply {
            removeOnCancelPolicy = true
        }
    }

    internal data class Snapshot(
        val capturedAtMs: Long,
        val props: Map<String, String>,
        val settings: Map<String, String>,
        val serviceGetters: Map<String, String>,
        val serviceSummary: List<String> = emptyList(),
    )

    internal data class SystemPackageInfo(
        val packageName: String,
        val sourceDir: String,
        val vdexFiles: List<File> = emptyList(),
    )

    internal sealed class ScanOutcome {
        data object Missing : ScanOutcome()
        data object SkippedPerm : ScanOutcome()
        data class SkippedErr(val reason: String = "error") : ScanOutcome()
        data class Scanned(
            val matches: List<String>,
            val bytesScanned: Long,
            val timedOut: Boolean,
            val entryErrors: Int = 0,
        ) : ScanOutcome()
    }

    internal interface ProbeEnvironment {
        fun deviceFingerprint(): Map<String, String>
        fun readFilteredProps(deadlineNs: Long): Map<String, String>
        fun readFilteredSettings(context: Context, deadlineNs: Long): Map<String, String>
        fun readServiceGetters(context: Context, deadlineNs: Long): Pair<List<String>, Map<String, String>>
        fun inspectVendorClasses(deadlineNs: Long): List<String>
        fun inspectViewAndSurfaceControl(deadlineNs: Long): List<String>
        fun listVendorSystemPackages(context: Context, deadlineNs: Long): List<SystemPackageInfo>
        fun fixedBinaryTargets(): List<File>
    }

    @Volatile
    private var baseline: Snapshot? = null

    @JvmStatic
    fun hasBaseline(): Boolean = baseline != null

    @JvmStatic
    fun clearBaseline() {
        baseline = null
    }

    @JvmStatic
    fun desensitizedDeviceId(): String =
        buildDesensitizedDeviceId(Build.BRAND.orEmpty(), Build.MODEL.orEmpty())

    @JvmStatic
    fun deviceLabel(): String =
        buildDeviceLabel(Build.MANUFACTURER.orEmpty(), Build.MODEL.orEmpty())

    @JvmStatic
    fun buildDesensitizedDeviceId(brand: String, model: String): String {
        val cleanBrand = brand.trim()
        val cleanModel = model.trim()
        val combined = when {
            cleanBrand.isEmpty() -> cleanModel
            cleanModel.isEmpty() -> cleanBrand
            cleanModel.lowercase(Locale.ROOT).startsWith(cleanBrand.lowercase(Locale.ROOT)) -> cleanModel
            else -> "$cleanBrand-$cleanModel"
        }
        val slug = combined.lowercase(Locale.ROOT)
            .replace(Regex("[^a-z0-9_-]+"), "-")
            .trim('-', '_')
            .take(64)
        return slug.ifEmpty { "eink-device" }
    }

    @JvmStatic
    fun buildDeviceLabel(manufacturer: String, model: String): String {
        val cleanMfg = manufacturer.trim()
        val cleanModel = model.trim()
        val combined = when {
            cleanMfg.isEmpty() -> cleanModel
            cleanModel.isEmpty() -> cleanMfg
            cleanModel.lowercase(Locale.ROOT).startsWith(cleanMfg.lowercase(Locale.ROOT)) -> cleanModel
            else -> "$cleanMfg $cleanModel"
        }
        val sanitized = sanitizeValue(combined).take(80).trim()
        return sanitized.ifEmpty { "E-Ink Device" }
    }

    @JvmStatic
    fun markBaseline(context: Context): Boolean = markBaseline(context, AndroidProbeEnvironment)

    internal fun markBaseline(
        context: Context,
        env: ProbeEnvironment,
        timeBudgetMs: Long = DEFAULT_TIME_BUDGET_MS,
    ): Boolean {
        val deadlineNs = System.nanoTime() + TimeUnit.MILLISECONDS.toNanos(timeBudgetMs.coerceAtMost(8_000L))
        val snapshot = captureSnapshot(context, env, deadlineNs)
        baseline = snapshot
        return true
    }

    @JvmStatic
    fun buildReport(context: Context): String = buildReport(context, AndroidProbeEnvironment)

    internal fun buildReport(
        context: Context,
        env: ProbeEnvironment,
        timeBudgetMs: Long = DEFAULT_TIME_BUDGET_MS,
        maxReportBytes: Int = MAX_REPORT_BYTES,
    ): String {
        val startNs = System.nanoTime()
        val budgetNs = TimeUnit.MILLISECONDS.toNanos(timeBudgetMs.coerceAtMost(8_000L))
        val deadlineNs = startNs + budgetNs
        val appContext = context.applicationContext ?: context

        val current = captureSnapshot(appContext, env, deadlineNs)
        val prior = baseline

        val sb = StringBuilder(8192)
        sb.append("# MangaAlpha E-Ink Hardware Probe (read-only)\n")
        sb.append("probe_schema=1\n")

        // 1. Place A->B Diff at the very top so it is never lost under truncation.
        sb.append("\n[DIFF_A_TO_B]\n")
        if (prior == null) {
            sb.append("baseline_marked=false\n")
        } else {
            val diffs = buildDiffLines(prior, current)
            sb.append("baseline_marked=true diff_count=").append(diffs.size).append('\n')
            for (line in diffs) {
                sb.append(line).append('\n')
            }
        }

        // 2. Desensitized device fingerprint (no serial, no android_id, 4-segment versions escaped with v).
        sb.append("\n[DEVICE_FINGERPRINT]\n")
        for ((k, v) in env.deviceFingerprint()) {
            sb.append(k).append('=').append(sanitizeValue(v, allowVersionEscape = true)).append('\n')
        }

        // 3. Filtered properties (strict whitelist + blacklist).
        sb.append("\n[FILTERED_PROPS]\n")
        if (current.props.isEmpty()) {
            sb.append("(none)\n")
        } else {
            for ((k, v) in current.props) {
                if (!isAllowedKey(k)) continue
                sb.append(k).append('=').append(sanitizeValue(v)).append('\n')
            }
        }

        // 4. Filtered settings (strict whitelist + blacklist).
        sb.append("\n[FILTERED_SETTINGS]\n")
        if (current.settings.isEmpty()) {
            sb.append("(none)\n")
        } else {
            for ((k, v) in current.settings) {
                val rawKey = k.substringAfter(':', k)
                if (rawKey != "<status>" && !isAllowedKey(rawKey)) continue
                sb.append(k).append('=').append(sanitizeValue(v)).append('\n')
            }
        }

        // 5. System services & read-only 0-arg getters (reuses current snapshot without double invocation).
        sb.append("\n[SYSTEM_SERVICES]\n")
        if (current.serviceSummary.isEmpty() && current.serviceGetters.isEmpty()) {
            sb.append("(none)\n")
        } else {
            for (line in current.serviceSummary) {
                sb.append("service ").append(sanitizeValue(line)).append('\n')
            }
            for ((k, v) in current.serviceGetters) {
                sb.append(sanitizeValue(k)).append('=').append(sanitizeValue(v)).append('\n')
            }
        }

        // 6. Vendor class & View / SurfaceControl reflection.
        sb.append("\n[VENDOR_CLASSES]\n")
        val vendorClasses = if (System.nanoTime() < deadlineNs) {
            runCatching { env.inspectVendorClasses(deadlineNs) }.getOrDefault(emptyList())
        } else {
            listOf("budget_exceeded")
        }
        if (vendorClasses.isEmpty()) {
            sb.append("(none)\n")
        } else {
            for (line in vendorClasses) {
                sb.append(sanitizeValue(line)).append('\n')
            }
        }

        sb.append("\n[VIEW_SURFACE_METHODS]\n")
        val viewMethods = if (System.nanoTime() < deadlineNs) {
            runCatching { env.inspectViewAndSurfaceControl(deadlineNs) }.getOrDefault(emptyList())
        } else {
            listOf("budget_exceeded")
        }
        if (viewMethods.isEmpty()) {
            sb.append("(none)\n")
        } else {
            for (line in viewMethods) {
                sb.append(sanitizeValue(line)).append('\n')
            }
        }

        // 7. System reader/settings packages (only /system, /system_ext, /product, /vendor — NEVER /data/app).
        val vendorPackages = if (System.nanoTime() < deadlineNs) {
            runCatching { env.listVendorSystemPackages(appContext, deadlineNs) }.getOrDefault(emptyList())
        } else {
            emptyList()
        }
        sb.append("\n[SYSTEM_PACKAGES]\n")
        if (vendorPackages.isEmpty()) {
            sb.append("(none)\n")
        } else {
            for (pkg in vendorPackages) {
                if (!isAllowedSystemPath(pkg.sourceDir)) continue
                sb.append(pkg.packageName).append(" -> ").append(pkg.sourceDir).append('\n')
            }
        }

        // 8. Lightweight 64 KiB streaming symbol scan (<= 16 MiB/file, <= 80 hits/target, <= 8s total).
        sb.append("\n[BINARY_SYMBOLS]\n")
        val scanTargets = linkedMapOf<String, File>()
        for (file in env.fixedBinaryTargets()) {
            scanTargets[file.path] = file
        }
        for (pkg in vendorPackages.take(MAX_SYSTEM_APKS)) {
            if (!isAllowedSystemPath(pkg.sourceDir)) continue
            val apkFile = File(pkg.sourceDir)
            scanTargets["${pkg.packageName}:${pkg.sourceDir}"] = apkFile
            for (vdex in pkg.vdexFiles) {
                if (isAllowedSystemPath(vdex.path)) {
                    scanTargets["${pkg.packageName}:${vdex.path}"] = vdex
                }
            }
        }
        for ((label, file) in scanTargets) {
            if (System.nanoTime() >= deadlineNs) {
                sb.append("target ").append(label).append(": skipped_budget\n")
                break
            }
            if (sb.length >= maxReportBytes - 1024) {
                sb.append("target ").append(label).append(": skipped_size_budget\n")
                break
            }
            val outcome = runCatching { scanFileStreaming(file, deadlineNs) }
                .getOrElse { err -> ScanOutcome.SkippedErr(err.javaClass.simpleName) }
            when (outcome) {
                ScanOutcome.Missing -> {
                    if (label in PRIMARY_REPORT_MISSING_PATHS) {
                        sb.append("target ").append(label).append(": missing\n")
                    }
                }
                ScanOutcome.SkippedPerm -> {
                    sb.append("target ").append(label).append(": skipped_perm\n")
                }
                is ScanOutcome.SkippedErr -> {
                    sb.append("target ").append(label).append(": skipped_err\n")
                }
                is ScanOutcome.Scanned -> {
                    sb.append("target ").append(label)
                        .append(" (bytes=").append(outcome.bytesScanned)
                        .append(", hits=").append(outcome.matches.size)
                        .append(if (outcome.timedOut) ", partial_timeout" else "")
                        .append(if (outcome.entryErrors > 0) ", skipped_err=${outcome.entryErrors}" else "")
                        .append(")\n")
                    for (sym in outcome.matches) {
                        sb.append("  ").append(sanitizeValue(sym)).append('\n')
                    }
                }
            }
        }

        val elapsedMs = TimeUnit.NANOSECONDS.toMillis(System.nanoTime() - startNs)
        sb.append("\n[META]\n")
        sb.append("elapsed_ms=").append(elapsedMs).append('\n')

        val sanitized = sanitizeReport(sb.toString())
        return truncateUtf8(sanitized, maxReportBytes)
    }

    @JvmStatic
    fun probeAndUpload(
        context: Context,
        session: ReaderPreferences.Session?,
        knownUserId: String?,
        appDeviceId: String?,
    ): ReaderPreferences.ProbeUploadResult {
        val report = buildReport(context)
        return ReaderPreferences.uploadEinkProbe(
            session,
            knownUserId,
            appDeviceId,
            desensitizedDeviceId(),
            deviceLabel(),
            report,
        )
    }

    private fun captureSnapshot(
        context: Context,
        env: ProbeEnvironment,
        deadlineNs: Long,
    ): Snapshot {
        val props = if (System.nanoTime() < deadlineNs) {
            runCatching { env.readFilteredProps(deadlineNs) }.getOrDefault(emptyMap())
        } else {
            emptyMap()
        }
        val settings = if (System.nanoTime() < deadlineNs) {
            runCatching { env.readFilteredSettings(context, deadlineNs) }.getOrDefault(emptyMap())
        } else {
            emptyMap()
        }
        val (serviceSummary, getters) = if (System.nanoTime() < deadlineNs) {
            runCatching { env.readServiceGetters(context, deadlineNs) }
                .getOrDefault(emptyList<String>() to emptyMap())
        } else {
            emptyList<String>() to emptyMap()
        }
        return Snapshot(
            capturedAtMs = System.currentTimeMillis(),
            props = TreeMap(props.filterKeys(::isAllowedKey)),
            settings = TreeMap(settings.filterKeys { k ->
                val rawKey = k.substringAfter(':', k)
                rawKey == "<status>" || isAllowedKey(rawKey)
            }),
            serviceGetters = TreeMap(getters),
            serviceSummary = serviceSummary,
        )
    }

    internal fun buildDiffLines(before: Snapshot, after: Snapshot): List<String> {
        val diffs = mutableListOf<String>()
        diffMap("prop", before.props.filterKeys(::isAllowedKey), after.props.filterKeys(::isAllowedKey), diffs)
        diffMap(
            "setting",
            before.settings.filterKeys { isAllowedKey(it.substringAfter(':', it)) },
            after.settings.filterKeys { isAllowedKey(it.substringAfter(':', it)) },
            diffs,
        )
        diffMap("service", before.serviceGetters, after.serviceGetters, diffs)
        return diffs
    }

    private fun diffMap(
        category: String,
        before: Map<String, String>,
        after: Map<String, String>,
        out: MutableList<String>,
    ) {
        val allKeys = sortedSetOf<String>()
        allKeys.addAll(before.keys)
        allKeys.addAll(after.keys)
        for (key in allKeys) {
            val oldVal = before[key]
            val newVal = after[key]
            if (oldVal != newVal) {
                val safeOld = oldVal?.let(::sanitizeValue) ?: "<absent>"
                val safeNew = newVal?.let(::sanitizeValue) ?: "<absent>"
                out.add("$category ${sanitizeValue(key)}: $safeOld -> $safeNew")
            }
        }
    }

    /**
     * Strict double-filter: a key is allowed ONLY if it matches the e-ink/display whitelist
     * AND does NOT match any sensitive privacy blacklist token or substring.
     */
    @JvmStatic
    fun isAllowedKey(key: String?): Boolean {
        val raw = key?.trim().orEmpty()
        if (raw.isEmpty()) return false
        if (isSensitiveKey(raw)) return false
        return matchesWhitelistKey(raw)
    }

    @JvmStatic
    fun isSensitiveKey(key: String?): Boolean {
        val raw = key?.trim().orEmpty()
        if (raw.isEmpty()) return false
        val lower = raw.lowercase(Locale.ROOT)
        for (sub in BLACKLIST_SUBSTRINGS) {
            if (lower.contains(sub)) return true
        }
        val tokens = tokenizeKey(raw)
        for (token in tokens) {
            if (token in BLACKLIST_EXACT_TOKENS) return true
            if (token in BLACKLIST_COMPOUND_IDS) return true
            if (token.endsWith("name")) return true
            if (token.startsWith("pass") || token.endsWith("pass")) return true
            if (token.startsWith("serial")) return true
            if (token.startsWith("user") || token.endsWith("user")) return true
            if (token.startsWith("locat")) return true
            if (token.startsWith("bluetooth") || token.startsWith("btaddr") || token.endsWith("btaddr")) return true
            if (token.startsWith("macaddr") || token.endsWith("macaddr")) return true
            if (token.startsWith("wifi") || token.startsWith("wlan")) return true
            if (token.startsWith("proxy") || token.endsWith("proxy")) return true
            if (token.startsWith("account") || token.endsWith("account")) return true
            if (token.startsWith("token") || token.endsWith("token")) return true
            if (token.startsWith("phone") || token.endsWith("phone")) return true
            if (token.startsWith("email") || token.endsWith("email")) return true
            if (token.startsWith("imei") || token.startsWith("imsi") || token.startsWith("iccid") || token.startsWith("meid")) {
                return true
            }
        }
        return false
    }

    internal fun matchesWhitelistKey(key: String): Boolean {
        val lower = key.lowercase(Locale.ROOT)
        for (kw in WHITELIST_SUBSTRINGS) {
            if (lower.contains(kw)) return true
        }
        val tokens = tokenizeKey(key)
        for (token in tokens) {
            if (token == "epd" || token.startsWith("epd") || token.endsWith("epd")) return true
            if (token == "ebc" || token.startsWith("ebc") || token.endsWith("ebc")) return true
            if (token == "a2" || token.startsWith("a2")) return true
            if (token == "pen") return true
            if (token.endsWith("pen") && token !in NON_PEN_SUFFIX_WORDS) return true
            if (token.startsWith("pen") && token !in NON_PEN_PREFIX_WORDS) return true
        }
        return false
    }

    internal fun tokenizeKey(raw: String): List<String> {
        val result = mutableListOf<String>()
        val parts = raw.split(KEY_SEPARATOR_REGEX)
        for (part in parts) {
            if (part.isEmpty()) continue
            var start = 0
            for (i in 1 until part.length) {
                val prev = part[i - 1]
                val curr = part[i]
                val next = if (i + 1 < part.length) part[i + 1] else '\u0000'
                val boundary = ((prev.isLowerCase() || prev.isDigit()) && curr.isUpperCase()) ||
                    (prev.isUpperCase() && curr.isUpperCase() && next.isLowerCase())
                if (boundary) {
                    result.add(part.substring(start, i).lowercase(Locale.ROOT))
                    start = i
                }
            }
            result.add(part.substring(start).lowercase(Locale.ROOT))
        }
        return result
    }

    internal fun isAllowedSystemPath(path: String?): Boolean {
        if (path.isNullOrBlank()) return false
        return path.startsWith("/system/") ||
            path.startsWith("/system_ext/") ||
            path.startsWith("/product/") ||
            path.startsWith("/vendor/")
    }

    internal fun matchesVendorPackage(packageName: String?): Boolean {
        if (packageName.isNullOrBlank()) return false
        return RE_VENDOR_PACKAGE.containsMatchIn(packageName)
    }

    @JvmStatic
    @JvmOverloads
    fun escapeVersionNumbers(text: String, allowVersionEscape: Boolean = false): String {
        if (text.isEmpty()) return ""
        return RE_FOUR_PART_NUM.replace(text) { match ->
            val a = match.groupValues[1].toIntOrNull() ?: return@replace match.value
            val b = match.groupValues[2].toIntOrNull() ?: return@replace match.value
            val c = match.groupValues[3].toIntOrNull() ?: return@replace match.value
            val d = match.groupValues[4].toIntOrNull() ?: return@replace match.value
            val hasPort = match.groupValues[5].isNotEmpty()
            val start = match.range.first
            val hasVersionPrefix = start > 0 &&
                (text[start - 1] == 'v' || text[start - 1] == 'V') &&
                (start == 1 || !text[start - 2].isLetterOrDigit())
            val isValidIPv4 = a in 0..255 && b in 0..255 && c in 0..255 && d in 0..255
            if (!isValidIPv4) {
                return@replace if (hasPort) "[redacted-ip]" else if (hasVersionPrefix) match.value else "v${match.value}"
            }
            val isReservedOrPrivateIp = a == 10 ||
                a == 127 ||
                (a == 192 && b == 168) ||
                (a == 172 && b in 16..31) ||
                (a == 100 && b in 64..127) ||
                (a == 169 && b == 254)
            if (hasPort || isReservedOrPrivateIp) {
                return@replace "[redacted-ip]"
            }
            if (hasVersionPrefix) return@replace match.value
            if (allowVersionEscape) "v${match.value}" else "[redacted-ip]"
        }
    }

    @JvmStatic
    @JvmOverloads
    fun sanitizeValue(raw: String?, allowVersionEscape: Boolean = false): String {
        if (raw == null) return ""
        var s = raw.replace('\r', ' ').replace('\n', ' ').trim()
        if (s.isEmpty()) return ""
        s = RE_URL.matcher(s).replaceAll("[redacted-url]")
        s = RE_SECRET_KV.matcher(s).replaceAll("[redacted-kv]")
        s = RE_PRIVATE_PATH.matcher(s).replaceAll("[redacted-path]")
        s = escapeVersionNumbers(s, allowVersionEscape)
        if (s.length > MAX_VALUE_LEN) {
            s = s.substring(0, MAX_VALUE_LEN) + "..."
        }
        return s
    }

    @JvmStatic
    fun sanitizeReport(raw: String): String {
        if (raw.isEmpty()) return ""
        var s = RE_URL.matcher(raw).replaceAll("[redacted-url]")
        s = RE_SECRET_KV.matcher(s).replaceAll("[redacted-kv]")
        s = RE_PRIVATE_PATH.matcher(s).replaceAll("[redacted-path]")
        s = escapeVersionNumbers(s, allowVersionEscape = false)
        return s
    }

    @JvmStatic
    fun truncateUtf8(text: String, maxBytes: Int): String {
        if (maxBytes <= 0) return ""
        val bytes = text.toByteArray(StandardCharsets.UTF_8)
        if (bytes.size <= maxBytes) return text
        val suffixBytes = TRUNCATION_SUFFIX.toByteArray(StandardCharsets.UTF_8)
        if (maxBytes <= suffixBytes.size) {
            return decodePrefixUtf8(bytes, maxBytes)
        }
        val bodyLimit = maxBytes - suffixBytes.size
        var cut = bodyLimit
        // Back up to UTF-8 codepoint lead byte boundary.
        while (cut > 0 && (bytes[cut].toInt() and 0xC0) == 0x80) {
            cut--
        }
        // Prefer trimming cleanly at a newline when close to the boundary.
        val searchFloor = (cut - 256).coerceAtLeast(0)
        for (i in cut - 1 downTo searchFloor) {
            if (bytes[i] == '\n'.code.toByte()) {
                cut = i
                break
            }
        }
        return String(bytes, 0, cut, StandardCharsets.UTF_8) + TRUNCATION_SUFFIX
    }

    private fun decodePrefixUtf8(bytes: ByteArray, limit: Int): String {
        var cut = limit.coerceAtMost(bytes.size)
        while (cut > 0 && (bytes[cut].toInt() and 0xC0) == 0x80) {
            cut--
        }
        return String(bytes, 0, cut, StandardCharsets.UTF_8)
    }

    internal fun parseFilteredProps(
        reader: BufferedReader,
        deadlineNs: Long = Long.MAX_VALUE,
        maxProps: Int = MAX_PROPS_COUNT,
    ): Map<String, String> {
        val out = TreeMap<String, String>()
        var line: String?
        while (true) {
            if (System.nanoTime() >= deadlineNs || out.size >= maxProps) break
            line = try {
                reader.readLine()
            } catch (_: IOException) {
                break
            } ?: break
            val match = RE_GETPROP_LINE.matchEntire(line.trim()) ?: continue
            val key = match.groupValues[1].trim()
            if (!isAllowedKey(key)) continue
            val value = sanitizeValue(match.groupValues[2])
            out[key] = value
        }
        return out
    }

    internal fun runPropsProcess(
        command: List<String>,
        timeoutMs: Long,
        maxProps: Int = MAX_PROPS_COUNT,
    ): Map<String, String> {
        val boundedMs = timeoutMs.coerceAtMost(GETPROP_MAX_TIMEOUT_MS)
        if (boundedMs <= 0L) return emptyMap()
        val deadlineNs = System.nanoTime() + TimeUnit.MILLISECONDS.toNanos(boundedMs)
        return runCatching {
            val process = ProcessBuilder(command).redirectErrorStream(true).start()
            val killedByWatchdog = AtomicBoolean(false)
            val watchdogTask = processWatchdog.schedule(
                {
                    killedByWatchdog.set(true)
                    runCatching { destroyForciblyCompat(process) }
                    runCatching { process.inputStream.close() }
                },
                boundedMs,
                TimeUnit.MILLISECONDS,
            )
            try {
                val reader = BufferedReader(InputStreamReader(process.inputStream, StandardCharsets.UTF_8))
                val parsed = parseFilteredProps(reader, deadlineNs, maxProps)
                val waitLeftMs = TimeUnit.NANOSECONDS.toMillis((deadlineNs - System.nanoTime()).coerceAtLeast(0L))
                    .coerceAtMost(200L)
                if (waitLeftMs > 0L && !killedByWatchdog.get()) {
                    runCatching { waitForCompat(process, waitLeftMs) }
                }
                parsed
            } finally {
                watchdogTask.cancel(false)
                runCatching { process.inputStream.close() }
                runCatching { process.outputStream.close() }
                runCatching { process.errorStream.close() }
                runCatching { destroyForciblyCompat(process) }
            }
        }.getOrDefault(emptyMap())
    }

    private fun waitForCompat(process: Process, timeoutMs: Long): Boolean {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
            return process.waitFor(timeoutMs, TimeUnit.MILLISECONDS)
        }
        val deadlineNs = System.nanoTime() + TimeUnit.MILLISECONDS.toNanos(timeoutMs.coerceAtLeast(0L))
        while (true) {
            try {
                process.exitValue()
                return true
            } catch (_: IllegalThreadStateException) {
                val remainingMs = TimeUnit.NANOSECONDS.toMillis(deadlineNs - System.nanoTime())
                if (remainingMs <= 0L) return false
                Thread.sleep(minOf(10L, remainingMs))
            }
        }
    }

    private fun destroyForciblyCompat(process: Process) {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
            process.destroyForcibly()
        } else {
            process.destroy()
        }
    }

    internal fun scanFileStreaming(
        file: File,
        deadlineNs: Long,
        maxFileBytes: Long = MAX_SCAN_FILE_BYTES,
        maxMatches: Int = MAX_MATCHES_PER_TARGET,
    ): ScanOutcome {
        if (System.nanoTime() >= deadlineNs) {
            return ScanOutcome.Scanned(emptyList(), 0L, timedOut = true)
        }
        val exists = runCatching { file.exists() }.getOrElse { err ->
            return if (err is SecurityException) ScanOutcome.SkippedPerm else ScanOutcome.SkippedErr(err.javaClass.simpleName)
        }
        if (!exists) return ScanOutcome.Missing
        val isRegular = runCatching { file.isFile }.getOrElse { err ->
            return if (err is SecurityException) ScanOutcome.SkippedPerm else ScanOutcome.SkippedErr(err.javaClass.simpleName)
        }
        if (!isRegular) return ScanOutcome.SkippedPerm
        val lowerName = file.name.lowercase(Locale.ROOT)
        val matches = LinkedHashSet<String>()
        var totalBytes = 0L
        var timedOut = false
        var entryErrors = 0
        val scanResult = runCatching {
            if (lowerName.endsWith(".jar") || lowerName.endsWith(".apk")) {
                ZipFile(file).use { zipFile ->
                    val entries = zipFile.entries()
                    while (totalBytes < maxFileBytes && matches.size < maxMatches) {
                        if (System.nanoTime() >= deadlineNs) {
                            timedOut = true
                            break
                        }
                        val hasNextResult = runCatching { entries.hasMoreElements() }
                        if (hasNextResult.isFailure) {
                            entryErrors++
                            break
                        }
                        if (hasNextResult.getOrNull() != true) break
                        val entryResult = runCatching { entries.nextElement() }
                        val entry = entryResult.getOrNull()
                        if (entryResult.isFailure || entry == null) {
                            entryErrors++
                            break
                        }
                        val interesting = runCatching {
                            !entry.isDirectory && isInterestingZipEntry(entry.name)
                        }.getOrElse {
                            entryErrors++
                            false
                        }
                        if (!interesting) continue
                        if (System.nanoTime() >= deadlineNs) {
                            timedOut = true
                            break
                        }
                        val remaining = maxFileBytes - totalBytes
                        if (remaining <= 0L) break
                        runCatching {
                            zipFile.getInputStream(entry).use { entryStream ->
                                scanStreamWindow(entryStream, remaining, matches, maxMatches, deadlineNs)
                            }
                        }.onSuccess { (read, hitTimeout) ->
                            totalBytes += read
                            if (hitTimeout) timedOut = true
                        }.onFailure {
                            entryErrors++
                        }
                        if (timedOut) break
                    }
                }
            } else {
                FileInputStream(file).use { fis ->
                    val (read, hitTimeout) = scanStreamWindow(fis, maxFileBytes, matches, maxMatches, deadlineNs)
                    totalBytes += read
                    timedOut = hitTimeout
                }
            }
        }
        scanResult.onFailure { err ->
            return when {
                err is SecurityException -> ScanOutcome.SkippedPerm
                err is FileNotFoundException && file.exists() && !file.canRead() -> ScanOutcome.SkippedPerm
                err is IOException && !file.canRead() -> ScanOutcome.SkippedPerm
                else -> ScanOutcome.SkippedErr(err.javaClass.simpleName)
            }
        }
        if (entryErrors > 0 && matches.isEmpty() && totalBytes == 0L && !timedOut) {
            return ScanOutcome.SkippedErr("zip_entry_error")
        }
        return ScanOutcome.Scanned(matches.toList(), totalBytes, timedOut, entryErrors)
    }

    private fun isInterestingZipEntry(entryName: String?): Boolean {
        if (entryName.isNullOrEmpty()) return false
        val lower = entryName.lowercase(Locale.ROOT)
        if (lower.startsWith("classes") && lower.endsWith(".dex")) return true
        if (lower == "androidmanifest.xml") return true
        if (lower.startsWith("lib/") && lower.endsWith(".so") && isInterestingLibName(lower)) return true
        return false
    }

    internal fun scanStreamWindow(
        input: InputStream,
        maxBytes: Long,
        matches: MutableSet<String>,
        maxMatches: Int = MAX_MATCHES_PER_TARGET,
        deadlineNs: Long = Long.MAX_VALUE,
    ): Pair<Long, Boolean> {
        val buffer = ByteArray(STREAM_BUFFER_BYTES)
        val token = StringBuilder(MAX_SYMBOL_LEN)
        var bytesRead = 0L
        var timedOut = false
        while (bytesRead < maxBytes && matches.size < maxMatches) {
            if (System.nanoTime() >= deadlineNs) {
                timedOut = true
                break
            }
            val toRead = minOf(buffer.size.toLong(), maxBytes - bytesRead).toInt()
            val count = input.read(buffer, 0, toRead)
            if (count <= 0) break
            bytesRead += count
            for (i in 0 until count) {
                val b = buffer[i].toInt() and 0xFF
                if (b in 0x20..0x7E) {
                    if (token.length < MAX_SYMBOL_LEN) {
                        token.append(b.toChar())
                    }
                } else {
                    if (token.length >= MIN_SYMBOL_LEN) {
                        maybeAddSymbol(token.toString(), matches)
                        if (matches.size >= maxMatches) {
                            token.setLength(0)
                            break
                        }
                    }
                    token.setLength(0)
                }
            }
        }
        if (matches.size < maxMatches && token.length >= MIN_SYMBOL_LEN) {
            maybeAddSymbol(token.toString(), matches)
        }
        return bytesRead to timedOut
    }

    private fun maybeAddSymbol(raw: String, out: MutableSet<String>) {
        val trimmed = raw.trim()
        if (trimmed.length < MIN_SYMBOL_LEN || trimmed.length > MAX_SYMBOL_LEN) return
        if (!RE_SYMBOL_KEYWORD.containsMatchIn(trimmed)) return
        if (isSensitiveSymbol(trimmed)) return
        out.add(sanitizeValue(trimmed))
    }

    private fun isSensitiveSymbol(symbol: String): Boolean {
        val lower = symbol.lowercase(Locale.ROOT)
        if (lower.contains("http://") || lower.contains("https://")) return true
        if (lower.contains("/data/app/") || lower.contains("/data/user/") || lower.contains("/data/data/")) return true
        if (RE_SECRET_KV.matcher(symbol).find()) return true
        for (sub in BLACKLIST_SUBSTRINGS) {
            if (lower.contains(sub)) return true
        }
        return false
    }

    private fun isInterestingLibName(entryName: String): Boolean =
        RE_SYMBOL_KEYWORD.containsMatchIn(entryName)

    internal fun collectServiceGetters(
        serviceName: String,
        service: Any,
        maxPerService: Int = MAX_SERVICE_GETTERS_PER_SERVICE,
        deadlineMs: Long = Long.MAX_VALUE,
    ): Map<String, String> {
        val result = TreeMap<String, String>()
        if (SystemClock.elapsedRealtime() >= deadlineMs) return result
        val methods = runCatching { service.javaClass.methods }.getOrNull() ?: return result
        val sorted = methods.sortedBy { it.name }
        for (method in sorted) {
            if (result.size >= maxPerService) break
            if (SystemClock.elapsedRealtime() >= deadlineMs) break
            if (method.declaringClass == Any::class.java) continue
            if (Modifier.isStatic(method.modifiers)) continue
            if (method.parameterTypes.isNotEmpty()) continue
            val name = method.name
            val readOnlyPrefix = name.startsWith("get") ||
                name.startsWith("is") ||
                name.startsWith("has") ||
                name.startsWith("read") ||
                name.startsWith("query")
            if (!readOnlyPrefix) continue
            if (isSensitiveKey(name)) continue
            if (SystemClock.elapsedRealtime() >= deadlineMs) break
            val value = runCatching { method.invoke(service) }.fold(
                onSuccess = { formatGetterResult(it) },
                onFailure = { err ->
                    val cause = err.cause ?: err
                    "err:${cause.javaClass.simpleName}"
                },
            )
            result["$serviceName.$name()"] = sanitizeValue(value)
        }
        return result
    }

    private fun formatGetterResult(value: Any?): String = when (value) {
        null -> "null"
        is Boolean, is Number, is Char, is Enum<*> -> value.toString()
        is CharSequence -> value.toString().take(120)
        is IntArray -> value.take(16).joinToString(prefix = "[", postfix = if (value.size > 16) ",...]" else "]")
        is Array<*> -> value.take(16).joinToString(prefix = "[", postfix = if (value.size > 16) ",...]" else "]") {
            it?.toString()?.take(32) ?: "null"
        }
        else -> value.javaClass.simpleName
    }

    private object AndroidProbeEnvironment : ProbeEnvironment {
        override fun deviceFingerprint(): Map<String, String> = linkedMapOf(
            "MANUFACTURER" to Build.MANUFACTURER.orEmpty(),
            "BRAND" to Build.BRAND.orEmpty(),
            "MODEL" to Build.MODEL.orEmpty(),
            "DEVICE" to Build.DEVICE.orEmpty(),
            "PRODUCT" to Build.PRODUCT.orEmpty(),
            "HARDWARE" to Build.HARDWARE.orEmpty(),
            "BOARD" to Build.BOARD.orEmpty(),
            "SDK_INT" to Build.VERSION.SDK_INT.toString(),
            "RELEASE" to Build.VERSION.RELEASE.orEmpty(),
            "FINGERPRINT" to Build.FINGERPRINT.orEmpty(),
        )

        override fun readFilteredProps(deadlineNs: Long): Map<String, String> {
            val out = TreeMap<String, String>()
            val remainingMs = TimeUnit.NANOSECONDS.toMillis(deadlineNs - System.nanoTime())
            if (remainingMs > 100L) {
                out.putAll(runPropsProcess(listOf("/system/bin/getprop"), minOf(remainingMs, GETPROP_MAX_TIMEOUT_MS)))
            }
            if (out.isEmpty()) {
                val getMethod = runCatching {
                    Class.forName("android.os.SystemProperties").getMethod("get", String::class.java)
                }.getOrNull()
                if (getMethod != null) {
                    for (prop in FALLBACK_WHITELIST_PROPS) {
                        if (System.nanoTime() >= deadlineNs || out.size >= MAX_PROPS_COUNT) break
                        if (!isAllowedKey(prop)) continue
                        val value = runCatching { getMethod.invoke(null, prop) as? String }.getOrNull()
                        if (!value.isNullOrBlank()) {
                            out[prop] = sanitizeValue(value)
                        }
                    }
                }
            }
            return out
        }

        override fun readFilteredSettings(context: Context, deadlineNs: Long): Map<String, String> {
            val out = TreeMap<String, String>()
            val namespaces = listOf(
                "system" to Settings.System.CONTENT_URI,
                "global" to Settings.Global.CONTENT_URI,
                "secure" to Settings.Secure.CONTENT_URI,
            )
            for ((ns, uri) in namespaces) {
                if (System.nanoTime() >= deadlineNs || out.size >= MAX_SETTINGS_COUNT) break
                querySettingsNamespace(context, ns, uri, out, deadlineNs)
            }
            return out
        }

        private fun querySettingsNamespace(
            context: Context,
            namespace: String,
            uri: Uri,
            out: MutableMap<String, String>,
            deadlineNs: Long,
        ) {
            try {
                context.contentResolver.query(uri, arrayOf("name", "value"), null, null, null)?.use { cursor ->
                    val nameIdx = cursor.getColumnIndex("name")
                    val valueIdx = cursor.getColumnIndex("value")
                    if (nameIdx < 0 || valueIdx < 0) return
                    while (cursor.moveToNext()) {
                        if (System.nanoTime() >= deadlineNs || out.size >= MAX_SETTINGS_COUNT) break
                        val key = cursor.getString(nameIdx) ?: continue
                        // Strict privacy gate BEFORE ever reading the setting value.
                        if (!isAllowedKey(key)) continue
                        val value = cursor.getString(valueIdx).orEmpty()
                        out["$namespace:$key"] = sanitizeValue(value)
                    }
                }
            } catch (_: SecurityException) {
                out["$namespace:<status>"] = "skipped_perm"
            } catch (_: Throwable) {
                out["$namespace:<status>"] = "skipped_perm"
            }
        }

        override fun readServiceGetters(context: Context, deadlineNs: Long): Pair<List<String>, Map<String, String>> {
            val candidateNames = LinkedHashSet(CANDIDATE_SYSTEM_SERVICES)
            runCatching {
                val listServices = Class.forName("android.os.ServiceManager").getMethod("listServices")
                val discovered = listServices.invoke(null) as? Array<*>
                discovered?.forEach { item ->
                    val name = item as? String ?: return@forEach
                    if (isAllowedKey(name)) candidateNames.add(name)
                }
            }
            val summaries = mutableListOf<String>()
            val getters = TreeMap<String, String>()
            val remainingMs = TimeUnit.NANOSECONDS.toMillis((deadlineNs - System.nanoTime()).coerceAtLeast(0L))
            val deadlineMs = SystemClock.elapsedRealtime() + remainingMs
            for (name in candidateNames) {
                if (System.nanoTime() >= deadlineNs || SystemClock.elapsedRealtime() >= deadlineMs ||
                    getters.size >= MAX_SERVICE_GETTERS_TOTAL
                ) {
                    break
                }
                val svc = runCatching { context.getSystemService(name) }.getOrNull() ?: continue
                summaries.add("$name -> ${svc.javaClass.name}")
                val found = collectServiceGetters(name, svc, MAX_SERVICE_GETTERS_PER_SERVICE, deadlineMs)
                for ((k, v) in found) {
                    if (getters.size >= MAX_SERVICE_GETTERS_TOTAL) break
                    getters[k] = v
                }
            }
            return summaries to getters
        }

        override fun inspectVendorClasses(deadlineNs: Long): List<String> {
            val out = mutableListOf<String>()
            val loader = EinkDeviceProbe::class.java.classLoader
            for (className in VENDOR_CLASSES) {
                if (System.nanoTime() >= deadlineNs) break
                val clazz = runCatching { Class.forName(className, false, loader) }.getOrNull() ?: continue
                out.add("class $className")
                val enums = runCatching { clazz.enumConstants }.getOrNull()
                if (enums != null && enums.isNotEmpty()) {
                    out.add("  enum=${enums.take(MAX_CLASS_CONSTANTS).joinToString(",")}")
                }
                val fields = runCatching { clazz.declaredFields }.getOrNull().orEmpty()
                var constCount = 0
                for (field in fields.sortedBy { it.name }) {
                    if (constCount >= MAX_CLASS_CONSTANTS) break
                    if (!Modifier.isStatic(field.modifiers) || !Modifier.isFinal(field.modifiers)) continue
                    if (isSensitiveKey(field.name)) continue
                    val type = field.type
                    if (type == Int::class.javaPrimitiveType || type == String::class.java) {
                        val value = runCatching {
                            field.isAccessible = true
                            field.get(null)
                        }.getOrNull()
                        if (value != null) {
                            out.add("  const ${field.name}=${sanitizeValue(value.toString())}")
                            constCount++
                        }
                    }
                }
                val methods = linkedSetOf<String>()
                runCatching { clazz.declaredMethods }.getOrNull().orEmpty().forEach { m ->
                    if (m.declaringClass != Any::class.java && !isSensitiveKey(m.name)) {
                        methods.add(formatMethodSignature(m.name, m.parameterTypes, m.returnType))
                    }
                }
                runCatching { clazz.methods }.getOrNull().orEmpty().forEach { m ->
                    if (m.declaringClass != Any::class.java && !isSensitiveKey(m.name)) {
                        methods.add(formatMethodSignature(m.name, m.parameterTypes, m.returnType))
                    }
                }
                for (sig in methods.sorted().take(MAX_CLASS_METHODS)) {
                    out.add("  method $sig")
                }
            }
            return out
        }

        override fun inspectViewAndSurfaceControl(deadlineNs: Long): List<String> {
            val out = mutableListOf<String>()
            val targets = mutableListOf<Pair<String, Class<*>>>("View" to View::class.java)
            runCatching { Class.forName("android.view.SurfaceControl", false, EinkDeviceProbe::class.java.classLoader) }
                .getOrNull()?.let { targets.add("SurfaceControl" to it) }
            for ((prefix, clazz) in targets) {
                if (System.nanoTime() >= deadlineNs) break
                val signatures = linkedSetOf<String>()
                val allMethods = buildList {
                    runCatching { addAll(clazz.declaredMethods) }
                    runCatching { addAll(clazz.methods) }
                }
                for (m in allMethods) {
                    if (m.declaringClass == Any::class.java) continue
                    if (isSensitiveKey(m.name)) continue
                    if (!RE_VIEW_EXTENSION_METHOD.containsMatchIn(m.name)) continue
                    signatures.add("$prefix.${formatMethodSignature(m.name, m.parameterTypes, m.returnType)}")
                }
                for (sig in signatures.sorted().take(MAX_CLASS_METHODS)) {
                    out.add(sig)
                }
            }
            return out
        }

        @Suppress("DEPRECATION")
        override fun listVendorSystemPackages(context: Context, deadlineNs: Long): List<SystemPackageInfo> {
            val pm = context.packageManager ?: return emptyList()
            val seen = LinkedHashMap<String, SystemPackageInfo>()

            fun considerApp(pkg: String, appInfo: ApplicationInfo?) {
                if (seen.size >= MAX_SYSTEM_APKS || System.nanoTime() >= deadlineNs) return
                if (pkg.isEmpty() || pkg == context.packageName || seen.containsKey(pkg)) return
                if (isSensitiveKey(pkg)) return
                val sourceDir = appInfo?.sourceDir ?: return
                if (!isAllowedSystemPath(sourceDir)) return
                val knownVendor = pkg in KNOWN_EINK_PACKAGES
                if (!knownVendor && !RE_VENDOR_PACKAGE.containsMatchIn(pkg)) return
                val vdexFiles = findSiblingVdexFiles(sourceDir)
                seen[pkg] = SystemPackageInfo(pkg, sourceDir, vdexFiles)
            }

            // 1. Check explicitly declared e-ink vendor packages first.
            for (pkg in KNOWN_EINK_PACKAGES) {
                if (System.nanoTime() >= deadlineNs) break
                val appInfo = runCatching {
                    if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
                        pm.getApplicationInfo(pkg, PackageManager.ApplicationInfoFlags.of(0))
                    } else {
                        pm.getApplicationInfo(pkg, 0)
                    }
                }.getOrNull()
                considerApp(pkg, appInfo)
            }

            // 2. Query launcher apps visible under <queries> ACTION_MAIN + CATEGORY_LAUNCHER.
            val launcherIntent = Intent(Intent.ACTION_MAIN).addCategory(Intent.CATEGORY_LAUNCHER)
            val resolved = runCatching {
                if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
                    pm.queryIntentActivities(launcherIntent, PackageManager.ResolveInfoFlags.of(PackageManager.MATCH_ALL.toLong()))
                } else {
                    pm.queryIntentActivities(launcherIntent, PackageManager.MATCH_ALL)
                }
            }.getOrDefault(emptyList())
            for (ri in resolved) {
                if (System.nanoTime() >= deadlineNs || seen.size >= MAX_SYSTEM_APKS) break
                val ai = ri.activityInfo ?: continue
                considerApp(ai.packageName.orEmpty(), ai.applicationInfo)
            }
            return seen.values.toList()
        }

        private fun findSiblingVdexFiles(sourceDir: String): List<File> {
            val parent = File(sourceDir).parentFile ?: return emptyList()
            val out = mutableListOf<File>()
            for (abi in listOf("arm64", "arm")) {
                val oatDir = File(parent, "oat/$abi")
                if (!isAllowedSystemPath(oatDir.path) || !oatDir.isDirectory) continue
                runCatching {
                    oatDir.listFiles()?.filter { it.isFile && it.name.endsWith(".vdex") }?.forEach { out.add(it) }
                }
            }
            return out
        }

        override fun fixedBinaryTargets(): List<File> = FIXED_BINARY_PATHS.map(::File)
    }

    private fun formatMethodSignature(name: String, params: Array<Class<*>>, ret: Class<*>): String {
        val args = params.joinToString(",") { it.simpleName }
        return "$name($args):${ret.simpleName}"
    }

    private val KEY_SEPARATOR_REGEX = Regex("[._\\-/\\s:]+")

    private val RE_GETPROP_LINE = Regex("^\\[([^\\]]+)]: \\[(.*)]$")

    private val RE_FOUR_PART_NUM = Regex("(?<![0-9.])(\\d{1,3})\\.(\\d{1,3})\\.(\\d{1,3})\\.(\\d{1,3})(?::(\\d{1,5}))?(?![0-9.])")

    private val RE_URL = java.util.regex.Pattern.compile("(?i)\\b(?:https?|socks5h?|content|file)://[^\\s\"'<>]+")

    private val RE_SECRET_KV = java.util.regex.Pattern.compile(
        "(?i)\\b(?:uid|token|password|passwd|secret|apikey|api_key|cookie|authorization|session|cid|seid|kid)\\s*[:=]\\s*[^\\s,;'\">&]*",
    )

    private val RE_PRIVATE_PATH = java.util.regex.Pattern.compile(
        "/(?:data/(?:app|user|data|local/tmp)|storage|sdcard|mnt|home|Users|var|etc|root|srv|opt|tmp)/[^\\s\"'<>:,;)]+",
    )

    private val RE_SYMBOL_KEYWORD = Regex(
        "(?i)(?:eink|epdc?|epdhint|oec|tolino|veradroid|waveform|refresh|regal|ripple|dither|contrast|hanvon|ireader|smartos|boox|onyx|meebook|bigme|viwoods|ebc|post-mode|effect-type|water|fullrefresh|partialrefresh|gc16|a2mode|hvpen|stylus)",
    )

    private val RE_VIEW_EXTENSION_METHOD = Regex(
        "(?i)(?:eink|epdc?|epdhint|oec|tolino|veradroid|ebc|waveform|refresh|regal|ripple|dither|contrast|hanvon|onyx|boox|ireader|ntx|gc16|water|postmode|effect|stylus|handwrit)",
    )

    private val RE_VENDOR_PACKAGE = Regex(
        "(?i)(?:eink|epd|epdhint|oec|tolino|veradroid|hanvon|hvreader|hvbook|hvsettings|ireader|zhangyue|onyx|boox|meebook|bigme|viwoods|ntx|ebc|ereader|ebook)",
    )

    private val WHITELIST_SUBSTRINGS = listOf(
        "eink", "epdc", "epdhint", "oec", "tolino", "veradroid", "waveform", "refresh",
        "regal", "ripple", "dither", "contrast", "display", "screen", "stylus", "boox",
        "onyx", "hanvon", "ireader", "smartos", "meebook", "bigme", "viwoods", "wave", "water",
    )

    private val NON_PEN_SUFFIX_WORDS = setOf(
        "open", "reopen", "happen", "sharpen", "deepen", "dampen", "cheapen", "ripen",
    )

    private val NON_PEN_PREFIX_WORDS = setOf(
        "pending", "penalty", "penetrate", "penguin", "pension", "pentium",
    )

    private val BLACKLIST_SUBSTRINGS = listOf(
        "android_id", "bluetooth", "wifi", "wlan", "proxy", "account", "token",
        "passwd", "password", "secret", "serial", "imei", "imsi", "iccid",
        "phone", "email", "cookie", "session", "location",
    )

    private val BLACKLIST_EXACT_TOKENS = setOf(
        "name", "names", "id", "ids", "uid", "uuid", "guid", "udid", "hwid",
        "cid", "did", "sid", "serial", "serialno", "sn", "mac", "bt", "bluetooth",
        "wifi", "wlan", "ssid", "bssid", "proxy", "account", "accounts", "user", "users",
        "token", "tokens", "pass", "passwd", "password", "passcode", "passphrase",
        "loc", "location", "locations", "gps", "imei", "imsi", "iccid", "meid",
        "phone", "email", "mail", "cookie", "session", "secret", "auth", "cred", "credential",
    )

    private val BLACKLIST_COMPOUND_IDS = setOf(
        "androidid", "deviceid", "userid", "clientid", "accountid",
        "sessionid", "machineid", "productid", "vendorid", "subscriberid",
    )

    private val CANDIDATE_SYSTEM_SERVICES = listOf(
        "eink", "epd", "epdc", "ebc", "hvpen", "hanvon", "hanvon_eink",
        "eink_service", "epd_service", "display_eink", "onyx_epd", "ireader_eink", "ntx_eink",
    )

    internal val VENDOR_CLASSES = listOf(
        "android.os.EinkManager",
        "android.os.IEinkManager",
        "android.os.IEinkManager\$Stub",
        "android.hardware.eink.EinkManager",
        "com.ntx.eink.EinkManager",
        "android.eink.EpdHint",
        "android.eink.EinkConfig",
        "android.eink.OecConfig",
        "android.eink.EPDCDevice",
        "android.eink.api.EinkAPI",
        "android.eink.api.ViewAPI",
        "android.view.View\$EINK_MODE",
        "android.onyx.hardware.EpdController",
        "com.onyx.android.sdk.api.device.epd.EpdController",
        "android.onyx.ViewUpdateHelper",
        "android.os.EpdManager",
        "android.os.EbcManager",
        "com.hanvon.eink.EinkManager",
        "android.hanvon.EinkManager",
        "com.rockchip.eink.EinkManager",
    )

    private val KNOWN_EINK_PACKAGES = listOf(
        "hanvon.aebr.hvreader",
        "hanvon.aebr.hvbook",
        "hanvon.aebr.hvsettings",
        "com.zhangyue.iReader.Eink",
        "com.onyx.kreader",
        "com.onyx.android.settings",
    )

    private val FIXED_BINARY_PATHS = listOf(
        "/vendor/lib64/libeink.so",
        "/vendor/lib/libeink.so",
        "/system/lib64/libeink.so",
        "/vendor/lib64/libepd.so",
        "/vendor/lib64/libebc.so",
        "/vendor/lib64/libhanvon_eink.so",
        "/system/framework/framework.jar",
        "/system/framework/oat/arm64/framework.vdex",
        "/system/framework/boot-framework.vdex",
    )

    private val PRIMARY_REPORT_MISSING_PATHS = setOf(
        "/vendor/lib64/libeink.so",
        "/system/framework/framework.jar",
    )

    private val FALLBACK_WHITELIST_PROPS = listOf(
        "sys.eink.mode",
        "persist.sys.eink.mode",
        "ro.eink.version",
        "ro.vendor.eink.type",
        "sys.epd.mode",
        "persist.sys.epd.mode",
        "persist.vendor.epd.mode",
        "ro.epd.version",
        "persist.sys.epdc.mode",
        "persist.sys.ebc.mode",
        "persist.vendor.ebc.mode",
        "ro.hanvon.version",
        "sys.hanvon.eink.mode",
        "persist.hanvon.eink.mode",
        "ro.ireader.version",
        "ro.smartos.version",
        "persist.sys.eink.refresh",
        "persist.sys.eink.waveform",
        "persist.sys.eink.dither",
        "persist.sys.eink.contrast",
        "persist.sys.eink.ripple",
    )
}
