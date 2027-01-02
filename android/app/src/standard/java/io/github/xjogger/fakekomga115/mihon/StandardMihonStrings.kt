// SPDX-License-Identifier: Apache-2.0
package io.github.xjogger.fakekomga115.mihon

import androidx.compose.runtime.Composable
import io.github.xjogger.fakekomga115.i18n.AppLanguageRegistry
import io.github.xjogger.fakekomga115.i18n.AppStrings
import io.github.xjogger.fakekomga115.i18n.LocalAppLanguage

/**
 * Compile-time checked bilingual UI text catalog for the Android Standard Mihon 4-Tab shell.
 * Keeps `src/main` dictionaries untouched while guaranteeing 100% zh-CN / en coverage and
 * zero raw CJK literals in UI rendering calls.
 */
enum class MihonText(val zh: String, val en: String) {
    HOME("首页", "Home"),
    LIBRARY("书库", "Library"),
    FAVORITES("收藏", "Favorites"),
    SETTINGS("设置", "Settings"),
    COLLECTIONS("收藏夹", "Collections"),
    READLISTS("阅读列表", "Read Lists"),
    PAGE_FAVORITES("单页收藏", "Page Favorites"),
    DOWNLOADS("已下载", "Downloads"),
    HISTORY("阅读历史", "Reading History"),
    CONTINUE_READING("继续阅读", "Continue Reading"),
    RECENTLY_UPDATED("最近更新", "Recently Updated"),
    RECENTLY_ADDED("最新入库", "Recently Added"),
    ALL("全部", "All"),
    SORT("排序", "Sort"),
    FILTER("筛选", "Filter"),
    RESET("重置", "Reset"),
    APPLY("应用", "Apply"),
    SORT_BY_TITLE("按名称", "Name"),
    SORT_BY_LAST_READ("最近阅读", "Last Read"),
    SORT_RANDOM("随机", "Random"),
    ASCENDING("升序", "Ascending"),
    DESCENDING("降序", "Descending"),
    READ_STATUS("阅读状态", "Reading Status"),
    UNREAD("未读", "Unread"),
    IN_PROGRESS("在读", "In Progress"),
    READ("已读", "Read"),
    SCRAPE_STATUS("刮削状态", "Metadata Status"),
    MATCHED("已匹配", "Matched"),
    UNMATCHED("未匹配", "Unmatched"),
    MERGE_BANGUMI("Bangumi 同作品合并", "Merge Bangumi Series"),
    NSFW_FILTER("NSFW 内容筛选", "NSFW Filter"),
    HIDE_NSFW("隐藏 NSFW", "Hide NSFW"),
    ONLY_NSFW("仅看 NSFW", "NSFW Only"),
    GENRES_TRISTATE_HINT("类型（点击循环：默认 → +包含 → -排除）", "Genres (tap: default → +include → -exclude)"),
    TAGS_TRISTATE_HINT("标签（点击循环：默认 → +包含 → -排除）", "Tags (tap: default → +include → -exclude)"),
    SEARCH_PLACEHOLDER("搜索作品、作者或标签…", "Search title, author, or tag…"),
    AUTHOR_CHIP("作者：%s", "Author: %s"),
    OFFLINE_UNREACHABLE("当前离线或无法连接服务器", "Offline or server unreachable"),
    OPEN_OFFLINE_SHELF("前往离线书架", "Open Offline Shelf"),
    ENTER_OFFLINE_SHELF("进入已下载离线书架", "Open Offline Shelf"),
    HAS_OFFLINE_CACHE("已有离线漫画缓存", "Offline cache available"),
    HAS_OFFLINE_CACHE_DESC("断网状态可直接阅读已下载内容", "Read downloaded volumes even when offline"),
    OFFLINE_MODE_ACTIVE("当前处于离线模式", "Currently in offline mode"),
    NO_OFFLINE_DOWNLOADS("暂无已下载离线漫画", "No offline downloads yet"),
    DOWNLOAD_QUEUE("下载队列", "Download Queue"),
    PURE_BLACK_AMOLED("纯黑 AMOLED 省电深色", "Pure Black AMOLED Dark"),
    APPEARANCE_SECTION("外观与阅读体验", "Appearance & Reading"),
    THEME_MODE("主题模式", "Theme Mode"),
    THEME_SYSTEM("跟随系统", "System"),
    THEME_LIGHT("浅色", "Light"),
    THEME_DARK("深色", "Dark"),
    UI_LANGUAGE("界面语言", "Interface Language"),
    GRID_DENSITY("书库网格密度", "Grid Density"),
    DENSITY_COMPACT("紧凑", "Compact"),
    DENSITY_STANDARD("标准", "Standard"),
    DENSITY_COMFORTABLE("宽松", "Comfortable"),
    ADMIN_AND_ACCOUNT("管理后台与账户", "Admin & Account"),
    SERVER_ADMIN_PANEL("服务器管理后台", "Server Admin Panel"),
    SERVER_ADMIN_DESC("免二次登录直接管理书库、刮削与系统设置（/admin）", "Manage libraries, metadata & server settings without re-login (/admin)"),
    ACCOUNT_KOBO_SETTINGS("高阶账户与 Kobo 设置", "Account & Kobo Settings"),
    ACCOUNT_KOBO_DESC("免二次登录管理密码、API Key、设备与 Kobo 同步（/account）", "Manage credentials, API keys, devices & Kobo sync (/account)"),
    ADMIN_ROLE_REQUIRED("仅管理员账号可进入管理后台", "Administrator role required for /admin"),
    EINK_MODE_SECTION("电纸书模式", "E-Ink Mode"),
    SWITCH_TO_EINK("切换为电纸书模式", "Switch to E-Ink Mode"),
    SWITCH_TO_EINK_DESC("进入纯黑白零残影原生电纸书书架与阅读器", "Open high-contrast monochrome E-Ink shelf and reader"),
    SERVER_CONNECTION_SECTION("服务器与连接", "Server & Connection"),
    SWITCH_SERVER("切换服务器", "Switch Server"),
    SIGN_OUT("退出登录", "Sign Out"),
    SIGN_OUT_DESC("默认保留当前账号的离线缓存（加密隔离在私有目录中，其他账号不可见）。", "Offline cache is kept privately isolated by default and hidden from other accounts."),
    SIGN_OUT_KEEP_CACHE("保留离线缓存并退出（默认）", "Sign Out (Keep Offline Cache)"),
    SIGN_OUT_CLEAR_CACHE("退出并清空当前账号离线缓存", "Sign Out & Clear Offline Cache"),
    EMBEDDED_SERVER_SECTION("本机内嵌 Go 服务器", "Embedded Local Server"),
    EMBEDDED_SERVER_DESC("在手机本地直接运行 MangaAlpha 服务端，支持 SAF 本机目录、115/WebDAV 与局域网共享。", "Run MangaAlpha locally on this device with SAF folders, 115/WebDAV, and LAN sharing."),
    EMBEDDED_LOCAL_LABEL("本机内嵌书库", "Embedded Local Library"),
    START_EMBEDDED_SERVER("启动本机内嵌服务器", "Start Embedded Server"),
    STOP_SERVICE("停止服务", "Stop Service"),
    PICK_SAF_FOLDER("选择本机漫画目录（SAF）", "Pick Local Folder (SAF)"),
    AUTHORIZED_FOLDERS("已授权目录", "Authorized Folders"),
    LAN_SHARING("局域网共享（LAN）", "LAN Sharing"),
    PORT("端口", "Port"),
    OFFLINE_SECTION("离线下载与存储管理", "Offline Downloads & Storage"),
    WIFI_ONLY("仅 Wi-Fi 下载", "Wi-Fi Only Downloads"),
    AUTO_DELETE_READ("读完自动删该卷离线缓存", "Auto-delete Read Offline Volume"),
    CLEAR_READ_OFFLINE("一键清理已读离线漫画", "Clear Read Offline Comics"),
    STORAGE_FLOOR("存储剩余空间保护下限", "Minimum Free Storage Floor"),
    PAUSE_ALL("全部暂停", "Pause All"),
    RESUME_ALL("全部继续", "Resume All"),
    ADD_TO_COLLECTION("加入收藏夹", "Collection"),
    MARK_READ("标为已读", "Mark Read"),
    MARK_UNREAD("标为未读", "Mark Unread"),
    BATCH_DOWNLOAD("批量离线", "Download"),
    REFRESH("刷新", "Refresh"),
    EXPAND_SUMMARY("展开简介", "More"),
    COLLAPSE_SUMMARY("收起简介", "Less"),
    SINGLE_PACK_BADGE("单包多话合集 · 共 %d 话", "Multi-Chapter Pack · %d Chapters"),
    MIXED_PACK_BADGE("合集包 · %1\$d 话 · 已读 %2\$d/%1\$d", "Pack · %1\$d Ch · Read %2\$d/%1\$d"),
    PARSE_CHAPTERS("解析包内章节", "Parse Chapters"),
    PARSING("正在解析…", "Parsing…"),
    CONTINUE_CHAPTER("继续阅读：%s", "Continue: %s"),
    CHAPTER_RANGE("%1\$d-%2\$d话", "Ch %1\$d-%2\$d"),
    DOWNLOAD_ALL("下整部", "Download All"),
    DOWNLOAD_UNREAD("下全部未读", "Download Unread"),
    DOWNLOAD_NEXT_5("下后续 5 话", "Download Next 5"),
    CUSTOM_SELECT("自选勾选", "Select Chapters"),
    DOWNLOAD_SELECTED("下载已选（%d）", "Download Selected (%d)"),
    JUMP_TO_BOOK_PAGE("跳回原书该页", "Jump to Page"),
    SAVE_ORIGINAL("保存原图", "Save Image"),
    REMOVE_FAVORITE("取消收藏", "Remove"),
    SAVED_TO_DOWNLOADS("已保存到 Download/MangaAlpha/%s", "Saved to Download/MangaAlpha/%s"),
    STORAGE_PERMISSION_DENIED("未授予存储权限，无法保存原图到下载目录", "Storage permission denied; unable to save image to Downloads"),
    ADD_IN_ADMIN("前往管理后台添加书库", "Add in Admin Panel"),
    HIDDEN_LIBRARIES("隐藏书库管理", "Hidden Libraries"),
    LOW_BANDWIDTH_MODE("低带宽省流模式", "Low Bandwidth Mode"),
    SHOW_NSFW("显示 NSFW 内容", "Show NSFW Content"),
    NEW_COLLECTION("新建收藏夹", "New Collection"),
    LOAD_MORE("加载更多", "Load More"),
    EMPTY_STATE("暂无内容", "Nothing here yet"),
    PAGE_OF_TOTAL("第 %1\$d/%2\$d 页", "Page %1\$d/%2\$d"),
    PAGE_NUM("第 %d 页", "Page %d"),
    COMPLETED("已读完", "Completed"),
    TOTAL_VOLUMES("共 %d 卷", "%d vols"),
    SERIES_COUNT_UNIT("部作品", "series"),
    REMOVE_HISTORY("删除进度", "Remove History"),
    APP_UPDATES_SECTION("应用版本与检查更新", "App Version & Updates"),
    CHECK_UPDATES("检查更新", "Check Updates"),
    DOWNLOAD_INSTALL_UPDATE("下载并安装更新", "Download & Install"),
    UP_TO_DATE("已是最新版本", "Up to date"),
    FOUND_NEW_VERSION("发现新版本 %s", "New version %s available"),
    GO_UPDATE("去更新", "Update"),
    IGNORE("忽略", "Dismiss"),
    HISTORY_SUBTITLE("按日期查看与管理最近阅读进度", "Browse and manage recent reading activity by date"),
    NATIVE_SUBTITLE("原生书架与 Mihon 阅读体验", "Native bookshelf & Mihon reading experience"),
    SERVER_UNCLAIMED("服务器尚未初始化管理员", "Server administrator not initialized"),
    SERVER_UNCLAIMED_DESC("请在内置向导中设置主管理员密码后返回登录。", "Set up the administrator password in the setup wizard, then sign in."),
    OPEN_SETUP_WIZARD("打开初始化向导（/setup）", "Open Setup Wizard (/setup)"),
    CONNECT_REMOTE_SERVER("连接远程服务器", "Connect Remote Server"),
    SERVER_ADDRESS("服务器地址", "Server URL"),
    CONNECT_SERVER("连接服务器", "Connect"),
    SIGN_IN_TITLE("登录 MangaAlpha", "Sign in to MangaAlpha"),
    USERNAME("用户名", "Username"),
    PASSWORD("密码", "Password"),
    SIGN_IN("登录", "Sign In"),
    BACK("返回", "Back"),
    CLOSE("关闭", "Close"),
    OK("确定", "OK"),
    CANCEL("取消", "Cancel"),
    RETRY("重试", "Retry"),
    CLEAR("清空", "Clear"),
    SELECT_ALL("全选", "Select All"),
    REMOVE("移除", "Remove"),
    DELETE("删除", "Delete"),
    PAUSE("暂停", "Pause"),
    RESUME("继续", "Resume"),
    DOWNLOAD("下载", "Download"),
    READ_ACTION("阅读", "Read"),
    READ_OFFLINE("离线阅读", "Read Offline"),
    PAUSED("已暂停", "Paused"),
    DOWNLOAD_FAILED("下载失败", "Download Failed"),
    NOT_CACHED_YET("尚未离线缓存", "Not downloaded yet"),
    STATUS_ENDED("已完结", "Completed"),
    STATUS_ONGOING("连载中", "Ongoing"),
    STATUS_ABANDONED("已弃坑", "Abandoned"),
    STATUS_HIATUS("休刊中", "On Hiatus"),
    TOFU_TITLE_NEW("验证服务器自签名证书", "Verify Self-Signed Certificate"),
    TOFU_TITLE_CHANGED("服务器证书指纹已变更", "Server Certificate Fingerprint Changed"),
    TRUST_CERT("信任此证书", "Trust Certificate"),
    FAILED_LOAD_IMAGE("无法加载原图", "Unable to load original image"),
    CONNECTING_SERVER("正在连接服务器…", "Connecting to server…"),
    CONNECTING_REMOTE("正在连接远端服务器…", "Connecting to remote server…"),
    CONNECTING_LOCAL("正在连接本机书库…", "Connecting to local library…"),
    STARTING_LOCAL("正在启动本机书库…", "Starting local library…"),
    LOCAL_STOPPED("本机书库已停止", "Local library stopped"),
    LOCAL_START_FAILED("本机书库启动失败", "Failed to start local library"),
    LOCAL_NOT_STARTED("本机书库尚未启动", "Local library is not running"),
    SAF_AUTHORIZED("已授权本机漫画目录，可在管理后台添加为书库", "Folder authorized; add it as a library in Admin Panel"),
    SAF_PERM_FAILED("未能保存目录读取权限", "Unable to persist folder permission"),
    INVALID_SERVER_URL("服务器地址无效", "Invalid server address"),
    ORIGIN_MISMATCH("服务器地址与当前连接不一致", "Server origin mismatch"),
    SESSION_EXPIRED("登录会话已失效，请重新登录", "Session expired, please sign in again"),
    SIGNING_OUT("正在退出登录…", "Signing out…"),
    SWITCHING_SERVER("正在切换服务器…", "Switching server…"),
    LOGIN_FAILED("登录失败", "Sign in failed"),
    LOGIN_FAILED_RETRY("登录失败，请重试", "Sign in failed, please retry"),
    BAD_CREDENTIALS("用户名或密码不正确", "Invalid username or password"),
    SERVER_UNREACHABLE("无法连接服务器", "Unable to reach server"),
    HTTP_ERROR("请求失败（HTTP %d）", "Request failed (HTTP %d)"),
    PAGE_LOAD_FAILED("页面加载失败（%s）", "Failed to load page (%s)"),
    EMPTY_RESPONSE("服务器响应为空", "Empty server response"),
    INVALID_SERIES_DATA("作品数据格式无效", "Invalid series payload"),
    INVALID_COLLECTION_DATA("收藏夹数据格式无效", "Invalid collection payload"),
    INVALID_IMAGE_URL("图片地址无效", "Invalid image URL"),
    IMAGE_TOO_LARGE("图片体积超出限制", "Image exceeds size limit"),
    LOAD_FAILED("加载失败", "Failed to load"),
    PARSE_FAILED("解析失败", "Failed to parse chapters"),
    SAVE_FAILED("保存失败", "Failed to save"),
    COLLECTIONS_UPDATED("收藏夹已更新", "Collections updated"),
    ENQUEUED_OFFLINE("已加入离线下载队列（%d 卷）", "Queued %d volume(s) for offline download"),
    CLEARED_READ_OFFLINE("已清理 %1\$d 卷已读离线漫画，释放 %2\$s", "Cleared %1\$d read volume(s), freed %2\$s"),
    NO_READ_OFFLINE("暂无可清理的已读离线漫画", "No read offline comics to clear"),
    OFFLINE_EPUB_MISSING("未找到离线 EPUB 文件", "Offline EPUB file not found"),
    COPIED_TEXT("已复制：%s", "Copied: %s"),
    CHECKING_UPDATES("正在检查更新…", "Checking for updates…"),
    CHECK_UPDATE_FAILED("检查更新失败", "Failed to check updates"),
    DOWNLOAD_UPDATE_FAILED("下载更新失败", "Failed to download update"),
    QUALITY_ORIGINAL("原图离线", "Original Quality"),
    QUALITY_DATA_SAVER("省流离线（1280px）", "Data Saver (1280px)"),
    SETUP_ADMIN_TITLE("初始化管理员", "Setup Administrator"),
    ;
}

