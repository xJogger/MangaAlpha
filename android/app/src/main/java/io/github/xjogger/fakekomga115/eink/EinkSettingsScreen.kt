// INVARIANT(§6.8, §6.12)

package io.github.xjogger.fakekomga115.eink

import android.app.Activity
import android.content.Context
import android.content.ContextWrapper
import android.os.SystemClock
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.layout.SubcomposeLayout
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.clearAndSetSemantics
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.Constraints
import androidx.compose.ui.unit.Dp
import androidx.compose.ui.unit.dp
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.LifecycleEventObserver
import androidx.lifecycle.compose.LocalLifecycleOwner
import io.github.xjogger.fakekomga115.BuildConfig
import io.github.xjogger.fakekomga115.i18n.AppLanguageRegistry
import io.github.xjogger.fakekomga115.i18n.AppStrings
import io.github.xjogger.fakekomga115.i18n.LocalAppLanguage
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadCapabilities
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadConfig
import io.github.xjogger.fakekomga115.reader.ui.EinkOffloadSettingsPanel
import io.github.xjogger.fakekomga115.reader.ui.EinkRefreshHelper
import io.github.xjogger.fakekomga115.shell.AppBootstrapPrefs
import io.github.xjogger.fakekomga115.shell.CellularNetworkGuard
import io.github.xjogger.fakekomga115.shell.DiagnosticsLog
import io.github.xjogger.fakekomga115.shell.EinkDeviceProbe
import io.github.xjogger.fakekomga115.shell.ReaderPreferences
import io.github.xjogger.fakekomga115.shell.ServerOrigin
import io.github.xjogger.fakekomga115.shell.TofuCertStore
import io.github.xjogger.fakekomga115.updater.AutoUpdateChecker
import io.github.xjogger.fakekomga115.updater.GitHubApkUpdater
import io.github.xjogger.fakekomga115.updater.UpdateInstaller
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import java.io.File
import java.io.IOException
import java.util.Locale

private enum class EinkSettingsPage(val shortLabel: String, val fullTitle: String) {
    ACCOUNT("账户", "账户与服务器"),
    DISPLAY("显示", "显示与操控"),
    OFFLOAD("卸载", "服务端实时算力卸载"),
    HARDWARE("硬件", "墨水屏硬件与免 ADB 探测"),
    UPDATE("更新", "专版应用自更新"),
}

private val AUTO_FULL_REFRESH_OPTIONS = listOf(
    0 to "关闭",
    3 to "每 3 页",
    5 to "每 5 页",
    10 to "每 10 页",
)

private const val CERTS_PER_DIALOG_PAGE = 2

private data class EinkDialogNotice(
    val title: String,
    val message: String,
)

private data class PendingInstallerChooser(
    val apkFile: File,
    val plan: UpdateInstaller.RoutePlan,
)

/**
 * Pure monochrome (#000000 / #FFFFFF), zero-scroll, zero-animation paged settings screen
 * designed for 6-inch 600x800+ e-ink devices down to API 23 (Android 6.0).
 *
 * Preserves the exact 9-parameter signature established in Wave S2-1.
 */
