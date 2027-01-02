package netaddr

import (
	"net/netip"
	"testing"
)

func TestPrivate(t *testing.T) {
	for _, tc := range []struct {
		addr string
		want bool
	}{
		{"127.0.0.1", true},
		{"::1", true},
		{"10.0.0.5", true},
		{"172.16.0.1", true},
		{"192.168.1.10", true},
		{"169.254.1.1", true},
		{"100.64.0.1", true},
		{"100.127.255.254", true},
		{"fd00::1", true},
		{"fe80::1", true},
		{"fe80::1%eth0", true},
		{"::ffff:127.0.0.1", true},
		{"::ffff:100.90.95.74", true},
		{"0.0.0.0", false},
		{"::", false},
		{"198.51.100.1", false},
		{"203.0.113.9", false},
		{"100.63.255.255", false},
		{"100.128.0.0", false},
		{"2001:db8::1", false},
	} {
		ip := netip.MustParseAddr(tc.addr)
		if got := Private(ip); got != tc.want {
			t.Errorf("Private(%s) = %t, want %t", tc.addr, got, tc.want)
		}
	}
	if Private(netip.Addr{}) {
		t.Error("Private(zero Addr) = true, want false")
	}
}
