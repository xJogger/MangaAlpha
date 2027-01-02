// INVARIANT(§3.7, §6.5)

package io.github.xjogger.fakekomga115.reader.data

import java.util.Calendar
import java.util.GregorianCalendar
import java.util.Locale
import java.util.TimeZone

/**
 * API 23-safe UTC timestamp with nanosecond sub-second precision for monotonic local progress
 * ordering and RFC3339Nano server comparison.
 */
internal data class ProgressInstant(
    val epochMillis: Long,
    val subMilliNanos: Int = 0,
) : Comparable<ProgressInstant> {
    init {
        require(subMilliNanos in 0..999_999) { "subMilliNanos out of range: $subMilliNanos" }
    }

    override fun compareTo(other: ProgressInstant): Int {
        val msCmp = epochMillis.compareTo(other.epochMillis)
        return if (msCmp != 0) msCmp else subMilliNanos.compareTo(other.subMilliNanos)
    }

    fun toRfc3339Utc(): String {
        val cal = GregorianCalendar(UTC_TZ, Locale.ROOT).apply {
            timeInMillis = epochMillis
        }
        val year = cal.get(Calendar.YEAR)
        val month = cal.get(Calendar.MONTH) + 1
        val day = cal.get(Calendar.DAY_OF_MONTH)
        val hour = cal.get(Calendar.HOUR_OF_DAY)
        val minute = cal.get(Calendar.MINUTE)
        val second = cal.get(Calendar.SECOND)
        val millis = cal.get(Calendar.MILLISECOND)
        val sb = StringBuilder(32)
        appendPadded(sb, year, 4)
        sb.append('-')
        appendPadded(sb, month, 2)
        sb.append('-')
        appendPadded(sb, day, 2)
        sb.append('T')
        appendPadded(sb, hour, 2)
        sb.append(':')
        appendPadded(sb, minute, 2)
        sb.append(':')
        appendPadded(sb, second, 2)
        sb.append('.')
        appendPadded(sb, millis, 3)
        if (subMilliNanos > 0) {
            val subBuf = StringBuilder(6)
            appendPadded(subBuf, subMilliNanos, 6)
            var end = subBuf.length
            while (end > 0 && subBuf[end - 1] == '0') end--
            sb.append(subBuf, 0, end)
        }
        sb.append('Z')
        return sb.toString()
    }

    companion object {
        private val UTC_TZ: TimeZone = TimeZone.getTimeZone("UTC")
        private val RFC3339_REGEX = Regex(
            """^(\d{4})-(\d{2})-(\d{2})[Tt ](\d{2}):(\d{2}):(\d{2})(?:\.(\d{1,9}))?([Zz]|([+-])(\d{2}):(\d{2}))$""",
        )

        fun parseRfc3339(raw: String?): ProgressInstant? {
            val trimmed = raw?.trim().orEmpty()
            if (trimmed.isEmpty()) return null
            val match = RFC3339_REGEX.matchEntire(trimmed) ?: return null
            val year = match.groupValues[1].toIntOrNull() ?: return null
            val month = match.groupValues[2].toIntOrNull() ?: return null
            val day = match.groupValues[3].toIntOrNull() ?: return null
            val hour = match.groupValues[4].toIntOrNull() ?: return null
            val minute = match.groupValues[5].toIntOrNull() ?: return null
            val second = match.groupValues[6].toIntOrNull() ?: return null
            val fracRaw = match.groupValues[7]
            val tzRaw = match.groupValues[8]

            if (month !in 1..12 || day !in 1..31 || hour !in 0..23 || minute !in 0..59 || second !in 0..59) {
                return null
            }
            var offsetMillis = 0L
            if (!tzRaw.equals("Z", ignoreCase = true)) {
                val sign = if (match.groupValues[9] == "-") -1L else 1L
                val tzHour = match.groupValues[10].toIntOrNull() ?: return null
                val tzMin = match.groupValues[11].toIntOrNull() ?: return null
                if (tzHour !in 0..23 || tzMin !in 0..59) return null
                offsetMillis = sign * ((tzHour * 60L + tzMin) * 60_000L)
            }
            val nanos = if (fracRaw.isEmpty()) {
                0
            } else {
                val padded = fracRaw.padEnd(9, '0').substring(0, 9)
                padded.toIntOrNull() ?: return null
            }
            val millisPart = nanos / 1_000_000
            val subMilliNanos = nanos % 1_000_000
            val cal = GregorianCalendar(UTC_TZ, Locale.ROOT).apply {
                isLenient = false
                clear()
                set(year, month - 1, day, hour, minute, second)
                set(Calendar.MILLISECOND, millisPart)
            }
            val utcMillis = try {
                cal.timeInMillis - offsetMillis
            } catch (_: IllegalArgumentException) {
                return null
            }
            if (utcMillis <= 0L) return null
            return ProgressInstant(utcMillis, subMilliNanos)
        }

        private fun appendPadded(sb: StringBuilder, value: Int, digits: Int) {
            val text = value.coerceAtLeast(0).toString()
            for (i in text.length until digits) sb.append('0')
            sb.append(text)
        }
    }
}

/**
 * Strictly monotonic sub-second clock resilient to same-millisecond bursts and OS wall-clock rollbacks.
 */
internal class MonotonicSubsecondClock(
    private val wallClockMillis: () -> Long = System::currentTimeMillis,
) {
    private val lock = Any()
    private var lastEpochMillis = 0L
    private var lastSubMilliNanos = 0

    fun next(): ProgressInstant = synchronized(lock) {
        val wall = wallClockMillis().coerceAtLeast(1L)
        if (wall > lastEpochMillis) {
            lastEpochMillis = wall
            lastSubMilliNanos = 0
        } else {
            lastEpochMillis += 1L
            lastSubMilliNanos = 0
        }
        ProgressInstant(lastEpochMillis, lastSubMilliNanos)
    }

    fun alignAtLeast(instant: ProgressInstant): ProgressInstant = synchronized(lock) {
        val current = ProgressInstant(lastEpochMillis, lastSubMilliNanos)
        if (instant > current) {
            lastEpochMillis = instant.epochMillis
            lastSubMilliNanos = instant.subMilliNanos
            instant
        } else {
            current
        }
    }

    fun current(): ProgressInstant? = synchronized(lock) {
        if (lastEpochMillis > 0L) ProgressInstant(lastEpochMillis, lastSubMilliNanos) else null
    }
}
