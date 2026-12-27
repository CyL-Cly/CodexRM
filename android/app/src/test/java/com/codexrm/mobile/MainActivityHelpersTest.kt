package com.codexrm.mobile

import org.json.JSONObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import java.io.IOException

class MainActivityHelpersTest {
    @Test fun startupUpdateRetriesOnlyAfterFailureCooldownAndNeverAfterSuccess() {
        val now = 10_000_000L
        assertTrue(shouldRetryStartupUpdateCheck(0L, 0L, now))
        assertFalse(shouldRetryStartupUpdateCheck(0L, now - 1_000L, now))
        assertFalse(shouldRetryStartupUpdateCheck(0L, now - STARTUP_UPDATE_RETRY_COOLDOWN_MS + 1L, now))
        assertTrue(shouldRetryStartupUpdateCheck(0L, now - STARTUP_UPDATE_RETRY_COOLDOWN_MS, now))
        assertFalse(shouldRetryStartupUpdateCheck(0L, now + 5_000L, now))
        assertFalse(shouldRetryStartupUpdateCheck(now - 120_000L, now - 120_000L, now))
    }

    @Test fun pairingClaimErrorMessageUsesMappedChineseCodesBeforeStatusFallbacks() {
        val cases = listOf(
            Triple(404, "pairing_not_found", "找不到这个配对码"),
            Triple(410, "pairing_expired", "配对码已过期"),
            Triple(409, "pairing_claimed", "已被使用"),
            Triple(429, "capacity_exceeded", "上限"),
            Triple(401, "secure_repair_required", "安全配对已升级"),
            Triple(400, "claim_failed", "配对请求被拒绝"),
        )
        for ((status, code, fragment) in cases) {
            val body = JSONObject().put("code", code).put("error", "english internal detail").toString()
            val error = parseApiError(status, body)
            val shown = pairingClaimErrorMessage(error, "配对失败")
            assertEquals(error.message, shown)
            assertTrue("Expected '$fragment' in $shown", shown.contains(fragment))
            assertFalse(shown.contains("english internal detail"))
            assertTrue(shown.any { it in '\u4e00'..'\u9fff' })
        }

        val codeBeatsStatus = parseApiError(404, """{"code":"pairing_expired","error":"wrong status"}""")
        assertTrue(pairingClaimErrorMessage(codeBeatsStatus).contains("配对码已过期"))

        assertTrue(pairingClaimErrorMessage(parseApiError(404, "{}")).contains("找不到这个配对码"))
        assertTrue(pairingClaimErrorMessage(parseApiError(410, "legacy expired")).contains("配对码已过期"))
        assertEquals("自定义失败", pairingClaimErrorMessage(null, "自定义失败"))
        assertEquals("网络连接失败详情", pairingClaimErrorMessage(IOException("网络连接失败详情"), "自定义失败"))
        assertEquals("自定义失败", pairingClaimErrorMessage(IOException("   "), "自定义失败"))
    }

    @Test fun versionInfoSurvivesBundleJsonRoundTrip() {
        val info = UpdateChecker.VersionInfo(
            versionCode = 91L,
            versionName = "1.7.13",
            releaseNotes = "修复更新与配对",
            downloadUrl = "https://updates.example/CodexRM-1.7.13.apk",
            fileSize = 12_345_678L,
            sha256 = "ab".repeat(32),
        )
        assertEquals(info, versionInfoFromJson(versionInfoToJson(info)))
        assertNull(versionInfoFromJson(null))
        assertNull(versionInfoFromJson("not json"))
        assertNull(versionInfoFromJson("""{"versionCode":0,"versionName":"1.0"}"""))
        assertTrue(info.isNewerThan(90L))
    }
}
