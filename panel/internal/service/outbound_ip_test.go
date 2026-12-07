package service

import (
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/Zayvian/veyra-panel/internal/store"
)

func setOutboundIP(t *testing.T, svc *Service, nodeID int64, v string) error {
	t.Helper()
	n, err := svc.Node(nodeID)
	if err != nil {
		t.Fatal(err)
	}
	n.OutboundIP = v
	return svc.UpdateNode(n)
}

// The default prefers IPv4, for nodes that predate the setting too.
func TestOutboundIPDefaultPrefersIPv4(t *testing.T) {
	svc, nodeID := editFixture(t)
	mustInbound(t, svc, nodeID, InboundSpec{Protocol: store.ProtoShadowsocks, Port: 8388})
	cfg, err := svc.NodeConfig(nodeID)
	if err != nil {
		t.Fatal(err)
	}
	r := cfg.Outbounds[0].DomainResolver
	if r == nil || r.Strategy != "prefer_ipv4" || cfg.DNS == nil || cfg.Route.DefaultDomainResolver != localDNS {
		t.Fatalf("default node got DNS %+v, route %+v, direct %+v", cfg.DNS, cfg.Route, cfg.Outbounds[0])
	}
	if len(cfg.Route.Rules) != 0 {
		t.Fatalf("default node got rules %+v", cfg.Route.Rules)
	}
}

func TestOutboundIPPreferIPv6ReachesSingBox(t *testing.T) {
	svc, nodeID := editFixture(t)
	mustInbound(t, svc, nodeID, InboundSpec{Protocol: store.ProtoShadowsocks, Port: 8388})
	if err := setOutboundIP(t, svc, nodeID, OutboundIPPreferIPv6); err != nil {
		t.Fatal(err)
	}
	n, _ := svc.Node(nodeID)
	if n.OutboundIP != OutboundIPPreferIPv6 {
		t.Fatalf("stored %q", n.OutboundIP)
	}
	cfg, err := svc.NodeConfig(nodeID)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(cfg)
	for _, want := range []string{
		`"domain_resolver":{"server":"local","strategy":"prefer_ipv6"}`,
		`"servers":[{"type":"local","tag":"local"}]`,
		`"default_domain_resolver":"local"`,
	} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("config lacks %s:\n%s", want, raw)
		}
	}
}

// With a policy and a DNS unlock already declaring the local server, the
// preference reuses it rather than declaring a second one.
func TestOutboundIPWithPolicyKeepsRules(t *testing.T) {
	svc, nodeID := editFixture(t)
	mustInbound(t, svc, nodeID, InboundSpec{Protocol: store.ProtoShadowsocks, Port: 8388})
	if err := svc.SetPolicy(Policy{BlockBitTorrent: true}); err != nil {
		t.Fatal(err)
	}
	if err := setOutboundIP(t, svc, nodeID, OutboundIPIPv6Only); err != nil {
		t.Fatal(err)
	}
	cfg, err := svc.NodeConfig(nodeID)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Route == nil || len(cfg.Route.Rules) == 0 || cfg.Route.DefaultDomainResolver != localDNS {
		t.Fatalf("route = %+v", cfg.Route)
	}
	if len(cfg.DNS.Servers) != 1 || cfg.Outbounds[0].DomainResolver.Strategy != "ipv6_only" {
		t.Fatalf("dns %+v, direct %+v", cfg.DNS, cfg.Outbounds[0])
	}
}

func TestOutboundIPRejectsUnknown(t *testing.T) {
	svc, nodeID := editFixture(t)
	if err := setOutboundIP(t, svc, nodeID, "ipv4_first"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("got %v, want invalid", err)
	}
}

func TestOutboundIPReachesXray(t *testing.T) {
	svc, node, _ := relayFixture(t)
	mustInbound(t, svc, node, InboundSpec{Protocol: store.ProtoVLESS, Core: store.CoreXray,
		Port: 8443, Handshake: "www.example.com:8443"})
	raw, err := svc.NodeXrayConfig(node, false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"direct_domain_strategy":"UseIPv4v6"`) {
		t.Fatalf("default node does not prefer IPv4: %s", raw)
	}
	if err := setOutboundIP(t, svc, node, OutboundIPPreferIPv6); err != nil {
		t.Fatal(err)
	}
	raw, err = svc.NodeXrayConfig(node, false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"direct_domain_strategy":"UseIPv6v4"`) {
		t.Fatalf("xray part lacks the strategy: %s", raw)
	}
}

