package com.codexrm.mobile

internal class DirectRetry {
    private var relayReadyAt = 0L
    private var retryAt = 0L
    private var failures = 0
    private var suspendedForMapping = false

    val consecutiveFailures: Int get() = failures

    fun delay(now: Long): Long? {
        if (suspendedForMapping) return null
        return (maxOf(relayReadyAt, retryAt) - now).coerceAtLeast(0)
    }

    fun suspendForMapping() {
        suspendedForMapping = true
    }

    fun onAgentAvailable() {
        suspendedForMapping = false
    }

    fun onNetworkChanged() {
        suspendedForMapping = false
        failures = 0
        retryAt = 0
    }

    // Explicit user retry: clear failure cooldowns but keep RM's per-socket begin window.
    fun onManualRetry() {
        suspendedForMapping = false
        failures = 0
        retryAt = 0
    }

    fun requested(now: Long) {
        // RM rate limits begin per WebSocket for the 20-second P2PAttempt window.
        // Allow a small margin when there is no start response to anchor the timer.
        relayReadyAt = now + RELAY_WINDOW_MS + 1_000
    }

    fun started(now: Long) {
        relayReadyAt = maxOf(relayReadyAt, now + RELAY_WINDOW_MS)
    }

    fun connected() {
        failures = 0
    }

    fun failed(now: Long, wasConnected: Boolean) {
        val delay = if (wasConnected) {
            1_000L
        } else {
            // UDP-blocked networks fail every negotiation; grow cooldown well past RM's 20 s window.
            val backoff = (INITIAL_BACKOFF_MS shl failures.coerceAtMost(MAX_BACKOFF_SHIFT))
                .coerceAtMost(MAX_BACKOFF_MS)
            failures = (failures + 1).coerceAtMost(MAX_TRACKED_FAILURES)
            backoff
        }
        retryAt = now + delay
    }

    fun reset() {
        relayReadyAt = 0
        retryAt = 0
        failures = 0
        suspendedForMapping = false
    }

    private companion object {
        const val RELAY_WINDOW_MS = 20_000L
        const val INITIAL_BACKOFF_MS = 4_000L
        const val MAX_BACKOFF_MS = 300_000L
        const val MAX_BACKOFF_SHIFT = 8
        const val MAX_TRACKED_FAILURES = 30
    }
}
