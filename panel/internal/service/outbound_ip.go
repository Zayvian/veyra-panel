package service

import "github.com/Zayvian/veyra-panel/internal/singbox"

// Which IP family a node goes out on.
//
// A node with both an IPv4 and an IPv6 address reaches a site that has both
// over whichever its core tries first, and for sing-box and Xray alike that is
// IPv4 unless told otherwise. On a host whose IPv6 is its own and whose IPv4
// is a NAT shared with its neighbours, that is exactly backwards: the shared
// address is the one sites rate-limit and ask for captchas, and it has a
// limited number of ports to go round.
//
// This only decides the source of the node's own outgoing connections. How
// clients reach the node is the node's address, and has nothing to do with it.
const (
	OutboundIPDefault    = ""
	OutboundIPPreferIPv6 = "prefer_ipv6"
	OutboundIPPreferIPv4 = "prefer_ipv4"
	OutboundIPIPv6Only   = "ipv6_only"
)

// OutboundIPChoices is the menu on the node form, in display order.
var OutboundIPChoices = []ProtocolChoice{
	{OutboundIPDefault, "默认（先 IPv4）"},
	{OutboundIPPreferIPv6, "优先 IPv6"},
	{OutboundIPPreferIPv4, "优先 IPv4"},
	{OutboundIPIPv6Only, "仅 IPv6"},
}

// OutboundIPLabel is how a stored value reads in the node table.
func OutboundIPLabel(v string) string {
	for _, c := range OutboundIPChoices {
		if c.Value == v {
			return c.Label
		}
	}
	return v
}

func checkOutboundIP(v string) error {
	for _, c := range OutboundIPChoices {
		if c.Value == v {
			return nil
		}
	}
	return invalid("unknown outbound IP preference %q", v)
}

// outboundIPResolver is the direct outbound's domain resolver for a node's
// preference, or nil for the default. The values are sing-box's own domain
// strategies, so they pass through unchanged.
func outboundIPResolver(v string) *singbox.DomainResolver {
	if v == OutboundIPDefault {
		return nil
	}
	return &singbox.DomainResolver{Server: localDNS, Strategy: v}
}

// xrayDomainStrategy is the same preference as Xray's freedom outbound spells
// it. Xray resolves with its built-in resolver, which without a dns block is
// the system's — the same one sing-box's "local" server is.
func xrayDomainStrategy(v string) string {
	switch v {
	case OutboundIPPreferIPv6:
		return "UseIPv6v4"
	case OutboundIPPreferIPv4:
		return "UseIPv4v6"
	case OutboundIPIPv6Only:
		return "UseIPv6"
	}
	return ""
}
