package egress

import (
	"net/netip"
	"testing"
)

func TestCheckRefusesEveryFormOfPrivateAddress(t *testing.T) {
	refused := []string{
		"0.0.0.0", "0.1.2.3", "::",
		"127.0.0.1", "127.9.9.9", "::1",
		"10.0.0.1", "172.16.0.1", "172.31.255.255", "192.168.1.1", "fc00::1", "fd12::1",
		"169.254.169.254", "fe80::1", "fe80::1%eth0", "fec0::1",
		"100.64.0.1", "100.127.255.255",
		"224.0.0.1", "239.1.1.1", "ff02::1",
		"192.0.0.8", "198.18.0.1", "240.0.0.1", "255.255.255.255",
		"::ffff:127.0.0.1", "::ffff:10.0.0.1", "::ffff:169.254.169.254", // IPv4-mapped
		"64:ff9b::7f00:1", "64:ff9b::a9fe:a9fe", // NAT64
		"64:ff9b:1::a00:1",                  // locally administered NAT64
		"2002:7f00:1::1", "2002:c0a8:101::", // 6to4
		"2002:6440:1::",           // 6to4 of a carrier-grade NAT address
		"::127.0.0.1", "::7f00:1", // IPv4-compatible
		"2001:0:1234::1", // Teredo
	}
	for _, text := range refused {
		err := check(netip.MustParseAddr(text), nil)
		if _, ok := asRefusal(err); !ok {
			t.Errorf("%s: got %v, want a refusal", text, err)
		}
	}
}

func TestCheckAcceptsPublicAddresses(t *testing.T) {
	for _, text := range []string{
		"1.1.1.1", "100.63.255.255", "100.128.0.1", "172.32.0.1", "2606:4700::1111",
		"::ffff:1.1.1.1", "64:ff9b::101:101", "2002:101:101::1",
	} {
		if err := check(netip.MustParseAddr(text), nil); err != nil {
			t.Errorf("%s: %v", text, err)
		}
	}
}

func TestAllowlistOpensOnlyItsRange(t *testing.T) {
	allow, err := ParseAllow([]string{" 192.168.1.7/24 ", "10.0.0.5", "fd00::/8"})
	if err != nil {
		t.Fatal(err)
	}
	for text, want := range map[string]bool{
		"192.168.1.200": true, "::ffff:192.168.1.200": true, "10.0.0.5": true, "fd00::9": true,
		"192.168.2.1": false, "10.0.0.6": false, "127.0.0.1": false,
	} {
		if got := check(netip.MustParseAddr(text), allow) == nil; got != want {
			t.Errorf("%s allowed = %v, want %v", text, got, want)
		}
	}
	for _, bad := range []string{"", "lan", "10.0.0.0/33", "fe80::1%eth0"} {
		if _, err := ParseAllow([]string{bad}); err == nil {
			t.Errorf("ParseAllow(%q) succeeded", bad)
		}
	}
}
