package com.codexrm.mobile

/** Policy for the RM socket once a direct transport has authenticated. */
internal class DirectRelayLifetime(independentLan: Boolean, persistent: Boolean, lanPath: Boolean, activatedAtMs: Long) {
    val survivesRelayLoss = independentLan || persistent
    private val parkAtMs = if (survivesRelayLoss && lanPath) activatedAtMs + 10_000L else null

    fun parkDelay(nowMs: Long): Long? = parkAtMs?.let { (it - nowMs).coerceAtLeast(0L) }
}
