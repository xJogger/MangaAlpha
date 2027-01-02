package io.github.xjogger.fakekomga115.eink

import android.content.res.Configuration
import android.graphics.Bitmap
import android.os.Looper
import android.util.LruCache
import android.view.KeyEvent
import android.view.View
import io.github.xjogger.fakekomga115.EinkBookshelfActivity
import io.github.xjogger.fakekomga115.NativeReaderActivity
import io.github.xjogger.fakekomga115.reader.ui.EinkRefreshHelper
import kotlinx.coroutines.Job
import org.junit.Assert.assertArrayEquals
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.Robolectric
import org.robolectric.RobolectricTestRunner
import org.robolectric.Shadows.shadowOf
import org.robolectric.annotation.Config
import java.io.File
import java.util.concurrent.CountDownLatch
import java.util.concurrent.atomic.AtomicInteger

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [26, 34], qualifiers = "zh-rCN-w600dp-h800dp-notnight-mdpi")
class EinkBookshelfNavigationAndPaginationTest : EinkBookshelfLifecycleTestSupport() {

    @Test
    fun onStopEvictsCoverMemoryLruWhilePreservingDiskCache() {
        Robolectric.buildActivity(EinkBookshelfActivity::class.java).setup().use { controller ->
            val activity = controller.get()
            val loader = fieldOf<EinkCoverLoader>(activity, "coverLoader")
            val memCache = fieldOf<LruCache<String, Bitmap>>(loader, "memoryCache")

            waitUntil {
                stageOf(activity) == EinkAppStage.Shelf &&
                    coverRequestCount.get() >= 1 &&
                    memCache.size() > 0 &&
                    loader.activeUiBitmapCount() > 0
            }

            val diskKey = EinkCoverLoader.diskKeyFor(
                origin = origin,
                resource = EinkCoverResource.SERIES,
                itemId = "s-cover-1",
                userId = "u-1",
                version = "1",
            )
            val diskFile = File(File(app.cacheDir, EinkCoverLoader.COVER_CACHE_DIR_NAME), "$diskKey.img")
            assertTrue("Expected cover file in disk cache before onStop()", diskFile.isFile && diskFile.length() > 0L)
            val diskBytesBeforeStop = diskFile.readBytes()
            val fetchesBeforeStop = coverRequestCount.get()
            assertFalse("coversReleasedForBackground must be false before onStop()", coversReleasedOf(activity))

            // Trigger real lifecycle onStop()
            controller.pause().stop()
            shadowOf(Looper.getMainLooper()).idle()

            assertTrue("coversReleasedForBackground must be true on onStop()", coversReleasedOf(activity))
            assertEquals("Memory LRU must be evicted to 0 bytes on onStop()", 0, memCache.size())
            assertTrue("Memory LRU snapshot must be empty on onStop()", memCache.snapshot().isEmpty())
            assertEquals("Compose UI cover slots must release Bitmap strong refs on onStop()", 0, loader.activeUiBitmapCount())
            assertTrue("Disk cache file must remain intact after onStop()", diskFile.isFile)
            assertArrayEquals(diskBytesBeforeStop, diskFile.readBytes())

            // Returning to foreground (onStart/onResume) reloads covers from disk cache with zero HTTP calls
            controller.restart().start().resume()
            waitUntil {
                !coversReleasedOf(activity) &&
                    coverSessionEpochOf(activity) >= 1 &&
                    memCache.size() > 0 &&
                    loader.activeUiBitmapCount() > 0
            }
            assertEquals(
                "Reload on onStart() after onStop() must hit disk cache without extra HTTP call",
                fetchesBeforeStop,
                coverRequestCount.get(),
            )
        }
    }

    @Test
    fun openNativeReaderEvictsCoverMemoryImmediatelyBeforeLaunchingReader() {
        Robolectric.buildActivity(EinkBookshelfActivity::class.java).setup().use { controller ->
            val activity = controller.get()
            val loader = fieldOf<EinkCoverLoader>(activity, "coverLoader")
            val memCache = fieldOf<LruCache<String, Bitmap>>(loader, "memoryCache")

            waitUntil {
                stageOf(activity) == EinkAppStage.Shelf &&
                    coverRequestCount.get() >= 1 &&
                    memCache.size() > 0 &&
                    loader.activeUiBitmapCount() > 0
            }

            // Calling openNativeReader must evict cover memory immediately (even before onStop fires).
            val opened = activity.openNativeReader(
                origin = origin,
                seriesId = "s-cover-1",
                bookId = "b-42-0",
                page = 1,
                incognito = false,
            )
            assertTrue("openNativeReader must succeed", opened)
            assertTrue("coversReleasedForBackground must flip true before launch", coversReleasedOf(activity))
            assertEquals("Cover memory LRU must be evicted immediately on openNativeReader", 0, memCache.size())
            assertTrue("Cover memory snapshot must be empty on openNativeReader", memCache.snapshot().isEmpty())
            assertEquals("UI cover bitmap slots must be released immediately", 0, loader.activeUiBitmapCount())

            val launched = shadowOf(activity).nextStartedActivity
            assertNotNull("Expected NativeReaderActivity launch intent", launched)
            assertEquals(NativeReaderActivity::class.java.name, launched.component?.className)
        }
    }

