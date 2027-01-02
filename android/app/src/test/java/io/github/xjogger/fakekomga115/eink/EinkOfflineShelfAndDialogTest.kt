package io.github.xjogger.fakekomga115.eink

import android.content.ComponentName
import androidx.activity.ComponentActivity
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import io.github.xjogger.fakekomga115.i18n.AppStrings
import io.github.xjogger.fakekomga115.offline.OfflineBatchPreset
import io.github.xjogger.fakekomga115.offline.OfflineBookManifest
import io.github.xjogger.fakekomga115.offline.OfflineDownloadRequest
import io.github.xjogger.fakekomga115.offline.OfflineDownloadStatus
import io.github.xjogger.fakekomga115.offline.OfflineQualityMode
import io.github.xjogger.fakekomga115.offline.OfflineQueueSnapshot
import io.github.xjogger.fakekomga115.offline.OfflineScopeKey
import io.github.xjogger.fakekomga115.offline.OfflineSeriesSummary
import io.github.xjogger.fakekomga115.offline.OfflineSettings
import io.github.xjogger.fakekomga115.offline.OfflineStorageStats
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

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34], qualifiers = "w600dp-h800dp-mdpi")
class EinkOfflineShelfAndDialogTest {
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
        AppStrings.resetForTest()
    }

    @After
    fun tearDown() {
        AppStrings.resetForTest()
    }

    @Test
    fun offlineShelfDisplaysSeriesNavigatesToBooksAndTriggersOfflineOpen() {
        val scope = OfflineScopeKey.from("https://manga.example.com", "u-1")
        val book1 = OfflineBookManifest(
            scopeHash = scope.scopeHash,
            serverOrigin = scope.serverOrigin,
            userId = scope.userId,
            bookId = "b-1",
            seriesId = "s-1",
            seriesTitle = "离线测试漫画",
            bookTitle = "第 1 卷",
            totalPages = 180,
            downloadedPages = 180,
            bytesOnDisk = 12L * 1024L * 1024L,
            status = OfflineDownloadStatus.COMPLETED,
            lastReadPage = 24,
            updatedAtMs = 2000L,
        )
        val summary = OfflineSeriesSummary(
            seriesId = "s-1",
            seriesTitle = "离线测试漫画",
            books = listOf(book1),
            completedCount = 1,
            totalCount = 1,
            readCount = 0,
            totalBytes = book1.bytesOnDisk,
            coverFile = null,
            latestUpdatedAtMs = 2000L,
        )
        val stats = OfflineStorageStats(
            scopeHash = scope.scopeHash,
            bookCount = 1,
            completedBookCount = 1,
            seriesCount = 1,
            totalBytes = book1.bytesOnDisk,
            availableDiskBytes = 4L * 1024L * 1024L * 1024L,
        )

        var openedBookId: String? = null
        var clearedRead = false
        compose.setContent {
            EinkMonoTheme {
                EinkOfflineShelfScreen(
                    username = "reader",
                    isStandaloneOfflineStage = false,
                    seriesSummaries = listOf(summary),
                    queueSnapshot = OfflineQueueSnapshot.fromBooks(scope.scopeHash, listOf(book1), null, false, 2000L),
                    stats = stats,
                    darkMode = false,
                    coverFileResolver = { _, _ -> null },
                    onBack = {},
                    onOpenOfflineSettings = {},
                    onOpenBookOffline = { openedBookId = it.bookId },
                    onDeleteBook = {},
                    onDeleteSeries = {},
                    onPauseBook = {},
                    onResumeBook = {},
                    onDeleteCompleted = { clearedRead = true },
                )
            }
        }
        compose.waitForIdle()
        compose.onNodeWithText("离线书架").assertIsDisplayed()
        compose.onNodeWithText("离线测试漫画").assertIsDisplayed()

        compose.onNodeWithText("清理已读").performClick()
        assertTrue(clearedRead)

        compose.onNodeWithText("离线测试漫画").performClick()
        compose.waitForIdle()
        compose.onNodeWithText("第 1 卷").assertIsDisplayed()
        compose.onNodeWithText("阅读").performClick()
        assertEquals("b-1", openedBookId)
    }

    @Test
    fun batchDownloadDialogSupportsPresetsAndCustomSelection() {
        val candidates = listOf(
            OfflineDownloadRequest("b-1", "s-1", "测试漫画", "第 1 话", readCompleted = true),
            OfflineDownloadRequest("b-2", "s-1", "测试漫画", "第 2 话", readCompleted = false),
            OfflineDownloadRequest("b-3", "s-1", "测试漫画", "第 3 话", readCompleted = false),
        )
        var chosenPreset: OfflineBatchPreset? = null
        compose.setContent {
            EinkMonoTheme {
                EinkOfflineBatchDownloadDialog(
                    seriesTitle = "测试漫画",
                    candidates = candidates,
                    existingStatuses = emptyMap(),
                    loadingCandidates = false,
                    qualityMode = OfflineQualityMode.ORIGINAL,
                    onEnqueuePreset = { chosenPreset = it },
                    onDismiss = {},
                )
            }
        }
        compose.waitForIdle()
        compose.onNodeWithText("下整部（待下载 3 卷）").assertIsDisplayed()
        compose.onNodeWithText("下全部未读（2 卷）").assertIsDisplayed()
        compose.onNodeWithText("下后续 5 话（2 卷）").assertIsDisplayed()

        // Switch to custom selection and pick chapter 2.
        compose.onNodeWithText("自选分卷 / 分话").performClick()
        compose.waitForIdle()
        compose.onNodeWithText("[ ] 第 2 话").performClick()
        compose.waitForIdle()
        compose.onNodeWithText("开始下载 (1)").performClick()

        assertEquals(OfflineBatchPreset.CustomSelected(setOf("b-2")), chosenPreset)
    }

    @Test
    fun offlineSettingsDialogDispatchesQualityWifiAutoDeleteAndFloorChanges() {
        var quality: OfflineQualityMode? = null
        var wifiOnly: Boolean? = null
        var autoDelete: Boolean? = null
        var floorMb: Int? = null
        val scopeHash = OfflineScopeKey.from("https://manga.example.com", "u-1").scopeHash

        compose.setContent {
            EinkMonoTheme {
                EinkOfflineSettingsDialog(
                    settings = OfflineSettings(),
                    stats = OfflineStorageStats(scopeHash, 2, 2, 1, 20L * 1024 * 1024, 2L * 1024 * 1024 * 1024),
                    queueSnapshot = OfflineQueueSnapshot(scopeHash = scopeHash),
                    feedbackMessage = null,
                    onQualityChange = { quality = it },
                    onWifiOnlyChange = { wifiOnly = it },
                    onAutoDeleteChange = { autoDelete = it },
                    onMinFreeStorageChange = { floorMb = it },
                    onPauseAll = {},
                    onResumeAll = {},
                    onDeleteCompleted = {},
                    onClearScope = {},
                    onOpenOfflineShelf = null,
                    onDismiss = {},
                )
            }
        }
        compose.waitForIdle()
        compose.onNodeWithText("省流离线（1280px）").performClick()
        compose.onNodeWithText("1 GB").performClick()
        compose.onNodeWithText("已开启").performClick() // toggles wifiOnly -> false
        compose.onNodeWithText("已关闭").performClick() // toggles autoDeleteCompleted -> true

        assertEquals(OfflineQualityMode.DATA_SAVER_1280, quality)
        assertEquals(1024, floorMb)
        assertEquals(false, wifiOnly)
        assertEquals(true, autoDelete)
    }
}
