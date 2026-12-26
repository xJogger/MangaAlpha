package io.github.xjogger.fakekomga115.reader.viewer

import android.content.Context
import android.content.res.ColorStateList
import android.content.res.Configuration
import android.graphics.drawable.GradientDrawable
import android.os.SystemClock
import android.view.Gravity
import android.view.View
import android.widget.Button
import android.widget.LinearLayout
import android.widget.ProgressBar
import android.widget.TextView
import androidx.compose.ui.graphics.toArgb
import io.github.xjogger.fakekomga115.i18n.AppStrings
import io.github.xjogger.fakekomga115.reader.data.BookLoadStatus
import io.github.xjogger.fakekomga115.reader.data.PageTransfer
import io.github.xjogger.fakekomga115.reader.data.ReaderBook
import io.github.xjogger.fakekomga115.reader.data.ReaderPage
import io.github.xjogger.fakekomga115.reader.data.ReaderPageStore
import io.github.xjogger.fakekomga115.reader.data.loadProgressDisplay
import io.github.xjogger.fakekomga115.reader.data.localized
import io.github.xjogger.fakekomga115.reader.data.pollLoadStatus
import io.github.xjogger.fakekomga115.reader.ui.ReaderMihonDarkColors
import io.github.xjogger.fakekomga115.reader.ui.ReaderMihonLightColors
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Job
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.launch