    @Test
    fun hardwareVolumeAndPageKeysConsumeDownAndUpSupportInversionAndTriggerAutoFullRefresh() {
        EinkShelfPrefs.save(
            app,
            EinkShelfPrefs(
                volumeKeysPageTurn = true,
                invertVolumeKeys = false,
                autoFullRefreshEveryPages = 3,
            ),
            origin.url,
        )

        val refreshHelper = EinkRefreshHelper.process
        val origSelected = fieldOf<Any?>(refreshHelper, "selected")
        val origRefreshHardware = fieldOf<Any?>(refreshHelper, "refreshHardware")
        val hardwareRefreshCalls = AtomicInteger(0)

        try {
            val spyProbe = EinkRefreshHelper.Probe(EinkRefreshHelper.Strategy.HARDWARE_VERADROID) {
                { _: View ->
                    hardwareRefreshCalls.incrementAndGet()
                    true
                }
            }
            val spyFn: (View) -> Boolean = { _ ->
                hardwareRefreshCalls.incrementAndGet()
                true
            }
            setField(refreshHelper, "selected", spyProbe)
            setField(refreshHelper, "refreshHardware", spyFn)

            Robolectric.buildActivity(EinkBookshelfActivity::class.java).setup().use { controller ->
                val activity = controller.get()
                waitUntil {
                    stageOf(activity) == EinkAppStage.Shelf &&
                        !pageLoadingOf(activity) &&
                        totalPagesOf(activity) == 5 &&
                        routeStackOf(activity).last().currentPage() == 0
                }
                hardwareRefreshCalls.set(0)

                // Turn #1: VOLUME_DOWN advances 0 -> 1; both ACTION_DOWN, repeat, and ACTION_UP return true
                assertTrue(activity.dispatchKeyEvent(KeyEvent(KeyEvent.ACTION_DOWN, KeyEvent.KEYCODE_VOLUME_DOWN)))
                assertTrue(
                    "Repeated key-down must be consumed without double turning",
                    activity.dispatchKeyEvent(KeyEvent(0L, 0L, KeyEvent.ACTION_DOWN, KeyEvent.KEYCODE_VOLUME_DOWN, 1)),
                )
                assertTrue(
                    "ACTION_UP must be consumed to suppress Android volume HUD",
                    activity.dispatchKeyEvent(KeyEvent(KeyEvent.ACTION_UP, KeyEvent.KEYCODE_VOLUME_DOWN)),
                )
                waitUntil { !pageLoadingOf(activity) && routeStackOf(activity).last().currentPage() == 1 }
                assertEquals(0, hardwareRefreshCalls.get())

                // Turn #2: PAGE_DOWN advances 1 -> 2
                assertTrue(activity.dispatchKeyEvent(KeyEvent(KeyEvent.ACTION_DOWN, KeyEvent.KEYCODE_PAGE_DOWN)))
                assertTrue(activity.dispatchKeyEvent(KeyEvent(KeyEvent.ACTION_UP, KeyEvent.KEYCODE_PAGE_DOWN)))
                waitUntil { !pageLoadingOf(activity) && routeStackOf(activity).last().currentPage() == 2 }
                assertEquals(0, hardwareRefreshCalls.get())

                // Turn #3: PAGE_UP retreats 2 -> 1 -> hits autoFullRefreshEveryPages = 3!
                assertTrue(activity.dispatchKeyEvent(KeyEvent(KeyEvent.ACTION_DOWN, KeyEvent.KEYCODE_PAGE_UP)))
                assertTrue(activity.dispatchKeyEvent(KeyEvent(KeyEvent.ACTION_UP, KeyEvent.KEYCODE_PAGE_UP)))
                waitUntil { !pageLoadingOf(activity) && routeStackOf(activity).last().currentPage() == 1 }
                assertEquals("3rd page turn must trigger hardware full refresh", 1, hardwareRefreshCalls.get())

                // Turn #4: VOLUME_UP retreats 1 -> 0
                assertTrue(activity.dispatchKeyEvent(KeyEvent(KeyEvent.ACTION_DOWN, KeyEvent.KEYCODE_VOLUME_UP)))
                assertTrue(activity.dispatchKeyEvent(KeyEvent(KeyEvent.ACTION_UP, KeyEvent.KEYCODE_VOLUME_UP)))
                waitUntil { !pageLoadingOf(activity) && routeStackOf(activity).last().currentPage() == 0 }
                assertEquals(1, hardwareRefreshCalls.get())

                // Enable invertVolumeKeys: VOLUME_UP now goes next (0 -> 1), VOLUME_DOWN goes prev (1 -> 0)
                val inverted = shelfPrefsOf(activity).copy(invertVolumeKeys = true)
                invokePrivate(activity, "handlePrefsChange", arrayOf(EinkShelfPrefs::class.java), inverted)

                // Turn #5: inverted VOLUME_UP -> page 1
                assertTrue(activity.dispatchKeyEvent(KeyEvent(KeyEvent.ACTION_DOWN, KeyEvent.KEYCODE_VOLUME_UP)))
                assertTrue(activity.dispatchKeyEvent(KeyEvent(KeyEvent.ACTION_UP, KeyEvent.KEYCODE_VOLUME_UP)))
                waitUntil { !pageLoadingOf(activity) && routeStackOf(activity).last().currentPage() == 1 }
                assertEquals(1, hardwareRefreshCalls.get())

                // Turn #6: inverted VOLUME_DOWN -> page 0 -> triggers 2nd hardware full refresh!
                assertTrue(activity.dispatchKeyEvent(KeyEvent(KeyEvent.ACTION_DOWN, KeyEvent.KEYCODE_VOLUME_DOWN)))
                assertTrue(activity.dispatchKeyEvent(KeyEvent(KeyEvent.ACTION_UP, KeyEvent.KEYCODE_VOLUME_DOWN)))
                waitUntil { !pageLoadingOf(activity) && routeStackOf(activity).last().currentPage() == 0 }
                assertEquals("6th page turn must trigger 2nd hardware full refresh", 2, hardwareRefreshCalls.get())

                // Dedicated PAGE_DOWN / PAGE_UP stay unaffected by invertVolumeKeys
                assertTrue(activity.dispatchKeyEvent(KeyEvent(KeyEvent.ACTION_DOWN, KeyEvent.KEYCODE_PAGE_DOWN)))
                assertTrue(activity.dispatchKeyEvent(KeyEvent(KeyEvent.ACTION_UP, KeyEvent.KEYCODE_PAGE_DOWN)))
                waitUntil { !pageLoadingOf(activity) && routeStackOf(activity).last().currentPage() == 1 }

                // Disabling volumeKeysPageTurn stops intercepting volume keys,
                // while dedicated KEYCODE_PAGE_DOWN / KEYCODE_PAGE_UP continue turning bookshelf pages.
                val disabled = shelfPrefsOf(activity).copy(volumeKeysPageTurn = false)
                invokePrivate(activity, "handlePrefsChange", arrayOf(EinkShelfPrefs::class.java), disabled)
                assertFalse(activity.dispatchKeyEvent(KeyEvent(KeyEvent.ACTION_DOWN, KeyEvent.KEYCODE_VOLUME_DOWN)))
                assertFalse(activity.dispatchKeyEvent(KeyEvent(KeyEvent.ACTION_DOWN, KeyEvent.KEYCODE_VOLUME_UP)))
                assertEquals(1, routeStackOf(activity).last().currentPage())

                assertTrue(
                    "Dedicated KEYCODE_PAGE_DOWN must keep turning pages when volumeKeysPageTurn=false",
                    activity.dispatchKeyEvent(KeyEvent(KeyEvent.ACTION_DOWN, KeyEvent.KEYCODE_PAGE_DOWN)),
                )
                assertTrue(activity.dispatchKeyEvent(KeyEvent(KeyEvent.ACTION_UP, KeyEvent.KEYCODE_PAGE_DOWN)))
                waitUntil { !pageLoadingOf(activity) && routeStackOf(activity).last().currentPage() == 2 }

                assertTrue(
                    "Dedicated KEYCODE_PAGE_UP must keep turning pages when volumeKeysPageTurn=false",
                    activity.dispatchKeyEvent(KeyEvent(KeyEvent.ACTION_DOWN, KeyEvent.KEYCODE_PAGE_UP)),
                )
                assertTrue(activity.dispatchKeyEvent(KeyEvent(KeyEvent.ACTION_UP, KeyEvent.KEYCODE_PAGE_UP)))
                waitUntil { !pageLoadingOf(activity) && routeStackOf(activity).last().currentPage() == 1 }
            }
        } finally {
            setField(refreshHelper, "selected", origSelected)
            setField(refreshHelper, "refreshHardware", origRefreshHardware)
        }
    }

