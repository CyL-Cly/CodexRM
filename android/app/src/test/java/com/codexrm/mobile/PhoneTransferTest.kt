package com.codexrm.mobile

import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertNotEquals
import org.junit.Test
import java.util.UUID

class PhoneTransferTest {
    private fun file(state: String, batch: String = "") =
        TransferEntry(UUID.randomUUID().toString(), "file.txt", 123, 0, state, batch)

    @Test fun foregroundShareOnlyAsksForCachingAfterThreeSecondsWithoutDirect() {
        val start = 10_000L
        val deadline = start + PHONE_SHARE_DIRECT_WAIT_MS
        assertEquals(13_000L, deadline)
        assertEquals(PhoneShareReadiness.DIRECT, phoneShareReadiness(true, start, deadline))
        assertEquals(PhoneShareReadiness.WAIT, phoneShareReadiness(false, deadline - 1, deadline))
        assertEquals(PhoneShareReadiness.CONFIRM, phoneShareReadiness(false, deadline, deadline))
        assertEquals(PhoneShareReadiness.DIRECT, phoneShareReadiness(true, deadline, deadline))
        assertEquals(PhoneShareReadiness.WAIT, phoneShareReadiness(false, deadline, deadline + PHONE_SHARE_DIRECT_WAIT_MS))
    }

    @Test fun cacheFallbackRetainsTransferIdButOmitsSavedItems() {
        val owner = Device("phone", "token", "https://relay.example", "agent", "desktop")
        val batch = PhoneShareBatch(owner, SharedContent("text", emptyList()))
        val initial = requireNotNull(batch.current())
        assertNull(initial.uri)
        assertEquals(listOf(initial), batch.remaining())
        assertEquals(initial.id, batch.current()?.id)
        batch.advance()
        assertNull(batch.current())
        assertEquals(emptyList<PhoneSharePart>(), batch.remaining())
    }

    @Test fun batchWaitsForOtherFilesButCanFinishAfterOneIsCancelled() {
        val batch = UUID.randomUUID().toString()
        val first = file("sent", batch)
        val second = file("pending", batch)
        assertNull(completedPhoneTransferBatch(listOf(first, second), emptySet()) { true })
        val partial = listOf(first, second.copy(state = "cancelledSend", batch = ""))
        assertEquals(batch, completedPhoneTransferBatch(partial, emptySet()) { true })
        assertNull(completedPhoneTransferBatch(partial, setOf(batch)) { true })
        assertNull(completedPhoneTransferBatch(partial, emptySet()) { false })
        assertNull(completedPhoneTransferBatch(partial.map { it.copy(batch = "") }, emptySet()) { true })
    }

    @Test fun firstReadyFileCanSendWhileBatchAndRemoteListingAreStillInProgress() {
        val batch = UUID.randomUUID().toString()
        val first = file("pending", batch)
        val alreadySent = file("sent", batch)
        val local = listOf(first, alreadySent)
        assertEquals(first, nextPhoneTransfer(local, emptyList(), canSend = true, preferSend = false) { true })
        assertNull(completedPhoneTransferBatch(listOf(alreadySent), setOf(batch)) { true })
        assertEquals(batch, completedPhoneTransferBatch(listOf(alreadySent), emptySet()) { true })
    }

    @Test fun dispatchKeepsDirectionFairnessPermissionsAndRetryEligibility() {
        val newer = file("pending")
        val older = file("pending")
        val incoming = file("remote")
        val local = listOf(newer, older)
        val remote = listOf(incoming)
        assertEquals(older, nextPhoneTransfer(local, remote, canSend = true, preferSend = true) { true })
        assertEquals(incoming, nextPhoneTransfer(local, remote, canSend = true, preferSend = false) { true })
        assertEquals(incoming, nextPhoneTransfer(local, remote, canSend = false, preferSend = true) { true })
        assertEquals(newer, nextPhoneTransfer(local, remote, canSend = true, preferSend = false) { it == newer.id })
        assertNull(nextPhoneTransfer(local, remote, canSend = true, preferSend = true) { false })
    }

    @Test fun cancellationAndBatchMetadataCanBeRestoredFromDisk() {
        val batch = UUID.randomUUID().toString()
        for (entry in listOf(file("pending", batch), file("cancelledSend"), file("cancelledIncoming"), file("cancelledReceive"))) {
            assertEquals(entry, TransferEntry.parse(entry.json()))
        }
        val legacy = file("pending")
        assertEquals(legacy, TransferEntry.parse(legacy.json().apply { remove("batch") }))
    }

    @Test fun savedFilesAreLinkedToTheSpecificPairAndTransfer() {
        val owner = Device("phone", "token", "https://relay.example", "agent", "desktop")
        val id = file("received").id
        val key = WorkspaceDownloads.transferKey(owner, id)
        assertEquals(key, WorkspaceDownloads.transferKey(owner.copy(serverName = "renamed"), id))
        assertNotEquals(key, WorkspaceDownloads.transferKey(owner.copy(clientId = "new-pair"), id))
        assertNotEquals(key, WorkspaceDownloads.transferKey(owner.copy(serverUrl = "https://other.example"), id))
        assertNotEquals(key, WorkspaceDownloads.transferKey(owner, file("received").id))
        assertNotEquals(key, WorkspaceDownloads.key(owner, RemoteFile("", "", id)))
    }
}
