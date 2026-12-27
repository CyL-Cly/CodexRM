package com.codexrm.mobile

import android.content.pm.PackageInstaller
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import java.io.File
import java.io.IOException
import java.net.SocketTimeoutException
import java.security.MessageDigest
import javax.net.ssl.SSLException

class UpdateCheckerTest {
    private val validManifest = """
        {
          "versionCode": 4,
          "versionName": "1.0.3",
          "downloadUrl": "updates/CodexRM.apk",
          "releaseNotes": "修复连接问题",
          "fileSize": 123456,
          "sha256": "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
        }
    """.trimIndent()

    private val manifestUrl = "https://updates.example/base/android-update.json"

    @Test fun updateAvailabilityFollowsTheBuildConfiguration() {
        assertEquals(
            UpdateChecker.updateEndpoint(BuildConfig.DEFAULT_UPDATE_SERVER, "android-update.json") != null,
            UpdateChecker.isAvailable,
        )
    }

    @Test fun acceptsOnlyAnExplicitHttpsUpdateServer() {
        assertEquals("", UpdateChecker.normalizeUpdateServer("  "))
        assertEquals(null, UpdateChecker.updateEndpoint("", "android-update.json"))
        assertEquals(manifestUrl, UpdateChecker.updateEndpoint(" https://updates.example/base/ ", "android-update.json"))
        assertEquals("https://updates.example/base/release-history.json",
            UpdateChecker.updateEndpoint("https://updates.example/base", "release-history.json"))
        for (invalid in listOf("http://updates.example", "https:updates.example", "https://user@updates.example",
            "https://@updates.example", "https://updates.example?x=1", "https://updates.example#fragment")) {
            assertEquals(null, UpdateChecker.normalizeUpdateServer(invalid))
        }
    }

    @Test fun parsesManifestAndResolvesRelativeDownload() {
        val info = UpdateChecker.parseManifest(validManifest, "https://rm.example/base/android-update.json")
        assertEquals(4L, info.versionCode)
        assertEquals("1.0.3", info.versionName)
        assertEquals("https://rm.example/base/updates/CodexRM.apk", info.downloadUrl)
        assertEquals("修复连接问题", info.releaseNotes)
        assertEquals(123456L, info.fileSize)
    }

    @Test fun historyShowsOnlyAndroidVersionsAndKeepsMultilineNotes() {
        val releases = UpdateChecker.parseHistory("""
            {
              "schemaVersion": 1,
              "releases": [
                {"platform":"android","versionName":"1.0.25","releaseNotes":"修复断线\n支持分页"},
                {"platform":"linux","versionName":"0.6.19","releaseNotes":"Agent"},
                {"platform":"android","versionName":"1.0.24","releaseNotes":"改善缓存"}
              ]
            }
        """.trimIndent())
        assertEquals(listOf("1.0.25", "1.0.24"), releases.map { it.versionName })
        assertEquals("修复断线\n支持分页", releases.first().notes)
    }

    @Test fun retainsCloudreveQueryString() {
        val manifest = validManifest.replace(
            "updates/CodexRM.apk",
            "https://cloud.example/f/permanent/CodexRM.apk?key=public",
        )
        val info = UpdateChecker.parseManifest(manifest, manifestUrl)
        assertEquals("https://cloud.example/f/permanent/CodexRM.apk?key=public", info.downloadUrl)
    }

    @Test(expected = IllegalArgumentException::class)
    fun rejectsNonHttpDownload() {
        UpdateChecker.parseManifest(validManifest.replace("updates/CodexRM.apk", "file:///tmp/update.apk"), manifestUrl)
    }

    @Test(expected = IllegalArgumentException::class)
    fun rejectsCredentialsInDownload() {
        UpdateChecker.parseManifest(
            validManifest.replace("updates/CodexRM.apk", "https://user:secret@cloud.example/update.apk"),
            manifestUrl,
        )
    }

    @Test(expected = IllegalArgumentException::class)
    fun rejectsSchemeRelativeDownload() {
        UpdateChecker.parseManifest(validManifest.replace("updates/CodexRM.apk", "//cloud.example/update.apk"), manifestUrl)
    }

    @Test(expected = IllegalArgumentException::class)
    fun rejectsInvalidSha256() {
        UpdateChecker.parseManifest(validManifest.replace("0123456789abcdef", "not-a-sha256-value"), manifestUrl)
    }

