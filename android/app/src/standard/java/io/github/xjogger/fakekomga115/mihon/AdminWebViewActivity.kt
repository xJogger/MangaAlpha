// INVARIANT(§6.4, §6.12, §6.16)
// SPDX-License-Identifier: Apache-2.0
package io.github.xjogger.fakekomga115.mihon

import android.Manifest
import android.annotation.SuppressLint
import android.app.Activity
import android.content.ActivityNotFoundException
import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager
import android.graphics.Bitmap
import android.net.Uri
import android.os.Bundle
import android.view.ViewGroup
import android.webkit.CookieManager
import android.webkit.JavascriptInterface
import android.webkit.ServiceWorkerController
import android.webkit.WebChromeClient
import android.webkit.WebResourceError
import android.webkit.WebResourceRequest
import android.webkit.WebResourceResponse
import android.webkit.WebSettings
import android.webkit.WebView
import android.webkit.WebViewClient
import android.widget.Toast
import androidx.activity.OnBackPressedCallback
import androidx.activity.compose.setContent
import androidx.activity.result.contract.ActivityResultContracts
import androidx.appcompat.app.AppCompatActivity
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.LinearProgressIndicator
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Text
import androidx.compose.material3.TopAppBar
import androidx.compose.material3.TopAppBarDefaults
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.compose.ui.viewinterop.AndroidView
import io.github.xjogger.fakekomga115.i18n.AppLanguageRegistry
import io.github.xjogger.fakekomga115.i18n.AppStrings
import io.github.xjogger.fakekomga115.i18n.LocalAppLanguage
import io.github.xjogger.fakekomga115.shell.AppBootstrapPrefs
import io.github.xjogger.fakekomga115.shell.DiagnosticsLog
import io.github.xjogger.fakekomga115.shell.EndpointSession
import io.github.xjogger.fakekomga115.shell.OriginWebRequests
import io.github.xjogger.fakekomga115.shell.PlatformCookieStore
import io.github.xjogger.fakekomga115.shell.ServerHttp
import io.github.xjogger.fakekomga115.shell.ServerOrigin
import io.github.xjogger.fakekomga115.shell.WebViewDownloadBridge
import org.json.JSONObject
import java.util.Collections

/**
 * Zero-relogin embedded WebView shell (`2.2A`) for `/admin`, `/account`, and local `/setup`.
 *
 * Mirrors active native session cookies (including `fk115_mobile_guard` in local mode) into
 * Chromium `CookieManager`, syncs UI language & dark/light theme, routes same-origin traffic
 * through [OriginWebRequests] (preserving TOFU TLS pinning & 304->200 conversion), and exposes
 * [WebViewDownloadBridge] + SAF folder picking.
 */
class AdminWebViewActivity : AppCompatActivity() {
    private lateinit var bootstrap: AppBootstrapPrefs
    private lateinit var mihonPrefs: StandardMihonPrefs
    private var origin: ServerOrigin? = null
    private var isLocal: Boolean = false
    private var targetPath: String = PATH_ADMIN
    private var webView: WebView? = null
    private var webRequests: OriginWebRequests? = null
    private var downloadBridge: WebViewDownloadBridge? = null
    private var pageProgress by mutableIntStateOf(0)
    private var errorText by mutableStateOf<String?>(null)
    private var pageTitle by mutableStateOf("")
    private var pendingSafFolder: String? = null
    private var lastLoadedIsDark: Boolean = false
    private var mainFrameFinished: Boolean = false
    private var lastSyncedSignature: String? = null

    private val safFolderPicker = registerForActivityResult(ActivityResultContracts.OpenDocumentTree()) { uri ->
        if (!isLocal || uri == null) return@registerForActivityResult
        try {
            contentResolver.takePersistableUriPermission(uri, Intent.FLAG_GRANT_READ_URI_PERMISSION)
            mihonPrefs.addSafFolder(uri.toString())
            pendingSafFolder = uri.toString()
            dispatchPendingSafFolder()
        } catch (e: SecurityException) {
            DiagnosticsLog.append(this, "error", "android_saf", "admin_pick_folder", "SECURITY_EXCEPTION", "")
            Toast.makeText(this, MihonStrings.tr(MihonText.SAF_PERM_FAILED), Toast.LENGTH_LONG).show()
        }
    }

