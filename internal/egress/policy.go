package egress

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strings"
)

// refusal says why an address may not be dialled. Its text reaches the user, so it is written for them.
type refusal struct {
	addr   netip.Addr
	reason string
}

func (r *refusal) Error() string {
	return fmt.Sprintf("%s is %s", r.addr, r.reason)
}

// asRefusal reports whether the policy, rather than the network, stopped a dial.
func asRefusal(err error) (*refusal, bool) {
	var refused *refusal
	ok := errors.As(err, &refused)
	return refused, ok
}

// Prefixes that translate to an IPv4 address held inside the IPv6 one. NAT64 is how an IPv6-only
// network reaches public IPv4, so these are judged by the address they carry, not refused outright.
var (
	nat64  = netip.MustParsePrefix("64:ff9b::/96")
	sixTo4 = netip.MustParsePrefix("2002::/16")
)

// globalIPv6 is the only IPv6 space assigned for public use, so everything outside it is refused:
// unique local, site-local, IPv4-compatible, locally administered NAT64 and whatever comes next.
var globalIPv6 = netip.MustParsePrefix("2000::/3")

// blockedPrefix is a range netip has no method for.
type blockedPrefix struct {
	prefix netip.Prefix
	reason string
}

var blockedPrefixes = []blockedPrefix{
	{netip.MustParsePrefix("0.0.0.0/8"), "an unspecified address"},
	{netip.MustParsePrefix("100.64.0.0/10"), "a carrier-grade NAT address"},
	{netip.MustParsePrefix("192.0.0.0/24"), "a reserved address"},
	{netip.MustParsePrefix("192.0.2.0/24"), "a documentation address"},
	{netip.MustParsePrefix("198.18.0.0/15"), "a benchmarking address"},
	{netip.MustParsePrefix("198.51.100.0/24"), "a documentation address"},
	{netip.MustParsePrefix("203.0.113.0/24"), "a documentation address"},
	{netip.MustParsePrefix("240.0.0.0/4"), "a reserved address"},
	{netip.MustParsePrefix("2001::/32"), "a Teredo tunnel address"},
	{netip.MustParsePrefix("2001:db8::/32"), "a documentation address"},
}

// embeddedIPv4 unwraps the IPv6 forms that lead to an IPv4 host. Others come back unchanged.
func embeddedIPv4(addr netip.Addr) netip.Addr {
	addr = addr.Unmap()
	bytes := addr.As16()
	switch {
	case nat64.Contains(addr):
		return netip.AddrFrom4([4]byte(bytes[12:16]))
	case sixTo4.Contains(addr):
		return netip.AddrFrom4([4]byte(bytes[2:6]))
	}
	return addr
}

// check returns a *refusal unless addr is public and not in one of the machine's own networks, or is
// inside an allowed prefix.
func check(addr netip.Addr, allow, own []netip.Prefix) error {
	target := embeddedIPv4(addr)
	for _, prefix := range allow {
		if prefix.Contains(target) {
			return nil
		}
	}
	if reason := privateReason(target); reason != "" {
		return &refusal{addr: addr, reason: reason}
	}
	for _, prefix := range own {
		if prefix.Contains(target) {
			return &refusal{addr: addr, reason: "on the same network as dlish"}
		}
	}
	return nil
}

// Networks wider than these are no home or office. An interface that claims one, such as a tunnel
// for everything, counts with its own address only, or it would close off much of the internet.
const (
	widestIPv4 = 16
	widestIPv6 = 48
)

// ownNetworks returns the networks of a machine's interfaces. With IPv6, devices at home usually have
// public addresses, so only this tells them from the internet.
func ownNetworks(interfaces []net.Addr) []netip.Prefix {
	var networks []netip.Prefix
	for _, address := range interfaces {
		network, ok := address.(*net.IPNet)
		if !ok {
			continue
		}
		addr, ok := netip.AddrFromSlice(network.IP)
		if !ok {
			continue
		}
		addr = addr.Unmap()
		bits, _ := network.Mask.Size()
		if addr.Is4() && bits < widestIPv4 || addr.Is6() && bits < widestIPv6 {
			bits = addr.BitLen()
		}
		networks = append(networks, netip.PrefixFrom(addr, bits).Masked())
	}
	return networks
}

// privateReason names what makes an address off limits, or returns "" for a public one.
func privateReason(addr netip.Addr) string {
	switch {
	case !addr.IsValid():
		return "not a valid address"
	case addr.IsUnspecified():
		return "an unspecified address"
	case addr.IsLoopback():
		return "a loopback address"
	case addr.IsPrivate():
		return "a private address"
	case addr.IsLinkLocalUnicast(), addr.Zone() != "":
		return "a link-local address"
	case addr.IsMulticast():
		return "a multicast address"
	}
	for _, blocked := range blockedPrefixes {
		if blocked.prefix.Contains(addr) {
			return blocked.reason
		}
	}
	if addr.Is6() && !globalIPv6.Contains(addr) {
		return "not a public address"
	}
	return ""
}

// ParseAllow reads the LAN ranges a user permits. Each is a CIDR such as "192.168.1.0/24" or a
// single address. Errors name the entry, so the settings page can show them as they are.
func ParseAllow(entries []string) ([]netip.Prefix, error) {
	prefixes := make([]netip.Prefix, 0, len(entries))
	for _, entry := range entries {
		entry = strings.TrimSpace(entry)
		if addr, err := netip.ParseAddr(entry); err == nil && addr.Zone() == "" {
			addr = addr.Unmap()
			prefixes = append(prefixes, netip.PrefixFrom(addr, addr.BitLen()))
			continue
		}
		prefix, err := netip.ParsePrefix(entry)
		if err != nil {
			return nil, fmt.Errorf("%q is not a network range such as 192.168.1.0/24", entry)
		}
		prefixes = append(prefixes, prefix.Masked())
	}
	return prefixes, nil
}