object MihonStrings {
    private val BY_ZH: Map<String, MihonText> by lazy {
        LinkedHashMap<String, MihonText>(MihonText.entries.size).apply {
            for (item in MihonText.entries) putIfAbsent(item.zh, item)
        }
    }

    fun tr(lang: String?, text: MihonText): String {
        val descriptor = AppLanguageRegistry.descriptorFor(lang)
        return if (descriptor.isSourceLocale) text.zh else text.en
    }

    fun tr(text: MihonText): String = tr(AppStrings.currentLanguage(), text)

    fun trfFor(lang: String?, text: MihonText, vararg args: Any?): String {
        val descriptor = AppLanguageRegistry.descriptorFor(lang)
        val pattern = if (descriptor.isSourceLocale) text.zh else text.en
        if (args.isEmpty()) return pattern
        return runCatching { String.format(descriptor.numberLocale, pattern, *args) }
            .getOrElse { runCatching { String.format(descriptor.numberLocale, text.zh, *args) }.getOrDefault(pattern) }
    }

    fun trf(text: MihonText, vararg args: Any?): String =
        trfFor(AppStrings.currentLanguage(), text, *args)

    /** Dynamic string lookup for labels supplied by `src/main` models (e.g. `OfflineQualityMode.label`). */
    fun tr(lang: String?, rawKey: String): String {
        val descriptor = AppLanguageRegistry.descriptorFor(lang)
        if (descriptor.isSourceLocale) return rawKey
        BY_ZH[rawKey]?.let { return it.en }
        return AppStrings.tr(descriptor.code, rawKey)
    }

    fun tr(rawKey: String): String = tr(AppStrings.currentLanguage(), rawKey)
}

@Composable
fun mtr(text: MihonText): String = MihonStrings.tr(LocalAppLanguage.current, text)

@Composable
fun mtr(rawKey: String): String = MihonStrings.tr(LocalAppLanguage.current, rawKey)

@Composable
fun mtrf(text: MihonText, vararg args: Any?): String =
    MihonStrings.trfFor(LocalAppLanguage.current, text, *args)
