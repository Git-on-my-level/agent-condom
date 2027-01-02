// Package netaddr classifies IP addresses for transport security checks.
package netaddr

import "net/netip"

// sharedAddresses is the carrier-grade NAT range (RFC 6598) used by overlay networks.
var sharedAddresses = netip.MustParsePrefix("100.64.0.0/10")

// Private reports whether ip is loopback, RFC 1918 / RFC 4193 private,
// link-local unicast, or in the RFC 6598 shared/overlay address space.
func Private(ip netip.Addr) bool {
	if !ip.IsValid() {
		return false
	}
	ip = ip.Unmap()
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || sharedAddresses.Contains(ip)
}
