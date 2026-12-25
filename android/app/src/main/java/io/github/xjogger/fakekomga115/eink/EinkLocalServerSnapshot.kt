// INVARIANT(§6.12)

package io.github.xjogger.fakekomga115.eink

/**
 * Snapshot of the embedded Go server state observed by [EinkBookshelfActivity]
 * when running inside the standard APK in `LOCAL + einkMode`.
 */
data class EinkLocalServerSnapshot(
    val active: Boolean,
    val originUrl: String?,
    val statusMessage: String,
)

/**
 * SAM callback bridging `FlavorEinkHostBridge.observeLocalServer` across Kotlin (`eink`)
 * and Java (`standard`) source sets with a uniform JVM signature.
 */
fun interface EinkLocalServerListener {
    fun onUpdate(snapshot: EinkLocalServerSnapshot)
}