    private fun handleJsLanguageChange(rawCode: String?) {
        val normalized = AppLanguageRegistry.normalize(rawCode)
        runOnUiThread {
            if (!isSameOriginBridgeUrl(origin, webView?.url)) return@runOnUiThread
            if (normalized != bootstrap.uiLang() || normalized != AppStrings.currentLanguage()) {
                AppStrings.setLanguage(this@AdminWebViewActivity, normalized)
            }
        }
    }

    private inner class AdminJsBridge {
        @JavascriptInterface
        fun isLocalMode(): Boolean = isLocal

        @JavascriptInterface
        fun getAppLanguage(): String = bootstrap.uiLang()

        @JavascriptInterface
        fun setAppLanguage(rawCode: String?) {
            handleJsLanguageChange(rawCode)
        }

        @JavascriptInterface
        fun setSystemBarTheme(bgHex: String?, lightIcons: Boolean) {
            // Native Compose TopAppBar manages system bar colors cleanly.
        }
    }

    private inner class AdminDownloadJsBridge {
        @JavascriptInterface fun isApp(): Boolean = true
        @JavascriptInterface fun isEinkMode(): Boolean = false
        @JavascriptInterface fun getUiLang(): String = bootstrap.uiLang()
        @JavascriptInterface fun setUiLang(rawCode: String?) {
            handleJsLanguageChange(rawCode)
        }
        @JavascriptInterface fun downloadGet(pathOrUrl: String?, fallbackFilename: String?): Boolean =
            downloadBridge?.downloadGet(pathOrUrl.orEmpty(), fallbackFilename) == true
        @JavascriptInterface fun downloadPost(path: String?, jsonBody: String?, fallbackFilename: String?, userId: String?): Boolean =
            downloadBridge?.downloadPost(path.orEmpty(), jsonBody.orEmpty(), fallbackFilename, userId) == true
        @JavascriptInterface fun beginBlobDownload(filename: String?, mimeType: String?): String =
            downloadBridge?.beginBlobDownload(filename, mimeType).orEmpty()
        @JavascriptInterface fun appendBlobChunk(token: String?, base64Chunk: String?): Boolean =
            downloadBridge?.appendBlobChunk(token.orEmpty(), base64Chunk.orEmpty()) == true
        @JavascriptInterface fun finishBlobDownload(token: String?): Boolean =
            downloadBridge?.finishBlobDownload(token.orEmpty()) == true
        @JavascriptInterface fun abortBlobDownload(token: String?) {
            downloadBridge?.abortBlobDownload(token.orEmpty())
        }
    }

