package com.codexrm.mobile

import android.os.Handler
import android.os.Looper
import okhttp3.Call
import okhttp3.Callback
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.RequestBody.Companion.toRequestBody
import okhttp3.Response
import okhttp3.ResponseBody
import org.json.JSONObject
import java.io.ByteArrayOutputStream
import java.io.IOException
import java.util.concurrent.TimeUnit

internal class ApiException(
    message: String,
    val status: Int = 0,
    val code: String? = null,
    val serverError: String? = null,
) : IOException(message)

internal fun interface HttpCallback { fun onComplete(result: JSONObject?, error: ApiException?) }

internal fun pairingErrorMessage(status: Int, code: String?, serverError: String? = null): String =
    when (code?.trim()) {
        "pairing_not_found" -> "找不到这个配对码，请核对配对码是否完整正确；若已失效，请在电脑上重新生成。"
        "pairing_expired" -> "配对码已过期（有效期 10 分钟），请在电脑上重新生成配对码后再试。"
        "pairing_claimed" -> "这个配对码已被使用，请在电脑上重新生成新的配对码后再扫码。"
        "capacity_exceeded" -> "服务器可配对的设备数量已达上限，请稍后再试，或在电脑端移除闲置的已配对设备后重试。"
        "unauthorized" -> "连接凭据已失效，请重新扫码配对。"
        "secure_repair_required" -> "安全配对已升级，请重新扫码配对（请在电脑上重新生成 rm2 加密配对码）。"
        "claim_failed" -> "配对请求被拒绝，请核对配对码后重试，或在电脑上重新生成配对码。"
        else -> serverError?.takeIf { it.isNotBlank() } ?: "HTTP $status"
    }

internal fun parseApiError(status: Int, text: String): ApiException {
    val trimmed = text.removePrefix("\uFEFF").trim()
    val json = if (trimmed.startsWith("{")) runCatching { JSONObject(trimmed) }.getOrNull() else null
    val code = (json?.opt("code") as? String)?.trim()?.takeIf { it.isNotEmpty() }
    val serverError = when {
        json != null -> (json.opt("error") as? String)?.takeIf { it.isNotEmpty() }
        trimmed.isNotEmpty() && !trimmed.startsWith("<") -> trimmed.take(200)
        else -> null
    }
    return ApiException(pairingErrorMessage(status, code, serverError), status, code, serverError)
}

internal fun bearerAuthorization(token: String): String? =
    token.trim().takeIf { it.isNotEmpty() }?.let { "Bearer $it" }

private val apiJsonType = "application/json; charset=utf-8".toMediaType()

internal fun buildApiRequest(
    serverUrl: String,
    path: String,
    token: String = "",
    body: JSONObject? = null,
): Request {
    val builder = Request.Builder()
        .url(serverUrl.trimEnd('/') + path)
        .header("Accept", "application/json")
    bearerAuthorization(token)?.let { builder.header("Authorization", it) }
    if (body == null) builder.get() else builder.post(body.toString().toRequestBody(apiJsonType))
    return builder.build()
}

internal object Network {
    private val main by lazy { Handler(Looper.getMainLooper()) }

    val client: OkHttpClient by lazy {
        OkHttpClient.Builder()
            .connectTimeout(10, TimeUnit.SECONDS)
            .readTimeout(30, TimeUnit.SECONDS)
            .writeTimeout(30, TimeUnit.SECONDS)
            .retryOnConnectionFailure(true)
            .build()
    }

    val webSocketClient: OkHttpClient by lazy {
        client.newBuilder()
            .readTimeout(0, TimeUnit.MILLISECONDS)
            .pingInterval(25, TimeUnit.SECONDS)
            .build()
    }

    fun request(
        serverUrl: String,
        path: String,
        token: String = "",
        body: JSONObject? = null,
        httpClient: OkHttpClient = client,
        callback: HttpCallback,
    ): Call {
        val call = httpClient.newCall(buildApiRequest(serverUrl, path, token, body))
        call.enqueue(object : Callback {
            override fun onFailure(call: Call, e: IOException) {
                main.post { callback.onComplete(null, ApiException(e.message ?: "网络连接失败")) }
            }

            override fun onResponse(call: Call, response: Response) {
                val result = runCatching {
                    response.use {
                        val text = readLimited(it.body, it.code)
                        if (!it.isSuccessful) throw parseApiError(it.code, text)
                        val cleanText = text.removePrefix("\uFEFF")
                        if (cleanText.isEmpty()) JSONObject() else JSONObject(cleanText)
                    }
                }
                main.post {
                    result.fold(
                        onSuccess = { callback.onComplete(it, null) },
                        onFailure = {
                            val error = it as? ApiException
                                ?: ApiException("服务器响应无效：${it.message ?: "无法解析"}")
                            callback.onComplete(null, error)
                        },
                    )
                }
            }
        })
        return call
    }

    private fun readLimited(body: ResponseBody?, status: Int = 0): String {
        if (body == null) return ""
        body.byteStream().use { input ->
            val output = ByteArrayOutputStream()
            val buffer = ByteArray(8192)
            while (true) {
                val count = input.read(buffer)
                if (count < 0) break
                if (output.size() + count > 1024 * 1024) throw ApiException("服务器响应超过 1 MiB", status)
                output.write(buffer, 0, count)
            }
            return output.toString("UTF-8")
        }
    }
}
