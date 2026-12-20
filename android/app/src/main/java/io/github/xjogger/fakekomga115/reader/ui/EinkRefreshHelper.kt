package io.github.xjogger.fakekomga115.reader.ui

import android.view.View
import androidx.compose.ui.graphics.Color
import kotlinx.coroutines.delay
import java.lang.reflect.Modifier

internal class EinkRefreshHelper(
    private val probes: List<Probe> = vendorProbes(),
    private val pause: suspend (Long) -> Unit = { delay(it) },
) {
    enum class Strategy(val label: String) {
        HARDWARE_ONYX("文石 Onyx 硬件全刷"),
        HARDWARE_VERADROID("VeraDroid 墨水屏硬件全刷"),
        HARDWARE_VIEW_METHOD("系统 View 墨水屏硬件全刷"),
        HARDWARE_EINK_MANAGER("系统 EinkManager 硬件全刷"),
        SOFTWARE_DOUBLE_FLASH("软件白黑双闪消残影"),
    }

    class Probe(val strategy: Strategy, val resolve: () -> ((View) -> Boolean)?)

    private var selected: Probe? = null
    private var refreshHardware: ((View) -> Boolean)? = null

    @Synchronized
    fun currentStrategy(): Strategy? = selected?.strategy

    @Synchronized
    fun refresh(view: View): Strategy {
        selected?.let {
            if (attempt { refreshHardware?.invoke(view) } == true) return it.strategy
            refreshHardware = null
            selected = software
            return software.strategy
        }
        for (probe in probes) {
            val refresh = attempt(probe.resolve) ?: continue
            if (attempt { refresh(view) } == true) {
                refreshHardware = refresh
                selected = probe
                return probe.strategy
            }
        }
        selected = software
        return software.strategy
    }

    suspend fun doubleFlash(show: (Color?) -> Unit) {
        try {
            show(Color.White)
            pause(125)
            show(Color.Black)
            pause(125)
        } finally {
            show(null)
        }
    }

    companion object {
        private const val FULL_GC16 = 32 or 2
        internal const val VERADROID_FULL_REFRESH_HINT = 0x12
        private val software = Probe(Strategy.SOFTWARE_DOUBLE_FLASH) { null }
        val process by lazy { EinkRefreshHelper() }

        // Reflection-based hardware refresh probes: keep VeraDroid EpdHint.refresh(0x12) strictly
        // ordered after onyxFrameworkRefresh() and before onyxRegionRefresh() with isolated fallback.
        // INVARIANT(§6.8, §6.12)
        internal fun vendorProbes(
            classLoader: (String) -> Class<*> = { Class.forName(it) },
        ): List<Probe> = buildList {
            for (typeName in listOf(
                "com.onyx.android.sdk.api.device.epd.EpdController",
                "android.onyx.hardware.EpdController",
            )) {
                for (methodName in listOf("invalidate", "repaintEveryServeralViews", "repaintEveryThing", "applyGCOnceUpdate")) {
                    add(Probe(Strategy.HARDWARE_ONYX) { onyx(classLoader(typeName), methodName) })
                }
            }
            add(Probe(Strategy.HARDWARE_ONYX) { onyxFrameworkRefresh(classLoader) })
            add(Probe(Strategy.HARDWARE_VERADROID) { veradroidEpdHintRefresh(classLoader) })
            add(Probe(Strategy.HARDWARE_ONYX) { onyxRegionRefresh() })
            add(Probe(Strategy.HARDWARE_VIEW_METHOD) { rockchipViewUpdate(classLoader) })
            add(Probe(Strategy.HARDWARE_VIEW_METHOD) { viewUpdate() })
            for (name in listOf("android.hardware.eink.EinkManager", "com.ntx.eink.EinkManager", "android.os.EinkManager")) {
                add(Probe(Strategy.HARDWARE_EINK_MANAGER) { manager(classLoader(name)) })
            }
            add(Probe(Strategy.HARDWARE_VIEW_METHOD) { ntxViewUpdate() })
        }

        private fun onyx(type: Class<*>, name: String): ((View) -> Boolean)? {
            val methods = type.methods.filter { it.name == name && Modifier.isStatic(it.modifiers) }
            for (method in methods.sortedByDescending { it.parameterTypes.size }) {
                val parameters = method.parameterTypes
                if (name == "invalidate" && (parameters.size != 2 || parameters.first() != View::class.java)) continue
                val argumentBuilders = parameters.map { parameter ->
                    when {
                        parameter == View::class.java -> { view: View -> view }
                        parameter == Array<View>::class.java -> { view: View -> arrayOf(view) }
                        parameter == Int::class.javaPrimitiveType ->
                            fullMode(type)?.let { mode -> { _: View -> mode } }
                        else -> parameter.enumConstants?.firstOrNull { (it as Enum<*>).name == "GC" }
                            ?.let { mode -> { _: View -> mode } }
                    }
                }
                if (argumentBuilders.any { it == null }) continue
                if (argumentBuilders.isEmpty() && name != "applyGCOnceUpdate") continue
                return { view ->
                    val success = method.invoke(null, *argumentBuilders.map { it!!(view) }.toTypedArray()) != false
                    if (success && name == "applyGCOnceUpdate") view.invalidate()
                    success
                }
            }
            return null
        }

        private fun onyxFrameworkRefresh(
            classLoader: (String) -> Class<*> = { Class.forName(it) },
        ): (View) -> Boolean {
            classLoader("android.onyx.ViewUpdateHelper")
            val method = View::class.java.getMethod("applyGCOnce")
            return { view ->
                val success = method.invoke(view) != false
                if (success) view.invalidate()
                success
            }
        }

        internal fun veradroidEpdHintRefresh(
            classLoader: (String) -> Class<*> = { Class.forName(it) },
        ): ((View) -> Boolean)? {
            val type = classLoader("android.eink.EpdHint")
            var staticRefresh: java.lang.reflect.Method? = null
            var instanceRefresh: java.lang.reflect.Method? = null
            var singletonGetter: java.lang.reflect.Method? = null
            val methods = type.methods
            for (method in methods) {
                val params = method.parameterTypes
                if (method.name == "refresh" && params.size == 1 && params[0] == Int::class.javaPrimitiveType) {
                    if (Modifier.isStatic(method.modifiers)) {
                        if (staticRefresh == null) staticRefresh = method
                    } else if (instanceRefresh == null) {
                        instanceRefresh = method
                    }
                } else if (
                    method.name == "getInstance" &&
                    Modifier.isStatic(method.modifiers) &&
                    params.isEmpty() &&
                    type.isAssignableFrom(method.returnType)
                ) {
                    if (singletonGetter == null) singletonGetter = method
                }
            }

            if (staticRefresh != null) {
                val method = staticRefresh
                return { view ->
                    val success = method.invoke(null, VERADROID_FULL_REFRESH_HINT) != false
                    if (success) view.invalidate()
                    success
                }
            }

            val method = instanceRefresh ?: return null

            if (singletonGetter != null) {
                val getter = singletonGetter
                val receiver = attempt { getter.invoke(null) }
                if (receiver != null && type.isInstance(receiver)) {
                    return { view ->
                        val success = method.invoke(receiver, VERADROID_FULL_REFRESH_HINT) != false
                        if (success) view.invalidate()
                        success
                    }
                }
            }

            val ctor = attempt { type.getConstructor() } ?: return null
            val receiver = attempt { ctor.newInstance() } ?: return null
            return { view ->
                val success = method.invoke(receiver, VERADROID_FULL_REFRESH_HINT) != false
                if (success) view.invalidate()
                success
            }
        }

        private fun onyxRegionRefresh(): (View) -> Boolean {
            val intType = Int::class.javaPrimitiveType
            val method = View::class.java.getMethod("refreshScreen", intType, intType, intType, intType, intType)
            return { view -> method.invoke(view, 0, 0, view.width, view.height, FULL_GC16) != false }
        }

        private fun rockchipViewUpdate(
            classLoader: (String) -> Class<*> = { Class.forName(it) },
        ): ((View) -> Boolean)? {
            val modeType = classLoader("android.view.View\$EINK_MODE")
            val mode = modeType.enumConstants?.firstOrNull { (it as Enum<*>).name == "EPD_FULL" } ?: return null
            val method = View::class.java.getMethod("requestEpdMode", modeType, Boolean::class.javaPrimitiveType)
            return { view -> method.invoke(view, mode, true) != false }
        }

        private fun viewUpdate(): (View) -> Boolean {
            val type = View::class.java
            val method = type.getMethod("setByEinkUpdateMode", Int::class.javaPrimitiveType)
            // Firmware exposing this setter uses 1 for a full update when no named constant is exported.
            val mode = fullMode(type) ?: 1
            return { view ->
                val success = method.invoke(view, mode) != false
                if (success) view.invalidate()
                success
            }
        }

        private fun manager(type: Class<*>): ((View) -> Boolean)? {
            for (name in listOf("sendOneFullFrame", "requestFullRefresh", "fullRefresh", "refreshScreen", "refresh")) {
                val noArg = name in listOf("sendOneFullFrame", "requestFullRefresh", "fullRefresh")
                val method = type.methods.firstOrNull {
                    it.name == name && if (noArg) it.parameterTypes.isEmpty()
                    else it.parameterTypes.contentEquals(arrayOf(Int::class.javaPrimitiveType))
                } ?: continue
                val mode = if (noArg) 0 else fullMode(type) ?: continue
                val singleton = type.methods.firstOrNull {
                    it.name == "getInstance" && Modifier.isStatic(it.modifiers) &&
                        it.parameterTypes.isEmpty() && type.isAssignableFrom(it.returnType)
                }
                return refresh@{ view ->
                    val receiver = if (Modifier.isStatic(method.modifiers)) null else
                        view.context.getSystemService("eink")?.takeIf(type::isInstance)
                            ?: singleton?.invoke(null) ?: return@refresh false
                    val result = if (noArg) method.invoke(receiver) else method.invoke(receiver, mode)
                    result != false
                }
            }
            return null
        }

        private fun ntxViewUpdate(): (View) -> Boolean {
            val intType = Int::class.javaPrimitiveType
            val method = View::class.java.getMethod(
                "postInvalidateDelayed", Long::class.javaPrimitiveType, intType, intType, intType, intType, intType,
            )
            return { view -> method.invoke(view, 0L, 0, 0, view.width, view.height, FULL_GC16) != false }
        }

        private fun fullMode(type: Class<*>): Int? =
            listOf("EPD_FULL", "EINK_MODE_FULL", "UPDATE_MODE_GC", "UPDATE_MODE_FULL", "EINK_FULL", "EINK_ONYX_GC_MASK")
                .firstNotNullOfOrNull { name -> attempt { type.getField(name).getInt(null) } }

        private inline fun <T> attempt(block: () -> T): T? = try {
            block()
        } catch (_: Throwable) {
            null
        }
    }
}
