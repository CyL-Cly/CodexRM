package com.codexrm.mobile

import org.json.JSONArray
import org.json.JSONObject
import org.junit.Assert.*
import org.junit.Test

class MessageImagesTest {
    private fun item(content: JSONArray) = JSONObject().put("type", "userMessage").put("id", "message").put("content", content)
    private fun text(value: String) = JSONObject().put("type", "text").put("text", value)

    @Test fun sentImagesKeepUploadIdentityAndDoNotDuplicateTheLocalImage() {
        val photo = JSONObject().put("id", "photo-id").put("name", "照片.png").put("path", "E:\\uploads\\photo.png")
            .put("mimeType", "image/png").put("size", 1024)
        val content = AttachmentStore.input("看看这张照片", listOf(photo))
        val message = ProtocolFormatter.fromItem(item(content))
        assertEquals("看看这张照片", message.body)
        assertEquals(listOf(MessageImage("E:\\uploads\\photo.png", "照片.png", "photo-id")), message.images)
        // Reopening history parses the same stable image identity without draft data.
        assertEquals(message.images, ProtocolFormatter.fromItem(JSONObject(item(content).toString())).images)
    }

    @Test fun imageOnlyMessagesHaveAnImageAndNoPlaceholderText() {
        val message = ProtocolFormatter.fromItem(item(JSONArray().put(JSONObject().put("type", "localImage").put("path", "/tmp/a.png"))))
        assertEquals("", message.body)
        assertEquals("/tmp/a.png", message.images.single().source)
    }

    @Test fun ordinaryFilesAndMalformedMetadataRemainVisible() {
        val file = JSONObject().put("id", "pdf").put("name", "报告.pdf").put("path", "/tmp/a.pdf").put("mimeType", "application/pdf").put("size", 1024)
        val message = ProtocolFormatter.fromItem(item(AttachmentStore.input("请阅读", listOf(file))))
        assertTrue(message.body.contains("报告.pdf"))
        assertTrue(message.images.isEmpty())
        val malformed = AttachmentStore.MARKER + "not-json"
        assertEquals(malformed, ProtocolFormatter.fromItem(item(JSONArray().put(text(malformed)))).body)
    }

    @Test fun urlAndDataImagesSupportBothProtocolFieldSpellings() {
        val values = JSONArray()
            .put(JSONObject().put("type", "image").put("url", "https://example.test/a.png"))
            .put(JSONObject().put("type", "input_image").put("image_url", JSONObject().put("url", "data:image/png;base64,YQ==")))
        assertEquals(listOf("https://example.test/a.png", "data:image/png;base64,YQ=="), MessageImages.fromItem(item(values)).map { it.source })
    }

    @Test fun toolImageDataAndEmbeddedResourcesAreExtracted() {
        val result = JSONObject().put("content", JSONArray()
            .put(JSONObject().put("type", "image").put("mimeType", "image/png").put("data", "YQ=="))
            .put(JSONObject().put("type", "resource").put("resource", JSONObject().put("mimeType", "image/jpeg").put("blob", "Yg=="))))
        val message = ProtocolFormatter.fromItem(JSONObject().put("id", "tool").put("type", "mcpToolCall").put("result", result))
        assertEquals(2, message.images.size)
        assertEquals("data:image/png;base64,YQ==", message.images.first().source)
        assertFalse(message.body.contains("YQ=="))
        assertFalse(message.body.contains("Yg=="))
    }

    @Test fun generatedAndViewedImagesUsePathsAndInlineGenerationFallback() {
        for (type in listOf("imageView", "imageGeneration")) {
            val item = JSONObject().put("id", "gen").put("type", type).put(if (type == "imageView") "path" else "savedPath", "/tmp/generated.png")
            assertEquals("/tmp/generated.png", ProtocolFormatter.fromItem(item).images.single().source)
        }
        val generated = JSONObject().put("id", "gen").put("type", "imageGeneration").put("result", "YQ==")
        assertEquals("data:image/png;base64,YQ==", ProtocolFormatter.fromItem(generated).images.single().source)
    }

    @Test fun dynamicToolImagesAreDisplayed() {
        val item = JSONObject().put("type", "dynamicToolCall").put("contentItems", JSONArray()
            .put(JSONObject().put("type", "inputImage").put("imageUrl", "https://example.test/tool.png")))
        assertEquals("https://example.test/tool.png", MessageImages.fromItem(item).single().source)
    }

