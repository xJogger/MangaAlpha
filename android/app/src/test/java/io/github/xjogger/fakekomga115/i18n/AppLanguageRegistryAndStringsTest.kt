package io.github.xjogger.fakekomga115.i18n

import android.content.ComponentName
import android.content.Context
import androidx.activity.ComponentActivity
import androidx.compose.material3.Text
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.assertIsSelected
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import io.github.xjogger.fakekomga115.eink.EinkMonoTheme
import io.github.xjogger.fakekomga115.eink.EinkSettingsScreen
import io.github.xjogger.fakekomga115.eink.EinkShelfPrefs
import io.github.xjogger.fakekomga115.reader.ui.ReaderTheme
import io.github.xjogger.fakekomga115.shell.AppBootstrapPrefs
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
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
import java.util.Locale

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34])
class AppLanguageRegistryAndStringsTest {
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

    private lateinit var savedJvmLocale: Locale

    @Before
    fun setUp() {
        savedJvmLocale = Locale.getDefault()
        clearState()
    }

    @After
    fun tearDown() {
        clearState()
        Locale.setDefault(savedJvmLocale)
    }

    private fun clearState() {
        val app = RuntimeEnvironment.getApplication()
        app.getSharedPreferences("bootstrap", Context.MODE_PRIVATE).edit().clear().commit()
        AppLanguageRegistry.resetToBuiltInsForTest()
        AppErrorMessages.resetToBuiltInsForTest()
        AppStrings.resetForTest()
    }

    @Test
    fun defaultLocaleIsStrictlyZhCnEvenWhenJvmLocaleIsUsAndNeverMutatesJvmLocale() {
        Locale.setDefault(Locale.US)
        val app = RuntimeEnvironment.getApplication()

        assertEquals("zh-CN", AppLanguageRegistry.DEFAULT_CODE)
        assertEquals("zh-CN", AppBootstrapPrefs(app).uiLang())
        assertEquals("zh-CN", AppStrings.init(app))
        assertEquals("zh-CN", AppStrings.currentLanguage())
        assertEquals("zh-CN", AppStrings.languageFlow.value)
        assertEquals(Locale.US, Locale.getDefault())

        // Switching app language must never mutate process-wide Locale.getDefault().
        assertEquals("en", AppStrings.setLanguage(app, "en"))
        assertEquals(Locale.US, Locale.getDefault())
        assertEquals("Phone Settings", AppStrings.tr("手机端设置"))

        assertEquals("zh-CN", AppStrings.setLanguage(app, "zh-CN"))
        assertEquals(Locale.US, Locale.getDefault())
        assertEquals("手机端设置", AppStrings.tr("手机端设置"))
    }

    @Test
    fun bootstrapPrefsPersistsValidLocalesAndNormalizesUnknownValuesToDefault() {
        val app = RuntimeEnvironment.getApplication()
        val prefs = AppBootstrapPrefs(app)

        assertEquals("zh-CN", prefs.uiLang())
        assertEquals(listOf("zh-CN", "en"), AppLanguageRegistry.supportedLocales().map { it.code })
        assertTrue(AppLanguageRegistry.isSupported("zh-CN"))
        assertTrue(AppLanguageRegistry.isSupported("en"))
        assertTrue(AppLanguageRegistry.isSupported("EN"))
        assertFalse(AppLanguageRegistry.isSupported("fr"))
        assertFalse(AppLanguageRegistry.isSupported(""))
        assertFalse(AppLanguageRegistry.isSupported(null))

        prefs.setUiLang("en")
        assertEquals("en", prefs.uiLang())
        assertEquals("en", AppStrings.init(app))

        // Unknown / empty / malicious inputs normalize back to zh-CN.
        prefs.setUiLang("fr-FR")
        assertEquals("zh-CN", prefs.uiLang())
        prefs.setUiLang("en'; alert(1)//")
        assertEquals("zh-CN", prefs.uiLang())
        prefs.setUiLang(null)
        assertEquals("zh-CN", prefs.uiLang())

        // Corrupt raw SharedPreferences value also normalizes safely on read.
        app.getSharedPreferences("bootstrap", Context.MODE_PRIVATE)
            .edit()
            .putString(AppBootstrapPrefs.KEY_UI_LANG, "xx-INVALID")
            .commit()
        assertEquals("zh-CN", prefs.uiLang())
        assertEquals("zh-CN", AppStrings.init(app))
    }

