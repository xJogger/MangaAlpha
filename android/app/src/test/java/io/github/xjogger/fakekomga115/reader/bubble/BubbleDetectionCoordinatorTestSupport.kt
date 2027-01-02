/*
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */
package io.github.xjogger.fakekomga115.reader.bubble

import android.graphics.Bitmap
import android.graphics.Color
import android.graphics.Rect
import android.graphics.RectF
import io.github.xjogger.fakekomga115.reader.data.PageHalf
import io.github.xjogger.fakekomga115.reader.data.PageSize
import io.github.xjogger.fakekomga115.reader.data.ReaderBook
import io.github.xjogger.fakekomga115.reader.data.ReaderPage
import io.github.xjogger.fakekomga115.reader.viewer.RetainedBitmap
import org.junit.After
import org.junit.Test
import org.robolectric.annotation.Config
import java.util.concurrent.atomic.AtomicInteger

abstract class BubbleDetectionCoordinatorTestSupport {

    internal val testBook = ReaderBook(
        id = "book-1",
        seriesId = "series-1",
        title = "Test Volume",
        numberLabel = "1",
        resumePage = 1,
    )

    internal val testPage = ReaderPage(
        number = 1,
        initialSize = PageSize(1000, 1500),
    )

    internal val bubbleA = BubbleCandidate(100f, 100f, 200f, 160f, 0.92f, BubbleKind.NORMAL_LIGHT)
    internal val bubbleB = BubbleCandidate(600f, 120f, 220f, 180f, 0.88f, BubbleKind.NORMAL_LIGHT)
    internal val bubbleC = BubbleCandidate(300f, 800f, 260f, 200f, 0.85f, BubbleKind.INVERTED_DARK)

    @After
    fun tearDown() {
        BubbleDetectorRegistry.resetToBuiltin()
        BubbleDetectorNative.resetTestOverrides()
    }

    internal fun makeDisplayBitmap(color: Int = Color.WHITE): RetainedBitmap {
        val bmp = Bitmap.createBitmap(200, 300, Bitmap.Config.ARGB_8888).apply {
            eraseColor(color)
        }
        return RetainedBitmap(bmp)
    }

    internal fun makeHit(
        effectiveX: Float,
        effectiveY: Float,
        displayBitmap: RetainedBitmap?,
        zoomRatio: Float = 1f,
        pageNumber: Int = 1,
    ): BubbleTapHit = BubbleTapHit(
        book = testBook,
        page = if (pageNumber == 1) testPage else ReaderPage(pageNumber, PageSize(1000, 1500)),
        slotKey = BubblePageSlotKey(
            bookId = testBook.id,
            pageNumber = pageNumber,
            half = PageHalf.FULL,
            cropBorders = false,
            rotation = 0,
            effectiveW = 1000,
            effectiveH = 1500,
        ),
        effectiveX = effectiveX,
        effectiveY = effectiveY,
        // 1:1 rendered scale at density=2 => 6dp border tolerance = 12 effective px.
        contentRectPx = RectF(0f, 0f, 1000f, 1500f),
        viewportWidthPx = 1080,
        viewportHeightPx = 1920,
        density = 2f,
        safeInsetsPx = Rect(0, 64, 0, 48),
        currentZoomRatio = zoomRatio,
        displayBitmap = displayBitmap,
    )

    internal class FakeProvider(
        override val id: String = "fake-cv",
        override val version: String = "1",
        val onDetectPage: (
            roi: Rect?,
            maxWorkingSide: Int,
        ) -> List<BubbleCandidate>? = { _, _ -> emptyList() },
        val onDetectLocal: (
            tapX: Float,
            tapY: Float,
            maxWorkingSide: Int,
        ) -> BubbleCandidate? = { _, _, _ -> null },
    ) : BubbleDetectorProvider {
        val pageCalls = AtomicInteger(0)
        val localCalls = AtomicInteger(0)
        @Volatile var lastMaxWorkingSide: Int = -1

        override fun detectPage(
            bitmap: Bitmap,
            logicalWidth: Float,
            logicalHeight: Float,
            roi: Rect?,
            maxWorkingSide: Int,
            readingDirection: BubbleReadingDirection,
            invertLuma: Boolean,
            jobEpoch: Int,
        ): List<BubbleCandidate>? {
            pageCalls.incrementAndGet()
            lastMaxWorkingSide = maxWorkingSide
            return onDetectPage(roi, maxWorkingSide)
        }

        override fun detectLocal(
            bitmap: Bitmap,
            logicalWidth: Float,
            logicalHeight: Float,
            tapX: Float,
            tapY: Float,
            maxWorkingSide: Int,
            invertLuma: Boolean,
            jobEpoch: Int,
        ): BubbleCandidate? {
            localCalls.incrementAndGet()
            lastMaxWorkingSide = maxWorkingSide
            return onDetectLocal(tapX, tapY, maxWorkingSide)
        }
    }
}