    @OptIn(ExperimentalMaterial3Api::class)
    override fun onCreate(savedInstanceState: Bundle?) {
        ServerHttp.init(this)
        super.onCreate(savedInstanceState)
        bootstrap = AppBootstrapPrefs(this)
        mihonPrefs = StandardMihonPrefs(this)
        AppStrings.init(this)

        val rawOrigin = intent.getStringExtra(EXTRA_ORIGIN).orEmpty().trim()
        isLocal = intent.getBooleanExtra(EXTRA_LOCAL, false)
        targetPath = resolveAllowedTargetPath(intent.getStringExtra(EXTRA_TARGET_PATH))
        val guardToken = intent.getStringExtra(EXTRA_GUARD_TOKEN)
        pendingSafFolder = intent.getStringExtra(EXTRA_PENDING_SAF_URI)?.trim()?.takeIf { isLocal && it.isNotEmpty() }
        pageTitle = intent.getStringExtra(EXTRA_TITLE).orEmpty().ifBlank { defaultTitleForPath(targetPath) }

        val parsedOrigin = runCatching { ServerOrigin.parse(rawOrigin) }.getOrNull()
        if (parsedOrigin == null) {
            Toast.makeText(this, MihonStrings.tr(MihonText.INVALID_SERVER_URL), Toast.LENGTH_SHORT).show()
            finish()
            return
        }
        origin = parsedOrigin
        syncCookiesToWebView(parsedOrigin.url, isLocal, guardToken)

        downloadBridge = WebViewDownloadBridge(
            context = this,
            requestStoragePermission = {
                runOnUiThread {
                    requestPermissions(
                        arrayOf(Manifest.permission.WRITE_EXTERNAL_STORAGE),
                        WebViewDownloadBridge.REQUEST_CODE_STORAGE_PERMISSION,
                    )
                }
            },
        ).also {
            it.updateSession(EndpointSession(parsedOrigin, isLocal), bootstrap.deviceId())
        }

        onBackPressedDispatcher.addCallback(
            this,
            object : OnBackPressedCallback(true) {
                override fun handleOnBackPressed() {
                    val wv = webView
                    if (wv != null && wv.canGoBack()) {
                        wv.goBack()
                    } else {
                        finish()
                    }
                }
            },
        )

        setContent {
            val settings by mihonPrefs.settingsFlow.collectAsState()
            MangaAlphaMihonTheme(
                themeMode = settings.themeMode,
                amoledPureBlack = settings.amoledPureBlack,
            ) {
                val isDark = LocalMihonDarkTheme.current
                val activeLang = LocalAppLanguage.current
                lastLoadedIsDark = isDark
                Scaffold(
                    topBar = {
                        TopAppBar(
                            title = {
                                Text(
                                    text = mtr(pageTitle),
                                    maxLines = 1,
                                    overflow = TextOverflow.Ellipsis,
                                )
                            },
                            navigationIcon = {
                                IconButton(onClick = { finish() }) {
                                    Icon(StandardMihonIcons.ArrowBack, contentDescription = mtr(MihonText.BACK))
                                }
                            },
                            actions = {
                                IconButton(onClick = {
                                    errorText = null
                                    webView?.reload()
                                }) {
                                    Icon(StandardMihonIcons.Refresh, contentDescription = mtr(MihonText.REFRESH))
                                }
                            },
                            colors = TopAppBarDefaults.topAppBarColors(
                                containerColor = MaterialTheme.colorScheme.surface,
                            ),
                        )
                    },
                ) { innerPadding ->
                    Column(
                        modifier = Modifier
                            .fillMaxSize()
                            .padding(innerPadding),
                    ) {
                        if (pageProgress in 1..99) {
                            LinearProgressIndicator(
                                progress = { pageProgress / 100f },
                                modifier = Modifier.fillMaxWidth(),
                            )
                        }
                        Box(modifier = Modifier.weight(1f).fillMaxWidth()) {
                            AndroidView(
                                factory = { ctx -> createConfiguredWebView(ctx, parsedOrigin, isDark) },
                                update = { view ->
                                    lastLoadedIsDark = isDark
                                    syncWebThemeAndLanguageIfReady(view, activeLang, isDark)
                                },
                                modifier = Modifier.fillMaxSize(),
                            )
                            errorText?.let { err ->
                                Box(
                                    modifier = Modifier.fillMaxSize().padding(24.dp),
                                    contentAlignment = Alignment.Center,
                                ) {
                                    Text(
                                        text = err,
                                        color = MaterialTheme.colorScheme.error,
                                        style = MaterialTheme.typography.bodyMedium,
                                    )
                                }
                            }
                        }
                    }
                }
            }
        }
    }

    @SuppressLint("SetJavaScriptEnabled")
    private fun createConfiguredWebView(ctx: Context, target: ServerOrigin, isDark: Boolean): WebView {
        runCatching {
            ServiceWorkerController.getInstance().serviceWorkerWebSettings.blockNetworkLoads = true
        }
        val view = WebView(ctx).apply {
            layoutParams = ViewGroup.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT,
                ViewGroup.LayoutParams.MATCH_PARENT,
            )
        }
        val ws = view.settings
        ws.javaScriptEnabled = true
        ws.domStorageEnabled = true
        ws.allowFileAccess = false
        ws.allowContentAccess = false
        ws.mixedContentMode = WebSettings.MIXED_CONTENT_NEVER_ALLOW
        val ua = (ws.userAgentString ?: "") +
            if (isLocal) " FK115Android/1 FK115AndroidLocal/1" else " FK115Android/1"
        ws.userAgentString = ua