    @Test
    @Config(sdk = [26, 34], qualifiers = "zh-rCN-w600dp-h1020dp-notnight-mdpi")
    fun libraryPage5ToSeriesDetailAndBackPreservesExactPageAndZeroCrossSizeRequests() {
        shelfTotalElements.set(90) // 10 pages at size=9, only 8 pages at size=12
        Robolectric.buildActivity(EinkBookshelfActivity::class.java).setup().use { controller ->
            val activity = controller.get()
            waitUntil {
                stageOf(activity) == EinkAppStage.Shelf &&
                    !pageLoadingOf(activity) &&
                    seriesItemsOf(activity).isNotEmpty()
            }

            // Open Libraries at page=4 (5th page of 10)
            invokePrivate(activity, "resetToRoute", arrayOf(EinkRoute::class.java), EinkRoute.Libraries(page = 4))
            waitUntil {
                !pageLoadingOf(activity) &&
                    routeStackOf(activity).lastOrNull() is EinkRoute.Libraries &&
                    routeEntriesOf(activity).last().pageSize > 0 &&
                    seriesItemsOf(activity).isNotEmpty()
            }

            val listEntryBefore = routeEntriesOf(activity).last()
            assertEquals("Expected Libraries to measure 9 tiles/page on 600x1020", 9, listEntryBefore.pageSize)
            assertEquals("Expected Libraries to stay on page=4 (5th page)", 4, listEntryBefore.route.currentPage())
            assertEquals("Expected 10 total pages for 90 items at size=9", 10, totalPagesOf(activity))
            assertEquals("Pure navigation must keep layoutEpoch=0", 0, layoutEpochOf(activity))

            // Enter SeriesDetail (no filter bars, no bottom nav -> measures 12 tiles/page)
            val reqBeforePush = recordedRequests.size
            invokePrivate(
                activity,
                "pushRoute",
                arrayOf(EinkRoute::class.java),
                EinkRoute.SeriesDetail(seriesId = "s-42", page = 0),
            )
            waitUntil {
                !pageLoadingOf(activity) &&
                    routeStackOf(activity).lastOrNull() == EinkRoute.SeriesDetail(seriesId = "s-42", page = 0) &&
                    routeEntriesOf(activity).last().pageSize > 0 &&
                    detailBooksOf(activity).isNotEmpty()
            }

            val detailEntry = routeEntriesOf(activity).last()
            assertEquals("Expected SeriesDetail to measure 12 tiles/page on 600x1020", 12, detailEntry.pageSize)
            assertEquals("Pushing SeriesDetail must never bump layoutEpoch", 0, layoutEpochOf(activity))
            val pushReqs = recordedRequests.toList().drop(reqBeforePush)
            val detailBookReqs = pushReqs.filter { it.startsWith("GET /api/v1/series/s-42/books") }
            assertEquals("pushRoute must send exactly one SeriesDetail books request after measuring; reqs=$detailBookReqs", 1, detailBookReqs.size)
            assertEquals("SeriesDetail request must use its own measured size=12, never stale size=9", 12, extractQueryInt(detailBookReqs.single(), "size", -1))

            // Pop back to Libraries -> must restore exact page=4, size=9 with zero size=12 requests!
            val reqBeforeBack = recordedRequests.size
            invokePrivate(activity, "popRouteOrHome")
            waitUntil {
                !pageLoadingOf(activity) &&
                    routeStackOf(activity).lastOrNull() is EinkRoute.Libraries &&
                    seriesItemsOf(activity).isNotEmpty()
            }
            drainComposeAndMainLooper()

            val listEntryAfter = routeEntriesOf(activity).last()
            assertEquals("Returning from SeriesDetail must preserve exact page=4 (never jump to page 10)", 4, listEntryAfter.route.currentPage())
            assertEquals("Returning from SeriesDetail must keep Libraries pageSize=9", 9, listEntryAfter.pageSize)
            assertEquals("Returning from SeriesDetail must keep layoutEpoch=0", 0, layoutEpochOf(activity))
            assertEquals(10, totalPagesOf(activity))

            val backSeriesReqs = recordedRequests.toList()
                .drop(reqBeforeBack)
                .filter { it.startsWith("GET /admin/api/bookshelf/series") }
            assertEquals("Returning to Libraries must issue exactly one series request; reqs=$backSeriesReqs", 1, backSeriesReqs.size)
            assertEquals(4, extractQueryInt(backSeriesReqs.single(), "page", -1))
            assertEquals(9, extractQueryInt(backSeriesReqs.single(), "size", -1))
            assertTrue(
                "Zero size=12 requests may hit /admin/api/bookshelf/series on return; reqs=$backSeriesReqs",
                backSeriesReqs.none { extractQueryInt(it, "size", -1) == 12 },
            )
        }
    }