    @Test fun completingAnImageItemInvalidatesTheExistingRow() {
        val existing = ChatMessage("gen", MessageKind.ASSISTANT, "Codex", "").apply { dirty = false }
        ProtocolFormatter.update(existing, JSONObject().put("type", "imageGeneration").put("savedPath", "/tmp/new.png"))
        assertTrue(existing.dirty)
        assertEquals("/tmp/new.png", existing.images.single().source)
    }

    @Test fun imageSourcesPreserveWindowsPathsAndDecodeLocalUris() {
        assertEquals("E:/图片 1.png", MessageImage.fromSource("file:///E:/%E5%9B%BE%E7%89%87%201.png")?.source)
        assertEquals("/mnt/data/a.png", MessageImage.fromSource("sandbox:/mnt/data/a.png")?.source)
        assertEquals("E:\\foo.png", MessageImage.fromSource("E:\\foo.png")?.source)
        assertNull(MessageImage.fromSource("javascript:alert(1)"))
        assertNull(MessageImage.fromSource("content://other.app/private"))
    }

    @Test fun markdownImagesResolveEncodedWorkspaceAndWindowsPaths() {
        val relative = MessageImage.fromMarkdown("reports/%E5%9B%BE%20A%2BB.png", link = true)
        assertEquals("reports/图 A+B.png", relative?.source)
        assertEquals("图 A+B.png", relative?.name)
        assertEquals("E:/报告 图.PNG", MessageImage.fromMarkdown("file:///E:/报告 图.PNG", link = true)?.source)
        assertEquals("/mnt/data/test#1.png", MessageImage.fromMarkdown("sandbox:/mnt/data/test%231.png")?.source)
        assertEquals("https://example.test/pic.png?signature=123", MessageImage.fromMarkdown(
            "https://example.test/pic.png?signature=123", link = true,
        )?.source)
        assertNull(MessageImage.fromMarkdown("file://host/remote.png", link = true))
        assertNull(MessageImage.fromMarkdown("report.pdf", link = true))
        assertNull(MessageImage.fromMarkdown("https://example.test/guide", link = true))
    }

    @Test fun cachesSeparateDevicesAndRelativePathsButUploadsSurviveWorkspaceChanges() {
        val image = MessageImage("preview.png")
        assertNotEquals(image.cacheKey("agent-a", "/one"), image.cacheKey("agent-b", "/one"))
        assertNotEquals(image.cacheKey("agent-a", "/one"), image.cacheKey("agent-a", "/two"))
        val upload = image.copy(attachmentId = "upload-id")
        assertEquals(upload.cacheKey("agent-a", "/one"), upload.cacheKey("agent-a", "/two"))
    }

    @Test fun localHistoryImagesCacheByMessageWithoutChangingAttachmentIdentity() {
        val image = MessageImage("/tmp/preview.png", messageId = "first")
        assertTrue(image.allowsEarlyCache)
        assertNotEquals(image.cacheKey("agent", "/project"), image.copy(messageId = "second").cacheKey("agent", "/project"))
        val upload = image.copy(attachmentId = "file-id")
        assertEquals(upload.cacheKey("agent", "/project"), upload.copy(messageId = "second").cacheKey("agent", "/project"))
    }

    @Test fun mutableAgentPathsAlwaysBypassEarlyMemoryAndDiskHits() {
        assertFalse(MessageImage("preview.png").allowsEarlyCache)
        assertFalse(MessageImage("/tmp/preview.png").allowsEarlyCache)
        assertFalse(MessageImage("E:\\preview.png").allowsEarlyCache)
        assertTrue(MessageImage("preview.png", attachmentId = "upload-id").allowsEarlyCache)
        assertTrue(MessageImage("https://example.test/preview.png").allowsEarlyCache)
        assertTrue(MessageImage("data:image/png;base64,YQ==").allowsEarlyCache)
    }

