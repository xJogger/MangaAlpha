// INVARIANT(§6.12, §6.16)

package io.github.xjogger.fakekomga115.i18n

/**
 * English (`en`) dictionary foundation for Android editions.
 *
 * Stage 1 registers core language-switcher labels, basic buttons, and [ReaderService] notification
 * entries; full screen-by-screen string extraction is expanded in Stage 3 (`3A-W4-Android`).
 */
object AppStringsEn {
    val entries: Map<String, String> = mapOf(
        // Language settings & common actions
        "语言 / Language" to "语言 / Language",
        "切换界面语言后立即生效，并与内置网页书架自动同步。" to
            "Changes apply immediately and sync automatically with the embedded web bookshelf.",
        "手机端设置" to "Phone Settings",
        "墨水屏设置" to "E-Ink Settings",
        "返回" to "Back",
        "确定" to "OK",
        "取消" to "Cancel",
        "关闭" to "Close",
        "重试" to "Retry",
        "停止" to "Stop",
        "上一页" to "Prev",
        "下一页" to "Next",
        "上子页" to "Prev",
        "下子页" to "Next",
        "已开启" to "On",
        "已关闭" to "Off",

        // E-Ink settings tab skeleton
        "账户" to "Account",
        "显示" to "Display",
        "卸载" to "Offload",
        "硬件" to "Device",
        "更新" to "Update",
        "显示与操控" to "Display & Controls",

        // ReaderService foreground notification & lifecycle status
        "本机书库" to "Local Library",
        "正在启动本机书库…" to "Starting local library…",
        "本机书库已停止" to "Local library stopped",
        "本机书库尚未启动" to "Local library is not running yet",
        "本机书库启动失败，请打开「手机端设置」导出诊断日志或重试" to
            "Failed to start local library. Open Phone Settings to export diagnostics or retry.",
        "MangaAlpha 正在运行" to "MangaAlpha is running",
        "仅本机运行 · 下拉或长按展开设置/停止" to
            "Local only · Expand for Settings / Stop",
        "局域网已开 (端口 %d) · 下拉或长按展开按钮" to
            "LAN enabled (port %d) · Expand for actions",
        "启动局域网监听失败" to "Failed to start LAN listener",
        "恢复局域网监听失败" to "Failed to restore LAN listener",
        "计费网络上已跳过自动更新检查" to "Skipped auto update check on metered network",
        "网络已切换，请重新确认下载" to "Network changed; please confirm download again",
        "更新包文件不存在" to "Update package file not found",
    )
}