    @Test
    @Config(sdk = [26, 34], qualifiers = "zh-rCN-w600dp-h1020dp-notnight-mdpi")
    fun highPageIndex9Of10SurvivesSeriesDetailRoundTripWithoutPrematureTruncationOrStaleMeasureCrosstalk() {
        shelfTotalElements.set(90) // size=9 => 10 pages (0..9); size=12 => only 8 pages (0..7)
        Robolectric.buildActivity(EinkBookshelfActivity::class.java).setup().use { controller ->
            val activity = controller.get()
            waitUntil {
                stageOf(activity) == EinkAppStage.Shelf &&
                    !pageLoadingOf(activity) &&
                    seriesItemsOf(activity).isNotEmpty()
            }

            // Land on page=8 (9th page of 10; out of range if stale size=12 were ever used!)
            invokePrivate(activity, "resetToRoute", arrayOf(EinkRoute::class.java), EinkRoute.Libraries(page = 8))
            waitUntil {
                !pageLoadingOf(activity) &&
                    routeStackOf(activity).lastOrNull() is EinkRoute.Libraries &&
                    routeEntriesOf(activity).last().pageSize == 9 &&
                    totalPagesOf(activity) == 10
            }

            invokePrivate(
                activity,
                "pushRoute",
                arrayOf(EinkRoute::class.java),
                EinkRoute.SeriesDetail(seriesId = "s-42", page = 0),
            )
            waitUntil {
                !pageLoadingOf(activity) &&
                    routeEntriesOf(activity).last().pageSize == 12 &&
                    detailBooksOf(activity).isNotEmpty()
            }
            val departedDetailEntryId = routeEntriesOf(activity).last().id

            val reqBeforeBack = recordedRequests.size
            invokePrivate(activity, "popRouteOrHome")
            waitUntil {
                !pageLoadingOf(activity) &&
                    routeStackOf(activity).lastOrNull() is EinkRoute.Libraries &&
                    seriesItemsOf(activity).isNotEmpty()
            }
            drainComposeAndMainLooper()

            assertEquals("Page 9 (index 8) must survive return without premature clamp", 8, routeStackOf(activity).last().currentPage())
            assertEquals(9, routeEntriesOf(activity).last().pageSize)
            assertEquals(10, totalPagesOf(activity))

            val backReqs = recordedRequests.toList()
                .drop(reqBeforeBack)
                .filter { it.startsWith("GET /admin/api/bookshelf/series") }
            assertEquals("Expected single exact request on return; reqs=$backReqs", 1, backReqs.size)
            assertEquals(8, extractQueryInt(backReqs.single(), "page", -1))
            assertEquals(9, extractQueryInt(backReqs.single(), "size", -1))

            // Simulate a late measurement callback emitted by the departing SeriesDetail entry: must be ignored!
            val reqBeforeStaleMeasure = recordedRequests.size
            invokePrivate(
                activity,
                "handlePageSizeMeasured",
                arrayOf(Long::class.javaPrimitiveType!!, Int::class.javaPrimitiveType!!),
                departedDetailEntryId,
                12,
            )
            drainComposeAndMainLooper()

            assertEquals("Stale departing entry measure must not alter page", 8, routeStackOf(activity).last().currentPage())
            assertEquals("Stale departing entry measure must not overwrite pageSize", 9, routeEntriesOf(activity).last().pageSize)
            assertEquals(
                "Stale departing entry measure must trigger zero network requests",
                0,
                recordedRequests.size - reqBeforeStaleMeasure,
            )
        }
    }

