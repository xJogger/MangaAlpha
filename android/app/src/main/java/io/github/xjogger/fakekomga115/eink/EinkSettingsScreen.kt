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
import io.github.xjogger.fakekomga115.i18n.AppErrorMessages
import io.github.xjogger.fakekomga115.i18n.AppLanguageRegistry
import io.github.xjogger.fakekomga115.i18n.AppStrings
import io.github.xjogger.fakekomga115.i18n.LocalAppLanguage
import io.github.xjogger.fakekomga115.i18n.ctr
import io.github.xjogger.fakekomga115.i18n.ctrOption
import io.github.xjogger.fakekomga115.i18n.ctrf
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
    val activeLang = LocalAppLanguage.current
    var updateBusy by remember { mutableStateOf(false) }
    var updateRelease by remember { mutableStateOf<GitHubApkUpdater.Release?>(cachedRelease) }
    var updateHasNew by remember { mutableStateOf(cachedRelease != null) }
    var updateStatusText by remember(installedVersion, cachedRelease, activeLang) {
        val cleanVer = installedVersion.removePrefix("v")
        val initialText = if (cachedRelease != null) {
            val sizePart = if (cachedRelease.apkSize > 0L) {
                " · ${formatByteSize(cachedRelease.apkSize)}"
            } else {
                ""
            }
            AppStrings.trfFor(activeLang, "当前版本：v%s", cleanVer) + "\n" +
                AppStrings.trfFor(activeLang, "发现新版本 %1\$s%2\$s（自动校验 SHA256SUMS）", cachedRelease.version, sizePart)
        } else {
            AppStrings.trfFor(activeLang, "当前版本：v%1\$s（%2\$s）", cleanVer, BuildConfig.UPDATER_APK_ASSET)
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
            permissionPromptMessage = AppStrings.tr("请先授予「允许安装未知应用」权限，授权后再次点击安装即可继续。")
            return
        }
        updateBusy = true
        updateProgressText = AppStrings.tr("正在提交系统安装会话…")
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
                updateProgressText = AppStrings.trf("启动系统安装失败：%s", error)
                dialogNotice = EinkDialogNotice(
                    AppStrings.tr("安装失败"),
                    AppStrings.trf("无法启动系统安装会话：%s", error),
                )
            } else {
                updateProgressText = AppStrings.tr("已提交系统安装器，请按系统弹窗确认覆盖安装。")
            }
        }
    }

    // Mark APK protected against cleanupStaleApks and defer install until ON_RESUME if backgrounded.
    fun deferInstallUntilForeground(apkFile: File) {
        UpdateInstaller.markProtectedApk(appContext, apkFile)
        pendingInstallApk = apkFile
        updateProgressText = AppStrings.tr("更新包已就绪，回到前台自动继续安装")
    }

    fun launchDownloadedApk(apkFile: File) {
        if (!apkFile.isFile) {
            dialogNotice = EinkDialogNotice(AppStrings.tr("安装失败"), AppStrings.tr("未找到已下载的安装包文件，请重新下载。"))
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
                    updateProgressText = AppStrings.trf("已调用外部安装器：%s", UpdateInstaller.formatCandidateChoiceLabel(target, false))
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
                    updateProgressText = AppStrings.tr("SHA-256 校验通过，正在调起安装器…")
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
            permissionPromptMessage = AppStrings.tr("首次从应用内更新需开启「允许安装未知应用」权限，授权后返回重新点击即可下载。")
            return
        }

        if (!meteredApproved && CellularNetworkGuard.isMetered(context)) {
            showMeteredConfirmDialog = true
            return
        }

        pendingInstallApk = null
        updateBusy = true
        updateProgressText = AppStrings.trf("正在校验 SHA256SUMS 并准备下载 %s…", release.version)
        scope.launch {
            var lastUiUpdateMs = 0L
            var lastReportedPct = -1
            val outcome = withContext(Dispatchers.IO) {
                try {
                    if (!meteredApproved && CellularNetworkGuard.isMetered(appContext)) {
                        throw IOException(AppStrings.tr("网络已切换为计费网络，请重新确认下载"))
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
                                AppStrings.trf("正在下载：%1\$s / %2\$s (%3\$d%%)", formatByteSize(done), formatByteSize(total), pct)
                            } else {
                                AppStrings.trf("正在下载：已接收 %s", formatByteSize(done))
                            }
                            scope.launch {
                                updateProgressText = text
                            }
                        }
                    }
                    Result.success(downloadedFile)
                } catch (e: Exception) {
                    val msg = if (e is IOException) {
                        DiagnosticsLog.sanitize(e.message).ifBlank { AppStrings.tr("下载或 SHA-256 校验失败") }
                    } else {
                        AppStrings.trf("无法获取 GitHub 安装包（%s）", e.javaClass.simpleName)
                    }
                    Result.failure(IOException(msg, e))
                }
            }
            updateBusy = false
            outcome.onSuccess { apkFile ->
                if (!lifecycleOwner.lifecycle.currentState.isAtLeast(Lifecycle.State.RESUMED)) {
                    deferInstallUntilForeground(apkFile)
                } else {
                    updateProgressText = AppStrings.tr("SHA-256 校验通过，正在调起安装器…")
                    launchDownloadedApk(apkFile)
                }
            }.onFailure { err ->
                val reason = err.message ?: AppStrings.tr("下载或校验失败")
                updateProgressText = AppStrings.trf("更新失败：%s", reason)
                dialogNotice = EinkDialogNotice(AppStrings.tr("下载更新失败"), reason)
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
                text = ctr("墨水屏设置"),
                style = MaterialTheme.typography.titleLarge.copy(fontWeight = FontWeight.Bold),
                color = colors.onBackground,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )
            EinkMonoButton(label = ctr("返回"), onClick = onBack)
        }

        // 5 segmented monochrome tabs (zero scroll)
        Row(
            modifier = Modifier.fillMaxWidth(),
            horizontalArrangement = Arrangement.spacedBy(6.dp),
        ) {
            for (idx in pages.indices) {
                val page = pages[idx]
                EinkMonoChip(
                    label = ctr(page.shortLabel),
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
                text = ctr(activePage.fullTitle),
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
                            ctrf("本机内嵌服务端（%s）", originUrl.removePrefix("http://"))
                        isLocalMode -> ctr("本机内嵌服务端")
                        originUrl.isNotBlank() -> originUrl
                        else -> ctr("尚未配置服务器")
                    }
                    val editionTag = if (BuildConfig.IS_EINK_EDITION) ctr("独立墨水屏专版") else ctr("标准版内嵌电纸书模式")
                    val accountSpacing = if (FlavorEinkHostBridge.SUPPORTS_STANDARD_MODE_SWITCH) 6.dp else 8.dp
                    val accountBlocks = buildList<@Composable () -> Unit> {
                        add {
                            EinkInfoBox {
                                EinkKeyValueRow(
                                    label = ctr("服务器"),
                                    value = serverLabel,
                                )
                                EinkDivider()
                                EinkKeyValueRow(
                                    label = ctr("当前账号"),
                                    value = username.ifBlank { ctr("尚未登录") },
                                )
                                EinkDivider()
                                EinkKeyValueRow(
                                    label = ctr("当前版本"),
                                    value = "v${installedVersion.removePrefix("v")} · $editionTag",
                                )
                            }
                        }

                        if (!isLocalMode) {
                            add {
                                EinkInfoBox {
                                    Text(
                                        text = ctr("已钉扎自签证书（TOFU）"),
                                        style = MaterialTheme.typography.labelLarge.copy(fontWeight = FontWeight.Bold),
                                        color = colors.onSurface,
                                    )
                                    val certSummary = when {
                                        pinnedCerts.isEmpty() -> ctr("当前无已钉扎的自签证书指纹。")
                                        currentPinnedHash != null ->
                                            ctrf("当前服务器已钉扎（共 %1\$d 条）：%2\$s", pinnedCerts.size, abbreviateFingerprint(currentPinnedHash))
                                        else -> ctrf("已钉扎 %d 个服务器的自签证书指纹。", pinnedCerts.size)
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
                                                label = ctrf("管理证书 (%d)", pinnedCerts.size),
                                                onClick = {
                                                    certDialogPage = 0
                                                    showCertDialog = true
                                                },
                                                modifier = Modifier.weight(1f),
                                            )
                                            if (normalizedCurrentOrigin != null && currentPinnedHash != null) {
                                                EinkMonoButton(
                                                    label = ctr("撤销当前信任"),
                                                    onClick = {
                                                        TofuCertStore.unpin(normalizedCurrentOrigin)
                                                        pinnedCerts = TofuCertStore.listPinned()
                                                        dialogNotice = EinkDialogNotice(
                                                            title = AppStrings.tr("已撤销证书信任"),
                                                            message = AppStrings.trf("已移除 %s 的自签证书指纹，下次连接将重新校验。", normalizedCurrentOrigin),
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
                                        label = ctr("切换服务器"),
                                        onClick = onSwitchServer,
                                        modifier = Modifier.weight(1f),
                                    )
                                    EinkMonoButton(
                                        label = ctr("退出登录"),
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
                                        label = ctr("返回标准彩色模式"),
                                        onClick = onSwitchToStandardMode,
                                        filled = true,
                                        modifier = Modifier.weight(1f),
                                    )
                                    EinkMonoButton(
                                        label = ctr("打开手机端设置"),
                                        onClick = onOpenPhoneSettings,
                                        modifier = Modifier.weight(1f),
                                    )
                                }
                            }
                        }
                    }

                    EinkPagedBlockColumn(
                        blocks = accountBlocks,
                        pageIndicatorPrefix = ctr("账户"),
                        pageKey = activePage,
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
                                label = ctr("黑夜模式（纯黑底白字）"),
                                subtitle = ctr("仅改变界面底色与文字，漫画画面是否反色由阅读器内独立控制"),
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
                                EinkSettingSectionLabel(ctr("书架网格密度"))
                                Row(
                                    modifier = Modifier.fillMaxWidth(),
                                    horizontalArrangement = Arrangement.spacedBy(6.dp),
                                ) {
                                    for (density in EinkGridDensity.entries) {
                                        EinkMonoChip(
                                            label = ctr(density.label),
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
                                EinkSettingSectionLabel(ctr("界面字号缩放"))
                                Row(
                                    modifier = Modifier.fillMaxWidth(),
                                    horizontalArrangement = Arrangement.spacedBy(6.dp),
                                ) {
                                    for (scale in EinkTextScale.entries) {
                                        EinkMonoChip(
                                            label = ctr(scale.label),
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
                                EinkSettingSectionLabel(ctr("书架自动全刷间隔"))
                                Row(
                                    modifier = Modifier.fillMaxWidth(),
                                    horizontalArrangement = Arrangement.spacedBy(6.dp),
                                ) {
                                    for ((pagesInterval, label) in AUTO_FULL_REFRESH_OPTIONS) {
                                        EinkMonoChip(
                                            label = ctrOption(label),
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
                                    label = ctr("清理本地封面缓存"),
                                    onClick = {
                                        onClearCoverCache()
                                        cacheClearedHint = true
                                    },
                                )
                                if (cacheClearedHint) {
                                    Text(
                                        text = ctr("已清理封面缓存"),
                                        style = MaterialTheme.typography.bodySmall.copy(fontWeight = FontWeight.Bold),
                                        color = colors.onBackground,
                                    )
                                }
                            }
                        }
                        // D-10: Pluggable UI language selector driven by AppLanguageRegistry
                        add {
                            val locales = AppLanguageRegistry.supportedLocales()
                            Column(
                                modifier = Modifier.fillMaxWidth(),
                                verticalArrangement = Arrangement.spacedBy(4.dp),
                            ) {
                                EinkSettingSectionLabel(ctr("语言 / Language"))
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
                                label = ctr("物理音量键翻书架页"),
                                checked = prefs.volumeKeysPageTurn,
                                onToggle = { onPrefsChange(prefs.copy(volumeKeysPageTurn = !prefs.volumeKeysPageTurn)) },
                            )
                        }
                        add {
                            EinkToggleRow(
                                label = ctr("反转音量键翻页方向"),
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
                                        label = ctr("返回标准彩色模式"),
                                        onClick = onSwitchToStandardMode,
                                        filled = true,
                                        modifier = Modifier.weight(1f),
                                    )
                                    EinkMonoButton(
                                        label = ctr("打开手机端设置"),
                                        onClick = onOpenPhoneSettings,
                                        modifier = Modifier.weight(1f),
                                    )
                                }
                            }
                        }
                    }

                    EinkPagedBlockColumn(
                        blocks = displayBlocks,
                        pageIndicatorPrefix = ctr("显示"),
                        pageKey = activePage,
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
                            label = ctr("刷新驱动"),
                            value = refreshStrategy?.label?.let { ctr(it) } ?: ctr("尚未探测（点击下方测试）"),
                        )
                        EinkMonoButton(
                            label = ctr("立即全刷清残影"),
                            onClick = {
                                onTriggerFullRefresh()
                                refreshStrategy = EinkRefreshHelper.process.currentStrategy()
                            },
                            modifier = Modifier.fillMaxWidth(),
                        )
                    }

                    EinkInfoBox {
                        Text(
                            text = ctr("免 ADB 硬件探测"),
                            style = MaterialTheme.typography.labelLarge.copy(fontWeight = FontWeight.Bold),
                            color = colors.onSurface,
                        )
                        Text(
                            text = ctr("只读采集脱敏后的墨水屏属性与驱动符号（严格过滤隐私）。可先记录基线，切到系统阅读器翻页后再上报对比。"),
                            style = MaterialTheme.typography.bodySmall,
                            color = colors.onSurface,
                        )
                        EinkKeyValueRow(
                            label = ctr("基线状态"),
                            value = if (hasBaseline) ctr("已记录（可直接上报对比变化）") else ctr("未记录"),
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
                            label = if (probeBusy) ctr("探测执行中…") else ctr("记录探测基线（换页前）"),
                            enabled = !probeBusy,
                            onClick = {
                                if (probeBusy) return@EinkMonoButton
                                probeBusy = true
                                probeStatusLine = AppStrings.tr("正在采集硬件基线…")
                                scope.launch {
                                    val ok = withContext(Dispatchers.IO) {
                                        runCatching { EinkDeviceProbe.markBaseline(appContext) }.getOrDefault(false)
                                    }
                                    probeBusy = false
                                    hasBaseline = EinkDeviceProbe.hasBaseline()
                                    probeStatusLine = if (ok) AppStrings.tr("已记录基线，请翻页后切回上报") else AppStrings.tr("记录基线失败")
                                    dialogNotice = EinkDialogNotice(
                                        title = if (ok) AppStrings.tr("探测基线已记录") else AppStrings.tr("记录基线失败"),
                                        message = if (ok) {
                                            AppStrings.tr("已完成基线快照采集。可切至系统阅读器执行翻页或刷新模式切换，再返回点击「上报硬件探测结果」。")
                                        } else {
                                            AppStrings.tr("记录硬件基线失败，请稍后重试。")
                                        },
                                    )
                                }
                            },
                            modifier = Modifier.fillMaxWidth(),
                        )
                        EinkMonoButton(
                            label = if (probeBusy) ctr("正在采集并上报…") else ctr("上报硬件探测结果（免 ADB）"),
                            enabled = !probeBusy,
                            filled = true,
                            onClick = {
                                if (probeBusy) return@EinkMonoButton
                                if (originUrl.isBlank()) {
                                    dialogNotice = EinkDialogNotice(
                                        title = AppStrings.tr("无法上报硬件探测"),
                                        message = AppStrings.tr("尚未配置服务器地址，请先连接服务器并登录后再上报。"),
                                    )
                                    return@EinkMonoButton
                                }
                                val parsedOrigin = runCatching { ServerOrigin.parse(originUrl) }.getOrNull()
                                if (parsedOrigin == null) {
                                    dialogNotice = EinkDialogNotice(
                                        title = AppStrings.tr("无法上报硬件探测"),
                                        message = AppStrings.tr("当前服务器地址无效，请在账户页重新配置服务器。"),
                                    )
                                    return@EinkMonoButton
                                }
                                probeBusy = true
                                probeStatusLine = AppStrings.tr("正在采集并上报硬件信息…")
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
                                                AppStrings.trf("硬件探测上报失败：%s", clean.ifBlank { t.javaClass.simpleName }),
                                            )
                                        }
                                    }
                                    probeBusy = false
                                    hasBaseline = EinkDeviceProbe.hasBaseline()
                                    val localizedMessage = AppErrorMessages.localizeProbeUploadMessage(
                                        result.statusCode,
                                        result.message,
                                    )
                                    probeStatusLine = localizedMessage
                                    dialogNotice = EinkDialogNotice(
                                        title = if (result.ok) AppStrings.tr("硬件探测上报成功") else AppStrings.tr("硬件探测上报失败"),
                                        message = localizedMessage,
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
                            label = ctr("专版安装包"),
                            value = BuildConfig.UPDATER_APK_ASSET,
                        )
                        EinkDivider()
                        Text(
                            text = updateStatusText,
                            style = MaterialTheme.typography.bodyMedium,
                            color = colors.onSurface,
                        )
                        if (release != null && release.notes.isNotBlank()) {
                            val localizedNotes = ctr(release.notes)
                            EinkDivider()
                            Text(
                                text = localizedNotes.take(180) + if (localizedNotes.length > 180) "…" else "",
                                style = MaterialTheme.typography.bodySmall,
                                color = colors.onSurface,
                                maxLines = 4,
                                overflow = TextOverflow.Ellipsis,
                            )
                            if (localizedNotes.length > 180) {
                                EinkMonoButton(
                                    label = ctr("查看完整更新摘要"),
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
                            label = if (updateBusy) ctr("处理中…") else ctr("检查更新"),
                            enabled = !updateBusy,
                            onClick = {
                                if (updateBusy) return@EinkMonoButton
                                pendingInstallApk = null
                                updateBusy = true
                                updateProgressText = ""
                                updateStatusText = AppStrings.trf("正在从 GitHub 检查 %s 最新版本…", BuildConfig.UPDATER_APK_ASSET)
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
                                                AppStrings.trf("发现新版本 %1\$s%2\$s（自动校验 SHA256SUMS）", latest.version, sizePart)
                                            }
                                            newer -> AppStrings.trf("发现新版本 %1\$s，但缺少 %2\$s 或校验文件", latest.version, BuildConfig.UPDATER_APK_ASSET)
                                            else -> AppStrings.trf("当前已是最新版本（最新：%s）", latest.version)
                                        }
                                        updateStatusText = AppStrings.trf("当前版本：v%s", installedVersion.removePrefix("v")) + "\n" + detail
                                    }.onFailure { err ->
                                        val clean = DiagnosticsLog.sanitize(err.message)
                                        updateStatusText = AppStrings.trf("检查更新失败：%s", clean.ifBlank { AppStrings.tr("无法连接 GitHub，请稍后重试") })
                                    }
                                }
                            },
                            modifier = Modifier.weight(1f),
                        )
                        if (installable) {
                            EinkMonoButton(
                                label = ctr("下载并安装"),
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
                label = ctr("上一页"),
                enabled = currentPageIdx > 0,
                onClick = { if (currentPageIdx > 0) currentPageIdx-- },
            )
            Text(
                text = ctrf("第 %1\$d / %2\$d 页 · %3\$s", currentPageIdx + 1, pages.size, ctr(pages[currentPageIdx].shortLabel)),
                style = MaterialTheme.typography.labelLarge.copy(fontWeight = FontWeight.Bold),
                color = colors.onBackground,
            )
            EinkMonoButton(
                label = ctr("下一页"),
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
                    label = ctr("知道了"),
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
            title = ctrf("已钉扎自签证书 (%d)", entries.size),
        ) {
            if (entries.isEmpty()) {
                Text(
                    text = ctr("暂无已钉扎的自签证书指纹。"),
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
                                label = ctr("撤销信任"),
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
                            label = ctr("上页"),
                            enabled = safePage > 0,
                            onClick = { certDialogPage = (safePage - 1).coerceAtLeast(0) },
                        )
                        EinkMonoButton(
                            label = ctr("下页"),
                            enabled = safePage < totalPages - 1,
                            onClick = { certDialogPage = (safePage + 1).coerceAtMost(totalPages - 1) },
                        )
                    }
                } else {
                    Spacer(modifier = Modifier.height(1.dp))
                }
                EinkMonoButton(
                    label = ctr("关闭"),
                    filled = true,
                    onClick = { showCertDialog = false },
                )
            }
        }
    }

    if (showNotesDialog && updateRelease != null) {
        val notes = ctr(updateRelease!!.notes)
        EinkDialog(
            onDismissRequest = { showNotesDialog = false },
            title = ctrf("更新摘要（%s）", updateRelease!!.version),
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
                    label = ctr("关闭"),
                    filled = true,
                    onClick = { showNotesDialog = false },
                )
            }
        }
    }

    if (showMeteredConfirmDialog) {
        EinkDialog(
            onDismissRequest = { showMeteredConfirmDialog = false },
            title = ctr("计费网络下载确认"),
        ) {
            Text(
                text = ctrf("当前正使用移动蜂窝或计费网络，下载 %s 可能消耗较多流量，是否继续？", BuildConfig.UPDATER_APK_ASSET),
                style = MaterialTheme.typography.bodyMedium,
                color = colors.onSurface,
            )
            Spacer(modifier = Modifier.height(14.dp))
            Row(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                EinkMonoButton(
                    label = ctr("取消"),
                    onClick = { showMeteredConfirmDialog = false },
                    modifier = Modifier.weight(1f),
                )
                EinkMonoButton(
                    label = ctr("继续下载"),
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
            title = ctr("需要安装未知应用权限"),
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
                    label = ctr("取消"),
                    onClick = { permissionPromptMessage = null },
                    modifier = Modifier.weight(1f),
                )
                EinkMonoButton(
                    label = ctr("前往授权"),
                    filled = true,
                    onClick = {
                        permissionPromptMessage = null
                        val host = activity
                        if (host == null) {
                            dialogNotice = EinkDialogNotice(
                                title = AppStrings.tr("无法打开系统设置"),
                                message = AppStrings.tr("请在系统设置中手动为「MangaAlpha 墨水屏」开启允许安装未知应用权限。"),
                            )
                        } else {
                            val opened = runCatching {
                                UpdateInstaller.openInstallPermissionSettings(host)
                                true
                            }.getOrDefault(false)
                            if (!opened) {
                                dialogNotice = EinkDialogNotice(
                                    title = AppStrings.tr("无法打开系统设置"),
                                    message = AppStrings.tr("当前设备不支持直接跳转授权页，请在系统安全设置中开启未知来源安装权限后重试。"),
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
                updateProgressText = AppStrings.tr("已取消选择安装器")
            },
            title = ctr("选择安装方式"),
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
                                updateProgressText = AppStrings.trf("已调用外部安装器：%s", UpdateInstaller.formatCandidateChoiceLabel(candidate, false))
                            } else {
                                installWithSystemSession(chooser.apkFile)
                            }
                        },
                        modifier = Modifier.fillMaxWidth(),
                    )
                }
                EinkMonoButton(
                    label = ctr("系统默认安装器"),
                    onClick = {
                        pendingChooser = null
                        installWithSystemSession(chooser.apkFile)
                    },
                    modifier = Modifier.fillMaxWidth(),
                )
                EinkMonoButton(
                    label = ctr("取消"),
                    onClick = {
                        pendingChooser = null
                        updateProgressText = AppStrings.tr("已取消选择安装器")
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
    pageKey: Any = pageIndicatorPrefix,
) {
    var requestedSubPage by remember(pageKey) { mutableIntStateOf(0) }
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
                label = ctr("上子页"),
                enabled = page > 1,
                onClick = onPrevious,
            )
            Text(
                text = "$prefix $page/$total",
                style = MaterialTheme.typography.labelLarge.copy(fontWeight = FontWeight.Bold),
                color = colors.onBackground,
            )
            EinkCompactPagerButton(
                label = ctr("下子页"),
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
            text = ctrf("%s：", label),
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
                label = if (checked) ctr("已开启") else ctr("已关闭"),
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
