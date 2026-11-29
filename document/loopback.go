package document

import (
	"net"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
)

// LiteralLoopbackOrigin accepts only an explicit HTTP loopback address and port.
func LiteralLoopbackOrigin(raw string) (string, netip.Addr, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" || u.Host == "" || u.User != nil || u.Opaque != "" || u.Path != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(raw, "#") {
		return "", netip.Addr{}, false
	}
	addr, err := netip.ParseAddr(u.Hostname())
	if err != nil || !addr.IsLoopback() || addr.Is4In6() || addr.Zone() != "" {
		return "", netip.Addr{}, false
	}
	port, err := strconv.ParseUint(u.Port(), 10, 16)
	if err != nil || port == 0 {
		return "", netip.Addr{}, false
	}
	return "http://" + net.JoinHostPort(addr.String(), strconv.FormatUint(port, 10)), addr, true
}

// LoopbackEgressMatches requires an exact single-host egress allowance.
func LoopbackEgressMatches(origin string, prefixes []netip.Prefix) bool {
	_, addr, ok := LiteralLoopbackOrigin(origin)
	return ok && len(prefixes) == 1 && prefixes[0] == netip.PrefixFrom(addr, addr.BitLen())
}