    @Test
    @Config(sdk = [26, 34], qualifiers = "zh-rCN-w600dp-h1020dp-notnight-mdpi")
    fun multipleRoundTripsAndCollectionsReadListsNavigationNeverDriftPage() {
        shelfTotalElements.set(90)
        Robolectric.buildActivity(EinkBookshelfActivity::class.java).setup().use { controller ->
            val activity = controller.get()
            waitUntil {
                stageOf(activity) == EinkAppStage.Shelf &&
                    !pageLoadingOf(activity) &&
                    seriesItemsOf(activity).isNotEmpty()
            }

            // Part A: 4 consecutive Libraries(page=4) <-> SeriesDetail round trips with zero drift
            invokePrivate(activity, "resetToRoute", arrayOf(EinkRoute::class.java), EinkRoute.Libraries(page = 4))
            waitUntil {
                !pageLoadingOf(activity) &&
                    routeEntriesOf(activity).last().pageSize == 9 &&
                    routeStackOf(activity).last().currentPage() == 4
            }

            repeat(4) { round ->
                invokePrivate(
                    activity,
                    "pushRoute",
                    arrayOf(EinkRoute::class.java),
                    EinkRoute.SeriesDetail(seriesId = "s-42", page = 0),
                )
                waitUntil {
                    !pageLoadingOf(activity) &&
                        routeEntriesOf(activity).last().pageSize == 12 &&
                        detailBooksOf(activity).isNotEmpty()
                }

                val reqBeforeBack = recordedRequests.size
                invokePrivate(activity, "popRouteOrHome")
                waitUntil {
                    !pageLoadingOf(activity) &&
                        routeStackOf(activity).lastOrNull() is EinkRoute.Libraries &&
                        seriesItemsOf(activity).isNotEmpty()
                }
                drainComposeAndMainLooper()

                assertEquals("Round $round must keep Libraries page=4", 4, routeStackOf(activity).last().currentPage())
                assertEquals("Round $round must keep Libraries pageSize=9", 9, routeEntriesOf(activity).last().pageSize)
                val roundSeriesReqs = recordedRequests.toList()
                    .drop(reqBeforeBack)
                    .filter { it.startsWith("GET /admin/api/bookshelf/series") }
                assertEquals("Round $round back must issue 1 exact request; reqs=$roundSeriesReqs", 1, roundSeriesReqs.size)
                assertEquals(4, extractQueryInt(roundSeriesReqs.single(), "page", -1))
                assertEquals(9, extractQueryInt(roundSeriesReqs.single(), "size", -1))
            }

            // Part B: Collections(page=3) -> CollectionDetail(page=2) -> SeriesDetail -> back -> back
            invokePrivate(activity, "resetToRoute", arrayOf(EinkRoute::class.java), EinkRoute.Collections(page = 3))
            waitUntil {
                !pageLoadingOf(activity) &&
                    routeStackOf(activity).lastOrNull() is EinkRoute.Collections &&
                    routeEntriesOf(activity).last().pageSize > 0
            }
            val collectionsPageSize = routeEntriesOf(activity).last().pageSize

            invokePrivate(
                activity,
                "pushRoute",
                arrayOf(EinkRoute::class.java),
                EinkRoute.CollectionDetail(collectionId = "col-1", collectionName = "精选收藏", page = 2),
            )
            waitUntil {
                !pageLoadingOf(activity) &&
                    routeStackOf(activity).lastOrNull() is EinkRoute.CollectionDetail &&
                    routeEntriesOf(activity).last().pageSize > 0 &&
                    seriesItemsOf(activity).isNotEmpty()
            }
            val collectionDetailPageSize = routeEntriesOf(activity).last().pageSize
            assertEquals(2, routeStackOf(activity).last().currentPage())

            invokePrivate(
                activity,
                "pushRoute",
                arrayOf(EinkRoute::class.java),
                EinkRoute.SeriesDetail(seriesId = "s-42", page = 0),
            )
            waitUntil {
                !pageLoadingOf(activity) &&
                    routeEntriesOf(activity).last().pageSize == 12 &&
                    detailBooksOf(activity).isNotEmpty()
            }

            invokePrivate(activity, "popRouteOrHome")
            waitUntil {
                !pageLoadingOf(activity) &&
                    routeStackOf(activity).lastOrNull() is EinkRoute.CollectionDetail &&
                    seriesItemsOf(activity).isNotEmpty()
            }
            drainComposeAndMainLooper()
            assertEquals("CollectionDetail must remain at page=2 after SeriesDetail back", 2, routeStackOf(activity).last().currentPage())
            assertEquals(collectionDetailPageSize, routeEntriesOf(activity).last().pageSize)

            invokePrivate(activity, "popRouteOrHome")
            waitUntil {
                !pageLoadingOf(activity) &&
                    routeStackOf(activity).lastOrNull() is EinkRoute.Collections
            }
            drainComposeAndMainLooper()
            assertEquals("Collections must remain at page=3 after CollectionDetail back", 3, routeStackOf(activity).last().currentPage())
            assertEquals(collectionsPageSize, routeEntriesOf(activity).last().pageSize)

            // Part C: ReadLists(page=2) -> ReadListDetail(page=1) -> back
            invokePrivate(activity, "resetToRoute", arrayOf(EinkRoute::class.java), EinkRoute.ReadLists(page = 2))
            waitUntil {
                !pageLoadingOf(activity) &&
                    routeStackOf(activity).lastOrNull() is EinkRoute.ReadLists &&
                    routeEntriesOf(activity).last().pageSize > 0
            }
            val readListsPageSize = routeEntriesOf(activity).last().pageSize

            invokePrivate(
                activity,
                "pushRoute",
                arrayOf(EinkRoute::class.java),
                EinkRoute.ReadListDetail(readListId = "rl-1", readListName = "待读清单", page = 1),
            )
            waitUntil {
                !pageLoadingOf(activity) &&
                    routeStackOf(activity).lastOrNull() is EinkRoute.ReadListDetail &&
                    routeEntriesOf(activity).last().pageSize > 0
            }

            invokePrivate(activity, "popRouteOrHome")
            waitUntil {
                !pageLoadingOf(activity) &&
                    routeStackOf(activity).lastOrNull() is EinkRoute.ReadLists
            }
            drainComposeAndMainLooper()
            assertEquals("ReadLists must remain at page=2 after ReadListDetail back", 2, routeStackOf(activity).last().currentPage())
            assertEquals(readListsPageSize, routeEntriesOf(activity).last().pageSize)
        }
    }

