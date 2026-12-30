package com.codexrm.mobile

import java.util.Locale

internal fun phoneListInterval(direct: Boolean, watching: Boolean): Long = when {
    !direct -> 3_000L
    watching -> 8_000L
    else -> 1_500L
}

internal fun transferSize(bytes: Long): String = when {
    bytes < 1024 -> "$bytes B"
    bytes < 1024 * 1024 -> String.format(Locale.US, "%.1f KB", bytes / 1024.0)
    else -> String.format(Locale.US, "%.1f MB", bytes / (1024.0 * 1024))
}

// Only actual downloads enter this state. Replaying an ACK never starts a dialog.
internal class PhoneReception(
    val item: TransferEntry,
    private val remaining: Set<String>,
    previous: PhoneReception?,
) {
    enum class Phase { RECEIVING, SAVING, RECEIVED, CANCELLED, FAILED, INTERRUPTED }

    val index: Int
    val total: Int get() = index + remaining.size
    var successes: Int = 0
        private set
    var minimized: Boolean = false
    init {
        val retry = item.id == previous?.item?.id
        val prior = previous?.takeIf { retry || item.id in it.remaining }
        index = (prior?.index ?: 0) + if (retry) 0 else 1
        successes = prior?.successes ?: 0
        minimized = prior?.minimized ?: false
    }

    var phase = Phase.RECEIVING
        private set
    var reason = ""
        private set
    var bytes = 0L
        private set
    val percent: Int get() = if (item.size == 0L) 100 else (bytes * 100 / item.size).toInt()
    var speed = 0L
        private set
    private val samples = ArrayDeque<Pair<Long, Long>>()

    fun visible(resumed: Boolean, sameOwner: Boolean) = resumed && sameOwner && !minimized

    // Rolling average over the last ~1.5 s. Keep a sample just before the
    // cutoff and include idle ticks so a stalled stream falls back to zero.
    fun sample(count: Long, now: Long) {
        if (phase != Phase.RECEIVING) return
        bytes = count.coerceIn(bytes, item.size)
        if (samples.isNotEmpty() && now <= samples.last().first) return
        samples.addLast(now to bytes)
        while (samples.size > 1 && samples[1].first <= now - 1500) samples.removeFirst()
        val (start, baseline) = samples.first()
        val elapsed = now - start
        if (elapsed >= 250) speed = (bytes - baseline) * 1000 / elapsed
    }

    fun saving() {
        if (phase == Phase.RECEIVING) phase = Phase.SAVING
    }

    fun finish(result: Phase, message: String = "") {
        if (phase != Phase.RECEIVING && phase != Phase.SAVING) return
        if (result == Phase.RECEIVED) successes++
        phase = result
        reason = message
    }
}
