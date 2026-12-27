package com.codexrm.mobile

internal enum class RevocationOutcome { DONE, WAIT_FOR_NETWORK, FAILED }

internal fun revocationOutcome(errorStatus: Int?, stillConnected: () -> Boolean): RevocationOutcome = when {
    // Success and 401 both mean the server no longer honors the old token.
    errorStatus == null || errorStatus == 401 -> RevocationOutcome.DONE
    errorStatus == 0 && !stillConnected() -> RevocationOutcome.WAIT_FOR_NETWORK
    else -> RevocationOutcome.FAILED
}

internal fun shouldReportRevocationFailure(outcome: RevocationOutcome): Boolean =
    outcome == RevocationOutcome.FAILED