    @Test
    @Config(sdk = [26, 34], qualifiers = "zh-rCN-w600dp-h1020dp-notnight-mdpi")
    fun settingsGridDensityChangeRescalesReturnedListPageProportionally() {
        shelfTotalElements.set(144)
        Robolectric.buildActivity(EinkBookshelfActivity::class.java).setup().use { controller ->
            val activity = controller.get()
            waitUntil {
                stageOf(activity) == EinkAppStage.Shelf &&
                    !pageLoadingOf(activity) &&
                    seriesItemsOf(activity).isNotEmpty()
            }

            invokePrivate(activity, "resetToRoute", arrayOf(EinkRoute::class.java), EinkRoute.Libraries(page = 4))
            waitUntil {
                !pageLoadingOf(activity) &&
                    routeEntriesOf(activity).last().pageSize == 9 &&
                    routeStackOf(activity).last().currentPage() == 4
            }

            // Enter Settings -> layoutEpoch must NOT change yet
            invokePrivate(activity, "pushRoute", arrayOf(EinkRoute::class.java), EinkRoute.Settings)
            drainComposeAndMainLooper()
            assertEquals(0, layoutEpochOf(activity))

            // Change gridDensity STANDARD (3 cols) -> COMPACT (4 cols) inside Settings
            val compactPrefs = shelfPrefsOf(activity).copy(gridDensity = EinkGridDensity.COMPACT)
            invokePrivate(activity, "handlePrefsChange", arrayOf(EinkShelfPrefs::class.java), compactPrefs)
            assertEquals("Changing gridDensity must increment layoutEpoch", 1, layoutEpochOf(activity))

            val reqBeforeBack = recordedRequests.size
            invokePrivate(activity, "popRouteOrHome")
            waitUntil {
                !pageLoadingOf(activity) &&
                    routeStackOf(activity).lastOrNull() is EinkRoute.Libraries &&
                    routeEntriesOf(activity).last().layoutEpoch == 1 &&
                    seriesItemsOf(activity).isNotEmpty()
            }
            drainComposeAndMainLooper()

            val updatedEntry = routeEntriesOf(activity).last()
            val newSize = updatedEntry.pageSize
            assertTrue("COMPACT density must measure larger pageSize than STANDARD 9, got $newSize", newSize > 9)
            val expectedPage = (4 * 9) / newSize
            assertEquals(
                "Returned page must rescale proportionally via (oldPage * oldSize) / newSize",
                expectedPage,
                updatedEntry.route.currentPage(),
            )
            assertEquals(1, updatedEntry.layoutEpoch)

            val backReqs = recordedRequests.toList()
                .drop(reqBeforeBack)
                .filter { it.startsWith("GET /admin/api/bookshelf/series") }
            assertEquals("Epoch-changed return must defer load until re-measure and fire exactly 1 request; reqs=$backReqs", 1, backReqs.size)
            assertEquals(expectedPage, extractQueryInt(backReqs.single(), "page", -1))
            assertEquals(newSize, extractQueryInt(backReqs.single(), "size", -1))
            assertTrue(
                "Zero stale size=9 requests may be fired after density changed in Settings; reqs=$backReqs",
                backReqs.none { extractQueryInt(it, "size", -1) == 9 },
            )

            // Re-enter Settings and toggle non-layout pref (invertVolumeKeys): epoch stays 1 & page stays untouched
            invokePrivate(activity, "pushRoute", arrayOf(EinkRoute::class.java), EinkRoute.Settings)
            drainComposeAndMainLooper()
            val toggledVolume = shelfPrefsOf(activity).copy(invertVolumeKeys = !shelfPrefsOf(activity).invertVolumeKeys)
            invokePrivate(activity, "handlePrefsChange", arrayOf(EinkShelfPrefs::class.java), toggledVolume)
            assertEquals("Non-layout pref change must not bump layoutEpoch", 1, layoutEpochOf(activity))

            invokePrivate(activity, "popRouteOrHome")
            waitUntil {
                !pageLoadingOf(activity) &&
                    routeStackOf(activity).lastOrNull() is EinkRoute.Libraries &&
                    seriesItemsOf(activity).isNotEmpty()
            }
            drainComposeAndMainLooper()
            assertEquals(expectedPage, routeStackOf(activity).last().currentPage())
            assertEquals(newSize, routeEntriesOf(activity).last().pageSize)
        }
    }

