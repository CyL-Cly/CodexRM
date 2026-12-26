package com.codexrm.mobile

import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class LanClipboardTest {
    @Test fun onlyBoundedPlainText() {
        assertTrue(validClipboardText(" \r\n"))
        assertTrue(validClipboardText("📋同步"))
        assertTrue(validClipboardText("x".repeat(65536)))
        assertFalse(validClipboardText(""))
        assertFalse(validClipboardText("a\u0000b"))
        assertFalse(validClipboardText("字".repeat(21846)))
        assertFalse(validClipboardText("x".repeat(65537)))
    }
}
