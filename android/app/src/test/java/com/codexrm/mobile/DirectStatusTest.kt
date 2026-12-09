package com.codexrm.mobile

import org.junit.Assert.assertEquals
import org.junit.Test

class DirectStatusTest {
    @Test fun directLabelShowsRouteAndActualAddressFamilyIndependently() {
        assertEquals("局域网直连 · IPv4", DirectStatus.Connected(lan = true, ipVersion = 4).label)
        assertEquals("局域网直连 · IPv6", DirectStatus.Connected(lan = true, ipVersion = 6).label)
        assertEquals("公网 P2P 直连 · IPv4", DirectStatus.Connected(lan = false, ipVersion = 4).label)
        assertEquals("公网 P2P 直连 · IPv6", DirectStatus.Connected(lan = false, ipVersion = 6).label)
    }

    @Test fun missingAddressFamilyIsNotAssumedToBeIpv4() {
        assertEquals("公网 P2P 直连 · IP 版本未知", DirectStatus.Connected(lan = false, ipVersion = 0).label)
    }
}