@Composable
internal fun EinkSettingsScreen(
    originUrl: String = "",
    username: String = "",
    prefs: EinkShelfPrefs = EinkShelfPrefs(),
    onPrefsChange: (EinkShelfPrefs) -> Unit = {},
    onBack: () -> Unit = {},
    onSwitchServer: () -> Unit = {},
    onLogout: () -> Unit = {},
    onTriggerFullRefresh: () -> Unit = {},
    onClearCoverCache: () -> Unit = {},
    offloadCapabilities: EinkOffloadCapabilities? = null,
    offloadConfig: EinkOffloadConfig = prefs.offloadConfig,
    onOffloadConfigChange: ((EinkOffloadConfig) -> Unit)? = null,
    isLocalMode: Boolean = false,
    onSwitchToStandardMode: () -> Unit = {},
    onOpenPhoneSettings: () -> Unit = {},
) {
    val colors = MaterialTheme.colorScheme
    val context = LocalContext.current
    val appContext = remember(context) { context.applicationContext ?: context }
    val activity = remember(context) { context.findActivity() }
    val lifecycleOwner = LocalLifecycleOwner.current
    val scope = rememberCoroutineScope()
    val pages = EinkSettingsPage.entries

    var currentPageIdx by remember { mutableIntStateOf(0) }
    var dialogNotice by remember { mutableStateOf<EinkDialogNotice?>(null) }

    // Page 0: TOFU pinned certificates state
    var pinnedCerts by remember { mutableStateOf(TofuCertStore.listPinned()) }
    var showCertDialog by remember { mutableStateOf(false) }
    var certDialogPage by remember { mutableIntStateOf(0) }

    // Page 1: Display & controls feedback
    var cacheClearedHint by remember { mutableStateOf(false) }

    // Page 2: Hardware refresh & no-ADB probe state
    var refreshStrategy by remember { mutableStateOf(EinkRefreshHelper.process.currentStrategy()) }
    var hasBaseline by remember { mutableStateOf(EinkDeviceProbe.hasBaseline()) }
    var probeBusy by remember { mutableStateOf(false) }
    var probeStatusLine by remember { mutableStateOf("") }

    // Page 3: Dedicated e-ink APK updater state
    val installedVersion = remember(appContext) {
        GitHubApkUpdater.currentVersion(appContext).ifBlank { BuildConfig.VERSION_NAME }
    }
    val cachedRelease = remember(appContext, installedVersion) {
        AutoUpdateChecker.getCachedAvailableRelease(appContext, true)
    }
    var updateBusy by remember { mutableStateOf(false) }
    var updateRelease by remember { mutableStateOf<GitHubApkUpdater.Release?>(cachedRelease) }
    var updateHasNew by remember { mutableStateOf(cachedRelease != null) }
    var updateStatusText by remember(installedVersion, cachedRelease) {
        val initialText = if (cachedRelease != null) {
            val sizePart = if (cachedRelease.apkSize > 0L) {
                " · ${formatByteSize(cachedRelease.apkSize)}"
            } else {
                ""
            }
            "当前版本：v${installedVersion.removePrefix("v")}\n发现新版本 ${cachedRelease.version}$sizePart（自动校验 SHA256SUMS）"
        } else {
            "当前版本：v${installedVersion.removePrefix("v")}（${BuildConfig.UPDATER_APK_ASSET}）"
        }
        mutableStateOf(initialText)
    }
    var updateProgressText by remember { mutableStateOf("") }
    var showNotesDialog by remember { mutableStateOf(false) }
    var showMeteredConfirmDialog by remember { mutableStateOf(false) }
    var permissionPromptMessage by remember { mutableStateOf<String?>(null) }
    var pendingChooser by remember { mutableStateOf<PendingInstallerChooser?>(null) }
    var pendingInstallApk by remember { mutableStateOf<File?>(null) }

    LaunchedEffect(appContext) {
        withContext(Dispatchers.IO) {
            runCatching { UpdateInstaller.cleanupStaleApks(appContext, null) }
        }
    }

    // Protect the downloaded APK from cleanupStaleApks while the external/system installer reads it.
    fun installWithSystemSession(apkFile: File) {
        UpdateInstaller.markProtectedApk(appContext, apkFile)
        if (!UpdateInstaller.canInstallPackages(context)) {
            permissionPromptMessage = "请先授予「允许安装未知应用」权限，授权后再次点击安装即可继续。"
            return
        }
        updateBusy = true
        updateProgressText = "正在提交系统安装会话…"
        scope.launch {
            val error = withContext(Dispatchers.IO) {
                try {
                    UpdateInstaller.installApk(appContext, apkFile)
                    null
                } catch (e: Exception) {
                    val sanitized = DiagnosticsLog.sanitize(e.message)
                    DiagnosticsLog.append(
                        appContext,
                        "error",
                        "android_update",
                        "eink_commit_session",
                        e.javaClass.simpleName,
                        sanitized,
                    )
                    sanitized.ifBlank { e.javaClass.simpleName }
                }
            }
            updateBusy = false
            if (error != null) {
                updateProgressText = "启动系统安装失败：$error"
                dialogNotice = EinkDialogNotice("安装失败", "无法启动系统安装会话：$error")
            } else {
                updateProgressText = "已提交系统安装器，请按系统弹窗确认覆盖安装。"
            }
        }
    }

    // Mark APK protected against cleanupStaleApks and defer install until ON_RESUME if backgrounded.
    fun deferInstallUntilForeground(apkFile: File) {
        UpdateInstaller.markProtectedApk(appContext, apkFile)
        pendingInstallApk = apkFile
        updateProgressText = "更新包已就绪，回到前台自动继续安装"
    }

    fun launchDownloadedApk(apkFile: File) {
        if (!apkFile.isFile) {
            dialogNotice = EinkDialogNotice("安装失败", "未找到已下载的安装包文件，请重新下载。")
            return
        }
        if (!lifecycleOwner.lifecycle.currentState.isAtLeast(Lifecycle.State.RESUMED)) {
            deferInstallUntilForeground(apkFile)
            return
        }
        UpdateInstaller.markProtectedApk(appContext, apkFile)
        val plan = UpdateInstaller.resolveRoute(context, apkFile)
        when (plan.action) {
            UpdateInstaller.RouteAction.DIRECT_THIRD_PARTY -> {
                val target = plan.defaultThirdParty
                if (activity != null && target != null &&
                    UpdateInstaller.launchExplicitInstaller(activity, plan.viewIntent, plan.contentUri, target.component)
                ) {
                    updateProgressText = "已调用外部安装器：${UpdateInstaller.formatCandidateChoiceLabel(target, false)}"
                } else {
                    installWithSystemSession(apkFile)
                }
            }
            UpdateInstaller.RouteAction.CHOOSE_INSTALLER -> {
                if (plan.thirdPartyCandidates.isNotEmpty()) {
                    pendingChooser = PendingInstallerChooser(apkFile, plan)
                } else {
                    installWithSystemSession(apkFile)
                }
            }
            UpdateInstaller.RouteAction.SYSTEM_SESSION -> {
                installWithSystemSession(apkFile)
            }
        }
    }

    // Resume deferred pendingInstallApk flow on ON_RESUME once the activity returns to foreground.
    DisposableEffect(lifecycleOwner) {
        val observer = LifecycleEventObserver { _, event ->
            if (event == Lifecycle.Event.ON_RESUME) {
                val apk = pendingInstallApk
                if (apk != null) {
                    pendingInstallApk = null
                    updateProgressText = "SHA-256 校验通过，正在调起安装器…"
                    launchDownloadedApk(apk)
                }
            }
        }
        lifecycleOwner.lifecycle.addObserver(observer)
        onDispose {
            lifecycleOwner.lifecycle.removeObserver(observer)
        }
    }

    fun startUpdateDownload(meteredApproved: Boolean) {
        val release = updateRelease ?: return
        if (updateBusy || !updateHasNew || release.apk == null || release.checksums == null) return

        if (!UpdateInstaller.shouldSkipUnknownSourcesPrecheck(context) &&
            !UpdateInstaller.canInstallPackages(context)
        ) {
            permissionPromptMessage = "首次从应用内更新需开启「允许安装未知应用」权限，授权后返回重新点击即可下载。"
            return
        }

        if (!meteredApproved && CellularNetworkGuard.isMetered(context)) {
            showMeteredConfirmDialog = true
            return
        }

        pendingInstallApk = null
        updateBusy = true
        updateProgressText = "正在校验 SHA256SUMS 并准备下载 ${release.version}…"
        scope.launch {
            var lastUiUpdateMs = 0L
            var lastReportedPct = -1
            val outcome = withContext(Dispatchers.IO) {
                try {
                    if (!meteredApproved && CellularNetworkGuard.isMetered(appContext)) {
                        throw IOException("网络已切换为计费网络，请重新确认下载")
                    }
                    val downloadedFile = GitHubApkUpdater.download(appContext, release) { done, total ->
                        val now = SystemClock.elapsedRealtime()
                        val pct = if (total > 0L) {
                            ((done * 100L) / total).toInt().coerceIn(0, 100)
                        } else {
                            -1
                        }
                        val shouldUpdate = pct == 100 ||
                            (pct >= 0 && pct - lastReportedPct >= 5) ||
                            (now - lastUiUpdateMs >= 500L)
                        if (shouldUpdate) {
                            lastUiUpdateMs = now
                            if (pct >= 0) lastReportedPct = pct
                            val text = if (total > 0L) {
                                "正在下载：${formatByteSize(done)} / ${formatByteSize(total)} ($pct%)"
                            } else {
                                "正在下载：已接收 ${formatByteSize(done)}"
                            }
                            scope.launch {
                                updateProgressText = text
                            }
                        }
                    }
                    Result.success(downloadedFile)
                } catch (e: Exception) {
                    val msg = if (e is IOException) {
                        DiagnosticsLog.sanitize(e.message).ifBlank { "下载或 SHA-256 校验失败" }
                    } else {
                        "无法获取 GitHub 安装包（${e.javaClass.simpleName}）"
                    }
                    Result.failure(IOException(msg, e))
                }
            }
            updateBusy = false
            outcome.onSuccess { apkFile ->
                if (!lifecycleOwner.lifecycle.currentState.isAtLeast(Lifecycle.State.RESUMED)) {
                    deferInstallUntilForeground(apkFile)
                } else {
                    updateProgressText = "SHA-256 校验通过，正在调起安装器…"
                    launchDownloadedApk(apkFile)
                }
            }.onFailure { err ->
                val reason = err.message ?: "下载或校验失败"
                updateProgressText = "更新失败：$reason"
                dialogNotice = EinkDialogNotice("下载更新失败", reason)
            }
        }
    }

    Column(
        modifier = Modifier
            .fillMaxSize()
            .background(colors.background)
            .padding(horizontal = 14.dp, vertical = 12.dp),
        verticalArrangement = Arrangement.spacedBy(8.dp),
    ) {
        // Top header
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.SpaceBetween,
        ) {
            Text(
                text = "墨水屏设置",
                style = MaterialTheme.typography.titleLarge.copy(fontWeight = FontWeight.Bold),
                color = colors.onBackground,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )
            EinkMonoButton(label = "返回", onClick = onBack)
        }

        // 5 segmented monochrome tabs (zero scroll)
        Row(
            modifier = Modifier.fillMaxWidth(),
            horizontalArrangement = Arrangement.spacedBy(6.dp),
        ) {
            for (idx in pages.indices) {
                val page = pages[idx]
                EinkMonoChip(
                    label = page.shortLabel,
                    selected = currentPageIdx == idx,
                    onClick = { currentPageIdx = idx },
                    modifier = Modifier.weight(1f),
                )
            }
        }

        EinkDivider(thickness = 2.dp)

        // Current page content area (fixed non-scrolling page body)
        Column(
            modifier = Modifier
                .fillMaxWidth()
                .weight(1f),
            verticalArrangement = Arrangement.spacedBy(if (FlavorEinkHostBridge.SUPPORTS_STANDARD_MODE_SWITCH) 6.dp else 8.dp),
        ) {
            val activePage = pages[currentPageIdx]
            Text(
                text = activePage.fullTitle,
                style = MaterialTheme.typography.titleMedium.copy(fontWeight = FontWeight.Bold),
                color = colors.onBackground,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )

            when (activePage) {
                EinkSettingsPage.ACCOUNT -> {
                    val normalizedCurrentOrigin = remember(originUrl) { TofuCertStore.normalizeOrigin(originUrl) }
                    val currentPinnedHash = if (normalizedCurrentOrigin != null) {
                        pinnedCerts[normalizedCurrentOrigin]
                    } else {
                        null
                    }
                    val serverLabel = when {
                        isLocalMode && originUrl.isNotBlank() ->
                            "本机内嵌服务端（${originUrl.removePrefix("http://")}）"
                        isLocalMode -> "本机内嵌服务端"
                        originUrl.isNotBlank() -> originUrl
                        else -> "尚未配置服务器"
                    }
                    val editionTag = if (BuildConfig.IS_EINK_EDITION) "独立墨水屏专版" else "标准版内嵌电纸书模式"
                    val accountSpacing = if (FlavorEinkHostBridge.SUPPORTS_STANDARD_MODE_SWITCH) 6.dp else 8.dp
                    val accountBlocks = buildList<@Composable () -> Unit> {
                        add {
                            EinkInfoBox {
                                EinkKeyValueRow(
                                    label = "服务器",
                                    value = serverLabel,
                                )
                                EinkDivider()
                                EinkKeyValueRow(
                                    label = "当前账号",
                                    value = username.ifBlank { "尚未登录" },
                                )
                                EinkDivider()
                                EinkKeyValueRow(
                                    label = "当前版本",
                                    value = "v${installedVersion.removePrefix("v")} · $editionTag",
                                )
                            }
                        }

                        if (!isLocalMode) {
                            add {
                                EinkInfoBox {
                                    Text(
                                        text = "已钉扎自签证书（TOFU）",
                                        style = MaterialTheme.typography.labelLarge.copy(fontWeight = FontWeight.Bold),
                                        color = colors.onSurface,
                                    )
                                    val certSummary = when {
                                        pinnedCerts.isEmpty() -> "当前无已钉扎的自签证书指纹。"
                                        currentPinnedHash != null ->
                                            "当前服务器已钉扎（共 ${pinnedCerts.size} 条）：${abbreviateFingerprint(currentPinnedHash)}"
                                        else -> "已钉扎 ${pinnedCerts.size} 个服务器的自签证书指纹。"
                                    }
                                    Text(
                                        text = certSummary,
                                        style = MaterialTheme.typography.bodySmall,
                                        color = colors.onSurface,
                                        maxLines = 2,
                                        overflow = TextOverflow.Ellipsis,
                                    )
                                    if (pinnedCerts.isNotEmpty()) {
                                        Row(
                                            modifier = Modifier.fillMaxWidth(),
                                            horizontalArrangement = Arrangement.spacedBy(8.dp),
                                        ) {
                                            EinkMonoButton(
                                                label = "管理证书 (${pinnedCerts.size})",
                                                onClick = {
                                                    certDialogPage = 0
                                                    showCertDialog = true
                                                },
                                                modifier = Modifier.weight(1f),
                                            )
                                            if (normalizedCurrentOrigin != null && currentPinnedHash != null) {
                                                EinkMonoButton(
                                                    label = "撤销当前信任",
                                                    onClick = {
                                                        TofuCertStore.unpin(normalizedCurrentOrigin)
                                                        pinnedCerts = TofuCertStore.listPinned()
                                                        dialogNotice = EinkDialogNotice(
                                                            title = "已撤销证书信任",
                                                            message = "已移除 $normalizedCurrentOrigin 的自签证书指纹，下次连接将重新校验。",
                                                        )
                                                    },
                                                    modifier = Modifier.weight(1f),
                                                )
                                            }
                                        }
                                    }
                                }
                            }

                            add {
                                Row(
                                    modifier = Modifier.fillMaxWidth(),
                                    horizontalArrangement = Arrangement.spacedBy(8.dp),
                                ) {
                                    EinkMonoButton(
                                        label = "切换服务器",
                                        onClick = onSwitchServer,
                                        modifier = Modifier.weight(1f),
                                    )
                                    EinkMonoButton(
                                        label = "退出登录",
                                        onClick = onLogout,
                                        modifier = Modifier.weight(1f),
                                    )
                                }
                            }
                        }

                        if (FlavorEinkHostBridge.SUPPORTS_STANDARD_MODE_SWITCH) {
                            add {
                                Row(
                                    modifier = Modifier.fillMaxWidth(),
                                    horizontalArrangement = Arrangement.spacedBy(8.dp),
                                ) {
                                    EinkMonoButton(
                                        label = "返回标准彩色模式",
                                        onClick = onSwitchToStandardMode,
                                        filled = true,
                                        modifier = Modifier.weight(1f),
                                    )
                                    EinkMonoButton(
                                        label = "打开手机端设置",
                                        onClick = onOpenPhoneSettings,
                                        modifier = Modifier.weight(1f),
                                    )
                                }
                            }
                        }
                    }

                    EinkPagedBlockColumn(
                        blocks = accountBlocks,
                        pageIndicatorPrefix = "账户",
                        spacing = accountSpacing,
                        modifier = Modifier
                            .fillMaxWidth()
                            .weight(1f),
                    )
                }

                EinkSettingsPage.DISPLAY -> {
                    val displaySpacing = if (FlavorEinkHostBridge.SUPPORTS_STANDARD_MODE_SWITCH) 6.dp else 8.dp
                    val displayBlocks = buildList<@Composable () -> Unit> {
                        // D-1: UI Theme (pure black & white dark mode)
                        add {
                            EinkToggleRow(
                                label = "黑夜模式（纯黑底白字）",
                                subtitle = "仅改变界面底色与文字，漫画画面是否反色由阅读器内独立控制",
                                checked = prefs.darkMode,
                                onToggle = { onPrefsChange(prefs.copy(darkMode = !prefs.darkMode)) },
                            )
                        }
                        // D-6: Grid density
                        add {
                            Column(
                                modifier = Modifier.fillMaxWidth(),
                                verticalArrangement = Arrangement.spacedBy(4.dp),
                            ) {
                                EinkSettingSectionLabel("书架网格密度")
                                Row(
                                    modifier = Modifier.fillMaxWidth(),
                                    horizontalArrangement = Arrangement.spacedBy(6.dp),
                                ) {
                                    for (density in EinkGridDensity.entries) {
                                        EinkMonoChip(
                                            label = density.label,
                                            selected = prefs.gridDensity == density,
                                            onClick = { onPrefsChange(prefs.copy(gridDensity = density)) },
                                            modifier = Modifier.weight(1f),
                                        )
                                    }
                                }
                            }
                        }
                        // D-7: Text scale
                        add {
                            Column(
                                modifier = Modifier.fillMaxWidth(),
                                verticalArrangement = Arrangement.spacedBy(4.dp),
                            ) {
                                EinkSettingSectionLabel("界面字号缩放")
                                Row(
                                    modifier = Modifier.fillMaxWidth(),
                                    horizontalArrangement = Arrangement.spacedBy(6.dp),
                                ) {
                                    for (scale in EinkTextScale.entries) {
                                        EinkMonoChip(
                                            label = scale.label,
                                            selected = prefs.textScale == scale,
                                            onClick = { onPrefsChange(prefs.copy(textScale = scale)) },
                                            modifier = Modifier.weight(1f),
                                        )
                                    }
                                }
                            }
                        }
                        // D-8: Shelf auto full refresh interval
                        add {
                            Column(
                                modifier = Modifier.fillMaxWidth(),
                                verticalArrangement = Arrangement.spacedBy(4.dp),
                            ) {
                                EinkSettingSectionLabel("书架自动全刷间隔")
                                Row(
                                    modifier = Modifier.fillMaxWidth(),
                                    horizontalArrangement = Arrangement.spacedBy(6.dp),
                                ) {
                                    for ((pagesInterval, label) in AUTO_FULL_REFRESH_OPTIONS) {
                                        EinkMonoChip(
                                            label = label,
                                            selected = prefs.autoFullRefreshEveryPages == pagesInterval,
                                            onClick = { onPrefsChange(prefs.copy(autoFullRefreshEveryPages = pagesInterval)) },
                                            modifier = Modifier.weight(1f),
                                        )
                                    }
                                }
                            }
                        }
                        // D-9: Clear local cover cache
                        add {
                            Row(
                                modifier = Modifier.fillMaxWidth(),
                                verticalAlignment = Alignment.CenterVertically,
                                horizontalArrangement = Arrangement.spacedBy(10.dp),
                            ) {
                                EinkMonoButton(
                                    label = "清理本地封面缓存",
                                    onClick = {
                                        onClearCoverCache()
                                        cacheClearedHint = true
                                    },
                                )
                                if (cacheClearedHint) {
                                    Text(
                                        text = "已清理封面缓存",
                                        style = MaterialTheme.typography.bodySmall.copy(fontWeight = FontWeight.Bold),
                                        color = colors.onBackground,
                                    )
                                }
                            }
                        }
                        // D-10: Pluggable UI language selector driven by AppLanguageRegistry
                        add {
                            val activeLang = LocalAppLanguage.current
                            val locales = AppLanguageRegistry.supportedLocales()
                            Column(
                                modifier = Modifier.fillMaxWidth(),
                                verticalArrangement = Arrangement.spacedBy(4.dp),
                            ) {
                                EinkSettingSectionLabel("语言 / Language")
                                for (rowLocales in locales.chunked(3)) {
                                    Row(
                                        modifier = Modifier.fillMaxWidth(),
                                        horizontalArrangement = Arrangement.spacedBy(6.dp),
                                    ) {
                                        for (desc in rowLocales) {
                                            EinkMonoChip(
                                                label = desc.autonym,
                                                selected = activeLang == desc.code,
                                                onClick = { AppStrings.setLanguage(appContext, desc.code) },
                                                modifier = Modifier.weight(1f),
                                            )
                                        }
                                    }
                                }
                            }
                        }
                        // Android-specific tail: hardware volume key page turning
                        add {
                            EinkToggleRow(
                                label = "物理音量键翻书架页",
                                checked = prefs.volumeKeysPageTurn,
                                onToggle = { onPrefsChange(prefs.copy(volumeKeysPageTurn = !prefs.volumeKeysPageTurn)) },
                            )
                        }
                        add {
                            EinkToggleRow(
                                label = "反转音量键翻页方向",
                                checked = prefs.invertVolumeKeys,
                                enabled = prefs.volumeKeysPageTurn,
                                onToggle = { onPrefsChange(prefs.copy(invertVolumeKeys = !prefs.invertVolumeKeys)) },
                            )
                        }
                        // Standard-edition host bridge escape actions
                        if (FlavorEinkHostBridge.SUPPORTS_STANDARD_MODE_SWITCH) {
                            add {
                                Row(
                                    modifier = Modifier.fillMaxWidth(),
                                    horizontalArrangement = Arrangement.spacedBy(8.dp),
                                ) {
                                    EinkMonoButton(
                                        label = "返回标准彩色模式",
                                        onClick = onSwitchToStandardMode,
                                        filled = true,
                                        modifier = Modifier.weight(1f),
                                    )
                                    EinkMonoButton(
                                        label = "打开手机端设置",
                                        onClick = onOpenPhoneSettings,
                                        modifier = Modifier.weight(1f),
                                    )
                                }
                            }
                        }
                    }

                    EinkPagedBlockColumn(
                        blocks = displayBlocks,
                        pageIndicatorPrefix = "显示",
                        spacing = displaySpacing,
                        modifier = Modifier
                            .fillMaxWidth()
                            .weight(1f),
                    )
                }

                EinkSettingsPage.OFFLOAD -> {
                    EinkOffloadSettingsPanel(
                        config = offloadConfig,
                        capabilities = offloadCapabilities,
                        onConfigChange = { updated ->
                            if (onOffloadConfigChange != null) {
                                onOffloadConfigChange(updated)
                            } else {
                                onPrefsChange(prefs.copy(offloadConfig = updated))
                            }
                        },
                    )
                }

                EinkSettingsPage.HARDWARE -> {
                    EinkInfoBox {
                        EinkKeyValueRow(
                            label = "刷新驱动",
                            value = refreshStrategy?.label ?: "尚未探测（点击下方测试）",
                        )
                        EinkMonoButton(
                            label = "立即全刷清残影",
                            onClick = {
                                onTriggerFullRefresh()
                                refreshStrategy = EinkRefreshHelper.process.currentStrategy()
                            },
                            modifier = Modifier.fillMaxWidth(),
                        )
                    }

                    EinkInfoBox {
                        Text(
                            text = "免 ADB 硬件探测",
                            style = MaterialTheme.typography.labelLarge.copy(fontWeight = FontWeight.Bold),
                            color = colors.onSurface,
                        )
                        Text(
                            text = "只读采集脱敏后的墨水屏属性与驱动符号（严格过滤隐私）。可先记录基线，切到系统阅读器翻页后再上报对比。",
                            style = MaterialTheme.typography.bodySmall,
                            color = colors.onSurface,
                        )
                        EinkKeyValueRow(
                            label = "基线状态",
                            value = if (hasBaseline) "已记录（可直接上报对比变化）" else "未记录",
                        )
                        if (probeStatusLine.isNotBlank()) {
                            Text(
                                text = probeStatusLine,
                                style = MaterialTheme.typography.bodySmall.copy(fontWeight = FontWeight.Bold),
                                color = colors.onSurface,
                                maxLines = 2,
                                overflow = TextOverflow.Ellipsis,
                            )
                        }
                        EinkMonoButton(
                            label = if (probeBusy) "探测执行中…" else "记录探测基线（换页前）",
                            enabled = !probeBusy,
                            onClick = {
                                if (probeBusy) return@EinkMonoButton
                                probeBusy = true
                                probeStatusLine = "正在采集硬件基线…"
                                scope.launch {
                                    val ok = withContext(Dispatchers.IO) {
                                        runCatching { EinkDeviceProbe.markBaseline(appContext) }.getOrDefault(false)
                                    }
                                    probeBusy = false
                                    hasBaseline = EinkDeviceProbe.hasBaseline()
                                    probeStatusLine = if (ok) "已记录基线，请翻页后切回上报" else "记录基线失败"
                                    dialogNotice = EinkDialogNotice(
                                        title = if (ok) "探测基线已记录" else "记录基线失败",
                                        message = if (ok) {
                                            "已完成基线快照采集。可切至系统阅读器执行翻页或刷新模式切换，再返回点击「上报硬件探测结果」。"
                                        } else {
                                            "记录硬件基线失败，请稍后重试。"
                                        },
                                    )
                                }
                            },
                            modifier = Modifier.fillMaxWidth(),
                        )
                        EinkMonoButton(
                            label = if (probeBusy) "正在采集并上报…" else "上报硬件探测结果（免 ADB）",
                            enabled = !probeBusy,
                            filled = true,
                            onClick = {
                                if (probeBusy) return@EinkMonoButton
                                if (originUrl.isBlank()) {
                                    dialogNotice = EinkDialogNotice(
                                        title = "无法上报硬件探测",
                                        message = "尚未配置服务器地址，请先连接服务器并登录后再上报。",
                                    )
                                    return@EinkMonoButton
                                }
                                val parsedOrigin = runCatching { ServerOrigin.parse(originUrl) }.getOrNull()
                                if (parsedOrigin == null) {
                                    dialogNotice = EinkDialogNotice(
                                        title = "无法上报硬件探测",
                                        message = "当前服务器地址无效，请在账户页重新配置服务器。",
                                    )
                                    return@EinkMonoButton
                                }
                                probeBusy = true
                                probeStatusLine = "正在采集并上报硬件信息…"
                                val knownUid = prefs.pinnedUserId.ifBlank { null }
                                scope.launch {
                                    val result = withContext(Dispatchers.IO) {
                                        try {
                                            val session = ReaderPreferences.Session(parsedOrigin, isLocalMode)
                                            val deviceId = AppBootstrapPrefs(appContext).deviceId()
                                            EinkDeviceProbe.probeAndUpload(appContext, session, knownUid, deviceId)
                                        } catch (t: Throwable) {
                                            val clean = DiagnosticsLog.sanitize(t.message)
                                            DiagnosticsLog.append(
                                                appContext,
                                                "error",
                                                "android_eink_probe",
                                                "eink_upload",
                                                t.javaClass.simpleName,
                                                clean,
                                            )
                                            ReaderPreferences.ProbeUploadResult(
                                                false,
                                                0,
                                                "硬件探测上报失败：${clean.ifBlank { t.javaClass.simpleName }}",
                                            )
                                        }
                                    }
                                    probeBusy = false
                                    hasBaseline = EinkDeviceProbe.hasBaseline()
                                    probeStatusLine = result.message
                                    dialogNotice = EinkDialogNotice(
                                        title = if (result.ok) "硬件探测上报成功" else "硬件探测上报失败",
                                        message = result.message,
                                    )
                                }
                            },
                            modifier = Modifier.fillMaxWidth(),
                        )
                    }
                }

                EinkSettingsPage.UPDATE -> {
                    val release = updateRelease
                    val installable = updateHasNew && release?.apk != null && release.checksums != null

                    EinkInfoBox {
                        EinkKeyValueRow(
                            label = "专版安装包",
                            value = BuildConfig.UPDATER_APK_ASSET,
                        )
                        EinkDivider()
                        Text(
                            text = updateStatusText,
                            style = MaterialTheme.typography.bodyMedium,
                            color = colors.onSurface,
                        )
                        if (release != null && release.notes.isNotBlank()) {
                            EinkDivider()
                            Text(
                                text = release.notes.take(180) + if (release.notes.length > 180) "…" else "",
                                style = MaterialTheme.typography.bodySmall,
                                color = colors.onSurface,
                                maxLines = 4,
                                overflow = TextOverflow.Ellipsis,
                            )
                            if (release.notes.length > 180) {
                                EinkMonoButton(
                                    label = "查看完整更新摘要",
                                    onClick = { showNotesDialog = true },
                                )
                            }
                        }
                        if (updateProgressText.isNotBlank()) {
                            EinkDivider()
                            Text(
                                text = updateProgressText,
                                style = MaterialTheme.typography.bodySmall.copy(fontWeight = FontWeight.Bold),
                                color = colors.onSurface,
                                maxLines = 2,
                                overflow = TextOverflow.Ellipsis,
                            )
                        }
                    }

                    Row(
                        modifier = Modifier.fillMaxWidth(),
                        horizontalArrangement = Arrangement.spacedBy(8.dp),
                    ) {
                        EinkMonoButton(
                            label = if (updateBusy) "处理中…" else "检查更新",
                            enabled = !updateBusy,
                            onClick = {
                                if (updateBusy) return@EinkMonoButton
                                pendingInstallApk = null
                                updateBusy = true
                                updateProgressText = ""
                                updateStatusText = "正在从 GitHub 检查 ${BuildConfig.UPDATER_APK_ASSET} 最新版本…"
                                scope.launch {
                                    val result = withContext(Dispatchers.IO) {
                                        runCatching {
                                            val latest = GitHubApkUpdater.latest(
                                                GitHubApkUpdater.defaultAssetName(),
                                                installedVersion,
                                            )
                                            AutoUpdateChecker.recordManualCheckResult(appContext, latest)
                                            latest
                                        }
                                    }
                                    updateBusy = false
                                    result.onSuccess { latest ->
                                        updateRelease = latest
                                        val newer = GitHubApkUpdater.newer(latest.version, installedVersion)
                                        updateHasNew = newer
                                        val canInstall = newer && latest.apk != null && latest.checksums != null
                                        val detail = when {
                                            canInstall -> {
                                                val sizePart = if (latest.apkSize > 0L) {
                                                    " · ${formatByteSize(latest.apkSize)}"
                                                } else {
                                                    ""
                                                }
                                                "发现新版本 ${latest.version}$sizePart（自动校验 SHA256SUMS）"
                                            }
                                            newer -> "发现新版本 ${latest.version}，但缺少 ${BuildConfig.UPDATER_APK_ASSET} 或校验文件"
                                            else -> "当前已是最新版本（最新：${latest.version}）"
                                        }
                                        updateStatusText = "当前版本：v${installedVersion.removePrefix("v")}\n$detail"
                                    }.onFailure { err ->
                                        val clean = DiagnosticsLog.sanitize(err.message)
                                        updateStatusText = "检查更新失败：${clean.ifBlank { "无法连接 GitHub，请稍后重试" }}"
                                    }
                                }
                            },
                            modifier = Modifier.weight(1f),
                        )
                        if (installable) {
                            EinkMonoButton(
                                label = "下载并安装",
                                enabled = !updateBusy,
                                filled = true,
                                onClick = { startUpdateDownload(meteredApproved = false) },
                                modifier = Modifier.weight(1f),
                            )
                        }
                    }
                }
            }
        }

        // Bottom fixed pager bar (prev / page indicator / next)
        EinkDivider()
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.SpaceBetween,
        ) {
            EinkMonoButton(
                label = "上一页",
                enabled = currentPageIdx > 0,
                onClick = { if (currentPageIdx > 0) currentPageIdx-- },
            )
            Text(
                text = "第 ${currentPageIdx + 1} / ${pages.size} 页 · ${pages[currentPageIdx].shortLabel}",
                style = MaterialTheme.typography.labelLarge.copy(fontWeight = FontWeight.Bold),
                color = colors.onBackground,
            )
            EinkMonoButton(
                label = "下一页",
                enabled = currentPageIdx < pages.lastIndex,
                onClick = { if (currentPageIdx < pages.lastIndex) currentPageIdx++ },
            )
        }
    }

    // Pure monochrome dialogs
    val notice = dialogNotice
    if (notice != null) {
        EinkDialog(
            onDismissRequest = { dialogNotice = null },
            title = notice.title,
        ) {
            Text(
                text = notice.message,
                style = MaterialTheme.typography.bodyMedium,
                color = colors.onSurface,
            )
            Spacer(modifier = Modifier.height(14.dp))
            Row(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.End,
            ) {
                EinkMonoButton(
                    label = "知道了",
                    filled = true,
                    onClick = { dialogNotice = null },
                )
            }
        }
    }

    if (showCertDialog) {
        val entries = pinnedCerts.entries.toList()
        val totalPages = ((entries.size + CERTS_PER_DIALOG_PAGE - 1) / CERTS_PER_DIALOG_PAGE).coerceAtLeast(1)
        val safePage = certDialogPage.coerceIn(0, totalPages - 1)
        val start = safePage * CERTS_PER_DIALOG_PAGE
        val end = minOf(entries.size, start + CERTS_PER_DIALOG_PAGE)

        EinkDialog(
            onDismissRequest = { showCertDialog = false },
            title = "已钉扎自签证书 (${entries.size})",
        ) {
            if (entries.isEmpty()) {
                Text(
                    text = "暂无已钉扎的自签证书指纹。",
                    style = MaterialTheme.typography.bodyMedium,
                    color = colors.onSurface,
                )
            } else {
                Column(verticalArrangement = Arrangement.spacedBy(10.dp)) {
                    for (idx in start until end) {
                        val (pinnedOrigin, sha256) = entries[idx]
                        Column(
                            modifier = Modifier
                                .fillMaxWidth()
                                .border(1.dp, colors.outline)
                                .padding(10.dp),
                            verticalArrangement = Arrangement.spacedBy(6.dp),
                        ) {
                            Text(
                                text = pinnedOrigin,
                                style = MaterialTheme.typography.labelLarge.copy(fontWeight = FontWeight.Bold),
                                color = colors.onSurface,
                                maxLines = 1,
                                overflow = TextOverflow.Ellipsis,
                            )
                            Text(
                                text = formatColonFingerprint(sha256),
                                style = MaterialTheme.typography.bodySmall,
                                color = colors.onSurface,
                                maxLines = 2,
                                overflow = TextOverflow.Ellipsis,
                            )
                            EinkMonoButton(
                                label = "撤销信任",
                                onClick = {
                                    TofuCertStore.unpin(pinnedOrigin)
                                    val updated = TofuCertStore.listPinned()
                                    pinnedCerts = updated
                                    if (updated.isEmpty()) {
                                        showCertDialog = false
                                    } else {
                                        val nextTotal = (updated.size + CERTS_PER_DIALOG_PAGE - 1) / CERTS_PER_DIALOG_PAGE
                                        if (certDialogPage >= nextTotal) {
                                            certDialogPage = (nextTotal - 1).coerceAtLeast(0)
                                        }
                                    }
                                },
                            )
                        }
                    }
                }
            }
            Spacer(modifier = Modifier.height(12.dp))
            Row(
                modifier = Modifier.fillMaxWidth(),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.SpaceBetween,
            ) {
                if (totalPages > 1) {
                    Row(horizontalArrangement = Arrangement.spacedBy(6.dp)) {
                        EinkMonoButton(
                            label = "上页",
                            enabled = safePage > 0,
                            onClick = { certDialogPage = (safePage - 1).coerceAtLeast(0) },
                        )
                        EinkMonoButton(
                            label = "下页",
                            enabled = safePage < totalPages - 1,
                            onClick = { certDialogPage = (safePage + 1).coerceAtMost(totalPages - 1) },
                        )
                    }
                } else {
                    Spacer(modifier = Modifier.height(1.dp))
                }
                EinkMonoButton(
                    label = "关闭",
                    filled = true,
                    onClick = { showCertDialog = false },
                )
            }
        }
    }

    if (showNotesDialog && updateRelease != null) {
        val notes = updateRelease!!.notes
        EinkDialog(
            onDismissRequest = { showNotesDialog = false },
            title = "更新摘要（${updateRelease!!.version}）",
        ) {
            Text(
                text = notes.take(600) + if (notes.length > 600) "…" else "",
                style = MaterialTheme.typography.bodySmall,
                color = colors.onSurface,
                maxLines = 14,
                overflow = TextOverflow.Ellipsis,
            )
            Spacer(modifier = Modifier.height(14.dp))
            Row(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.End,
            ) {
                EinkMonoButton(
                    label = "关闭",
                    filled = true,
                    onClick = { showNotesDialog = false },
                )
            }
        }
    }

    if (showMeteredConfirmDialog) {
        EinkDialog(
            onDismissRequest = { showMeteredConfirmDialog = false },
            title = "计费网络下载确认",
        ) {
            Text(
                text = "当前正使用移动蜂窝或计费网络，下载 ${BuildConfig.UPDATER_APK_ASSET} 可能消耗较多流量，是否继续？",
                style = MaterialTheme.typography.bodyMedium,
                color = colors.onSurface,
            )
            Spacer(modifier = Modifier.height(14.dp))
            Row(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                EinkMonoButton(
                    label = "取消",
                    onClick = { showMeteredConfirmDialog = false },
                    modifier = Modifier.weight(1f),
                )
                EinkMonoButton(
                    label = "继续下载",
                    filled = true,
                    onClick = {
                        showMeteredConfirmDialog = false
                        startUpdateDownload(meteredApproved = true)
                    },
                    modifier = Modifier.weight(1f),
                )
            }
        }
    }

    val permMsg = permissionPromptMessage
    if (permMsg != null) {
        EinkDialog(
            onDismissRequest = { permissionPromptMessage = null },
            title = "需要安装未知应用权限",
        ) {
            Text(
                text = permMsg,
                style = MaterialTheme.typography.bodyMedium,
                color = colors.onSurface,
            )
            Spacer(modifier = Modifier.height(14.dp))
            Row(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                EinkMonoButton(
                    label = "取消",
                    onClick = { permissionPromptMessage = null },
                    modifier = Modifier.weight(1f),
                )
                EinkMonoButton(
                    label = "前往授权",
                    filled = true,
                    onClick = {
                        permissionPromptMessage = null
                        val host = activity
                        if (host == null) {
                            dialogNotice = EinkDialogNotice(
                                title = "无法打开系统设置",
                                message = "请在系统设置中手动为「MangaAlpha 墨水屏」开启允许安装未知应用权限。",
                            )
                        } else {
                            val opened = runCatching {
                                UpdateInstaller.openInstallPermissionSettings(host)
                                true
                            }.getOrDefault(false)
                            if (!opened) {
                                dialogNotice = EinkDialogNotice(
                                    title = "无法打开系统设置",
                                    message = "当前设备不支持直接跳转授权页，请在系统安全设置中开启未知来源安装权限后重试。",
                                )
                            }
                        }
                    },
                    modifier = Modifier.weight(1f),
                )
            }
        }
    }

    val chooser = pendingChooser
    if (chooser != null) {
        EinkDialog(
            onDismissRequest = {
                pendingChooser = null
                updateProgressText = "已取消选择安装器"
            },
            title = "选择安装方式",
        ) {
            Column(verticalArrangement = Arrangement.spacedBy(8.dp)) {
                val maxShown = minOf(chooser.plan.thirdPartyCandidates.size, 4)
                for (i in 0 until maxShown) {
                    val candidate = chooser.plan.thirdPartyCandidates[i]
                    EinkMonoButton(
                        label = UpdateInstaller.formatCandidateChoiceLabel(candidate),
                        filled = candidate.dedicatedInstaller,
                        onClick = {
                            pendingChooser = null
                            val host = activity
                            UpdateInstaller.markProtectedApk(appContext, chooser.apkFile)
                            if (host != null && UpdateInstaller.launchExplicitInstaller(
                                    host,
                                    chooser.plan.viewIntent,
                                    chooser.plan.contentUri,
                                    candidate.component,
                                )
                            ) {
                                updateProgressText = "已调用外部安装器：${UpdateInstaller.formatCandidateChoiceLabel(candidate, false)}"
                            } else {
                                installWithSystemSession(chooser.apkFile)
                            }
                        },
                        modifier = Modifier.fillMaxWidth(),
                    )
                }
                EinkMonoButton(
                    label = "系统默认安装器",
                    onClick = {
                        pendingChooser = null
                        installWithSystemSession(chooser.apkFile)
                    },
                    modifier = Modifier.fillMaxWidth(),
                )
                EinkMonoButton(
                    label = "取消",
                    onClick = {
                        pendingChooser = null
                        updateProgressText = "已取消选择安装器"
                    },
                    modifier = Modifier.fillMaxWidth(),
                )
            }
        }
    }
}

