package egress

import (
	"net"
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
		err := check(netip.MustParseAddr(text), nil, nil)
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
		if err := check(netip.MustParseAddr(text), nil, nil); err != nil {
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
		if got := check(netip.MustParseAddr(text), allow, nil) == nil; got != want {
			t.Errorf("%s allowed = %v, want %v", text, got, want)
		}
	}
	for _, bad := range []string{"", "lan", "10.0.0.0/33", "fe80::1%eth0"} {
		if _, err := ParseAllow([]string{bad}); err == nil {
			t.Errorf("ParseAllow(%q) succeeded", bad)
		}
	}
}

func TestOwnNetworksAreRefused(t *testing.T) {
	var interfaces []net.Addr
	for _, text := range []string{
		"2600:1700:abc:10::5/64", // a home with public IPv6
		"8.8.4.4/24",             // a server with a public address
		"172.17.0.2/16",          // Docker, private already
		"2a01:4f8:1:2::1/128", "9.9.9.9/32",
		"2606:4700::1/0", "1.0.0.1/0", "2606:4700:10::1/3", "20.0.0.1/8", // tunnels that claim everything
	} {
		ip, network, err := net.ParseCIDR(text)
		if err != nil {
			t.Fatal(err)
		}
		interfaces = append(interfaces, &net.IPNet{IP: ip, Mask: network.Mask})
	}
	interfaces = append(interfaces, &net.UnixAddr{Name: "x"})
	own := ownNetworks(interfaces)
	allow := []netip.Prefix{netip.MustParsePrefix("2600:1700:abc:10::77/128")}
	for text, refused := range map[string]bool{
		"2600:1700:abc:10::99": true, "2600:1700:abc:10::5": true, "2600:1700:abc:11::1": false,
		"2600:1700:abc:10::77": false, // allowed in settings
		"8.8.4.200":            true, "::ffff:8.8.4.200": true, "64:ff9b::808:4c8": true, "8.8.8.8": false,
		"2a01:4f8:1:2::1": true, "2a01:4f8:1:2::2": false, "9.9.9.9": true, "9.9.9.10": false,
		"2606:4700::1": true, "2606:4700::1111": false, "1.0.0.1": true, "1.1.1.1": false, "20.0.0.1": true, "20.1.1.1": false,
	} {
		if _, got := asRefusal(check(netip.MustParseAddr(text), allow, own)); got != refused {
			t.Errorf("%s refused = %v, want %v", text, got, refused)
		}
	}
}
