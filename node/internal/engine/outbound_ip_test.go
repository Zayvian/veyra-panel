package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"testing"
)

// The panel's outbound IP preference is a domain resolver on the direct
// outbound naming the system resolver. sing-box has to accept it as sent.
func TestDirectOutboundIPPreferenceStarts(t *testing.T) {
	e := New(slog.New(slog.NewTextHandler(io.Discard, nil)))
	defer e.Close()
	port := freePort(t)
	const psk = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="
	for _, strategy := range []string{"prefer_ipv6", "prefer_ipv4", "ipv4_only", "ipv6_only"} {
		cfg := json.RawMessage(fmt.Sprintf(`{
		  "inbounds":[{"type":"shadowsocks","tag":"ss","listen":"::","listen_port":%d,
		    "method":"2022-blake3-aes-256-gcm","password":%q}],
		  "outbounds":[{"type":"direct","tag":"direct",
		    "domain_resolver":{"server":"local","strategy":%q}}],
		  "dns":{"servers":[{"type":"local","tag":"local"}],"final":"local"},
		  "route":{"default_domain_resolver":"local"}}`, port, psk, strategy))
		if err := e.ApplyConfig(context.Background(), cfg, nil); err != nil {
			t.Fatalf("%s: %v", strategy, err)
		}
	}
}

// The rules the panel sends for "IPv4-only sites go through an exit": resolve
// both families, then everything without an IPv6 address to the exit.
func TestIPv4ExitRulesStart(t *testing.T) {
	e := New(slog.New(slog.NewTextHandler(io.Discard, nil)))
	defer e.Close()
	port := freePort(t)
	const psk = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="
	cfg := json.RawMessage(fmt.Sprintf(`{
	  "inbounds":[{"type":"shadowsocks","tag":"ss","listen":"::","listen_port":%d,
	    "method":"2022-blake3-aes-256-gcm","password":%q}],
	  "outbounds":[{"type":"direct","tag":"direct"},
	    {"type":"shadowsocks","tag":"unlock-1","server":"192.0.2.1","server_port":8388,
	     "method":"2022-blake3-aes-256-gcm","password":%q}],
	  "dns":{"servers":[{"type":"local","tag":"local"}],"final":"local"},
	  "route":{"default_domain_resolver":"local","rules":[
	    {"action":"sniff","sniffer":["tls","http","quic"],"timeout":"300ms"},
	    {"domain_suffix":["netflix.com"],"action":"route","outbound":"direct"},
	    {"action":"resolve","server":"local","strategy":"prefer_ipv6"},
	    {"ip_cidr":["::/0"],"invert":true,"action":"route","outbound":"unlock-1"}]}}`, port, psk, psk))
	if err := e.ApplyConfig(context.Background(), cfg, nil); err != nil {
		t.Fatal(err)
	}
}