private data class SettingsBlockProbeKey(val index: Int)
private data class SettingsBlockVisibleKey(val index: Int)

/**
 * Height-driven automatic sub-pagination container isomorphic to `EinkModalSheet`:
 * keeps zero vertical scrollbars and prevents bottom clipping at 1.30x font scale,
 * 6-inch 300 PPI viewports, or landscape orientation.
 */
@Composable
private fun EinkPagedBlockColumn(
    blocks: List<@Composable () -> Unit>,
    pageIndicatorPrefix: String,
    spacing: Dp,
    modifier: Modifier = Modifier,
) {
    var requestedSubPage by remember(pageIndicatorPrefix) { mutableIntStateOf(0) }
    SubcomposeLayout(modifier = modifier) { constraints ->
        val width = constraints.maxWidth.coerceAtLeast(0)
        val maxHeight = constraints.maxHeight.coerceAtLeast(0)
        val spacingPx = spacing.roundToPx()
        val rowConstraints = Constraints.fixedWidth(width)

        // Height probes are measured at the same width, never placed, and stripped from semantics.
        val heights = blocks.mapIndexed { index, block ->
            subcompose(SettingsBlockProbeKey(index)) {
                Box(Modifier.fillMaxWidth().clearAndSetSemantics {}) { block() }
            }.single().measure(rowConstraints).height
        }
        val totalWithoutPager = heights.sum() + (heights.size - 1).coerceAtLeast(0) * spacingPx
        val needsSubPaging = heights.size > 1 && totalWithoutPager > maxHeight

        val subPagerHeight = if (needsSubPaging) {
            subcompose("sub_pager_probe") {
                Box(Modifier.fillMaxWidth().clearAndSetSemantics {}) {
                    EinkSubPagerBar(
                        prefix = pageIndicatorPrefix,
                        page = 1,
                        total = 2,
                        onPrevious = {},
                        onNext = {},
                    )
                }
            }.single().measure(rowConstraints).height
        } else {
            0
        }

        val starts = mutableListOf(0)
        if (needsSubPaging) {
            val bodyHeight = (maxHeight - subPagerHeight - spacingPx).coerceAtLeast(1)
            var used = 0
            for (index in heights.indices) {
                val gap = if (index > starts.last()) spacingPx else 0
                if (index > starts.last() && used + gap + heights[index] > bodyHeight) {
                    starts.add(index)
                    used = 0
                }
                used += (if (index > starts.last()) spacingPx else 0) + heights[index]
            }
        }

        val lastSubPage = starts.lastIndex
        val safePage = requestedSubPage.coerceIn(0, lastSubPage)
        val sliceStart = starts[safePage]
        val sliceEnd = starts.getOrNull(safePage + 1) ?: blocks.size

        val visiblePlaceables = (sliceStart until sliceEnd).map { index ->
            subcompose(SettingsBlockVisibleKey(index)) {
                Box(Modifier.fillMaxWidth()) { blocks[index]() }
            }.single().measure(rowConstraints)
        }

        val subPagerPlaceable = subcompose("sub_pager") {
            LaunchedEffect(lastSubPage) {
                if (requestedSubPage > lastSubPage) requestedSubPage = lastSubPage
            }
            if (lastSubPage > 0) {
                EinkSubPagerBar(
                    prefix = pageIndicatorPrefix,
                    page = safePage + 1,
                    total = starts.size,
                    onPrevious = { if (requestedSubPage > 0) requestedSubPage-- },
                    onNext = { if (requestedSubPage < lastSubPage) requestedSubPage++ },
                )
            }
        }.singleOrNull()?.measure(rowConstraints)

        layout(width, maxHeight) {
            var y = 0
            for (placeable in visiblePlaceables) {
                placeable.placeRelative(0, y)
                y += placeable.height + spacingPx
            }
            if (subPagerPlaceable != null) {
                subPagerPlaceable.placeRelative(0, (maxHeight - subPagerPlaceable.height).coerceAtLeast(0))
            }
        }
    }
}

