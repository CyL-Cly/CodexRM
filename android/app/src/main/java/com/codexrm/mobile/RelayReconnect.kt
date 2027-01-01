package com.codexrm.mobile

internal class RelayReconnect(private val pickDelay: (LongRange) -> Long = { it.random() }) {
    private var attempt = 0
    private var welcomeAt: Long? = null

    fun onWelcome(now: Long) {
        // Repeated agent_status events belong to the same socket.
        if (welcomeAt == null) welcomeAt = now
    }

    fun onDisconnected(now: Long) {
        // A welcome followed by a short-lived connection must not restart the retry loop at 1 s.
        welcomeAt?.let { if (now - it >= STABLE_CONNECTION_MS) attempt = 0 }
        welcomeAt = null
    }

    fun nextDelay(networkRestored: Boolean = false): Long {
        if (networkRestored) {
            attempt = 0
            return 0L
        }
        val base = (1_000L shl attempt).coerceAtMost(24_000L)
        attempt = (attempt + 1).coerceAtMost(5)
        return pickDelay(base..(base + base / 4))
    }

    private companion object {
        const val STABLE_CONNECTION_MS = 10_000L
    }
}