    @Test(expected = IllegalArgumentException::class)
    fun rejectsOversizedPackage() {
        UpdateChecker.parseManifest(validManifest.replace("123456", (UpdateChecker.MAX_PACKAGE_SIZE + 1L).toString()), manifestUrl)
    }

    @Test fun silentInstallFlagIsLimitedToAndroid12AndNewer() {
        assertEquals(false, UpdateChecker.shouldUseSilentInstallFlag(28))
        assertEquals(false, UpdateChecker.shouldUseSilentInstallFlag(29))
        assertEquals(false, UpdateChecker.shouldUseSilentInstallFlag(30))
        assertEquals(true, UpdateChecker.shouldUseSilentInstallFlag(31))
        assertEquals(true, UpdateChecker.shouldUseSilentInstallFlag(35))
    }

    @Test fun hashesFilesAsLowercaseHex() {
        val file = File.createTempFile("codexrm-update", ".bin")
        try {
            file.writeBytes("CodexRM update".toByteArray())
            val expected = MessageDigest.getInstance("SHA-256")
                .digest(file.readBytes())
                .joinToString("") { "%02x".format(it) }
            assertEquals(expected, UpdateChecker.sha256Hex(file))
        } finally {
            file.delete()
        }
    }
    @Test fun silentInstallFailureFallsBackOnce() {
        assertEquals(
            true,
            UpdateChecker.shouldRetryWithInteractiveInstall(
                PackageInstaller.STATUS_FAILURE,
                silentAttempt = true,
                interactiveAlreadyStarted = false,
            ),
        )
        assertEquals(
            true,
            UpdateChecker.shouldRetryWithInteractiveInstall(
                PackageInstaller.STATUS_FAILURE_ABORTED,
                silentAttempt = true,
                interactiveAlreadyStarted = false,
            ),
        )
        assertEquals(
            true,
            UpdateChecker.shouldRetryWithInteractiveInstall(
                PackageInstaller.STATUS_FAILURE_BLOCKED,
                silentAttempt = true,
                interactiveAlreadyStarted = false,
            ),
        )
        assertEquals(
            true,
            UpdateChecker.shouldRetryWithInteractiveInstall(
                PackageInstaller.STATUS_FAILURE_TIMEOUT,
                silentAttempt = true,
                interactiveAlreadyStarted = false,
            ),
        )
        assertEquals(
            false,
            UpdateChecker.shouldRetryWithInteractiveInstall(
                PackageInstaller.STATUS_PENDING_USER_ACTION,
                silentAttempt = true,
                interactiveAlreadyStarted = false,
            ),
        )
        assertEquals(
            false,
            UpdateChecker.shouldRetryWithInteractiveInstall(
                PackageInstaller.STATUS_SUCCESS,
                silentAttempt = true,
                interactiveAlreadyStarted = false,
            ),
        )
        assertEquals(
            false,
            UpdateChecker.shouldRetryWithInteractiveInstall(
                PackageInstaller.STATUS_FAILURE,
                silentAttempt = false,
                interactiveAlreadyStarted = false,
            ),
        )
        assertEquals(
            false,
            UpdateChecker.shouldRetryWithInteractiveInstall(
                PackageInstaller.STATUS_FAILURE,
                silentAttempt = true,
                interactiveAlreadyStarted = true,
            ),
        )
        assertEquals(
            false,
            UpdateChecker.shouldRetryWithInteractiveInstall(
                PackageInstaller.STATUS_FAILURE_STORAGE,
                silentAttempt = true,
                interactiveAlreadyStarted = false,
            ),
        )
    }

