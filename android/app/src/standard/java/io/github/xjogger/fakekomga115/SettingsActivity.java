package io.github.xjogger.fakekomga115;

import android.app.Activity;
import android.app.AlertDialog;
import android.content.ClipData;
import android.content.ClipboardManager;
import android.content.Context;
import android.content.Intent;
import android.content.SharedPreferences;
import android.content.res.Configuration;
import android.graphics.Insets;
import android.graphics.Typeface;
import android.graphics.drawable.GradientDrawable;
import android.net.Uri;
import android.os.Build;
import android.os.Bundle;
import android.text.InputType;
import android.view.View;
import android.view.Window;
import android.view.WindowInsets;
import android.view.WindowInsetsController;
import android.widget.Button;
import android.widget.EditText;
import android.widget.LinearLayout;
import android.widget.ProgressBar;
import android.widget.ScrollView;
import android.widget.Switch;
import android.widget.TextView;
import android.widget.Toast;

import io.github.xjogger.fakekomga115.i18n.AppErrorMessages;
import io.github.xjogger.fakekomga115.i18n.AppLanguageRegistry;
import io.github.xjogger.fakekomga115.i18n.AppLocaleDescriptor;
import io.github.xjogger.fakekomga115.i18n.AppStrings;
import io.github.xjogger.fakekomga115.shell.AppBootstrapPrefs;
import io.github.xjogger.fakekomga115.shell.CellularNetworkGuard;
import io.github.xjogger.fakekomga115.shell.DiagnosticsLog;
import io.github.xjogger.fakekomga115.shell.EinkDeviceProbe;
import io.github.xjogger.fakekomga115.shell.EmbeddedServerBinding;
import io.github.xjogger.fakekomga115.shell.ReaderPreferences;
import io.github.xjogger.fakekomga115.shell.ServerOrigin;
import io.github.xjogger.fakekomga115.shell.StandardDiagnosticsLog;
import io.github.xjogger.fakekomga115.shell.WebViewCompat;
import io.github.xjogger.fakekomga115.updater.AutoUpdateChecker;
import io.github.xjogger.fakekomga115.updater.GitHubApkUpdater;
import io.github.xjogger.fakekomga115.updater.UpdateInstaller;

import org.json.JSONObject;

import java.io.File;
import java.io.OutputStream;
import java.net.Inet4Address;
import java.net.InetAddress;
import java.net.NetworkInterface;
import java.nio.charset.StandardCharsets;
import java.text.SimpleDateFormat;
import java.util.ArrayList;
import java.util.Date;
import java.util.Enumeration;
import java.util.List;
import java.util.Locale;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;
import java.util.concurrent.atomic.AtomicInteger;

import mobile.Instance;

public final class SettingsActivity extends Activity {
    private static final int EXPORT_DOCUMENT = 21;
    private static final int MAX_SHARE_CHARS = 100_000;
    private static final int COLOR_LIGHT_BG = 0xFFF4F6FA;
    private static final int COLOR_DARK_BG = 0xFF0F1117;

    private ScrollView rootScroll;
    private AppBootstrapPrefs bootstrap;
    private AppBootstrapPrefs.Mode mode;
    private String remoteAddress;
    private boolean einkMode;
    private TextView modeStatus;
    private TextView languageHintView;
    private final List<String> languageButtonCodes = new ArrayList<>();
    private final List<Button> languageButtons = new ArrayList<>();
    private String renderedLanguage = AppLanguageRegistry.DEFAULT_CODE;
    private boolean darkTheme;
    private EditText remoteInput;
    private LinearLayout serviceCard;
    private LinearLayout lanCard;
    private LinearLayout einkProbeCard;
    private TextView einkProbeStatusView;
    private Button markEinkBaselineBtn;
    private Button reportEinkProbeBtn;
    private Switch webReaderSwitch;
    private TextView readerStatus;
    private TextView webReaderCompatHint;
    private ReaderPreferences.Session preferenceSession;
    private String preferenceUserId;
    private int preferenceSequence;
    private GitHubApkUpdater.Release remoteRelease;
    private int updateSequence;
    private TextView serviceStatusView;
    private Switch lanSwitch;
    private EditText lanPortInput;
    private TextView lanStatusView;
    private TextView lanAddressesView;
    private Button copyLanBtn;
    private Switch verboseSwitch;
    private TextView diagPreviewView;
    private TextView updateStatusView;
    private TextView updateNotesView;
    private ProgressBar updateProgressBar;
    private TextView updateProgressText;
    private Button checkUpdateBtn;
    private Button installUpdateBtn;

    private final ExecutorService diagExecutor = Executors.newSingleThreadExecutor();
    private final AtomicInteger diagSeq = new AtomicInteger();
    private final ExecutorService updateExecutor = Executors.newSingleThreadExecutor();
    private final ExecutorService preferenceExecutor = Executors.newSingleThreadExecutor();
    private final ExecutorService probeExecutor = Executors.newSingleThreadExecutor();
    private final SharedPreferences.OnSharedPreferenceChangeListener bootstrapListener = (prefs, key) -> {
        if (AppBootstrapPrefs.KEY_UI_LANG.equals(key)) {
            AppStrings.init(this);
            runOnUiThread(this::refreshLanguageButtons);
            return;
        }
        applyMode();
    };

    private EmbeddedServerBinding localBinding;
    private boolean updatingUi;
    private String pendingExportText;
    private String primaryLanUrl = "";
    private boolean updateBusy;
    private boolean updateCheckedOnConnect;
    private boolean updateHasNew;
    private String updateLatestVersion = "";
    private String updateAssetName = "";
    private String updateAssetUrl = "";
    private File pendingInstallApk;
    private boolean pendingSystemSessionOnly;
    private File activeInstallApk;
    private boolean activityResumed;
    private boolean pendingDownloadAfterPerm;
    private boolean probeBusy;

    private final EmbeddedServerBinding.Listener localServerListener = new EmbeddedServerBinding.Listener() {
        @Override
        public void onStateChanged(Instance instance, String message) {
            refreshUi();
            refreshReaderPreference(false);
            if (instance != null && !updateCheckedOnConnect) {
                updateCheckedOnConnect = true;
                requestUpdateStatus(false);
            }
        }

        @Override
        public void onDisconnected() {
            refreshUi();
            refreshReaderPreference(false);
        }
    };

    private ReaderService.LocalBinder localService() {
        return localBinding != null ? localBinding.getBinder() : null;
    }

    @Override protected void onCreate(Bundle savedInstanceState) {
        super.onCreate(savedInstanceState);
        bootstrap = new AppBootstrapPrefs(this);
        renderedLanguage = AppStrings.init(this);
        boolean dark = (getResources().getConfiguration().uiMode & Configuration.UI_MODE_NIGHT_MASK)
                == Configuration.UI_MODE_NIGHT_YES;
        darkTheme = dark;
        int bgColor = dark ? COLOR_DARK_BG : COLOR_LIGHT_BG;
        int cardColor = dark ? 0xFF1C212C : 0xFFFFFFFF;
        int textColor = dark ? 0xFFEEF1F7 : 0xFF141923;
        int mutedColor = dark ? 0xFF9AA4B8 : 0xFF4E5A6E;

        rootScroll = new ScrollView(this);
        rootScroll.setBackgroundColor(bgColor);
        if (Build.VERSION.SDK_INT >= 30) {
            getWindow().setDecorFitsSystemWindows(false);
            rootScroll.setOnApplyWindowInsetsListener((v, insets) -> {
                Insets bars = insets.getInsets(WindowInsets.Type.systemBars()
                        | WindowInsets.Type.displayCutout() | WindowInsets.Type.ime());
                v.setPadding(bars.left, bars.top, bars.right, bars.bottom);
                return WindowInsets.CONSUMED;
            });
        }

        LinearLayout container = new LinearLayout(this);
        container.setOrientation(LinearLayout.VERTICAL);
        container.setPadding(dp(16), dp(16), dp(16), dp(28));
        rootScroll.addView(container);

        TextView title = makeSectionTitle(AppStrings.tr("手机端设置"), textColor);
        title.setTextSize(22f);
        title.setPadding(0, 0, 0, dp(14));
        container.addView(title);

        // Card 0: Pluggable UI language selector dynamically driven by AppLanguageRegistry
        LinearLayout languageCard = makeCard(cardColor);
        languageCard.addView(makeSectionTitle("语言 / Language", textColor));
        languageHintView = new TextView(this);
        languageHintView.setText(AppStrings.tr("切换界面语言后立即生效，并与内置网页书架自动同步。"));
        languageHintView.setTextSize(12.5f);
        languageHintView.setTextColor(mutedColor);
        languageHintView.setPadding(0, dp(4), 0, dp(8));
        languageCard.addView(languageHintView);

        languageButtonCodes.clear();
        languageButtons.clear();
        List<AppLocaleDescriptor> supportedLocales = AppLanguageRegistry.supportedLocales();
        final int maxPerRow = 3;
        for (int start = 0; start < supportedLocales.size(); start += maxPerRow) {
            int end = Math.min(supportedLocales.size(), start + maxPerRow);
            LinearLayout langRow = makeButtonRow();
            Button[] rowButtons = new Button[end - start];
            for (int i = start; i < end; i++) {
                AppLocaleDescriptor desc = supportedLocales.get(i);
                final String localeCode = desc.getCode();
                Button btn = makeRowButton(desc.getAutonym());
                btn.setOnClickListener(v -> selectLanguage(localeCode));
                languageButtonCodes.add(localeCode);
                languageButtons.add(btn);
                rowButtons[i - start] = btn;
            }
            addRowButtons(langRow, rowButtons);
            languageCard.addView(langRow);
        }
        refreshLanguageButtons();
        container.addView(languageCard);

        LinearLayout modeCard = makeCard(cardColor);
        modeCard.addView(makeSectionTitle(AppStrings.tr("运行模式与服务器"), textColor));
        modeStatus = new TextView(this);
        modeStatus.setTextColor(mutedColor);
        modeStatus.setPadding(0, dp(6), 0, dp(4));
        modeCard.addView(modeStatus);
        remoteInput = new EditText(this);
        remoteInput.setSingleLine(true);
        remoteInput.setInputType(InputType.TYPE_CLASS_TEXT | InputType.TYPE_TEXT_VARIATION_URI);
        remoteInput.setHint("https://manga.example.com");
        modeCard.addView(remoteInput);

        addModeOption(modeCard, AppStrings.tr("网页壳模式（连接远程服务器 · 默认）"),
                AppStrings.tr("常规网页书架与原生 Mihon 阅读器，无需启动本机服务。"),
                mutedColor, () -> connectRemote(false));

        View modeDivider = new View(this);
        modeDivider.setBackgroundColor(dark ? 0xFF2B3242 : 0xFFE2E7F0);
        LinearLayout.LayoutParams modeDividerLp = new LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT, Math.max(1, dp(1)));
        modeDividerLp.topMargin = dp(8);
        modeDividerLp.bottomMargin = dp(10);
        modeCard.addView(modeDivider, modeDividerLp);

