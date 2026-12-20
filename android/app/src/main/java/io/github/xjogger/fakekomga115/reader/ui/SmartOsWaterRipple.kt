// SPDX-License-Identifier: Apache-2.0
// SmartOS detection and command mapping adapted from Shihon (conezcc and contributors).
package io.github.xjogger.fakekomga115.reader.ui

import android.os.Build
import android.view.Surface
import java.lang.reflect.Modifier
import java.util.concurrent.TimeUnit

internal class SmartOsWaterRipple(private val postCommand: ((String) -> Unit)?) : EinkWaterRipple(
    probes = if (postCommand != null) {
        listOf(Probe(Strategy.SMARTOS_EPDC) { Driver(postCommand) })
    } else {
        emptyList()
    },
) {
    internal class Driver(private val postCommand: (String) -> Unit) : WaterRippleDriver {
        override val strategy: Strategy = Strategy.SMARTOS_EPDC

        override fun prepare(forward: Boolean, rightToLeft: Boolean, rotation: Int, mode: WaterRippleMode): Boolean =
            send(postCommand, forward, rightToLeft, rotation, mode)
    }

    companion object {
        internal const val FORCE_POST_MODE_COMMAND = "epdc-force-next-post-mode 1000063"

        val process: SmartOsWaterRipple by lazy {
            SmartOsWaterRipple(detect(Build.MANUFACTURER, Build.BRAND, ::smartOsVersion, ::findCommand))
        }

        internal fun probe(
            manufacturer: String = Build.MANUFACTURER,
            brand: String = Build.BRAND,
            readVersion: () -> String? = ::smartOsVersion,
            findCommand: () -> ((String) -> Unit)? = ::findCommand,
        ): Probe = Probe(Strategy.SMARTOS_EPDC) {
            detect(manufacturer, brand, readVersion, findCommand)?.let(::Driver)
        }

        internal fun send(
            postCommand: ((String) -> Unit)?,
            forward: Boolean,
            rightToLeft: Boolean,
            rotation: Int,
            mode: WaterRippleMode,
        ): Boolean {
            if (postCommand == null) return false
            val mainCommand = command(forward, rightToLeft, rotation, mode) ?: return false
            val mainResult = runCatching { postCommand.invoke(mainCommand) }
            if (mainResult.isFailure) return false
            // Reinforce post-mode on SmartOS (Ocean 4 Turbo / Ocean 6 Pro) so water ripple
            // does not silently degrade after ~15 consecutive pages without global full refresh.
            // Ignore errors independently so older firmware remains unaffected. INVARIANT(§6.8)
            runCatching { postCommand.invoke(FORCE_POST_MODE_COMMAND) }
            return true
        }

        internal fun detect(
            manufacturer: String,
            brand: String,
            readVersion: () -> String?,
            findCommand: () -> ((String) -> Unit)?,
        ): ((String) -> Unit)? {
            if (!manufacturer.equals("iReader", ignoreCase = true) && !brand.equals("iReader", ignoreCase = true)) {
                return null
            }
            val major = readVersion()?.trim()?.substringBefore('.')?.toIntOrNull() ?: return null
            return if (major >= 4) findCommand() else null
        }

        internal fun command(forward: Boolean, rightToLeft: Boolean, rotation: Int, mode: WaterRippleMode): String? {
            if (mode == WaterRippleMode.OFF) return null
            val systemForward = if (rightToLeft) !forward else forward
            val direction = when (rotation) {
                Surface.ROTATION_90 -> if (systemForward) 4 else 3
                Surface.ROTATION_180 -> if (systemForward) 2 else 1
                Surface.ROTATION_270 -> if (systemForward) 3 else 4
                else -> if (systemForward) 1 else 2
            }
            return "next-effect-type ${direction or mode.commandFlag}"
        }

        private fun findCommand(): ((String) -> Unit)? = runCatching {
            val method = Class.forName("android.eink.EPDCDevice").getMethod("nativePostCommand", String::class.java)
            if (!Modifier.isStatic(method.modifiers)) return null
            { command: String ->
                method.invoke(null, command)
                Unit
            }
        }.getOrNull()

        private fun smartOsVersion(): String? {
            val property = "ro.build.versionCode"
            val reflected = runCatching {
                Class.forName("android.os.SystemProperties")
                    .getMethod("get", String::class.java)
                    .invoke(null, property) as? String
            }.getOrNull()
            if (!reflected.isNullOrBlank()) return reflected
            return readPropertyProcess("/system/bin/getprop", property)
        }

        internal fun readPropertyProcess(vararg command: String, timeoutMs: Long = 200L): String? = runCatching {
            val process = ProcessBuilder(*command).redirectErrorStream(true).start()
            try {
                if (!waitForCompat(process, timeoutMs)) {
                    destroyForciblyCompat(process)
                    return null
                }
                if (process.exitValue() != 0) return null
                process.inputStream.bufferedReader().use { it.readLine() }
            } finally {
                runCatching { process.inputStream.close() }
                runCatching { process.outputStream.close() }
                process.destroy()
            }
        }.getOrNull()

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
    }
}