/** The holder supplies the visible demand. Hiding or detaching the view also stops its polling. */
internal class PageLoadingView(
    context: Context,
    private val scope: CoroutineScope,
    private val store: ReaderPageStore,
    private val book: ReaderBook,
    totalPages: Int,
    private val events: ViewerEvents,
) : LinearLayout(context) {
    private val averagePageBytes = book.sizeBytes / totalPages.coerceAtLeast(1)
    private val spinner = ProgressBar(context)
    private val detailsBackground = GradientDrawable().apply {
        cornerRadius = context.dp(8).toFloat()
    }
    private val details = LinearLayout(context).apply {
        orientation = VERTICAL
        gravity = Gravity.CENTER_HORIZONTAL
        setPadding(context.dp(10), context.dp(6), context.dp(10), context.dp(6))
        background = detailsBackground
        visibility = GONE
    }
    private val caption = TextView(context).apply {
        gravity = Gravity.CENTER
        textSize = 12f
        maxWidth = context.dp(216)
    }
    private val track = ProgressBar(context, null, android.R.attr.progressBarStyleHorizontal).apply {
        max = 1000
    }
    private var page: ReaderPage? = null
    private var polling: Job? = null
    private var visible = false
    private val enableLowBandwidth = Button(context).apply {
        text = AppStrings.tr("页面较大，本次临时开启省流模式")
        isAllCaps = false
        textSize = 12f
        maxWidth = context.dp(216)
        visibility = GONE
        setOnClickListener { page?.let { events.enableLowBandwidth(book.id, it.number) } }
    }
    private val ignoreLowBandwidth = Button(context, null, android.R.attr.borderlessButtonStyle).apply {
        text = AppStrings.tr("忽略")
        isAllCaps = false
        textSize = 12f
        visibility = GONE
        setOnClickListener {
            events.dismissLowBandwidth(book.id)
            showBandwidthPrompt(false)
        }
    }

    init {
        orientation = VERTICAL
        gravity = Gravity.CENTER_HORIZONTAL
        addView(spinner, LayoutParams(context.dp(40), context.dp(40)))
        details.addView(caption, LayoutParams(-2, -2))
        details.addView(track, LayoutParams(context.dp(132), context.dp(4)).apply { topMargin = context.dp(5) })
        details.addView(enableLowBandwidth, LayoutParams(-2, -2))
        details.addView(ignoreLowBandwidth, LayoutParams(-2, -2))
        addView(details, LayoutParams(-2, -2).apply { topMargin = context.dp(6) })
        applyTheme(resources.configuration)
    }

    override fun onConfigurationChanged(newConfig: Configuration) {
        super.onConfigurationChanged(newConfig)
        applyTheme(newConfig)
    }

    private fun applyTheme(configuration: Configuration) {
        val palette = if (configuration.uiMode and Configuration.UI_MODE_NIGHT_MASK ==
            Configuration.UI_MODE_NIGHT_YES
        ) ReaderMihonDarkColors else ReaderMihonLightColors
        detailsBackground.setColor(palette.surfaceContainerHigh.toArgb())
        caption.setTextColor(palette.onSurface.toArgb())
        val primary = ColorStateList.valueOf(palette.primary.toArgb())
        val secondaryContainer = ColorStateList.valueOf(palette.secondaryContainer.toArgb())
        spinner.indeterminateTintList = primary
        track.progressTintList = primary
        track.progressBackgroundTintList = secondaryContainer
        track.indeterminateTintList = primary
        enableLowBandwidth.backgroundTintList = secondaryContainer
        enableLowBandwidth.setTextColor(palette.onSecondaryContainer.toArgb())
        ignoreLowBandwidth.setTextColor(palette.primary.toArgb())
    }

    fun observe(next: ReaderPage?) {
        if (page === next) return
        stop()
        page = next
        start()
    }

    override fun onVisibilityAggregated(isVisible: Boolean) {
        super.onVisibilityAggregated(isVisible)
        visible = isVisible
        if (visible) start() else stop()
    }

    override fun onDetachedFromWindow() {
        visible = false
        stop()
        super.onDetachedFromWindow()
    }

    private fun start() {
        val current = page ?: return
        if (!visible || polling != null) return
        val started = SystemClock.elapsedRealtime()
        polling = scope.launch {
            coroutineScope {
                var server: BookLoadStatus? = null
                var transferJob: Job? = null
                var transfer: PageTransfer? = null
                fun display() {
                    current.transfer.value?.let { transfer = it }
                    val elapsed = SystemClock.elapsedRealtime() - started
                    val progress = loadProgressDisplay(
                        AppStrings.tr("正在加载漫画页面…"),
                        server,
                        elapsed,
                        transfer,
                    ).localized()
                    val bytesHint = maxOf(
                        current.sizeBytes, averagePageBytes, transfer?.bytesTotal ?: 0,
                        transfer?.bytesLoaded ?: 0, server?.bytesTotal ?: 0,
                    )
                    showBandwidthPrompt(events.offerLowBandwidth(bytesHint, maxOf(elapsed, server?.elapsedMs ?: 0)))
                    caption.text = listOfNotNull(
                        progress.provider, progress.message,
                        listOfNotNull(progress.bytes, progress.context).joinToString(" · "),
                    ).joinToString("\n")
                    val fraction = progress.fraction
                    track.isIndeterminate = fraction == null
                    if (fraction != null) track.progress = (fraction * track.max).toInt()
                    details.visibility = View.VISIBLE
                }
                pollLoadStatus({ store.loadStatus(book, current) }) {
                    // Keep the last active stage during the transition to HTTP response bytes.
                    if (it?.active == true) server = it
                    display()
                    if (transferJob == null) transferJob = launch { current.transfer.collect { display() } }
                }
            }
        }
    }

    fun hitsAction(parent: View, x: Float, y: Float): Boolean =
        enableLowBandwidth.containsTouch(parent, x, y) || ignoreLowBandwidth.containsTouch(parent, x, y)

    private fun showBandwidthPrompt(show: Boolean) {
        if (show) {
            enableLowBandwidth.text = AppStrings.tr("页面较大，本次临时开启省流模式")
            ignoreLowBandwidth.text = AppStrings.tr("忽略")
        }
        val visibility = if (show) VISIBLE else GONE
        enableLowBandwidth.visibility = visibility
        ignoreLowBandwidth.visibility = visibility
    }

    private fun stop() {
        polling?.cancel()
        polling = null
        showBandwidthPrompt(false)
        if (details.visibility != GONE) details.visibility = GONE
    }
}