@Composable
private fun EinkSubPagerBar(
    prefix: String,
    page: Int,
    total: Int,
    onPrevious: () -> Unit,
    onNext: () -> Unit,
) {
    val colors = MaterialTheme.colorScheme
    Column(modifier = Modifier.fillMaxWidth()) {
        EinkDivider()
        Spacer(modifier = Modifier.height(4.dp))
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.SpaceBetween,
        ) {
            EinkCompactPagerButton(
                label = "上子页",
                enabled = page > 1,
                onClick = onPrevious,
            )
            Text(
                text = "$prefix $page/$total",
                style = MaterialTheme.typography.labelLarge.copy(fontWeight = FontWeight.Bold),
                color = colors.onBackground,
            )
            EinkCompactPagerButton(
                label = "下子页",
                enabled = page < total,
                onClick = onNext,
            )
        }
    }
}

@Composable
private fun EinkCompactPagerButton(
    label: String,
    enabled: Boolean,
    onClick: () -> Unit,
) {
    val colors = MaterialTheme.colorScheme
    Box(
        modifier = Modifier
            .heightIn(min = 36.dp)
            .background(colors.background)
            .border(if (enabled) 2.dp else 1.dp, colors.outline)
            .clickable(enabled = enabled, role = Role.Button, onClick = onClick)
            .padding(horizontal = 12.dp, vertical = 6.dp),
        contentAlignment = Alignment.Center,
    ) {
        Text(
            text = label,
            style = MaterialTheme.typography.labelMedium.copy(
                fontWeight = if (enabled) FontWeight.Bold else FontWeight.Normal,
            ),
            color = colors.onBackground,
            textAlign = TextAlign.Center,
        )
    }
}