        TextView advancedModeHeading = new TextView(this);
        advancedModeHeading.setText(AppStrings.tr("进阶 / 兼容模式"));
        advancedModeHeading.setTextSize(13.5f);
        advancedModeHeading.setTypeface(null, Typeface.BOLD);
        advancedModeHeading.setTextColor(mutedColor);
        advancedModeHeading.setPadding(0, 0, 0, dp(6));
        modeCard.addView(advancedModeHeading);

        addModeOption(modeCard, AppStrings.tr("本机内嵌服务端模式（服务器 + 阅读器）"),
                AppStrings.tr("管理本机目录（SAF）、115 和 WebDAV 书库，可向局域网共享。"), mutedColor, () -> {
                    bootstrap.useLocal();
                    openViewer();
                });
        addModeOption(modeCard, AppStrings.tr("以电纸书原生纯黑白书架打开本机书库"),
                AppStrings.tr("启动本机内嵌服务端并直接进入零 WebView 纯黑白原生书架与墨水屏阅读器。"), mutedColor, () -> {
                    bootstrap.useLocal(true);
                    openViewer();
                });
        addModeOption(modeCard, AppStrings.tr("电纸书模式（连接远程服务器 · 兼容备用）"),
                AppStrings.tr("内置零 WebView 纯黑白原生书架与墨水屏阅读器，支持全刷、实体键和条漫按屏步进。\n提示：纯墨水屏设备也可选装独立轻量专版「MangaAlpha 墨水屏（mangaalpha-eink.apk）」。"),
                mutedColor, () -> connectRemote(true));
        container.addView(modeCard);

        LinearLayout preferenceCard = makeCard(cardColor);
        preferenceCard.addView(makeSectionTitle(AppStrings.tr("阅读器偏好"), textColor));
        webReaderSwitch = new Switch(this);
        webReaderSwitch.setText(AppStrings.tr("使用网页内置阅读器（备用开关）"));
        webReaderSwitch.setTextColor(textColor);
        webReaderSwitch.setEnabled(false);
        webReaderSwitch.setOnCheckedChangeListener((view, checked) -> {
            if (!updatingUi) saveReaderPreference(checked);
        });
        preferenceCard.addView(webReaderSwitch);
        readerStatus = new TextView(this);
        readerStatus.setTextColor(mutedColor);
        readerStatus.setTextSize(12.5f);
        readerStatus.setPadding(0, dp(6), 0, 0);
        preferenceCard.addView(readerStatus);
        webReaderCompatHint = new TextView(this);
        webReaderCompatHint.setTextColor(dark ? 0xFFF2C066 : 0xFF9A5A00);
        webReaderCompatHint.setTextSize(12.5f);
        webReaderCompatHint.setPadding(0, dp(6), 0, 0);
        webReaderCompatHint.setVisibility(View.GONE);
        preferenceCard.addView(webReaderCompatHint);
        container.addView(preferenceCard);

        // Card 1.25: E-Ink Hardware Probe (no ADB / no Root, visible only in e-ink mode)
        einkProbeCard = makeCard(cardColor);
        einkProbeCard.addView(makeSectionTitle(AppStrings.tr("墨水屏硬件探测（免 ADB）"), textColor));
        TextView einkProbeDesc = new TextView(this);
        einkProbeDesc.setText(AppStrings.tr("用于排查或适配水波纹翻页与硬件全刷。可先点击「记录基线」，切到系统内置阅读器开启水波纹翻页后再切回上报；严格过滤设备名、序列号、账号等隐私。"));
        einkProbeDesc.setTextSize(12.5f);
        einkProbeDesc.setTextColor(mutedColor);
        einkProbeDesc.setPadding(0, dp(4), 0, dp(8));
        einkProbeCard.addView(einkProbeDesc);

        einkProbeStatusView = new TextView(this);
        einkProbeStatusView.setTextSize(12.5f);
        einkProbeStatusView.setTextColor(mutedColor);
        einkProbeStatusView.setPadding(0, 0, 0, dp(8));
        einkProbeCard.addView(einkProbeStatusView);