        view.addJavascriptInterface(AdminJsBridge(), "FK115AndroidBridge")
        view.addJavascriptInterface(AdminDownloadJsBridge(), "MangaAlphaAndroid")
        runCatching {
            val cm = CookieManager.getInstance()
            cm.setAcceptCookie(true)
            cm.setAcceptThirdPartyCookies(view, false)
        }
        downloadBridge?.let { bridge ->
            view.setDownloadListener(bridge.createDownloadListener { externalUrl ->
                openExternal(Uri.parse(externalUrl))
            })
        }

        val requests = OriginWebRequests(
            this,
            target,
            isLocal,
            ua,
            bootstrap.deviceId(),
            object : OriginWebRequests.Navigation {
                override fun redirect(from: Uri, to: Uri) {
                    runOnUiThread {
                        if (webView !== view) return@runOnUiThread
                        if (target.contains(to)) {
                            loadSameOrigin(view, to.toString())
                        } else {
                            openExternal(to)
                        }
                    }
                }

                override fun failed(url: Uri, code: String) {
                    runOnUiThread {
                        if (webView === view) errorText = MihonStrings.trf(MihonText.PAGE_LOAD_FAILED, code)
                    }
                }
            },
        )
        webRequests = requests
        webView = view

        view.webViewClient = object : WebViewClient() {
            override fun shouldOverrideUrlLoading(current: WebView, request: WebResourceRequest): Boolean {
                val uri = request.url
                if (!request.isForMainFrame) return !target.contains(uri)
                if (!target.contains(uri)) {
                    openExternal(uri)
                    return true
                }
                if (isLocal && uri.path == "/__android/pick-folder" && request.hasGesture()) {
                    runCatching { safFolderPicker.launch(null) }
                    return true
                }
                return false
            }

            override fun shouldInterceptRequest(current: WebView, request: WebResourceRequest): WebResourceResponse? =
                requests.intercept(request)

            override fun onPageStarted(current: WebView, url: String, favicon: Bitmap?) {
                if (!target.contains(url)) {
                    current.stopLoading()
                    openExternal(Uri.parse(url))
                    return
                }
                mainFrameFinished = false
                lastSyncedSignature = null
                errorText = null
                downloadBridge?.onMainFramePageStarted(url)
            }

            override fun doUpdateVisitedHistory(current: WebView, url: String, isReload: Boolean) {
                if (!target.contains(url)) return
                downloadBridge?.updateCurrentPageUrl(url)
                PlatformCookieStore.reconcileWithCookieManager(target.url)
            }

            override fun onPageFinished(current: WebView, url: String) {
                if (!target.contains(url)) return
                mainFrameFinished = true
                lastSyncedSignature = null
                downloadBridge?.updateCurrentPageUrl(url)
                PlatformCookieStore.reconcileWithCookieManager(target.url)
                syncWebThemeAndLanguageIfReady(current, AppStrings.currentLanguage(), lastLoadedIsDark)
                dispatchPendingSafFolder()
            }

            override fun onReceivedError(current: WebView, request: WebResourceRequest, error: WebResourceError) {
                if (request.isForMainFrame) {
                    errorText = MihonStrings.trf(MihonText.PAGE_LOAD_FAILED, error.errorCode.toString())
                }
            }
        }
        view.webChromeClient = object : WebChromeClient() {
            override fun onProgressChanged(current: WebView?, newProgress: Int) {
                pageProgress = newProgress
            }
        }

