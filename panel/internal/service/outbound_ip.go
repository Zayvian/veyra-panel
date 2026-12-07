package service

import "github.com/Zayvian/veyra-panel/internal/singbox"

// Which IP family a node goes out on.
//
// The default prefers IPv4, which is what both cores do untold and what an
// operator with ordinary hosts expects to see from an IP check. A host whose
// IPv6 is its own and whose IPv4 is a NAT shared with its neighbours wants the
// opposite — the shared address is the one sites rate-limit and ask for
// captchas.
//
// This only decides the source of the node's own outgoing connections. How
// clients reach the node is the node's address, and has nothing to do with it.
const (
	// OutboundIPDefault prefers IPv4. Stored as "" so that every node that
	// predates the setting has it.
	OutboundIPDefault    = ""
	OutboundIPPreferIPv6 = "prefer_ipv6"
	OutboundIPIPv4Only   = "ipv4_only"
	OutboundIPIPv6Only   = "ipv6_only"
)

// OutboundIPChoices is the menu on the node form, in display order.
var OutboundIPChoices = []ProtocolChoice{
	{OutboundIPDefault, "优先 IPv4（默认）"},
	{OutboundIPPreferIPv6, "优先 IPv6"},
	{OutboundIPIPv4Only, "仅 IPv4"},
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
// preference. The values are sing-box's own domain strategies, so they pass
// through unchanged; the default is prefer_ipv4.
func outboundIPResolver(v string) *singbox.DomainResolver {
	if v == OutboundIPDefault {
		v = "prefer_ipv4"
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
	case OutboundIPIPv4Only:
		return "UseIPv4"
	case OutboundIPIPv6Only:
		return "UseIPv6"
	}
	return "UseIPv4v6"
}
