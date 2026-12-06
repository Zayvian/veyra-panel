package service

import (
	"encoding/json"
	"errors"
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

// The default sends nothing new: a node nobody touched gets the config it
// always did.
func TestOutboundIPDefaultChangesNothing(t *testing.T) {
	svc, nodeID := editFixture(t)
	mustInbound(t, svc, nodeID, InboundSpec{Protocol: store.ProtoShadowsocks, Port: 8388})
	cfg, err := svc.NodeConfig(nodeID)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DNS != nil || cfg.Route != nil || cfg.Outbounds[0].DomainResolver != nil {
		t.Fatalf("default node got DNS %+v, route %+v, direct %+v", cfg.DNS, cfg.Route, cfg.Outbounds[0])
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
	if strings.Contains(string(raw), "direct_domain_strategy") {
		t.Fatalf("default node sent a strategy: %s", raw)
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
