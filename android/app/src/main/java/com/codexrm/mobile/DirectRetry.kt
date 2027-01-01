package com.codexrm.mobile

internal class DirectRetry(private val pickJitter: (LongRange) -> Long = { it.random() }) {
    private var relayReadyAt = 0L
    private var retryAt = 0L
    private var failures = 0
    private var suspendedForMapping = false

    val consecutiveFailures: Int get() = failures
    var lastFailure: String? = null
        private set

    fun delay(now: Long): Long? {
        if (suspendedForMapping) return null
        return (maxOf(relayReadyAt, retryAt) - now).coerceAtLeast(0)
    }

    fun suspendForMapping(now: Long, reason: String? = null) {
        // A fresh RM socket may immediately announce the same Agent again.
        failed(now, wasConnected = false, reason = reason)
        suspendedForMapping = true
    }

    fun onAgentAvailable() {
        suspendedForMapping = false
    }

    fun onNetworkChanged() {
        suspendedForMapping = false
        clearFailures()
    }

    // Explicit user retry: clear failure cooldowns but keep RM's per-socket begin window.
    fun onManualRetry() {
        onNetworkChanged()
    }

    // A replacement socket gets a new RM window, but the same network may still block UDP.
    fun onRelayReplaced() {
        relayReadyAt = 0
    }

    fun requested(now: Long) {
        // RM rate limits begin per WebSocket for the 20-second P2PAttempt window.
        // Allow a small margin when there is no start response to anchor the timer.
        relayReadyAt = now + RELAY_WINDOW_MS + 1_000
    }

    fun started(now: Long) {
        relayReadyAt = maxOf(relayReadyAt, now + RELAY_WINDOW_MS)
    }

    fun connected() = clearFailures()

    private fun clearFailures() {
        lastFailure = null
        failures = 0
        retryAt = 0
    }

    fun failed(now: Long, wasConnected: Boolean, reason: String? = null) {
        lastFailure = reason
        if (wasConnected) {
            retryAt = now + 1_000L
            return
        }
        // Add jitter after RM's window so even early failures don't all retry at its boundary.
        val backoff = (INITIAL_BACKOFF_MS shl failures.coerceAtMost(MAX_BACKOFF_SHIFT))
            .coerceAtMost(MAX_BASE_BACKOFF_MS)
        failures = (failures + 1).coerceAtMost(MAX_TRACKED_FAILURES)
        val jitter = pickJitter(0L..minOf(backoff / 4, MAX_BACKOFF_MS - backoff))
        retryAt = maxOf(now + backoff, relayReadyAt) + jitter
    }

    fun reset() {
        onRelayReplaced()
        onNetworkChanged()
    }

    private companion object {
        const val RELAY_WINDOW_MS = 20_000L
        // Give transient failures two early retries. RM's begin window
        // still applies, and sustained failures back off to five minutes.
        const val INITIAL_BACKOFF_MS = 4_000L
        const val MAX_BASE_BACKOFF_MS = 280_000L // Leave room for jitter even at the cap.
        const val MAX_BACKOFF_MS = 300_000L
        const val MAX_BACKOFF_SHIFT = 7
        const val MAX_TRACKED_FAILURES = 30
    }
}
