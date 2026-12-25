// INVARIANT(§6.12)

package io.github.xjogger.fakekomga115.eink

import android.app.Activity
import android.content.Context
import java.io.Closeable

/**
 * Standalone e-ink edition stub for [FlavorEinkHostBridge].
 * Keeps the `eink` APK 100% free of WebView, embedded Go server (`mobile.*`),
 * and standard-color mode switching UI.
 */
object FlavorEinkHostBridge {
    @JvmField
    val SUPPORTS_STANDARD_MODE_SWITCH: Boolean = false

    @JvmStatic
    fun isLocalEmbeddedMode(context: Context): Boolean = false

    @JvmStatic
    fun observeLocalServer(
        activity: Activity,
        onUpdate: EinkLocalServerListener,
    ): Closeable = Closeable {}

    @JvmStatic
    fun switchBackToStandardColorMode(activity: Activity) = Unit

    @JvmStatic
    fun openStandardPhoneSettings(activity: Activity) = Unit
}