    @Test
    @Config(sdk = [26, 34], qualifiers = "zh-rCN-w600dp-h1020dp-notnight-mdpi")
    fun serverSideDeletionClampsToLatestLastPageAndSlowStaleResponseNeverClampsNewTop() {
        shelfTotalElements.set(90)
        Robolectric.buildActivity(EinkBookshelfActivity::class.java).setup().use { controller ->
            val activity = controller.get()
            waitUntil {
                stageOf(activity) == EinkAppStage.Shelf &&
                    !pageLoadingOf(activity) &&
                    seriesItemsOf(activity).isNotEmpty()
            }

            // Part A: Real server deletion shrinks totalPages from 10 -> 3; page=8 must clamp to page=2
            invokePrivate(activity, "resetToRoute", arrayOf(EinkRoute::class.java), EinkRoute.Libraries(page = 8))
            waitUntil {
                !pageLoadingOf(activity) &&
                    routeEntriesOf(activity).last().pageSize == 9 &&
                    routeStackOf(activity).last().currentPage() == 8 &&
                    totalPagesOf(activity) == 10
            }

            val reqBeforeReload = recordedRequests.size
            shelfTotalElements.set(27) // 3 pages (0..2) at size=9
            invokePrivate(activity, "loadCurrentRoute", arrayOf(Boolean::class.javaPrimitiveType!!), false)
            waitUntil {
                !pageLoadingOf(activity) &&
                    routeStackOf(activity).last().currentPage() == 2 &&
                    totalPagesOf(activity) == 3
            }

            val reloadReqs = recordedRequests.toList()
                .drop(reqBeforeReload)
                .filter { it.startsWith("GET /admin/api/bookshelf/series") }
            assertTrue(
                "Expected clamp reload to request page=2&size=9; reqs=$reloadReqs",
                reloadReqs.any { extractQueryInt(it, "page", -1) == 2 && extractQueryInt(it, "size", -1) == 9 },
            )
            assertEquals(9, routeEntriesOf(activity).last().pageSize)

            // Part B: Slow out-of-range response from old route must NEVER clamp a newly pushed route!
            shelfTotalElements.set(90)
            invokePrivate(activity, "resetToRoute", arrayOf(EinkRoute::class.java), EinkRoute.Libraries(page = 6))
            waitUntil {
                !pageLoadingOf(activity) &&
                    routeEntriesOf(activity).last().pageSize == 9 &&
                    routeStackOf(activity).last().currentPage() == 6
            }

            val gate = CountDownLatch(1)
            seriesListGate.set(gate)
            shelfTotalElements.set(9) // Would report totalPages=1 for the slow Libraries request
            try {
                invokePrivate(activity, "loadCurrentRoute", arrayOf(Boolean::class.javaPrimitiveType!!), false)
                // Push SeriesDetail(page=1) while Libraries request is blocked in-flight
                val detailRoute = EinkRoute.SeriesDetail(seriesId = "s-42", page = 1)
                invokePrivate(activity, "pushRoute", arrayOf(EinkRoute::class.java), detailRoute)
                gate.countDown()
                seriesListGate.set(null)

                waitUntil {
                    !pageLoadingOf(activity) &&
                        routeStackOf(activity).lastOrNull() == detailRoute &&
                        routeEntriesOf(activity).last().pageSize == 12 &&
                        detailBooksOf(activity).isNotEmpty()
                }
                drainComposeAndMainLooper()

                assertEquals("Slow stale Libraries response must never clamp newly pushed SeriesDetail", detailRoute, routeStackOf(activity).last())
                assertEquals(12, routeEntriesOf(activity).last().pageSize)
            } finally {
                gate.countDown()
                seriesListGate.set(null)
            }
        }
    }

