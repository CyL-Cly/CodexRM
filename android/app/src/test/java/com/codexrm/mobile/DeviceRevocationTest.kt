package com.codexrm.mobile

import org.json.JSONObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

class DeviceRevocationTest {
    @Test fun successfulAndAlreadyRevokedRequestsAreDone() {
        assertEquals(RevocationOutcome.DONE, revocationOutcome(null) { false })
        assertEquals(RevocationOutcome.DONE, revocationOutcome(401) { true })
    }

    @Test fun http401IsTerminalSettledWhetherOnlineOrOffline() {
        for (connected in listOf(true, false)) {
            val outcome = revocationOutcome(401, stillConnected = { connected })
            assertEquals(RevocationOutcome.DONE, outcome)
            assertFalse(shouldReportRevocationFailure(outcome))
        }
        assertFalse(shouldReportRevocationFailure(revocationOutcome(null) { false }))
        assertTrue(shouldReportRevocationFailure(RevocationOutcome.FAILED))
        assertFalse(shouldReportRevocationFailure(RevocationOutcome.WAIT_FOR_NETWORK))
    }

    @Test fun nonJsonAndBom401BodiesKeep401StatusAndSettle() {
        val bodies = listOf(
            """{"code":"unauthorized","error":"unauthorized"}""",
            "\uFEFF{\"code\":\"unauthorized\"}",
            "",
            "<html><head><title>401 Authorization Required</title></head><body>401</body></html>",
            "Unauthorized",
        )
        for (body in bodies) {
            val error = parseApiError(401, body)
            assertEquals(401, error.status)
            assertEquals(RevocationOutcome.DONE, revocationOutcome(error.status) { true })
            assertEquals(RevocationOutcome.DONE, revocationOutcome(error.status) { false })
            assertFalse(shouldReportRevocationFailure(revocationOutcome(error.status) { false }))
        }
        assertEquals("unauthorized", parseApiError(401, bodies[0]).code)
        assertEquals("unauthorized", parseApiError(401, bodies[1]).code)
    }

    @Test fun repeated401ResultsDrainQueueWithoutRetryOrScaryFailure() {
        val pending = mutableListOf(
            PendingDeviceRevocation("https://relay-a.example", "token-a"),
            PendingDeviceRevocation("https://relay-b.example", "token-b"),
            PendingDeviceRevocation("https://relay-c.example", "token-c"),
        )
        var requests = 0
        var reschedules = 0
        var failureNotices = 0
        var guard = 0
        while (pending.isNotEmpty() && guard < 20) {
            guard++
            val item = pending.first()
            // Server has already deleted these tokens; openresty may return HTML instead of JSON.
            val error = if (requests % 2 == 0) {
                parseApiError(401, """{"code":"unauthorized","error":"unauthorized"}""")
            } else {
                parseApiError(401, "<html>401 Unauthorized</html>")
            }
            requests++
            when (val outcome = revocationOutcome(error.status) { false }) {
                RevocationOutcome.WAIT_FOR_NETWORK -> reschedules++
                RevocationOutcome.DONE -> {
                    pending.remove(item)
                    if (shouldReportRevocationFailure(outcome)) failureNotices++
                }
                RevocationOutcome.FAILED -> {
                    pending.remove(item)
                    if (shouldReportRevocationFailure(outcome)) failureNotices++
                }
            }
        }
        assertEquals(3, requests)
        assertEquals(0, reschedules)
        assertEquals(0, failureNotices)
        assertTrue(pending.isEmpty())
    }

    @Test fun onlyInterruptedOfflineTransportWaitsForAnotherNetwork() {
        assertEquals(RevocationOutcome.WAIT_FOR_NETWORK, revocationOutcome(0) { false })
        assertEquals(RevocationOutcome.FAILED, revocationOutcome(0) { true })
        assertEquals(RevocationOutcome.FAILED, revocationOutcome(500) { true })
        assertEquals(RevocationOutcome.FAILED, revocationOutcome(500) { false })
        assertFalse(shouldReportRevocationFailure(revocationOutcome(0) { false }))
    }

    @Test fun pendingReportRetainsOnlyTheDeletedPairingEndpointAndToken() {
        val pending = PendingDeviceRevocation("https://relay.example", "old-pairing-token")
        val encoded = pending.toJson()
        assertEquals(setOf("serverUrl", "token"), encoded.keys().asSequence().toSet())
        assertEquals(pending, PendingDeviceRevocation.fromJson(JSONObject(encoded.toString())))
        assertNull(PendingDeviceRevocation.fromJson(encoded.apply { remove("token") }))
    }
}