        markEinkBaselineBtn = makeRowButton(AppStrings.tr("记录基线（翻页前点）"));
        markEinkBaselineBtn.setSingleLine(false);
        markEinkBaselineBtn.setOnClickListener(v -> markEinkProbeBaseline());
        LinearLayout.LayoutParams baselineLp = new LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT);
        baselineLp.bottomMargin = dp(6);
        einkProbeCard.addView(markEinkBaselineBtn, baselineLp);

        reportEinkProbeBtn = makeRowButton(AppStrings.tr("探测并上报硬件信息"));
        reportEinkProbeBtn.setSingleLine(false);
        reportEinkProbeBtn.setOnClickListener(v -> reportEinkProbe());
        einkProbeCard.addView(reportEinkProbeBtn, new LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT));
        einkProbeCard.setVisibility(View.GONE);
        container.addView(einkProbeCard);

        serviceCard = makeCard(cardColor);
        serviceCard.addView(makeSectionTitle(AppStrings.tr("本机服务状态"), textColor));
        serviceStatusView = new TextView(this);
        serviceStatusView.setTextSize(13.5f);
        serviceStatusView.setTextColor(mutedColor);
        serviceStatusView.setPadding(0, dp(6), 0, dp(10));
        serviceCard.addView(serviceStatusView);

        LinearLayout serviceActions = makeButtonRow();
        Button backBtn = makeRowButton(AppStrings.tr("返回书架"));
        backBtn.setOnClickListener(v -> openViewer());
        Button startBtn = makeRowButton(AppStrings.tr("启动服务"));
        startBtn.setOnClickListener(v -> {
            if (!isLocal()) return;
            try {
                if (localBinding == null || localBinding.isClosed()) {
                    localBinding = EmbeddedServerBinding.startAndBind(
                            this, "manual_start", true, localServerListener);
                } else {
                    localBinding.startServiceAndEnsureRunning();
                }
            } catch (Throwable t) {
                DiagnosticsLog.append(this, "error", "android_service", "manual_start",
                        t.getClass().getSimpleName(), t.getMessage());
                Toast.makeText(this, AppStrings.tr("启动服务失败，请查看诊断日志"), Toast.LENGTH_LONG).show();
            }
            refreshUi();
        });
        Button stopBtn = makeRowButton(AppStrings.tr("停止服务"));
        stopBtn.setOnClickListener(v -> {
            if (!isLocal()) return;
            try {
                ReaderService.LocalBinder svc = localService();
                if (svc != null) svc.stopNow();
                else stopService(new Intent(this, ReaderService.class));
            } catch (Throwable t) {
                DiagnosticsLog.append(this, "error", "android_service", "manual_stop",
                        t.getClass().getSimpleName(), t.getMessage());
            }
            refreshUi();
        });
        addRowButtons(serviceActions, backBtn, startBtn, stopBtn);
        serviceCard.addView(serviceActions);
        container.addView(serviceCard);

        // Card 1.5: App Update (verified SHA256SUMS + PackageInstaller)
        LinearLayout updateCard = makeCard(cardColor);
        updateCard.addView(makeSectionTitle(AppStrings.tr("应用版本与更新"), textColor));
        updateStatusView = new TextView(this);
        updateStatusView.setTextSize(13f);
        updateStatusView.setTextColor(mutedColor);
        updateStatusView.setPadding(0, dp(6), 0, dp(6));
        updateStatusView.setText(AppStrings.tr("正在读取版本信息…"));
        updateCard.addView(updateStatusView);

        updateNotesView = new TextView(this);
        updateNotesView.setTextSize(12f);
        updateNotesView.setTextColor(mutedColor);
        updateNotesView.setBackgroundColor(dark ? 0xFF131720 : 0xFFF8F9FC);
        updateNotesView.setPadding(dp(10), dp(8), dp(10), dp(8));
        updateNotesView.setMaxLines(8);
        updateNotesView.setVisibility(View.GONE);
        LinearLayout.LayoutParams notesLp = new LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT);
        notesLp.bottomMargin = dp(8);
        updateNotesView.setLayoutParams(notesLp);
        updateCard.addView(updateNotesView);

        updateProgressBar = new ProgressBar(this, null, android.R.attr.progressBarStyleHorizontal);
        updateProgressBar.setMax(100);
        updateProgressBar.setVisibility(View.GONE);
        updateCard.addView(updateProgressBar);

        updateProgressText = new TextView(this);
        updateProgressText.setTextSize(12f);
        updateProgressText.setTextColor(mutedColor);
        updateProgressText.setPadding(0, dp(4), 0, dp(8));
        updateProgressText.setVisibility(View.GONE);
        updateCard.addView(updateProgressText);

        LinearLayout updateActions = makeButtonRow();
        checkUpdateBtn = makeRowButton(AppStrings.tr("检查更新"));
        checkUpdateBtn.setOnClickListener(v -> requestUpdateStatus(true));
        installUpdateBtn = makeRowButton(AppStrings.tr("下载并安装更新"));
        installUpdateBtn.setVisibility(View.GONE);
        installUpdateBtn.setOnClickListener(v -> startDownloadAndInstallUpdate());
        addRowButtons(updateActions, checkUpdateBtn, installUpdateBtn);
        updateCard.addView(updateActions);
        container.addView(updateCard);

        // Card 2: LAN Server
        lanCard = makeCard(cardColor);
        lanCard.addView(makeSectionTitle(AppStrings.tr("手机充当局域网服务器（默认关闭）"), textColor));
        TextView lanDesc = new TextView(this);
        lanDesc.setText(AppStrings.tr("开启后额外监听 0.0.0.0:<端口>，局域网浏览器及 Komga / Mihon / Koharia 客户端可按账号密码或 API Key 访问。本机 WebView 仍独立走回环地址保护；重启应用会记住此开关与端口。"));
        lanDesc.setTextSize(12.5f);
        lanDesc.setTextColor(mutedColor);
        lanDesc.setPadding(0, dp(4), 0, dp(10));
        lanCard.addView(lanDesc);

        lanSwitch = new Switch(this);
        lanSwitch.setText(AppStrings.tr("开启局域网访问"));
        lanSwitch.setTextColor(textColor);
        lanSwitch.setOnCheckedChangeListener((buttonView, isChecked) -> {
            if (updatingUi) return;
            applyLanFromControls(isChecked);
        });
        lanCard.addView(lanSwitch);

        LinearLayout portRow = new LinearLayout(this);
        portRow.setOrientation(LinearLayout.HORIZONTAL);
        portRow.setGravity(android.view.Gravity.CENTER_VERTICAL);
        portRow.setPadding(0, dp(8), 0, dp(6));
        TextView portLabel = new TextView(this);
        portLabel.setText(AppStrings.tr("监听端口："));
        portLabel.setTextColor(textColor);
        lanPortInput = new EditText(this);
        lanPortInput.setInputType(InputType.TYPE_CLASS_NUMBER);
        lanPortInput.setTextColor(textColor);
        lanPortInput.setMinWidth(dp(84));
        LinearLayout.LayoutParams portInputLp = new LinearLayout.LayoutParams(
                0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f);
        portInputLp.leftMargin = dp(4);
        portInputLp.rightMargin = dp(8);
        lanPortInput.setLayoutParams(portInputLp);
        Button applyPortBtn = makeRowButton(AppStrings.tr("应用端口"));
        applyPortBtn.setOnClickListener(v -> applyLanFromControls(lanSwitch.isChecked()));
        portRow.addView(portLabel);
        portRow.addView(lanPortInput);
        portRow.addView(applyPortBtn);
        lanCard.addView(portRow);

        lanStatusView = new TextView(this);
        lanStatusView.setTextSize(12.5f);
        lanStatusView.setTextColor(mutedColor);
        lanStatusView.setPadding(0, dp(4), 0, dp(4));
        lanCard.addView(lanStatusView);

        lanAddressesView = new TextView(this);
        lanAddressesView.setTextSize(13f);
        lanAddressesView.setTypeface(Typeface.MONOSPACE);
        lanAddressesView.setTextColor(textColor);
        lanAddressesView.setPadding(0, dp(4), 0, dp(8));
        lanCard.addView(lanAddressesView);

        copyLanBtn = new Button(this);
        copyLanBtn.setText(AppStrings.tr("复制局域网地址"));
        copyLanBtn.setOnClickListener(v -> {
            if (primaryLanUrl.isEmpty()) return;
            ClipboardManager cm = (ClipboardManager) getSystemService(Context.CLIPBOARD_SERVICE);
            if (cm != null) {
                cm.setPrimaryClip(ClipData.newPlainText("MangaAlpha LAN URL", primaryLanUrl));
                Toast.makeText(this, AppStrings.trf("已复制：%s", primaryLanUrl), Toast.LENGTH_SHORT).show();
            }
        });
        lanCard.addView(copyLanBtn);
        container.addView(lanCard);

        // Card 3: Sanitized Diagnostics
        LinearLayout diagCard = makeCard(cardColor);
        diagCard.addView(makeSectionTitle(AppStrings.tr("脱敏诊断日志与导出"), textColor));
        TextView diagDesc = new TextView(this);
        diagDesc.setText(AppStrings.tr("默认精简记录关键阶段与错误，排障时可临时开启详细模式。仅记录脱敏后的版本、阶段、耗时与错误类别，绝不包含密码、Token、Cookie、完整 URL 或私人路径。"));
        diagDesc.setTextSize(12.5f);
        diagDesc.setTextColor(mutedColor);
        diagDesc.setPadding(0, dp(4), 0, dp(10));
        diagCard.addView(diagDesc);

        verboseSwitch = new Switch(this);
        verboseSwitch.setText(AppStrings.tr("详细排障模式"));
        verboseSwitch.setTextColor(textColor);
        verboseSwitch.setOnCheckedChangeListener((buttonView, isChecked) -> {
            if (updatingUi) return;
            ReaderService.LocalBinder svc = localService();
            if (svc != null) {
                svc.setDiagnosticsVerbose(isChecked, this::refreshDiagnosticsPreview);
            } else {
                Toast.makeText(this, AppStrings.tr("服务未运行，启动后可切换详细模式"), Toast.LENGTH_SHORT).show();
                updatingUi = true;
                verboseSwitch.setChecked(false);
                updatingUi = false;
            }
        });
        diagCard.addView(verboseSwitch);

        LinearLayout diagActionsRow1 = makeButtonRow();
        LinearLayout diagActionsRow2 = makeButtonRow();
        Button refreshDiagBtn = makeRowButton(AppStrings.tr("刷新预览"));
        refreshDiagBtn.setOnClickListener(v -> refreshDiagnosticsPreview());
        Button saveDiagBtn = makeRowButton(AppStrings.tr("保存文件"));
        saveDiagBtn.setOnClickListener(v -> startSaveDiagnosticsDocument());
        Button shareDiagBtn = makeRowButton(AppStrings.tr("分享日志"));
        shareDiagBtn.setOnClickListener(v -> shareDiagnosticsText());
        Button clearDiagBtn = makeRowButton(AppStrings.tr("清空日志"));
        clearDiagBtn.setOnClickListener(v -> {
            ReaderService.LocalBinder svc = localService();
            StandardDiagnosticsLog.clearAll(this, svc != null ? svc.getInstance() : null);
            Toast.makeText(this, AppStrings.tr("诊断日志已清空"), Toast.LENGTH_SHORT).show();
            refreshDiagnosticsPreview();
        });
        addRowButtons(diagActionsRow1, refreshDiagBtn, clearDiagBtn);
        addRowButtons(diagActionsRow2, saveDiagBtn, shareDiagBtn);
        diagCard.addView(diagActionsRow1);
        diagCard.addView(diagActionsRow2);

        diagPreviewView = new TextView(this);
        diagPreviewView.setTypeface(Typeface.MONOSPACE);
        diagPreviewView.setTextSize(11f);
        diagPreviewView.setTextColor(mutedColor);
        diagPreviewView.setBackgroundColor(dark ? 0xFF131720 : 0xFFF8F9FC);
        diagPreviewView.setPadding(dp(10), dp(10), dp(10), dp(10));
        diagPreviewView.setTextIsSelectable(true);
        LinearLayout.LayoutParams prevLp = new LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT);
        prevLp.topMargin = dp(10);
        diagPreviewView.setLayoutParams(prevLp);
        diagCard.addView(diagPreviewView);
        container.addView(diagCard);

        setContentView(rootScroll);
        applySystemBars(bgColor, !dark);
        bootstrap.listen(bootstrapListener);
        final Context appCtx = getApplicationContext();
        updateExecutor.execute(() -> UpdateInstaller.cleanupStaleApks(appCtx, activeInstallApk));
        applyMode();
        refreshWebReaderCompatHint();
    }

    private void selectLanguage(String rawCode) {
        String applied = AppStrings.setLanguage(this, rawCode);
        ReaderService.LocalBinder svc = localService();
        if (svc != null) svc.refreshNotificationLanguage();
        refreshLanguageButtons();
        if (!applied.equals(renderedLanguage) && !isFinishing() && !isDestroyed()) {
            recreate();
        }
    }

    private void refreshLanguageButtons() {
        String active = AppStrings.currentLanguage();
        if (languageHintView != null) {
            languageHintView.setText(AppStrings.tr("切换界面语言后立即生效，并与内置网页书架自动同步。"));
        }
        int activeFill = darkTheme ? 0xFF2F6BFF : 0xFF1B5FCC;
        int activeText = 0xFFFFFFFF;
        int idleFill = darkTheme ? 0xFF252C3A : 0xFFF1F4F9;
        int idleText = darkTheme ? 0xFFEEF1F7 : 0xFF141923;
        int idleStroke = darkTheme ? 0xFF3A445C : 0xFFD0D7E2;
        for (int i = 0; i < languageButtons.size(); i++) {
            Button btn = languageButtons.get(i);
            boolean selected = active.equals(languageButtonCodes.get(i));
            btn.setSelected(selected);
            btn.setTypeface(null, selected ? Typeface.BOLD : Typeface.NORMAL);
            btn.setTextColor(selected ? activeText : idleText);
            GradientDrawable bg = new GradientDrawable();
            bg.setCornerRadius(dp(8));
            bg.setColor(selected ? activeFill : idleFill);
            bg.setStroke(Math.max(1, dp(1)), selected ? activeFill : idleStroke);
            btn.setBackground(bg);
        }
    }

    private void addModeOption(LinearLayout card, String title, String description, int color, Runnable action) {
        Button button = makeRowButton(title);
        button.setSingleLine(false);
        button.setEllipsize(null);
        button.setOnClickListener(v -> action.run());
        card.addView(button, new LinearLayout.LayoutParams(-1, -2));
        TextView summary = new TextView(this);
        summary.setText(description);
        summary.setTextColor(color);
        summary.setPadding(dp(8), 0, dp(8), dp(8));
        card.addView(summary);
    }

    private void connectRemote(boolean eink) {
        try {
            String address = remoteInput.getText().toString();
            if (eink) bootstrap.useEinkRemote(address);
            else bootstrap.useRemote(address);
            remoteInput.clearFocus();
            remoteInput.setText(bootstrap.remoteUrl());
            openViewer();
        } catch (IllegalArgumentException e) {
            String msg = e.getMessage();
            remoteInput.setError(msg != null ? AppStrings.tr(msg) : null);
        }
    }

    private boolean isLocal() {
        return mode == AppBootstrapPrefs.Mode.LOCAL;
    }

    private void applyMode() {
        AppBootstrapPrefs.Mode next = bootstrap.mode();
        String address = bootstrap.remoteUrl();
        boolean nextEink = bootstrap.isEinkMode();
        if (mode == next && address.equals(remoteAddress) && einkMode == nextEink) return;
        if (isLocal() && next != AppBootstrapPrefs.Mode.LOCAL) {
            ReaderService.LocalBinder svc = localService();
            if (svc != null) svc.stopNow();
            else stopService(new Intent(this, ReaderService.class));
            disconnectLocal();
        }
        mode = next;
        einkMode = nextEink;
        remoteAddress = address;
        modeStatus.setText(AppStrings.tr(isLocal() && einkMode ? "当前使用本机内嵌服务端模式（原生电纸书书架）"
                : isLocal() ? "当前使用本机内嵌服务端模式"
                : einkMode ? "当前使用电纸书模式（原生纯黑白书架）"
                : mode == AppBootstrapPrefs.Mode.REMOTE ? "当前使用网页壳模式（远程服务器）"
                : "尚未配置服务器地址"));
        remoteInput.setText(address);
        serviceCard.setVisibility(isLocal() ? View.VISIBLE : View.GONE);
        lanCard.setVisibility(isLocal() ? View.VISIBLE : View.GONE);
        verboseSwitch.setVisibility(isLocal() ? View.VISIBLE : View.GONE);
        einkProbeCard.setVisibility(einkMode ? View.VISIBLE : View.GONE);
        refreshEinkProbeUi();
        resetUpdateStatus();
        if (isLocal()) connectLocal();
        refreshUi();
        refreshReaderPreference(true);
    }

    private void openViewer() {
        Class<?> target = bootstrap != null && bootstrap.isEinkMode()
                ? EinkBookshelfActivity.class
                : io.github.xjogger.fakekomga115.mihon.StandardMihonActivity.class;
        startActivity(new Intent(this, target)
                .addFlags(Intent.FLAG_ACTIVITY_CLEAR_TOP | Intent.FLAG_ACTIVITY_SINGLE_TOP));
        finish();
    }

    private void connectLocal() {
        if (isLocal() && (localBinding == null || localBinding.isClosed())) {
            localBinding = EmbeddedServerBinding.bindExisting(this, "settings_bind", localServerListener);
        }
    }

    private void disconnectLocal() {
        if (localBinding != null) {
            localBinding.close();
            localBinding = null;
        }
    }

    private ReaderPreferences.Session readerSession() {
        ServerOrigin target = null;
        try {
            ReaderService.LocalBinder svc = localService();
            if (mode == AppBootstrapPrefs.Mode.REMOTE) target = ServerOrigin.parse(remoteAddress);
            else if (isLocal() && svc != null && svc.getInstance() != null) {
                target = ServerOrigin.parse(svc.getInstance().origin());
            }
        } catch (IllegalArgumentException ignored) {}
        return new ReaderPreferences.Session(target, isLocal());
    }

    private void refreshReaderPreference(boolean force) {
        ReaderPreferences.Session session = readerSession();
        if (!force && preferenceSession != null && session.key.equals(preferenceSession.key)
                && sameTarget(session.origin, preferenceSession.origin)) return;
        preferenceSession = session;
        preferenceUserId = null;
        int sequence = ++preferenceSequence;
        webReaderSwitch.setEnabled(false);
        if (einkMode) {
            updatingUi = true;
            webReaderSwitch.setChecked(false);
            updatingUi = false;
            readerStatus.setText(AppStrings.tr("电纸书模式始终使用原生阅读器。"));
            return;
        }
        readerStatus.setText(AppStrings.tr("正在读取阅读器偏好…"));
        preferenceExecutor.execute(() -> {
            ReaderPreferences.State state = ReaderPreferences.load(session);
            runOnUiThread(() -> applyReaderPreference(sequence, session, state));
        });
    }

    private static boolean sameTarget(ServerOrigin left, ServerOrigin right) {
        return left == null ? right == null : right != null && left.url.equals(right.url);
    }

    private void saveReaderPreference(boolean value) {
        ReaderPreferences.Session session = preferenceSession;
        if (session == null) return;
        String userId = preferenceUserId;
        int sequence = ++preferenceSequence;
        readerStatus.setText(AppStrings.tr("正在保存…"));
        webReaderSwitch.setEnabled(false);
        preferenceExecutor.execute(() -> {
            ReaderPreferences.State state = ReaderPreferences.save(session, userId, value);
            runOnUiThread(() -> applyReaderPreference(sequence, session, state));
        });
    }

    private void applyReaderPreference(int sequence, ReaderPreferences.Session session, ReaderPreferences.State state) {
        if (isFinishing() || isDestroyed() || sequence != preferenceSequence) return;
        if (state == null || !session.current()) {
            refreshReaderPreference(true);
            return;
        }
        preferenceUserId = state.userId;
        updatingUi = true;
        webReaderSwitch.setChecked(state.useWebReader);
        webReaderSwitch.setEnabled(true);
        updatingUi = false;
        readerStatus.setText(AppStrings.tr(state.synced ? "与当前账号同步"
                : "仅在本次运行中生效。请检查登录状态、网络或服务端版本。"));
    }

    private void refreshWebReaderCompatHint() {
        if (webReaderCompatHint == null) return;
        int chromiumMajor = WebViewCompat.detectChromiumMajor(this);
        if (!WebViewCompat.isBelowWebReaderMinimum(chromiumMajor)) {
            webReaderCompatHint.setText("");
            webReaderCompatHint.setVisibility(View.GONE);
        } else {
            webReaderCompatHint.setText(AppStrings.trf(
                    "当前系统 WebView 内核为 Chromium v%1$d，内置网页阅读器需要 Chromium %2$d+，建议继续使用原生阅读器或升级系统 WebView。",
                    chromiumMajor, WebViewCompat.MIN_WEB_READER_CHROMIUM_MAJOR));
            webReaderCompatHint.setVisibility(View.VISIBLE);
        }
    }

    @SuppressWarnings("deprecation")
    private void applySystemBars(int bgColor, boolean lightIcons) {
        try {
            Window window = getWindow();
            if (window == null) return;
            View decor = window.getDecorView();
            if (decor == null) return;
            if (Build.VERSION.SDK_INT < 35) {
                window.setStatusBarColor(bgColor);
                window.setNavigationBarColor(bgColor);
            }
            if (Build.VERSION.SDK_INT >= 30) {
                WindowInsetsController ctrl = window.getInsetsController();
                if (ctrl != null) {
                    int mask = WindowInsetsController.APPEARANCE_LIGHT_STATUS_BARS
                            | WindowInsetsController.APPEARANCE_LIGHT_NAVIGATION_BARS;
                    ctrl.setSystemBarsAppearance(lightIcons ? mask : 0, mask);
                }
            } else {
                int flags = decor.getSystemUiVisibility();
                int mask = View.SYSTEM_UI_FLAG_LIGHT_STATUS_BAR | View.SYSTEM_UI_FLAG_LIGHT_NAVIGATION_BAR;
                if (lightIcons) flags |= mask;
                else flags &= ~mask;
                decor.setSystemUiVisibility(flags);
            }
        } catch (Throwable t) {
            DiagnosticsLog.append(this, "warn", "android_ui", "system_bars",
                    t.getClass().getSimpleName(), t.getMessage());
        }
    }

    private void applyLanFromControls(boolean enabled) {
        if (!isLocal()) return;
        int port = ReaderService.DEFAULT_LAN_PORT;
        try {
            port = Integer.parseInt(lanPortInput.getText().toString().trim());
        } catch (NumberFormatException ignored) {}
        if (port < 1024 || port > 65535) {
            Toast.makeText(this, AppStrings.tr("端口号须在 1024 到 65535 之间"), Toast.LENGTH_SHORT).show();
            refreshUi();
            return;
        }
        ReaderService.LocalBinder svc = localService();
        if (svc != null) {
            svc.applyLanConfig(enabled, port, this::refreshUi);
        } else {
            getSharedPreferences(ReaderService.PREFS, MODE_PRIVATE).edit()
                    .putBoolean(ReaderService.KEY_LAN_ENABLED, enabled)
                    .putInt(ReaderService.KEY_LAN_PORT, port)
                    .apply();
            Toast.makeText(this, AppStrings.tr("已保存设置，将在服务启动后生效"), Toast.LENGTH_SHORT).show();
            refreshUi();
        }
    }

    private void refreshUi() {
        if (isFinishing() || isDestroyed()) return;
        if (!isLocal()) {
            refreshDiagnosticsPreview();
            return;
        }
        updatingUi = true;
        try {
            ReaderService.LocalBinder svc = localService();
            SharedPreferences prefs = getSharedPreferences(ReaderService.PREFS, MODE_PRIVATE);
            boolean lanPref = svc != null ? svc.isLanEnabledPref() : prefs.getBoolean(ReaderService.KEY_LAN_ENABLED, false);
            int lanPort = svc != null ? svc.getLanPortPref() : prefs.getInt(ReaderService.KEY_LAN_PORT, ReaderService.DEFAULT_LAN_PORT);

            if (svc != null && svc.isRunning()) {
                Instance inst = svc.getInstance();
                serviceStatusView.setText(AppStrings.trf("运行中（本机回环：%s）", inst != null ? inst.origin() : "-"));
            } else if (svc != null && svc.isStarting()) {
                serviceStatusView.setText(AppStrings.tr("正在启动本机书库…"));
            } else {
                serviceStatusView.setText(svc != null ? AppStrings.tr(svc.getMessage()) : AppStrings.tr("未连接到后台服务"));
            }

            lanSwitch.setChecked(lanPref);
            if (!lanPortInput.hasFocus()) {
                lanPortInput.setText(String.valueOf(lanPort));
            }

            boolean lanActive = svc != null && svc.isLanActive();
            int activePort = svc != null ? svc.getLanActivePort() : 0;
            String lanErr = svc != null ? svc.getLanError() : "";

            if (lanActive) {
                lanStatusView.setText(AppStrings.trf("状态：已开启局域网监听（0.0.0.0:%d）", activePort));
                List<String> urls = listLanUrls(activePort);
                primaryLanUrl = urls.isEmpty() ? "" : urls.get(0);
                if (urls.isEmpty()) {
                    lanAddressesView.setText(AppStrings.tr("未检测到活跃的局域网 Wi-Fi/以太网 IPv4 地址"));
                    copyLanBtn.setVisibility(View.GONE);
                } else {
                    StringBuilder sb = new StringBuilder();
                    for (String u : urls) {
                        if (sb.length() > 0) sb.append('\n');
                        sb.append(u);
                    }
                    lanAddressesView.setText(sb.toString());
                    copyLanBtn.setVisibility(View.VISIBLE);
                }
            } else {
                primaryLanUrl = "";
                copyLanBtn.setVisibility(View.GONE);
                lanAddressesView.setText("");
                if (lanErr != null && !lanErr.isEmpty()) {
                    lanStatusView.setText(AppStrings.trf("状态：未开启（原因：%s）", AppStrings.tr(lanErr)));
                } else if (lanPref) {
                    lanStatusView.setText(AppStrings.tr("状态：已配置开启，等待本机服务就绪"));
                } else {
                    lanStatusView.setText(AppStrings.tr("状态：已关闭（仅本机回环可访问）"));
                }
            }

            Instance inst = svc != null ? svc.getInstance() : null;
            verboseSwitch.setChecked(inst != null && inst.diagnosticsVerbose());
        } catch (Throwable t) {
            DiagnosticsLog.append(this, "error", "android_ui", "refresh_settings",
                    t.getClass().getSimpleName(), t.getMessage());
        } finally {
            updatingUi = false;
        }
        refreshDiagnosticsPreview();
    }

    private void refreshDiagnosticsPreview() {
        if (isFinishing() || isDestroyed() || diagExecutor.isShutdown()) return;
        final int seq = diagSeq.incrementAndGet();
        final ReaderService.LocalBinder svc = localService();
        final Instance inst = svc != null ? svc.getInstance() : null;
        final Context appCtx = getApplicationContext();
        try {
            diagExecutor.execute(() -> {
                String text;
                try {
                    text = StandardDiagnosticsLog.buildExportText(appCtx, inst);
                } catch (Throwable t) {
                    DiagnosticsLog.append(appCtx, "error", "android_diag", "preview",
                            t.getClass().getSimpleName(), t.getMessage());
                    text = AppStrings.trf("# 诊断日志加载失败\n%s", t.getClass().getSimpleName());
                }
                final String shown = text.length() > 8000 ? text.substring(text.length() - 8000) : text;
                runOnUiThread(() -> {
                    if (seq != diagSeq.get() || isFinishing() || isDestroyed()) return;
                    diagPreviewView.setText(shown);
                });
            });
        } catch (RuntimeException ignored) {}
    }

    private void startSaveDiagnosticsDocument() {
        if (isFinishing() || isDestroyed() || diagExecutor.isShutdown()) return;
        final ReaderService.LocalBinder svc = localService();
        final Instance inst = svc != null ? svc.getInstance() : null;
        final Context appCtx = getApplicationContext();
        try {
            diagExecutor.execute(() -> {
                final String text = StandardDiagnosticsLog.buildExportText(appCtx, inst);
                runOnUiThread(() -> {
                    if (isFinishing() || isDestroyed()) return;
                    pendingExportText = text;
                    String ts = new SimpleDateFormat("yyyyMMdd-HHmmss", Locale.US).format(new Date());
                    Intent intent = new Intent(Intent.ACTION_CREATE_DOCUMENT);
                    intent.addCategory(Intent.CATEGORY_OPENABLE);
                    intent.setType("text/plain");
                    intent.putExtra(Intent.EXTRA_TITLE, "mangaalpha-android-diagnostics-" + ts + ".txt");
                    try {
                        startActivityForResult(intent, EXPORT_DOCUMENT);
                    } catch (Throwable e) {
                        shareDiagnosticsText();
                    }
                });
            });
        } catch (RuntimeException ignored) {}
    }

    private void shareDiagnosticsText() {
        if (isFinishing() || isDestroyed() || diagExecutor.isShutdown()) return;
        final ReaderService.LocalBinder svc = localService();
        final Instance inst = svc != null ? svc.getInstance() : null;
        final Context appCtx = getApplicationContext();
        try {
            diagExecutor.execute(() -> {
                String text = StandardDiagnosticsLog.buildExportText(appCtx, inst);
                if (text.length() > MAX_SHARE_CHARS) {
                    text = AppStrings.trf("# 提示：日志较长，分享仅包含末尾 %d 字符，完整内容请使用「保存文件」。\n\n", MAX_SHARE_CHARS)
                            + text.substring(text.length() - MAX_SHARE_CHARS);
                }
                final String shareBody = text;
                runOnUiThread(() -> {
                    if (isFinishing() || isDestroyed()) return;
                    Intent send = new Intent(Intent.ACTION_SEND);
                    send.setType("text/plain");
                    send.putExtra(Intent.EXTRA_SUBJECT, "MangaAlpha Android Diagnostics");
                    send.putExtra(Intent.EXTRA_TEXT, shareBody);
                    try {
                        startActivity(Intent.createChooser(send, AppStrings.tr("分享脱敏诊断日志")));
                    } catch (Throwable e) {
                        DiagnosticsLog.append(this, "error", "android_diag", "share",
                                e.getClass().getSimpleName(), e.getMessage());
                        Toast.makeText(this, AppStrings.tr("无法打开分享面板，请改用「保存文件」"), Toast.LENGTH_LONG).show();
                    }
                });
            });
        } catch (RuntimeException ignored) {}
    }

    @Override protected void onActivityResult(int requestCode, int resultCode, Intent data) {
        super.onActivityResult(requestCode, resultCode, data);
        if (requestCode == EXPORT_DOCUMENT && resultCode == RESULT_OK && data != null && data.getData() != null && pendingExportText != null) {
            Uri uri = data.getData();
            try (OutputStream out = getContentResolver().openOutputStream(uri)) {
                if (out != null) {
                    out.write(pendingExportText.getBytes(StandardCharsets.UTF_8));
                    Toast.makeText(this, AppStrings.tr("诊断日志已保存"), Toast.LENGTH_SHORT).show();
                }
            } catch (Exception e) {
                Toast.makeText(this, AppStrings.trf("保存失败：%s", e.getMessage()), Toast.LENGTH_LONG).show();
            } finally {
                pendingExportText = null;
            }
        }
    }

    private static List<String> listLanUrls(int port) {
        List<String> out = new ArrayList<>();
        try {
            Enumeration<NetworkInterface> ifaces = NetworkInterface.getNetworkInterfaces();
            while (ifaces != null && ifaces.hasMoreElements()) {
                NetworkInterface nif = ifaces.nextElement();
                if (!nif.isUp() || nif.isLoopback() || nif.isVirtual()) continue;
                Enumeration<InetAddress> addrs = nif.getInetAddresses();
                while (addrs.hasMoreElements()) {
                    InetAddress addr = addrs.nextElement();
                    if (addr instanceof Inet4Address && !addr.isLoopbackAddress() && !addr.isLinkLocalAddress()) {
                        out.add("http://" + addr.getHostAddress() + ":" + port);
                    }
                }
            }
        } catch (Exception ignored) {}
        return out;
    }

    private LinearLayout makeCard(int bgColor) {
        LinearLayout card = new LinearLayout(this);
        card.setOrientation(LinearLayout.VERTICAL);
        card.setBackgroundColor(bgColor);
        card.setPadding(dp(14), dp(14), dp(14), dp(14));
        LinearLayout.LayoutParams lp = new LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT);
        lp.bottomMargin = dp(14);
        card.setLayoutParams(lp);
        return card;
    }

    private TextView makeSectionTitle(String text, int color) {
        TextView tv = new TextView(this);
        tv.setText(text);
        tv.setTextSize(15.5f);
        tv.setTypeface(null, Typeface.BOLD);
        tv.setTextColor(color);
        return tv;
    }

    private LinearLayout makeButtonRow() {
        LinearLayout row = new LinearLayout(this);
        row.setOrientation(LinearLayout.HORIZONTAL);
        LinearLayout.LayoutParams lp = new LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT);
        lp.topMargin = dp(4);
        row.setLayoutParams(lp);
        return row;
    }

    private Button makeRowButton(String label) {
        Button btn = new Button(this);
        btn.setText(label);
        btn.setAllCaps(false);
        btn.setTextSize(13f);
        btn.setSingleLine(true);
        btn.setEllipsize(android.text.TextUtils.TruncateAt.END);
        btn.setPadding(dp(8), dp(6), dp(8), dp(6));
        btn.setMinimumWidth(0);
        btn.setMinWidth(0);
        return btn;
    }

    private void addRowButtons(LinearLayout row, Button... buttons) {
        for (int i = 0; i < buttons.length; i++) {
            LinearLayout.LayoutParams lp = new LinearLayout.LayoutParams(
                    0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f);
            if (i > 0) lp.leftMargin = dp(6);
            buttons[i].setLayoutParams(lp);
            row.addView(buttons[i]);
        }
    }

    private int dp(int value) {
        return Math.round(value * getResources().getDisplayMetrics().density);
    }

    @Override protected void onPause() {
        activityResumed = false;
        super.onPause();
    }

    @Override protected void onResume() {
        super.onResume();
        activityResumed = true;
        String latestLang = AppStrings.init(this);
        if (!latestLang.equals(renderedLanguage) && !isFinishing() && !isDestroyed()) {
            recreate();
            return;
        }
        refreshLanguageButtons();
        applyMode();
        refreshWebReaderCompatHint();
        refreshEinkProbeUi();
        if (isLocal()) connectLocal();
        else if (!updateBusy && remoteRelease == null) applyCachedRemoteUpdateIfAvailable();
        if (preferenceSession != null && !preferenceSession.current()) refreshReaderPreference(true);
        if (pendingInstallApk != null) {
            if (!pendingSystemSessionOnly) {
                File apk = pendingInstallApk;
                pendingInstallApk = null;
                if (apk.isFile()) {
                    launchApkInstaller(apk);
                }
            } else if (UpdateInstaller.canInstallPackages(this)) {
                File apk = pendingInstallApk;
                pendingInstallApk = null;
                pendingSystemSessionOnly = false;
                installWithSystemSession(apk);
            }
        } else if (pendingDownloadAfterPerm && UpdateInstaller.canInstallPackages(this)) {
            pendingDownloadAfterPerm = false;
            startDownloadAndInstallUpdate();
        }
    }

    private void resetUpdateStatus() {
        updateSequence++;
        updateBusy = false;
        updateCheckedOnConnect = false;
        updateHasNew = false;
        updateLatestVersion = "";
        updateAssetName = "";
        updateAssetUrl = "";
        remoteRelease = null;
        pendingDownloadAfterPerm = false;
        pendingInstallApk = null;
        pendingSystemSessionOnly = false;
        checkUpdateBtn.setEnabled(true);
        installUpdateBtn.setEnabled(true);
        installUpdateBtn.setVisibility(View.GONE);
        updateNotesView.setVisibility(View.GONE);
        updateProgressBar.setVisibility(View.GONE);
        updateProgressText.setVisibility(View.GONE);
        String current = GitHubApkUpdater.currentVersion(this);
        updateStatusView.setText(AppStrings.trf("当前版本：%s", current.isEmpty() ? AppStrings.tr("未知") : current));
        if (!isLocal()) {
            applyCachedRemoteUpdateIfAvailable();
        }
    }

    private void applyCachedRemoteUpdateIfAvailable() {
        if (isLocal() || updateBusy) return;
        GitHubApkUpdater.Release cached = AutoUpdateChecker.getCachedAvailableRelease(this, true);
        if (cached == null) return;
        applyRemoteRelease(cached, GitHubApkUpdater.currentVersion(this));
    }

    private void applyRemoteRelease(GitHubApkUpdater.Release release, String installed) {
        remoteRelease = release;
        updateHasNew = GitHubApkUpdater.newer(release.version, installed);
        updateLatestVersion = release.version;
        boolean installable = updateHasNew && release.apk != null && release.checksums != null;
        String detail = updateHasNew
                ? AppStrings.trf("发现新版本 %s", release.version)
                : AppStrings.trf("最新版本 %s", release.version);
        if (updateHasNew && !installable) detail += AppStrings.tr("（缺少 ARM64 APK 或校验文件）");
        else if (installable && release.apkSize > 0) detail += " · " + formatMiB(release.apkSize);
        updateStatusView.setText(AppStrings.trf("当前版本：%s", installed.isEmpty() ? AppStrings.tr("未知") : installed)
                + "\n" + detail);
        if (updateHasNew && !release.notes.isEmpty()) {
            String localizedNotes = AppStrings.tr(release.notes);
            updateNotesView.setText(localizedNotes.substring(0, Math.min(600, localizedNotes.length())));
            updateNotesView.setVisibility(View.VISIBLE);
        } else {
            updateNotesView.setVisibility(View.GONE);
        }
        installUpdateBtn.setText(AppStrings.trf("下载并安装 %s", release.version));
        installUpdateBtn.setVisibility(installable ? View.VISIBLE : View.GONE);
    }

    private void checkGitHub() {
        int sequence = ++updateSequence;
        updateBusy = true;
        checkUpdateBtn.setEnabled(false);
        installUpdateBtn.setVisibility(View.GONE);
        updateNotesView.setVisibility(View.GONE);
        String installed = GitHubApkUpdater.currentVersion(this);
        updateStatusView.setText(AppStrings.tr("正在检查 GitHub 最新版本…"));
        final Context appCtx = getApplicationContext();
        updateExecutor.execute(() -> {
            try {
                GitHubApkUpdater.Release release = GitHubApkUpdater.latest(
                        GitHubApkUpdater.defaultAssetName(), installed);
                AutoUpdateChecker.recordManualCheckResult(appCtx, release);
                runOnUiThread(() -> {
                    if (!updateIsCurrent(sequence)) return;
                    updateBusy = false;
                    checkUpdateBtn.setEnabled(true);
                    applyRemoteRelease(release, installed);
                });
            } catch (Exception e) {
                runOnUiThread(() -> {
                    if (!updateIsCurrent(sequence)) return;
                    updateBusy = false;
                    checkUpdateBtn.setEnabled(true);
                    updateStatusView.setText(AppStrings.tr("无法检查 GitHub 更新，请稍后重试。"));
                });
            }
        });
    }

    private boolean updateIsCurrent(int sequence) {
        return sequence == updateSequence && !isFinishing() && !isDestroyed();
    }

    private void requestUpdateStatus(boolean force) {
        if (updateBusy) return;
        if (!isLocal()) {
            if (!force && CellularNetworkGuard.isMetered(this)) {
                DiagnosticsLog.append(this, "info", "android_update", "metered_skip", "", "已跳过计费网络上的自动更新检查");
                return;
            }
            checkGitHub();
            return;
        }
        ReaderService.LocalBinder svc = localService();
        if (svc == null || !svc.isRunning()) {
            String cur = svc != null ? svc.getAppVersionName() : "";
            updateStatusView.setText(cur.isEmpty()
                    ? AppStrings.tr("本机服务启动后可检查更新")
                    : AppStrings.trf("当前版本：%s · 本机服务启动后可检查更新", cur));
            return;
        }
        updateBusy = true;
        checkUpdateBtn.setEnabled(false);
        installUpdateBtn.setEnabled(false);
        if (force) {
            updateStatusView.setText(AppStrings.tr("正在检查 GitHub 最新版本（自动复用 Bangumi 网络代理配置）…"));
        }
        int sequence = ++updateSequence;
        svc.checkUpdate(force, (json, error) -> {
            if (!updateIsCurrent(sequence)) return;
            updateBusy = false;
            checkUpdateBtn.setEnabled(true);
            installUpdateBtn.setEnabled(true);
            if (error != null || json == null) {
                updateStatusView.setText(AppStrings.trf("检查更新失败：%s",
                        error != null ? AppStrings.tr(error) : AppStrings.tr("未知错误")));
                return;
            }
            applyUpdateStatusJson(json, force);
        });
    }

    private void applyUpdateStatusJson(String json, boolean manual) {
        try {
            ReaderService.LocalBinder svc = localService();
            JSONObject obj = new JSONObject(json);
            String cur = obj.optString("currentVersion", "");
            if (cur.isEmpty() && svc != null) cur = svc.getAppVersionName();
            String latest = obj.optString("latestVersion", "");
            boolean hasUpdate = obj.optBoolean("hasUpdate", false);
            String assetName = obj.optString("assetName", "");
            String assetUrl = obj.optString("assetUrl", "");
            long assetSize = obj.optLong("assetSize", 0L);
            String notes = obj.optString("releaseNotes", "").trim();
            String lastErr = obj.optString("lastError", "").trim();
            String checkedAt = obj.optString("checkedAt", "").trim();

            updateHasNew = hasUpdate;
            updateLatestVersion = latest;
            updateAssetName = !assetName.isEmpty() ? assetName : assetUrl;
            updateAssetUrl = assetUrl;

            if (!lastErr.isEmpty() && manual) {
                updateStatusView.setText(AppStrings.trf("当前版本：%1$s\n检查失败：%2$s", cur, AppStrings.tr(lastErr)));
            } else if (hasUpdate && !latest.isEmpty()) {
                String sizeHint = assetSize > 0 ? AppStrings.trf(" · 安装包约 %s", formatMiB(assetSize)) : "";
                updateStatusView.setText(AppStrings.trf(
                        "当前版本：%1$s → 发现新版本：%2$s%3$s\n下载时自动校验 SHA256SUMS 完整性。",
                        cur, latest, sizeHint));
            } else if (!latest.isEmpty()) {
                String checkedSuffix = checkedAt.isEmpty()
                        ? ""
                        : AppStrings.trf("\n最近检查：%s", checkedAt.replace("T", " ").replace("Z", " UTC"));
                updateStatusView.setText(AppStrings.trf("当前版本：%1$s（已是最新版本 %2$s）%3$s",
                        cur, latest, checkedSuffix));
            } else {
                updateStatusView.setText(AppStrings.trf("当前版本：%s · 尚未检查更新", cur.isEmpty() ? "-" : cur));
            }

            if (hasUpdate && !notes.isEmpty()) {
                String localizedNotes = AppStrings.tr(notes);
                updateNotesView.setText(localizedNotes.length() > 600 ? localizedNotes.substring(0, 600) + "…" : localizedNotes);
                updateNotesView.setVisibility(View.VISIBLE);
            } else {
                updateNotesView.setVisibility(View.GONE);
            }

            if (hasUpdate && !assetUrl.isEmpty()) {
                installUpdateBtn.setText(AppStrings.trf("下载并安装 %s", latest));
                installUpdateBtn.setVisibility(View.VISIBLE);
            } else {
                installUpdateBtn.setVisibility(View.GONE);
            }
        } catch (Throwable t) {
            updateStatusView.setText(AppStrings.trf("解析更新状态失败：%s", t.getMessage()));
        }
    }

    private void startDownloadAndInstallUpdate() {
        startDownloadAndInstallUpdate(false);
    }

    private void startDownloadAndInstallUpdate(boolean meteredApproved) {
        if (updateBusy || !updateHasNew) return;
        final boolean local = isLocal();
        final GitHubApkUpdater.Release release = remoteRelease;
        if (local && updateAssetUrl.isEmpty()) return;
        if (!local && (release == null || release.apk == null || release.checksums == null)) return;
        final ReaderService.LocalBinder svc = localService();
        if (local && (svc == null || !svc.isRunning())) {
            Toast.makeText(this, AppStrings.tr("请先启动本机书库服务"), Toast.LENGTH_SHORT).show();
            return;
        }
        if (!UpdateInstaller.shouldSkipUnknownSourcesPrecheck(this) && !UpdateInstaller.canInstallPackages(this)) {
            pendingDownloadAfterPerm = true;
            Toast.makeText(this, AppStrings.tr("请先开启「允许安装未知应用」，返回后将自动继续下载更新"), Toast.LENGTH_LONG).show();
            try {
                UpdateInstaller.openInstallPermissionSettings(this);
            } catch (Throwable t) {
                pendingDownloadAfterPerm = false;
                Toast.makeText(this, AppStrings.trf("无法打开安装权限设置：%s", t.getMessage()), Toast.LENGTH_LONG).show();
            }
            return;
        }

        if (!meteredApproved && CellularNetworkGuard.isMetered(this)) {
            int sequence = updateSequence;
            new AlertDialog.Builder(this)
                    .setMessage(AppStrings.tr("当前正使用移动蜂窝网络，下载安装包可能消耗较多流量，是否继续？"))
                    .setPositiveButton(AppStrings.tr("继续下载"), (dialog, which) -> {
                        if (updateIsCurrent(sequence)) startDownloadAndInstallUpdate(true);
                    })
                    .setNegativeButton(AppStrings.tr("取消"), null)
                    .show();
            return;
        }

        updateBusy = true;
        checkUpdateBtn.setEnabled(false);
        installUpdateBtn.setEnabled(false);
        updateProgressBar.setVisibility(View.VISIBLE);
        updateProgressBar.setIndeterminate(true);
        updateProgressText.setVisibility(View.VISIBLE);
        updateProgressText.setText(AppStrings.trf("正在获取 SHA256SUMS 并准备下载 %s…", updateLatestVersion));

        int sequence = ++updateSequence;
        ReaderService.UpdateProgressListener onProgress = (downloaded, total) -> {
            if (!updateIsCurrent(sequence)) return;
            if (total > 0) {
                int pct = (int) Math.min(100, Math.max(0, (downloaded * 100L) / total));
                updateProgressBar.setIndeterminate(false);
                updateProgressBar.setProgress(pct);
                updateProgressText.setText(AppStrings.trf("正在下载更新包：%1$s / %2$s (%3$d%%)",
                        formatMiB(downloaded), formatMiB(total), pct));
            } else {
                updateProgressBar.setIndeterminate(true);
                updateProgressText.setText(AppStrings.trf("正在下载更新包：已接收 %s", formatMiB(downloaded)));
            }
        };
        ReaderService.UpdateDownloadCallback onComplete = (apkFile, error) -> {
            if (!updateIsCurrent(sequence)) {
                return;
            }
            updateBusy = false;
            checkUpdateBtn.setEnabled(true);
            installUpdateBtn.setEnabled(true);
            if (error != null || apkFile == null) {
                updateProgressBar.setVisibility(View.GONE);
                String resolvedErr = error != null ? AppStrings.tr(error) : AppStrings.tr("未知错误");
                updateProgressText.setText(AppStrings.trf("下载或 SHA256 校验失败：%s", resolvedErr));
                Toast.makeText(this, AppStrings.trf("更新失败：%s", resolvedErr), Toast.LENGTH_LONG).show();
                return;
            }
            updateProgressBar.setIndeterminate(false);
            updateProgressBar.setProgress(100);
            updateProgressText.setText(AppStrings.tr("SHA256 校验通过，正在调用安装器…"));
            launchApkInstaller(apkFile);
        };
        if (local) {
            svc.downloadVerifiedUpdate(meteredApproved, updateLatestVersion, updateAssetName, onProgress, onComplete);
        } else {
            updateExecutor.execute(() -> {
                try {
                    if (!meteredApproved && CellularNetworkGuard.isMetered(this)) {
                        DiagnosticsLog.append(this, "info", "android_update", "metered_skip",
                                "", "已跳过未经确认的计费网络更新下载");
                        runOnUiThread(() -> onComplete.onResult(null, AppStrings.tr("网络已切换，请重新确认下载")));
                        return;
                    }
                    File apk = GitHubApkUpdater.download(this, release,
                            (done, total) -> runOnUiThread(() -> onProgress.onProgress(done, total)));
                    runOnUiThread(() -> onComplete.onResult(apk, null));
                } catch (Exception e) {
                    String error = e instanceof java.io.IOException
                            ? DiagnosticsLog.sanitize(e.getMessage()) : AppStrings.tr("无法获取 GitHub 安装包");
                    runOnUiThread(() -> onComplete.onResult(null, error));
                }
            });
        }
    }

    private void deferInstallUntilForeground(File apkFile) {
        pendingInstallApk = apkFile;
        pendingSystemSessionOnly = false;
        UpdateInstaller.markProtectedApk(this, apkFile);
        updateProgressBar.setVisibility(View.VISIBLE);
        updateProgressBar.setIndeterminate(false);
        updateProgressBar.setProgress(100);
        updateProgressText.setVisibility(View.VISIBLE);
        updateProgressText.setText(AppStrings.tr("更新包已就绪，回到前台继续安装"));
    }

    private void launchApkInstaller(File apkFile) {
        if (apkFile == null || !apkFile.isFile() || isFinishing() || isDestroyed()) return;
        activeInstallApk = apkFile;
        UpdateInstaller.markProtectedApk(this, apkFile);
        if (!activityResumed) {
            deferInstallUntilForeground(apkFile);
            return;
        }
        UpdateInstaller.RoutePlan plan = UpdateInstaller.resolveRoute(this, apkFile);
        if (plan.action == UpdateInstaller.RouteAction.DIRECT_THIRD_PARTY && plan.defaultThirdParty != null) {
            updateProgressText.setText(AppStrings.tr("正在调用安装器…"));
            if (UpdateInstaller.launchExplicitInstaller(
                    this, plan.viewIntent, plan.contentUri, plan.defaultThirdParty.component)) {
                return;
            }
            // Silent fallback to PackageInstaller.Session when explicit launch fails.
            installWithSystemSession(apkFile);
            return;
        }
        if (plan.action == UpdateInstaller.RouteAction.CHOOSE_INSTALLER && !plan.thirdPartyCandidates.isEmpty()) {
            showInstallerChooserDialog(apkFile, plan);
            return;
        }
        installWithSystemSession(apkFile);
    }

    private void showInstallerChooserDialog(File apkFile, UpdateInstaller.RoutePlan plan) {
        if (isFinishing() || isDestroyed()) return;
        if (!activityResumed) {
            deferInstallUntilForeground(apkFile);
            return;
        }
        List<UpdateInstaller.InstallerCandidate> candidates = plan.thirdPartyCandidates;
        CharSequence[] items = new CharSequence[candidates.size() + 1];
        for (int i = 0; i < candidates.size(); i++) {
            items[i] = UpdateInstaller.formatCandidateChoiceLabel(candidates.get(i));
        }
        items[candidates.size()] = AppStrings.tr("系统默认安装器");
        new AlertDialog.Builder(this)
                .setTitle(AppStrings.tr("选择安装方式"))
                .setItems(items, (dialog, which) -> {
                    if (isFinishing() || isDestroyed()) return;
                    if (!activityResumed) {
                        deferInstallUntilForeground(apkFile);
                        return;
                    }
                    if (which >= 0 && which < candidates.size()) {
                        UpdateInstaller.InstallerCandidate chosen = candidates.get(which);
                        UpdateInstaller.markProtectedApk(SettingsActivity.this, apkFile);
                        updateProgressText.setText(AppStrings.tr("正在调用安装器…"));
                        if (!UpdateInstaller.launchExplicitInstaller(
                                SettingsActivity.this, plan.viewIntent, plan.contentUri, chosen.component)) {
                            installWithSystemSession(apkFile);
                        }
                    } else {
                        installWithSystemSession(apkFile);
                    }
                })
                .setNegativeButton(AppStrings.tr("取消"), (dialog, which) -> updateProgressText.setText(AppStrings.tr("已取消选择安装器")))
                .setOnCancelListener(dialog -> updateProgressText.setText(AppStrings.tr("已取消选择安装器")))
                .show();
    }

    private void installWithSystemSession(File apkFile) {
        if (apkFile == null || !apkFile.isFile() || isFinishing() || isDestroyed()) return;
        UpdateInstaller.markProtectedApk(this, apkFile);
        if (!UpdateInstaller.canInstallPackages(this)) {
            pendingInstallApk = apkFile;
            pendingSystemSessionOnly = true;
            Toast.makeText(this, AppStrings.tr("请授予安装未知应用权限后返回继续安装"), Toast.LENGTH_LONG).show();
            try { UpdateInstaller.openInstallPermissionSettings(this); } catch (Throwable ignored) {}
            return;
        }
        int sequence = updateSequence;
        updateBusy = true;
        checkUpdateBtn.setEnabled(false);
        installUpdateBtn.setEnabled(false);
        updateProgressText.setText(AppStrings.tr("正在调用安装器…"));
        updateExecutor.execute(() -> {
            String error = null;
            try {
                UpdateInstaller.installApk(getApplicationContext(), apkFile);
            } catch (Exception e) {
                error = DiagnosticsLog.sanitize(e.getMessage());
                DiagnosticsLog.append(this, "error", "android_update", "commit_session",
                        e.getClass().getSimpleName(), error);
            }
            // Do NOT delete apkFile immediately here; stale APKs under <cacheDir>/updates/ are
            // cleaned on app/settings startup and before the next download so installers can read safely. INVARIANT(§6.8)
            String failure = error;
            runOnUiThread(() -> {
                if (!updateIsCurrent(sequence)) return;
                updateBusy = false;
                checkUpdateBtn.setEnabled(true);
                installUpdateBtn.setEnabled(true);
                if (failure != null) updateProgressText.setText(AppStrings.trf("启动系统安装失败：%s", failure));
            });
        });
    }

    private void refreshEinkProbeUi() {
        if (einkProbeStatusView == null || markEinkBaselineBtn == null || reportEinkProbeBtn == null) return;
        markEinkBaselineBtn.setEnabled(!probeBusy);
        reportEinkProbeBtn.setEnabled(!probeBusy);
        if (probeBusy) return;
        if (EinkDeviceProbe.hasBaseline()) {
            einkProbeStatusView.setText(AppStrings.tr("基线状态：已记录，请切到系统内置阅读器翻页后切回点击上报"));
        } else {
            einkProbeStatusView.setText(AppStrings.tr("基线状态：未记录（可先记录基线对比变化，或直接上报）"));
        }
    }

    private void markEinkProbeBaseline() {
        if (!einkMode || probeBusy || probeExecutor.isShutdown()) return;
        probeBusy = true;
        refreshEinkProbeUi();
        einkProbeStatusView.setText(AppStrings.tr("正在记录硬件基线…"));
        final Context appCtx = getApplicationContext();
        try {
            probeExecutor.execute(() -> {
                boolean ok = false;
                try {
                    ok = EinkDeviceProbe.markBaseline(appCtx);
                } catch (Throwable t) {
                    DiagnosticsLog.append(appCtx, "warn", "android_eink_probe", "baseline",
                            t.getClass().getSimpleName(), t.getMessage());
                }
                final boolean succeeded = ok;
                runOnUiThread(() -> {
                    if (isFinishing() || isDestroyed()) return;
                    probeBusy = false;
                    refreshEinkProbeUi();
                    Toast.makeText(
                            this,
                            AppStrings.tr(succeeded ? "已记录硬件基线，请切到系统阅读器翻页后切回上报" : "记录硬件基线失败，请重试"),
                            Toast.LENGTH_LONG
                    ).show();
                });
            });
        } catch (RuntimeException ignored) {
            probeBusy = false;
            refreshEinkProbeUi();
        }
    }

    private void reportEinkProbe() {
        if (!einkMode || probeBusy || probeExecutor.isShutdown()) return;
        probeBusy = true;
        refreshEinkProbeUi();
        einkProbeStatusView.setText(AppStrings.tr("正在探测并上报硬件信息…"));
        final Context appCtx = getApplicationContext();
        final ReaderPreferences.Session session = readerSession();
        final String knownUid = preferenceUserId;
        final String appDeviceId = bootstrap.deviceId();
        try {
            probeExecutor.execute(() -> {
                ReaderPreferences.ProbeUploadResult result;
                try {
                    result = EinkDeviceProbe.probeAndUpload(appCtx, session, knownUid, appDeviceId);
                } catch (Throwable t) {
                    DiagnosticsLog.append(appCtx, "error", "android_eink_probe", "upload",
                            t.getClass().getSimpleName(), t.getMessage());
                    result = new ReaderPreferences.ProbeUploadResult(false, 0, AppStrings.tr("硬件探测上报失败，请重试"));
                }
                final ReaderPreferences.ProbeUploadResult finalResult = result;
                runOnUiThread(() -> {
                    if (isFinishing() || isDestroyed()) return;
                    probeBusy = false;
                    refreshEinkProbeUi();
                    String localizedMessage = AppErrorMessages.localizeProbeUploadMessage(
                            finalResult.statusCode, finalResult.message);
                    einkProbeStatusView.setText(localizedMessage);
                    Toast.makeText(
                            this,
                            localizedMessage,
                            finalResult.ok ? Toast.LENGTH_SHORT : Toast.LENGTH_LONG
                    ).show();
                });
            });
        } catch (RuntimeException ignored) {
            probeBusy = false;
            refreshEinkProbeUi();
        }
    }

    private static String formatMiB(long bytes) {
        if (bytes < 1024L * 1024L) {
            return String.format(Locale.US, "%.1f KiB", bytes / 1024.0);
        }
        return String.format(Locale.US, "%.2f MiB", bytes / (1024.0 * 1024.0));
    }

    @Override protected void onDestroy() {
        bootstrap.unlisten(bootstrapListener);
        diagExecutor.shutdownNow();
        updateExecutor.shutdownNow();
        preferenceExecutor.shutdownNow();
        probeExecutor.shutdownNow();
        pendingInstallApk = null;
        pendingSystemSessionOnly = false;
        disconnectLocal();
        super.onDestroy();
    }
}