@Composable
private fun EinkInfoBox(
    content: @Composable () -> Unit,
) {
    val colors = MaterialTheme.colorScheme
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .background(colors.surface)
            .border(1.dp, colors.outline)
            .padding(10.dp),
        verticalArrangement = Arrangement.spacedBy(8.dp),
    ) {
        content()
    }
}

@Composable
private fun EinkSettingSectionLabel(text: String) {
    Text(
        text = text,
        style = MaterialTheme.typography.labelLarge.copy(fontWeight = FontWeight.Bold),
        color = MaterialTheme.colorScheme.onBackground,
    )
}

@Composable
private fun EinkKeyValueRow(
    label: String,
    value: String,
) {
    val colors = MaterialTheme.colorScheme
    Row(
        modifier = Modifier.fillMaxWidth(),
        verticalAlignment = Alignment.Top,
        horizontalArrangement = Arrangement.spacedBy(8.dp),
    ) {
        Text(
            text = "$label：",
            style = MaterialTheme.typography.labelLarge.copy(fontWeight = FontWeight.Bold),
            color = colors.onSurface,
        )
        Text(
            text = value,
            style = MaterialTheme.typography.bodyMedium,
            color = colors.onSurface,
            maxLines = 2,
            overflow = TextOverflow.Ellipsis,
            modifier = Modifier.weight(1f),
        )
    }
}

