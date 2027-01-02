// INVARIANT(§6.17)

package io.github.xjogger.fakekomga115.offline

import io.github.xjogger.fakekomga115.i18n.AppStrings
import io.github.xjogger.fakekomga115.shell.EndpointSession
import io.github.xjogger.fakekomga115.shell.ServerHttp
import okhttp3.CacheControl
import okhttp3.OkHttpClient
import okhttp3.Request
import org.json.JSONObject
import java.io.ByteArrayOutputStream
import java.io.IOException
import java.io.InputStream
import java.util.concurrent.TimeUnit

internal class OfflineNonRetryableHttpException(
    val statusCode: Int,
    val errorCode: String,
    message: String,
) : IOException(message)

/**
 * Shared authenticated HTTP request builder, error classifier, and bounded stream readers
 * used by [OfflineDownloadManager].
 */
internal object OfflineHttpTransfer {
    val defaultDownloadClient: OkHttpClient by lazy {
        ServerHttp.client().newBuilder()
            .connectTimeout(15, TimeUnit.SECONDS)
            .readTimeout(90, TimeUnit.SECONDS)
            .callTimeout(5, TimeUnit.MINUTES)
            .followRedirects(false)
            .followSslRedirects(false)
            .build()
    }

    fun buildAuthedGetRequest(
        endpoint: EndpointSession,
        userId: String,
        deviceId: String,
        url: String,
        accept: String,
    ): Request {
        if (!endpoint.origin.contains(url)) {
            throw IOException(AppStrings.tr("下载地址与当前服务器不一致"))
        }
        val builder = Request.Builder()
            .url(url)
            .cacheControl(CacheControl.FORCE_NETWORK)
            .header("Accept", accept)
            .header("X-FK115-UI", "1")
        val cookie = ServerHttp.cookies(endpoint, url)
        if (cookie.isNotEmpty()) {
            builder.header("Cookie", cookie)
        }
        val cleanDevice = deviceId.trim()
        if (cleanDevice.isNotEmpty()) {
            builder.header(ServerHttp.DEVICE_ID_HEADER, cleanDevice)
        }
        val cleanUser = userId.trim()
        if (cleanUser.isNotEmpty()) {
            builder.header("X-FK115-User-Id", cleanUser)
        }
        return builder.get().build()
    }

    fun classifyHttpFailure(status: Int, rawBody: String): IOException {
        var code = ""
        var serverMsg = ""
        val trimmed = rawBody.trim()
        if (trimmed.startsWith("{")) {
            runCatching {
                val obj = JSONObject(trimmed)
                code = obj.optString("code").trim().ifEmpty { obj.optString("error").trim() }
                serverMsg = obj.optString("message").trim()
            }
        }
        val msg = serverMsg.ifBlank {
            when (status) {
                401 -> AppStrings.tr("未登录或会话已失效，请返回书架登录后重试")
                403 -> AppStrings.tr("当前账号没有操作权限。")
                404 -> AppStrings.tr("要下载的文件不存在")
                409 -> AppStrings.tr("登录账号已变更，请返回书架刷新后重试")
                423 -> AppStrings.tr("此卷需要解压密码。")
                else -> AppStrings.trf("下载失败（HTTP %d）", status)
            }
        }
        return if (status in 400..499 && status != 408 && status != 429) {
            OfflineNonRetryableHttpException(status, code, msg)
        } else {
            IOException(msg)
        }
    }

    fun readBoundedUtf8(input: InputStream, maxBytes: Int): String {
        val bytes = readBoundedBytes(input, maxBytes) ?: return ""
        return String(bytes, Charsets.UTF_8)
    }

    fun readBoundedBytes(input: InputStream, maxBytes: Int): ByteArray? = input.use { src ->
        val out = ByteArrayOutputStream()
        val buf = ByteArray(4096)
        while (true) {
            val n = src.read(buf)
            if (n == -1) break
            if (out.size() + n > maxBytes) return null
            out.write(buf, 0, n)
        }
        out.toByteArray()
    }
}