        loadSameOrigin(view, target.url + targetPath)
        return view
    }

    private fun loadSameOrigin(view: WebView, url: String) {
        downloadBridge?.updateCurrentPageUrl(url)
        view.loadUrl(url, Collections.singletonMap(ServerHttp.DEVICE_ID_HEADER, bootstrap.deviceId()))
    }

    private fun syncWebThemeAndLanguageIfReady(view: WebView, lang: String, isDark: Boolean) {
        if (!mainFrameFinished) return
        if (!isSameOriginBridgeUrl(origin, view.url)) return
        val signature = "${AppLanguageRegistry.normalize(lang)}|$isDark"
        if (signature == lastSyncedSignature) return
        lastSyncedSignature = signature
        view.evaluateJavascript(buildThemeAndLanguageSyncScript(lang, isDark), null)
    }

    private fun dispatchPendingSafFolder() {
        val folder = pendingSafFolder ?: return
        val wv = webView ?: return
        if (!isSameOriginBridgeUrl(origin, wv.url)) return
        pendingSafFolder = null
        wv.evaluateJavascript(buildPendingSafDispatchScript(folder), null)
    }

    private fun openExternal(uri: Uri) {
        if (!ServerOrigin.isHttp(uri)) return
        try {
            startActivity(Intent(Intent.ACTION_VIEW, uri))
        } catch (_: ActivityNotFoundException) {}
    }

    override fun onPause() {
        origin?.let { orig ->
            PlatformCookieStore.reconcileWithCookieManager(orig.url)
            if (!isLocal) OriginWebRequests.syncRemoteCacheOwner(this, orig, false)
        }
        super.onPause()
    }

    override fun onRequestPermissionsResult(requestCode: Int, permissions: Array<out String>, grantResults: IntArray) {
        super.onRequestPermissionsResult(requestCode, permissions, grantResults)
        if (requestCode == WebViewDownloadBridge.REQUEST_CODE_STORAGE_PERMISSION) {
            val granted = grantResults.isNotEmpty() && grantResults[0] == PackageManager.PERMISSION_GRANTED
            downloadBridge?.onStoragePermissionResult(granted)
        }
    }

    override fun onDestroy() {
        origin?.let { orig ->
            PlatformCookieStore.reconcileWithCookieManager(orig.url)
            if (!isLocal) OriginWebRequests.syncRemoteCacheOwner(this, orig, false)
        }
        webRequests?.close()
        webRequests = null
        downloadBridge?.cleanup()
        downloadBridge = null
        webView?.let { wv ->
            (wv.parent as? ViewGroup)?.removeView(wv)
            wv.stopLoading()
            wv.destroy()
        }
        webView = null
        super.onDestroy()
    }

    companion object {
        const val PATH_ADMIN = "/admin"
        const val PATH_ACCOUNT = "/account"
        const val PATH_SETUP = "/setup"
        const val EXTRA_ORIGIN = "admin_origin"
        const val EXTRA_LOCAL = "admin_local"
        const val EXTRA_TARGET_PATH = "admin_target_path"
        const val EXTRA_TITLE = "admin_title"
        const val EXTRA_GUARD_TOKEN = "admin_guard_token"
        const val EXTRA_PENDING_SAF_URI = "admin_pending_saf_uri"

        fun createIntent(
            context: Context,
            origin: ServerOrigin,
            isLocal: Boolean,
            targetPath: String,
            title: String = "",
            guardToken: String? = null,
            pendingSafUri: String? = null,
        ): Intent {
            val safePath = resolveAllowedTargetPath(targetPath)
            return Intent(context, AdminWebViewActivity::class.java)
                .putExtra(EXTRA_ORIGIN, origin.url)
                .putExtra(EXTRA_LOCAL, isLocal)
                .putExtra(EXTRA_TARGET_PATH, safePath)
                .putExtra(EXTRA_TITLE, title.ifBlank { defaultTitleForPath(safePath) })
                .apply {
                    if (!guardToken.isNullOrBlank()) putExtra(EXTRA_GUARD_TOKEN, guardToken)
                    if (isLocal && !pendingSafUri.isNullOrBlank()) putExtra(EXTRA_PENDING_SAF_URI, pendingSafUri.trim())
                }
        }

        fun isSameOriginBridgeUrl(origin: ServerOrigin?, currentUrl: String?): Boolean =
            origin != null && !currentUrl.isNullOrBlank() && origin.contains(currentUrl)

        /**
         * Pure ES5 script dispatching `fk115-folder` into the `/admin` create-library modal,
         * opening `#lib-create-open-btn` and switching `#nl-provider` to `local` when needed.
         */
        fun buildPendingSafDispatchScript(folderUri: String): String {
            val qFolder = JSONObject.quote(folderUri)
            return "(function(f){try{" +
                "var opened=false,tries=0;" +
                "function apply(){" +
                "var inp=document.getElementById('nl-local-path');" +
                "if(inp){" +
                "var sel=document.getElementById('nl-provider');" +
                "if(sel&&sel.value!=='local'){sel.value='local';if(typeof sel.onchange==='function'){sel.onchange();}}" +
                "window.dispatchEvent(new CustomEvent('fk115-folder',{detail:f}));" +
                "return true;}" +
                "if(!opened){var btn=document.getElementById('lib-create-open-btn');if(btn){opened=true;btn.click();}}" +
                "return false;}" +
                "if(!apply()){var t=window.setInterval(function(){tries+=1;if(apply()||tries>=40){window.clearInterval(t);}},150);}" +
                "}catch(e){}})($qFolder);"
        }

        fun resolveAllowedTargetPath(rawPath: String?): String {
            val trimmed = rawPath?.trim().orEmpty()
            if (trimmed.isEmpty() || !trimmed.startsWith("/") || trimmed.startsWith("//") || trimmed.contains("..")) {
                return PATH_ADMIN
            }
            val clean = trimmed.substringBefore('?').substringBefore('#')
            val allowed = clean == PATH_ADMIN || clean.startsWith("$PATH_ADMIN/") ||
                clean == PATH_ACCOUNT || clean.startsWith("$PATH_ACCOUNT/") ||
                clean == PATH_SETUP
            return if (allowed) trimmed else PATH_ADMIN
        }

        fun defaultTitleForPath(path: String): String = when {
            path.startsWith(PATH_ACCOUNT) -> MihonText.ACCOUNT_KOBO_SETTINGS.zh
            path.startsWith(PATH_SETUP) -> MihonText.SETUP_ADMIN_TITLE.zh
            else -> MihonText.SERVER_ADMIN_PANEL.zh
        }

        /**
         * Syncs persisted [PlatformCookieStore] cookies (and local `fk115_mobile_guard`) into
         * Chromium [CookieManager] so `/admin` and `/account` open with zero second login.
         */
        fun syncCookiesToWebView(originUrl: String, isLocal: Boolean, guardToken: String? = null) {
            if (originUrl.isBlank()) return
            if (isLocal && !guardToken.isNullOrBlank()) {
                val guardCookie = "${ServerHttp.GUARD}=$guardToken; Path=/; HttpOnly; SameSite=Lax"
                PlatformCookieStore.setCookie(originUrl, guardCookie)
            }
            val cm = runCatching { CookieManager.getInstance() }.getOrNull() ?: return
            val merged = PlatformCookieStore.getCookieHeader(originUrl).orEmpty()
            if (merged.isNotEmpty()) {
                val secure = originUrl.startsWith("https://", ignoreCase = true)
                for (pair in merged.split(';')) {
                    val trimmed = pair.trim()
                    val eq = trimmed.indexOf('=')
                    if (eq <= 0) continue
                    val name = trimmed.substring(0, eq).trim()
                    if (!isLocal && name == ServerHttp.GUARD) continue
                    val sb = StringBuilder(trimmed).append("; Path=/")
                    if (secure) sb.append("; Secure")
                    runCatching { cm.setCookie(originUrl, sb.toString()) }
                }
                runCatching { cm.flush() }
            }
        }

        /** Pure ES5 script syncing language (`fk115_ui_lang`) and theme (`fk115_theme_mode`). */
        fun buildThemeAndLanguageSyncScript(rawLang: String, isDark: Boolean): String {
            val lang = AppLanguageRegistry.normalize(rawLang)
            val theme = if (isDark) "dark" else "light"
            val qLang = JSONObject.quote(lang)
            val qTheme = JSONObject.quote(theme)
            return "(function(l,t){try{" +
                "try{window.localStorage.setItem('fk115_ui_lang',l);}catch(e){}" +
                "try{window.localStorage.setItem('fk115_theme_mode',t);}catch(e){}" +
                "var d=document.documentElement;" +
                "if(d){d.setAttribute('data-theme',t);d.lang=l;}" +
                "if(typeof window.__MA_SET_LANG__==='function'){window.__MA_SET_LANG__(l,{fromNative:true});}" +
                "}catch(e){}})($qLang,$qTheme);"
        }
    }
}
