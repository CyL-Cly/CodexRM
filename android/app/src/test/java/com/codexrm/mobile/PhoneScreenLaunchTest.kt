package com.codexrm.mobile

import android.content.pm.ActivityInfo
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class PhoneScreenLaunchTest {
    @Test fun `virtual display allows launcher modes that honor multiple tasks`() {
        for (mode in listOf(ActivityInfo.LAUNCH_MULTIPLE, ActivityInfo.LAUNCH_SINGLE_TOP)) {
            assertTrue(PhoneScreenMain.canLaunchInNewTask(mode, ActivityInfo.DOCUMENT_LAUNCH_NONE))
            assertTrue(PhoneScreenMain.canLaunchInNewTask(mode, ActivityInfo.DOCUMENT_LAUNCH_ALWAYS))
            assertTrue(PhoneScreenMain.canLaunchInNewTask(mode, ActivityInfo.DOCUMENT_LAUNCH_INTO_EXISTING))
        }
    }

    @Test fun `virtual display rejects launcher modes that may reuse an existing task`() {
        for (mode in listOf(ActivityInfo.LAUNCH_SINGLE_TASK, ActivityInfo.LAUNCH_SINGLE_INSTANCE,
            ActivityInfo.LAUNCH_SINGLE_INSTANCE_PER_TASK, -1)) {
            assertFalse(PhoneScreenMain.canLaunchInNewTask(mode, ActivityInfo.DOCUMENT_LAUNCH_NONE))
        }
        assertFalse(PhoneScreenMain.canLaunchInNewTask(ActivityInfo.LAUNCH_MULTIPLE, ActivityInfo.DOCUMENT_LAUNCH_NEVER))
    }
}