    @Test fun manifest90IsDetectedAsNewerThanInstalled87() {
        val sha = "30e3f40cbecbedfdd39765940ea940d76b70a7470686f80c5558d16897826d55"
        val manifest = """
            {
              "versionCode": 90,
              "versionName": "1.7.12",
              "downloadUrl": "https://cdn.example.com/f/public/CodexRM.apk",
              "releaseNotes": "可靠性修复",
              "fileSize": 12562409,
              "sha256": "${sha.uppercase()}"
            }
        """.trimIndent()
        val info = UpdateChecker.parseManifest(manifest, "https://updates.example/android-update.json")
        assertEquals(90L, info.versionCode)
        assertEquals("1.7.12", info.versionName)
        assertEquals(12562409L, info.fileSize)
        assertEquals(sha, info.sha256)
        assertTrue(info.isNewerThan(87L))
        assertFalse(info.isNewerThan(90L))
        assertFalse(info.isNewerThan(91L))

        val older = UpdateChecker.parseManifest(
            manifest.replace("\"versionCode\": 90", "\"versionCode\": 87"),
            manifestUrl,
        )
        assertEquals(87L, older.versionCode)
        assertFalse(older.isNewerThan(87L))
        assertEquals("https://updates.example/base/updates/CodexRM.apk",
            UpdateChecker.parseManifest(validManifest, manifestUrl).downloadUrl)
    }

    @Test fun manifestsWithUtf8BomParseLikeServerUpdater() {
        val info = UpdateChecker.parseManifest("\uFEFF$validManifest", manifestUrl)
        assertEquals(4L, info.versionCode)
        val history = UpdateChecker.parseHistory(
            "\uFEFF{\"schemaVersion\":1,\"releases\":[{\"platform\":\"android\",\"versionName\":\"1.7.12\",\"publishedAt\":\"2026-12-26T10:00:00Z\",\"releaseNotes\":\"修复\"}]}",
        )
        assertEquals(listOf("1.7.12"), history.map { it.versionName })
    }

    @Test fun malformedOrInvalidManifestsFailWithClearReasons() {
        val zeroVersion = assertIllegalArg {
            UpdateChecker.parseManifest(validManifest.replace("\"versionCode\": 4", "\"versionCode\": 0"), manifestUrl)
        }
        assertEquals("缺少有效的版本号", zeroVersion.message)
        val badSize = assertIllegalArg { UpdateChecker.parseManifest(validManifest.replace("123456", "0"), manifestUrl) }
        assertTrue(badSize.message!!.contains("大小"))
        val httpDownload = assertIllegalArg {
            UpdateChecker.parseManifest(validManifest.replace("updates/CodexRM.apk", "http://updates.example/a.apk"), manifestUrl)
        }
        assertEquals("安装包下载必须使用 HTTPS", httpDownload.message)
        val oversized = assertIllegalArg { UpdateChecker.parseManifest(" ".repeat(1024 * 1024 + 1), manifestUrl) }
        assertEquals("更新清单超过 1 MiB", oversized.message)
    }

    @Test fun updateEndpointIsIdempotentAndHandlesTrimmedFileNames() {
        assertEquals("https://updates.example/android-update.json",
            UpdateChecker.updateEndpoint("https://updates.example/android-update.json", "android-update.json"))
        assertEquals("https://updates.example/base/android-update.json",
            UpdateChecker.updateEndpoint("https://updates.example/base/", " /android-update.json "))
        assertEquals(null, UpdateChecker.updateEndpoint("https://updates.example/base", " "))
        assertEquals("https://updates.example/base",
            UpdateChecker.normalizeUpdateServer("HTTPS://updates.example/base/"))
        assertEquals(null, UpdateChecker.normalizeUpdateServer("https://user%40name@updates.example/base"))
    }

    @Test fun transientRetryRulesNeverRetryPermanentClientOrTlsErrors() {
        for (status in listOf(408, 429, 500, 502, 503, 504)) {
            assertTrue("Expected transient status $status", UpdateChecker.isTransientUpdateStatus(status))
        }
        for (status in listOf(200, 304, 400, 401, 403, 404, 409, 410)) {
            assertFalse("Must not retry status $status", UpdateChecker.isTransientUpdateStatus(status))
        }
        assertTrue(UpdateChecker.isRetryableUpdateError(IOException("connection reset")))
        assertTrue(UpdateChecker.isRetryableUpdateError(SocketTimeoutException("timeout")))
        assertFalse(UpdateChecker.isRetryableUpdateError(SSLException("untrusted certificate")))
        assertFalse(UpdateChecker.isRetryableUpdateError(IllegalArgumentException("invalid url")))
        assertTrue(UpdateChecker.MAX_MANIFEST_RETRIES in 1..3)
    }

    private fun assertIllegalArg(block: () -> Unit): IllegalArgumentException {
        try {
            block()
        } catch (error: IllegalArgumentException) {
            return error
        }
        throw AssertionError("Expected IllegalArgumentException")
    }

}
