package io.github.xjogger.fakekomga115.reader.ui

import android.content.ComponentName
import android.content.Context
import androidx.activity.ComponentActivity
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.getBoundsInRoot
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.onRoot
import androidx.compose.ui.test.performClick
import androidx.compose.ui.unit.Density
import androidx.compose.ui.unit.Dp
import io.github.xjogger.fakekomga115.i18n.AppStrings
import io.github.xjogger.fakekomga115.reader.data.ProgressInstant
import io.github.xjogger.fakekomga115.reader.data.RemoteProgressConflictState
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Rule
import org.junit.Test
import org.junit.rules.ExternalResource
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.Shadows
import org.robolectric.annotation.Config
import java.util.concurrent.atomic.AtomicInteger

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34], qualifiers = "w360dp-h640dp-mdpi")
class ReaderProgressConflictBannerTest {
    @get:Rule(order = 0)
    val registerTestActivity = object : ExternalResource() {
        override fun before() {
            val app = RuntimeEnvironment.getApplication()
            Shadows.shadowOf(app.packageManager).addActivityIfNotPresent(
                ComponentName(app, ComponentActivity::class.java),
            )
        }
    }

    @get:Rule(order = 1)
    val compose = createComposeRule()

    @Before
    fun setUp() {
        val app = RuntimeEnvironment.getApplication()
        app.getSharedPreferences("bootstrap", Context.MODE_PRIVATE).edit().clear().commit()
        AppStrings.resetForTest()
    }

    @After
    fun tearDown() {
        val app = RuntimeEnvironment.getApplication()
        app.getSharedPreferences("bootstrap", Context.MODE_PRIVATE).edit().clear().commit()
        AppStrings.resetForTest()
    }

    @Test
    fun bannerRendersBilinguallyAt360dp130xScaleInStandardAndEinkWithoutOverflow() {
        val app = RuntimeEnvironment.getApplication()
        val jumps = AtomicInteger(0)
        val dismissals = AtomicInteger(0)
        val bannerState = RemoteProgressConflictState.ConflictBanner(
            bookId = "book-conflict",
            remotePage = 18,
            remoteCompleted = false,
            remoteUpdatedAt = ProgressInstant(1_767_000_000_123L),
            rawUpdatedAt = "2026-12-27T08:00:00.123Z",
        )

        compose.setContent {
            val baseDensity = LocalDensity.current
            CompositionLocalProvider(
                LocalDensity provides Density(density = baseDensity.density, fontScale = 1.30f),
            ) {
                ReaderTheme(einkMode = true) {
                    ReaderProgressConflictBanner(
                        state = bannerState,
                        onJump = { jumps.incrementAndGet() },
                        onDismiss = { dismissals.incrementAndGet() },
                    )
                }
            }
        }
        compose.waitForIdle()

        // Default locale: zh-CN
        compose.onNodeWithTag("reader_progress_conflict_banner").assertIsDisplayed()
        compose.onNodeWithText("其他设备已读至第 18 页").assertIsDisplayed()
        compose.onNodeWithText("跳转").assertIsDisplayed()
        compose.onNodeWithText("忽略").assertIsDisplayed()

        val rootRightZh = compose.onRoot().getBoundsInRoot().right
        for (tag in listOf("reader_progress_conflict_banner", "reader_progress_conflict_jump", "reader_progress_conflict_dismiss")) {
            val bounds = compose.onNodeWithTag(tag).getBoundsInRoot()
            assertTrue("zh-CN $tag overflowed root right ($bounds vs $rootRightZh)", bounds.right <= rootRightZh + Dp(1f))
            assertTrue("zh-CN $tag had non-positive width: $bounds", bounds.right > bounds.left)
        }

        // Live switch to English at 1.30x scale on 360dp viewport
        compose.runOnIdle { AppStrings.setLanguage(app, "en") }
        compose.waitForIdle()

        compose.onNodeWithText("Other device at p.18").assertIsDisplayed()
        compose.onNodeWithText("Jump").assertIsDisplayed()
        compose.onNodeWithText("Dismiss").assertIsDisplayed()

        val rootRightEn = compose.onRoot().getBoundsInRoot().right
        for (tag in listOf("reader_progress_conflict_banner", "reader_progress_conflict_jump", "reader_progress_conflict_dismiss")) {
            val bounds = compose.onNodeWithTag(tag).getBoundsInRoot()
            assertTrue("en $tag overflowed root right ($bounds vs $rootRightEn)", bounds.right <= rootRightEn + Dp(1f))
            assertTrue("en $tag had non-positive width: $bounds", bounds.right > bounds.left)
        }

        compose.onNodeWithTag("reader_progress_conflict_jump").performClick()
        compose.onNodeWithTag("reader_progress_conflict_dismiss").performClick()
        assertEquals(1, jumps.get())
        assertEquals(1, dismissals.get())
    }
}
