package io.github.xjogger.fakekomga115.eink

import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test

class EinkGridLayoutCalculatorTest {
    private data class ScreenProfile(
        val name: String,
        val widthPx: Int,
        val heightPx: Int,
        val density: Float,
    )

    private val referenceScreens = listOf(
        // 6-inch legacy e-ink (full screen & realistic grid viewport)
        ScreenProfile("6inch-full-600x800", 600, 800, 1.0f),
        ScreenProfile("6inch-viewport-584x620", 584, 620, 1.0f),
        // Kindle Paperwhite 3/4 300PPI (full screen & realistic grid viewport)
        ScreenProfile("kindle-pw-full-1072x1448", 1072, 1448, 1.875f),
        ScreenProfile("kindle-pw-viewport-1040x1150", 1040, 1150, 1.875f),
        // 10.3-inch 227PPI e-ink tablet (full screen & realistic grid viewport)
        ScreenProfile("10inch-full-1404x1872", 1404, 1872, 1.5f),
        ScreenProfile("10inch-viewport-1372x1620", 1372, 1620, 1.5f),
    )

    @Test
    fun allReferenceEinkScreensAcrossThreeDensitiesAndThreeTextScalesProduceValidZeroOverflowGrids() {
        for (screen in referenceScreens) {
            for (gridDensity in EinkGridDensity.entries) {
                for (textScale in EinkTextScale.entries) {
                    val layout = calculateEinkGrid(
                        containerWidthPx = screen.widthPx,
                        containerHeightPx = screen.heightPx,
                        density = screen.density,
                        gridDensity = gridDensity,
                        textScale = textScale,
                    )
                    val tag = "${screen.name}/${gridDensity.name}/${textScale.name}"

                    assertTrue("$tag: columns must be >= 1", layout.columns >= 1)
                    assertTrue("$tag: rows must be >= 1", layout.rows >= 1)
                    assertEquals("$tag: pageSize must equal columns * rows", layout.columns * layout.rows, layout.pageSize)
                    assertTrue("$tag: pageSize must be >= 2", layout.pageSize >= 2)
                    assertTrue("$tag: cellWidthPx must be positive", layout.cellWidthPx > 0)
                    assertTrue("$tag: cellHeightPx must be positive", layout.cellHeightPx > 0)
                    assertTrue("$tag: coverWidthPx must be positive", layout.coverWidthPx > 0)
                    assertTrue("$tag: coverHeightPx must be positive", layout.coverHeightPx > 0)
                    assertTrue("$tag: captionHeightPx must be positive", layout.captionHeightPx > 0)

                    val totalWidth = layout.columns * layout.cellWidthPx + (layout.columns - 1) * layout.horizontalGapPx
                    val totalHeight = layout.rows * layout.cellHeightPx + (layout.rows - 1) * layout.verticalGapPx
                    assertTrue(
                        "$tag: horizontal overflow totalWidth=$totalWidth > container=${screen.widthPx}",
                        totalWidth <= screen.widthPx,
                    )
                    assertTrue(
                        "$tag: vertical overflow totalHeight=$totalHeight > container=${screen.heightPx}",
                        totalHeight <= screen.heightPx,
                    )
                    assertTrue(
                        "$tag: coverWidthPx=${layout.coverWidthPx} exceeds cellWidthPx=${layout.cellWidthPx}",
                        layout.coverWidthPx <= layout.cellWidthPx,
                    )
                    assertTrue(
                        "$tag: coverHeightPx+captionHeightPx exceeds cellHeightPx",
                        layout.coverHeightPx + layout.captionHeightPx <= layout.cellHeightPx,
                    )
                }
            }
        }
    }

    @Test
    fun densityIncreasesColumnCountAndPageSizeAndTextScaleExpandsCaption() {
        for (screen in referenceScreens) {
            for (textScale in EinkTextScale.entries) {
                val large = calculateEinkGrid(screen.widthPx, screen.heightPx, screen.density, EinkGridDensity.LARGE, textScale)
                val standard = calculateEinkGrid(screen.widthPx, screen.heightPx, screen.density, EinkGridDensity.STANDARD, textScale)
                val compact = calculateEinkGrid(screen.widthPx, screen.heightPx, screen.density, EinkGridDensity.COMPACT, textScale)

                assertTrue("${screen.name}: LARGE.cols <= STANDARD.cols", large.columns <= standard.columns)
                assertTrue("${screen.name}: STANDARD.cols <= COMPACT.cols", standard.columns <= compact.columns)
                assertTrue("${screen.name}: LARGE.pageSize <= STANDARD.pageSize", large.pageSize <= standard.pageSize)
                assertTrue("${screen.name}: STANDARD.pageSize <= COMPACT.pageSize", standard.pageSize <= compact.pageSize)
            }

            for (gridDensity in EinkGridDensity.entries) {
                val normal = calculateEinkGrid(screen.widthPx, screen.heightPx, screen.density, gridDensity, EinkTextScale.NORMAL)
                val largeText = calculateEinkGrid(screen.widthPx, screen.heightPx, screen.density, gridDensity, EinkTextScale.LARGE)
                val xlText = calculateEinkGrid(screen.widthPx, screen.heightPx, screen.density, gridDensity, EinkTextScale.EXTRA_LARGE)

                assertTrue("${screen.name}: NORMAL caption < LARGE caption", normal.captionHeightPx < largeText.captionHeightPx)
                assertTrue("${screen.name}: LARGE caption < EXTRA_LARGE caption", largeText.captionHeightPx < xlText.captionHeightPx)
            }
        }
    }

    @Test
    fun landscapeWideScreenAndZeroContainerFallbackAreValid() {
        val landscape = calculateEinkGrid(
            containerWidthPx = 1872,
            containerHeightPx = 1200,
            density = 1.5f,
            gridDensity = EinkGridDensity.STANDARD,
            textScale = EinkTextScale.NORMAL,
        )
        assertTrue("Wide landscape should expand columns above 3", landscape.columns > 3)
        assertTrue(landscape.columns * landscape.cellWidthPx + (landscape.columns - 1) * landscape.horizontalGapPx <= 1872)
        assertTrue(landscape.rows * landscape.cellHeightPx + (landscape.rows - 1) * landscape.verticalGapPx <= 1200)

        val fallback = calculateEinkGrid(
            containerWidthPx = 0,
            containerHeightPx = 0,
            density = 1.0f,
            gridDensity = EinkGridDensity.STANDARD,
            textScale = EinkTextScale.NORMAL,
        )
        assertTrue(fallback.columns >= 2)
        assertTrue(fallback.rows >= 1)
        assertTrue(fallback.pageSize >= 2)
    }
}