// IPv4-only sites go through the chosen exit: resolve both families, then
// whatever has no IPv6 address to the exit. A DNS-unlocked site is let
// through first, so its unlock addresses are not re-resolved away.
func TestIPv4ExitRoutesSitesWithoutIPv6(t *testing.T) {
	svc, hk := editFixture(t)
	mustInbound(t, svc, hk, InboundSpec{Protocol: store.ProtoShadowsocks, Port: 8388})
	proxy, err := svc.SaveExit(Exit{Name: "v4", Kind: ExitSOCKS, Server: "192.0.2.1", Port: 1080})
	if err != nil {
		t.Fatal(err)
	}
	dns, err := svc.SaveExit(Exit{Name: "dns", Kind: ExitDNS, Server: "192.0.2.53", Port: 53})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.SetNodeIPv4Exit(hk, dns.ID); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a DNS exit was accepted: %v", err)
	}
	if err := svc.SetNodeUnlock(hk, []UnlockRule{{ExitID: dns.ID, Domains: []string{"netflix.com"}}}); err != nil {
		t.Fatal(err)
	}
	if err := svc.SetNodeIPv4Exit(hk, proxy.ID); err != nil {
		t.Fatal(err)
	}
	cfg, err := svc.NodeConfig(hk)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(cfg.Route.Rules)
	want := `{"domain_suffix":["netflix.com"],"action":"route","outbound":"direct"},` +
		`{"action":"resolve","server":"local","strategy":"prefer_ipv6"},` +
		`{"ip_cidr":["::/0"],"invert":true,"action":"route","outbound":"unlock-` +
		strconv.FormatInt(proxy.ID, 10) + `"}]`
	if !strings.HasSuffix(string(raw), want) {
		t.Fatalf("rules:\n%s\nwant suffix\n%s", raw, want)
	}
	if err := svc.DeleteExit(proxy.ID); !errors.Is(err, ErrInvalid) {
		t.Fatalf("deleting the IPv4 exit in use: %v", err)
	}
	if err := svc.SetNodeIPv4Exit(hk, 0); err != nil {
		t.Fatal(err)
	}
	cfg, _ = svc.NodeConfig(hk)
	raw, _ = json.Marshal(cfg)
	if strings.Contains(string(raw), "invert") {
		t.Fatalf("cleared IPv4 exit still routed: %s", raw)
	}
}

// Xray cannot tell IPv4-only sites apart, so with an IPv4 exit its inbounds
// hand everything to sing-box over the bridge.
func TestIPv4ExitHandsXrayEverything(t *testing.T) {
	svc, node, _ := relayFixture(t)
	mustInbound(t, svc, node, InboundSpec{Protocol: store.ProtoVLESS, Core: store.CoreXray,
		Port: 8443, Handshake: "www.example.com:8443"})
	proxy, err := svc.SaveExit(Exit{Name: "v4", Kind: ExitSOCKS, Server: "192.0.2.1", Port: 1080})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.SetNodeIPv4Exit(node, proxy.ID); err != nil {
		t.Fatal(err)
	}
	cfg, err := svc.NodeConfig(node)
	if err != nil {
		t.Fatal(err)
	}
	bridged := false
	for _, in := range cfg.Inbounds {
		bridged = bridged || in.Tag == xrayBridgeTag
	}
	if !bridged {
		t.Fatalf("no bridge for Xray: %+v", cfg.Inbounds)
	}
	raw, err := svc.NodeXrayConfig(node, true)
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	if !strings.Contains(s, `"unlock_all":"veyra-unlock"`) || strings.Contains(s, `"unlock":[`) ||
		!strings.Contains(s, `"tag":"veyra-unlock"`) {
		t.Fatalf("xray part: %s", raw)
	}
	// A node that cannot take the unlock routing gets none of it.
	raw, _ = svc.NodeXrayConfig(node, false)
	if strings.Contains(string(raw), "unlock") {
		t.Fatalf("old node got unlock routing: %s", raw)
	}
}
