package io.github.xjogger.fakekomga115

import android.os.Bundle
import androidx.activity.compose.setContent
import androidx.appcompat.app.AppCompatActivity
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.unit.dp
import io.github.xjogger.fakekomga115.eink.EinkDivider
import io.github.xjogger.fakekomga115.eink.EinkMonoButton
import io.github.xjogger.fakekomga115.eink.EinkMonoTheme
import io.github.xjogger.fakekomga115.eink.EinkSettingsScreen
import io.github.xjogger.fakekomga115.eink.EinkShelfPrefs
import io.github.xjogger.fakekomga115.reader.ui.EinkRefreshHelper
import io.github.xjogger.fakekomga115.shell.AppBootstrapPrefs
import io.github.xjogger.fakekomga115.shell.PlatformCookieStore
import io.github.xjogger.fakekomga115.shell.ReaderPreferences
import io.github.xjogger.fakekomga115.shell.ServerHttp
import io.github.xjogger.fakekomga115.shell.ServerOrigin

/**
 * Entry Activity for the zero-WebView, pure-monochrome e-ink edition.
 *
 * Wave S2-1 establishes the compilable bootstrap skeleton, TLS/cookie initialization,
 * monochrome theme root, settings route hook, and NativeReaderActivity handoff.
 * Wave S2-2 W2A fills in the complete native bookshelf, server onboarding, and detail flows.
 */
class EinkBookshelfActivity : AppCompatActivity() {
    private lateinit var bootstrapPrefs: AppBootstrapPrefs

    override fun onCreate(savedInstanceState: Bundle?) {
        ServerHttp.init(this)
        super.onCreate(savedInstanceState)
        bootstrapPrefs = AppBootstrapPrefs(this)
        val initialOrigin = bootstrapPrefs.remoteUrl()
        val initialPrefs = EinkShelfPrefs.load(this, initialOrigin)

        setContent {
            var shelfPrefs by remember { mutableStateOf(initialPrefs) }
            var showSettings by remember { mutableStateOf(false) }

            EinkMonoTheme(textScale = shelfPrefs.textScale) {
                if (showSettings) {
                    EinkSettingsScreen(
                        originUrl = initialOrigin,
                        username = shelfPrefs.pinnedUsername,
                        prefs = shelfPrefs,
                        onPrefsChange = { updated ->
                            shelfPrefs = updated
                            EinkShelfPrefs.save(this@EinkBookshelfActivity, updated, initialOrigin)
                        },
                        onBack = { showSettings = false },
                        onSwitchServer = { showSettings = false },
                        onLogout = {
                            runCatching { ServerOrigin.parse(initialOrigin) }
                                .getOrNull()
                                ?.let { PlatformCookieStore.clearOrigin(it) }
                            EinkShelfPrefs.clearPinnedIdentity(this@EinkBookshelfActivity, initialOrigin)
                            showSettings = false
                        },
                        onTriggerFullRefresh = {
                            window?.decorView?.let { EinkRefreshHelper.process.refresh(it) }
                        },
                        onClearCoverCache = {},
                    )
                } else {
                    Column(
                        modifier = Modifier
                            .fillMaxSize()
                            .background(Color.White)
                            .padding(20.dp),
                        verticalArrangement = Arrangement.spacedBy(12.dp),
                    ) {
                        Text(
                            text = "MangaAlpha 墨水屏",
                            style = MaterialTheme.typography.headlineSmall.copy(fontWeight = FontWeight.Bold),
                            color = Color.Black,
                        )
                        EinkDivider()
                        Text(
                            text = if (initialOrigin.isBlank()) "尚未配置服务器地址" else "服务器：$initialOrigin",
                            style = MaterialTheme.typography.bodyMedium,
                            color = Color.Black,
                            modifier = Modifier.fillMaxWidth(),
                        )
                        EinkMonoButton(
                            label = "设置",
                            onClick = { showSettings = true },
                        )
                    }
                }
            }
        }
    }

    internal fun openNativeReader(
        origin: ServerOrigin,
        seriesId: String,
        bookId: String,
        page: Int = 0,
        incognito: Boolean = false,
    ): Boolean {
        val session = ReaderPreferences.Session(origin, false)
        return NativeReaderActivity.launch(
            host = this,
            requestCode = REQUEST_NATIVE_READER,
            origin = origin.url,
            local = false,
            sessionKey = session.key,
            seriesId = seriesId,
            bookId = bookId,
            page = page,
            incognito = incognito,
            einkMode = true,
        )
    }

    companion object {
        internal const val REQUEST_NATIVE_READER = 4101
    }
}
