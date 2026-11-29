// Package netguard decides whether an outbound connection may reach an address (SSRF guard). Every
// client that dials a URL a person or agent typed in (notification channels, agent triggers, uptime
// monitors) checks the address actually dialled, after DNS resolution, in its dialer's Control hook, so
// DNS rebinding cannot get around it.
package netguard

import "net/netip"

// Ranges that are not public beyond what net/netip's predicates cover.
var blocked = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),       // "this network" (0.x.x.x reaches the local host on Linux)
	netip.MustParsePrefix("100.64.0.0/10"),   // carrier-grade NAT
	netip.MustParsePrefix("192.0.0.0/24"),    // IETF protocol assignments
	netip.MustParsePrefix("192.0.2.0/24"),    // TEST-NET-1
	netip.MustParsePrefix("198.18.0.0/15"),   // benchmarking
	netip.MustParsePrefix("198.51.100.0/24"), // TEST-NET-2
	netip.MustParsePrefix("203.0.113.0/24"),  // TEST-NET-3
	netip.MustParsePrefix("240.0.0.0/4"),     // reserved, broadcast
	netip.MustParsePrefix("::/96"),           // IPv4-compatible IPv6 (deprecated; can embed a private IPv4)
	netip.MustParsePrefix("64:ff9b::/96"),    // NAT64 (can embed a private IPv4)
	netip.MustParsePrefix("64:ff9b:1::/48"),  // local-use NAT64
	netip.MustParsePrefix("2001:db8::/32"),   // documentation
	netip.MustParsePrefix("2002::/16"),       // 6to4 (can embed a private IPv4)
	netip.MustParsePrefix("100::/64"),        // discard-only
}

// Public reports whether addr is a public unicast address an outbound request may reach.
func Public(addr netip.Addr) bool {
	addr = addr.Unmap()
	if !addr.IsValid() || addr.IsLoopback() || addr.IsPrivate() || addr.IsLinkLocalUnicast() ||
		addr.IsLinkLocalMulticast() || addr.IsInterfaceLocalMulticast() || addr.IsMulticast() || addr.IsUnspecified() {
		return false
	}
	for _, p := range blocked {
		if p.Contains(addr) {
			return false
		}
	}
	return true
}