    @Test fun imageReadMethodPrefersDirectWhenConnectedAndRelayHistoryWhenRelayed() {
        assertEquals("codexrm/attachment/read", imageReadMethod(true, usingDirect = true, relayImages = true, relayHistoryImages = true, threadId = "t1"))
        assertEquals("codexrm/chatImage/read", imageReadMethod(true, usingDirect = false, relayImages = true, relayHistoryImages = true, threadId = "t1"))
        assertEquals("codexrm/attachment/read", imageReadMethod(true, usingDirect = false, relayImages = false, relayHistoryImages = true, threadId = "t1"))

        assertEquals("codexrm/image/read", imageReadMethod(false, usingDirect = true, relayImages = true, relayHistoryImages = true, threadId = "t1"))
        assertEquals("codexrm/chatImage/readHistory", imageReadMethod(false, usingDirect = false, relayImages = true, relayHistoryImages = true, threadId = "t1"))
        assertEquals("codexrm/image/read", imageReadMethod(false, usingDirect = false, relayImages = true, relayHistoryImages = false, threadId = "t1"))
        assertEquals("codexrm/image/read", imageReadMethod(false, usingDirect = false, relayImages = true, relayHistoryImages = true, threadId = ""))
    }

    @Test fun chatImageUploadUsesDirectAttachmentRpcWhenP2PActive() {
        assertTrue(shouldUseRelayChatImage(relayImages = true, usingDirect = false, name = "photo.png", mimeType = "image/png"))
        assertFalse(shouldUseRelayChatImage(relayImages = true, usingDirect = true, name = "photo.png", mimeType = "image/png"))
        assertFalse(shouldUseRelayChatImage(relayImages = false, usingDirect = false, name = "photo.png", mimeType = "image/png"))
        assertFalse(shouldUseRelayChatImage(relayImages = true, usingDirect = false, name = "report.pdf", mimeType = "application/pdf"))
    }

    @Test fun computerUseScreenshotsBecomeReferencesInsteadOfInlinePayloads() {
        val reference = JSONObject().put("id", "shot-1").put("size", 2048).put("mimeType", "image/png")
        val item = JSONObject().put("id", "call").put("type", "mcpToolCall").put("server", "cua_repl").put("tool", "js")
            .put("arguments", JSONObject().put("title", "打开浏览器").put("code", "await page.goto('https://example.test')"))
            .put("result", JSONObject().put("content", JSONArray()
                .put(JSONObject().put("type", "image").put("codexrmImage", reference))
                .put(JSONObject().put("type", "text").put("text", "已截图"))))
        val message = ProtocolFormatter.fromItem(item)
        assertEquals("操作电脑 · 打开浏览器", message.title)
        assertTrue(message.body.contains("await page.goto"))
        assertTrue(message.body.contains("已截图"))
        assertEquals(listOf("shot-1"), message.images.map { it.referenceId })
        assertTrue(message.images.single().allowsEarlyCache)
        // The same reference repeated in a result and on the tool call stays one image.
        item.put("codexrmImage", reference)
        assertEquals(1, MessageImages.fromItem(item).size)
    }

    @Test fun computerUseTitleFallsBackToTheAppSurfaceAndKeepsOtherToolsUntouched() {
        val surface = JSONObject().put("id", "call").put("type", "mcpToolCall").put("server", "node_repl")
            .put("result", JSONObject().put("_meta", JSONObject().put("codex/toolSurface",
                JSONObject().put("kind", "computerUse").put("app", JSONObject().put("displayName", "Chrome")))))
        assertEquals("操作电脑 · Chrome", ProtocolFormatter.fromItem(surface).title)
        val other = JSONObject().put("id", "call").put("type", "mcpToolCall").put("server", "github").put("tool", "search")
        assertEquals("github / search", ProtocolFormatter.fromItem(other).title)
    }

    @Test fun referencesReadThroughTheComputerUseRpcEvenOverRelay() {
        val env = ImageEnvironment("agent", "/project", null, localImages = false, computerUseImages = true)
        val image = MessageImage("", "电脑截图", referenceId = "shot-1")
        assertNotEquals(image.cacheKey("agent", "/one"), image.copy(referenceId = "shot-2").cacheKey("agent", "/one"))
        val (method, params) = imageReadRequest(image, env, 0L, "")
        assertEquals("codexrm/computerUse/image", method)
        assertEquals("shot-1", params.string("imageId"))
        assertEquals(0L, params.optLong("offset"))
        assertFalse(params.has("version"))
        val (resumed, next) = imageReadRequest(image, env, 262_144L, "v1")
        assertEquals("codexrm/computerUse/image", resumed)
        assertEquals("v1", next.string("version"))
        // Ordinary paths keep their existing method and parameters.
        val (pathMethod, pathParams) = imageReadRequest(MessageImage("/tmp/a.png"), env, 0L, "")
        assertEquals("codexrm/image/read", pathMethod)
        assertEquals("/tmp/a.png", pathParams.string("path"))
    }
}