    @Test
    fun dynamicallyRegisteringThirdLocaleImmediatelyActivatesAcrossRegistryStringsAndErrorMessages() {
        val app = RuntimeEnvironment.getApplication()
        assertFalse(AppLanguageRegistry.isSupported("zh-TW"))
        assertEquals("zh-CN", AppLanguageRegistry.normalize("zh-TW"))

        val zhTwDescriptor = AppLocaleDescriptor(
            code = "zh-TW",
            autonym = "繁體中文",
            numberLocale = Locale.TRADITIONAL_CHINESE,
            isSourceLocale = false,
            dictProvider = {
                mapOf(
                    "手机端设置" to "手機端設定",
                    "局域网已开 (端口 %d) · 下拉或长按展开按钮" to "區域網路已開 (連接埠 %d) · 下拉展開按鈕",
                    "当前版本：%s" to "目前版本：%s",
                )
            },
        )
        AppLanguageRegistry.registerLocale(zhTwDescriptor)
        AppErrorMessages.registerLocaleMessages("zh-TW") {
            mapOf("REMOTE_MOUNT_DISABLED" to "上游執行個體未開啟遠端書庫掛載功能。")
        }

        assertEquals(
            listOf("zh-CN", "en", "zh-TW"),
            AppLanguageRegistry.supportedLocales().map { it.code },
        )
        assertTrue(AppLanguageRegistry.isSupported("zh-TW"))
        assertEquals("zh-TW", AppLanguageRegistry.normalize("zh-tw"))

        assertEquals("zh-TW", AppStrings.setLanguage(app, "zh-TW"))
        assertEquals("zh-TW", AppBootstrapPrefs(app).uiLang())
        assertEquals("手機端設定", AppStrings.tr("手机端设置"))
        assertEquals("區域網路已開 (連接埠 25600) · 下拉展開按鈕", AppStrings.trf("局域网已开 (端口 %d) · 下拉或长按展开按钮", 25600))
        // String argument must format without colliding with explicit-locale overloads.
        assertEquals("目前版本：v4.10.0", AppStrings.trf("当前版本：%s", "v4.10.0"))
        assertEquals("LAN enabled (port 25600) · Expand for actions", AppStrings.trfFor("en", "局域网已开 (端口 %d) · 下拉或长按展开按钮", 25600))
        assertEquals("區域網路已開 (連接埠 8080) · 下拉展開按鈕", AppStrings.trf(zhTwDescriptor, "局域网已开 (端口 %d) · 下拉或长按展开按钮", 8080))

        // Error code lookup follows the active locale and falls back gracefully.
        assertEquals(
            "上游執行個體未開啟遠端書庫掛載功能。",
            AppErrorMessages.resolve("REMOTE_MOUNT_DISABLED"),
        )
        assertEquals(
            "Downstream library mounting is disabled on the upstream server.",
            AppErrorMessages.resolve("en", "REMOTE_MOUNT_DISABLED", null),
        )
        assertEquals(
            "Custom server fallback",
            AppErrorMessages.resolve("zh-TW", "UNMAPPED_CODE", "Custom server fallback"),
        )
        assertNull(AppErrorMessages.resolve("zh-TW", "UNMAPPED_CODE", null))
    }

    @Test
    fun composeThemesProvideLocalAppLanguageAndEinkSettingsRendersDynamicLocales() {
        val app = RuntimeEnvironment.getApplication()
        AppLanguageRegistry.registerLocale(
            AppLocaleDescriptor(
                code = "zh-TW",
                autonym = "繁體中文",
                numberLocale = Locale.TRADITIONAL_CHINESE,
                dictProvider = { mapOf("手机端设置" to "手機端設定") },
            ),
        )

        compose.setContent {
            ReaderTheme(einkMode = false) {
                Text(text = "READER:" + ctr("手机端设置") + ":" + ctrf("局域网已开 (端口 %d) · 下拉或长按展开按钮", 25600))
            }
        }
        compose.waitForIdle()
        compose.onNodeWithText("READER:手机端设置:局域网已开 (端口 25600) · 下拉或长按展开按钮").assertIsDisplayed()

        compose.runOnIdle { AppStrings.setLanguage(app, "en") }
        compose.waitForIdle()
        compose.onNodeWithText("READER:Phone Settings:LAN enabled (port 25600) · Expand for actions").assertIsDisplayed()

        compose.runOnIdle { AppStrings.setLanguage(app, "zh-TW") }
        compose.waitForIdle()
        compose.onNodeWithText("READER:手機端設定:局域网已开 (端口 25600) · 下拉或长按展开按钮").assertIsDisplayed()
    }

    @Test
    @Config(qualifiers = "w600dp-h800dp-mdpi")
    fun einkSettingsScreenDisplayPageDynamicallyListsRegisteredLocalesAndPersistsSelection() {
        val app = RuntimeEnvironment.getApplication()
        AppLanguageRegistry.registerLocale(
            AppLocaleDescriptor(
                code = "zh-TW",
                autonym = "繁體中文",
                numberLocale = Locale.TRADITIONAL_CHINESE,
            ),
        )

        compose.setContent {
            EinkMonoTheme {
                EinkSettingsScreen(
                    originUrl = "https://manga.example.com",
                    username = "eink_reader",
                    prefs = EinkShelfPrefs(),
                )
            }
        }
        compose.waitForIdle()
        compose.onNodeWithText("显示").performClick()
        compose.waitForIdle()

        compose.onNodeWithText("语言 / Language").assertIsDisplayed()
        compose.onNodeWithText("简体中文").assertIsDisplayed().assertIsSelected()
        compose.onNodeWithText("English").assertIsDisplayed()
        compose.onNodeWithText("繁體中文").assertIsDisplayed()

        compose.onNodeWithText("English").performClick()
        compose.waitForIdle()
        assertEquals("en", AppStrings.currentLanguage())
        assertEquals("en", AppBootstrapPrefs(app).uiLang())
        compose.onNodeWithText("English").assertIsSelected()

        compose.onNodeWithText("繁體中文").performClick()
        compose.waitForIdle()
        assertEquals("zh-TW", AppStrings.currentLanguage())
        assertEquals("zh-TW", AppBootstrapPrefs(app).uiLang())
        compose.onNodeWithText("繁體中文").assertIsSelected()
    }
}