    @Test
    @Config(sdk = [26, 34], qualifiers = "zh-rCN-w600dp-h1020dp-notnight-mdpi")
    fun inFlightLoadWithConfigurationChangedAndSamePageSizeNeverDeadlocksPageLoading() {
        shelfTotalElements.set(90)
        Robolectric.buildActivity(EinkBookshelfActivity::class.java).setup().use { controller ->
            val activity = controller.get()
            waitUntil {
                stageOf(activity) == EinkAppStage.Shelf &&
                    !pageLoadingOf(activity) &&
                    seriesItemsOf(activity).isNotEmpty()
            }

            // Land on Libraries(page=4) with measured pageSize=9
            invokePrivate(activity, "resetToRoute", arrayOf(EinkRoute::class.java), EinkRoute.Libraries(page = 4))
            waitUntil {
                !pageLoadingOf(activity) &&
                    routeStackOf(activity).lastOrNull() is EinkRoute.Libraries &&
                    routeEntriesOf(activity).last().pageSize == 9 &&
                    seriesItemsOf(activity).isNotEmpty()
            }
            val initialEntryId = routeEntriesOf(activity).last().id
            assertEquals(0, layoutEpochOf(activity))

            // Part A: Idle state + configuration change that yields the same pageSize=9 triggers zero redundant requests.
            val reqBeforeIdleConfig = recordedRequests.size
            val idleConfig = Configuration(activity.resources.configuration).apply {
                screenWidthDp += 1
            }
            activity.onConfigurationChanged(idleConfig)
            drainComposeAndMainLooper()
            assertEquals("Idle config change must bump layoutEpoch", 1, layoutEpochOf(activity))
            assertEquals("Idle config change with same pageSize must update entry layoutEpoch", 1, routeEntriesOf(activity).last().layoutEpoch)
            assertEquals(9, routeEntriesOf(activity).last().pageSize)
            assertFalse("Idle state must remain not loading", pageLoadingOf(activity))
            assertEquals(
                "Idle config change with identical pageSize must issue zero redundant requests",
                0,
                recordedRequests.toList().drop(reqBeforeIdleConfig).count { it.startsWith("GET /admin/api/bookshelf/series") },
            )

            // Part B: In-flight load + configuration change yielding the SAME pageSize=9 must cancel stale job,
            // re-trigger load after re-measure, recover pageLoading=false, and render cleanly without deadlocking!
            val firstReqGate = CountDownLatch(1)
            seriesListGate.set(firstReqGate)
            val reqBeforeInFlight = recordedRequests.size
            try {
                invokePrivate(activity, "loadCurrentRoute", arrayOf(Boolean::class.javaPrimitiveType!!), false)
                waitUntil {
                    pageLoadingOf(activity) &&
                        fieldOf<Job?>(activity, "loadJob")?.isActive == true
                }

                val inFlightConfig = Configuration(activity.resources.configuration).apply {
                    screenWidthDp += 2
                }
                activity.onConfigurationChanged(inFlightConfig)
                assertEquals("In-flight config change must bump layoutEpoch", 2, layoutEpochOf(activity))
                assertTrue("Old in-flight loadJob must be cancelled on config change", fieldOf<Job?>(activity, "loadJob")?.isActive != true)
                assertEquals(
                    "pendingMeasureLoadEntryId must be armed for active route entry",
                    initialEntryId,
                    fieldOf<Long>(activity, "pendingMeasureLoadEntryId"),
                )

                // Release gate so the replacement request after re-measure completes cleanly.
                seriesListGate.set(null)
                firstReqGate.countDown()

                waitUntil {
                    !pageLoadingOf(activity) &&
                        routeEntriesOf(activity).last().layoutEpoch == 2 &&
                        routeEntriesOf(activity).last().pageSize == 9 &&
                        seriesItemsOf(activity).isNotEmpty()
                }
                drainComposeAndMainLooper()

                assertFalse("pageLoading must recover to false (never deadlock)", pageLoadingOf(activity))
                assertEquals(4, routeStackOf(activity).last().currentPage())
                assertEquals(9, routeEntriesOf(activity).last().pageSize)
                assertEquals(0L, fieldOf<Long>(activity, "pendingMeasureLoadEntryId"))
                val postConfigReqs = recordedRequests.toList()
                    .drop(reqBeforeInFlight)
                    .filter { it.startsWith("GET /admin/api/bookshelf/series") }
                assertTrue(
                    "Expected replacement /admin/api/bookshelf/series request at page=4&size=9; reqs=$postConfigReqs",
                    postConfigReqs.any { extractQueryInt(it, "page", -1) == 4 && extractQueryInt(it, "size", -1) == 9 },
                )
            } finally {
                seriesListGate.set(null)
                firstReqGate.countDown()
            }
        }
    }
}