@Composable
private fun EinkToggleRow(
    label: String,
    checked: Boolean,
    enabled: Boolean = true,
    subtitle: String? = null,
    onToggle: () -> Unit,
) {
    val colors = MaterialTheme.colorScheme
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .border(1.dp, colors.outline)
            .padding(horizontal = 10.dp, vertical = 5.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.SpaceBetween,
    ) {
        Column(
            modifier = Modifier.weight(1f),
            verticalArrangement = Arrangement.spacedBy(2.dp),
        ) {
            Text(
                text = label,
                style = MaterialTheme.typography.bodyMedium.copy(
                    fontWeight = if (enabled) FontWeight.Bold else FontWeight.Normal,
                ),
                color = colors.onSurface,
            )
            if (!subtitle.isNullOrBlank()) {
                Text(
                    text = subtitle,
                    style = MaterialTheme.typography.bodySmall,
                    color = colors.onSurface,
                    maxLines = 2,
                    overflow = TextOverflow.Ellipsis,
                )
            }
        }
        Box(modifier = Modifier.padding(start = 8.dp)) {
            EinkMonoChip(
                label = if (checked) "已开启" else "已关闭",
                selected = checked && enabled,
                enabled = enabled,
                onClick = onToggle,
            )
        }
    }
}

private tailrec fun Context.findActivity(): Activity? = when (this) {
    is Activity -> this
    is ContextWrapper -> baseContext.findActivity()
    else -> null
}

private fun formatColonFingerprint(sha256Hex: String): String {
    val clean = sha256Hex.trim().uppercase(Locale.ROOT)
    if (clean.length < 2) return clean
    val sb = StringBuilder(clean.length + clean.length / 2)
    var i = 0
    while (i < clean.length) {
        if (i > 0) sb.append(':')
        val end = minOf(i + 2, clean.length)
        sb.append(clean, i, end)
        i += 2
    }
    return sb.toString()
}

private fun abbreviateFingerprint(sha256Hex: String): String {
    val full = formatColonFingerprint(sha256Hex)
    if (full.length <= 29) return full
    return full.substring(0, 14) + "…" + full.substring(full.length - 11)
}

private fun formatByteSize(bytes: Long): String {
    if (bytes < 1024L * 1024L) {
        return String.format(Locale.US, "%.1f KiB", bytes / 1024.0)
    }
    return String.format(Locale.US, "%.2f MiB", bytes / (1024.0 * 1024.0))
}
