package sub

import (
	"encoding/json"
	"slices"
	"testing"

	"gopkg.in/yaml.v3"
)

// The operator's choices: AI and Apple off, Netflix renamed, Disney+ on, a
// name that clashes with a node, and no catch-all group.
var testGroups = Groups{
	"ai":      {On: false},
	"apple":   {On: false},
	"netflix": {On: true, Name: "奈飞"},
	"disney":  {On: true},
	"youtube": {On: true, Name: "东京 01"},
	FinalKey:  {On: false},
}

func TestClashCustomGroups(t *testing.T) {
	raw, err := Clash([]Entry{node("东京 01")}, testRules, testGroups)
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		ProxyGroups []struct {
			Name    string
			Proxies []string
		} `yaml:"proxy-groups"`
		RuleProviders map[string]any `yaml:"rule-providers"`
		Rules         []string
	}
	if err := yaml.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, g := range cfg.ProxyGroups {
		names = append(names, g.Name)
	}
	want := []string{groupProxy, groupYouTube, "奈飞", groupDisney, groupGoogle, groupMS}
	if !slices.Equal(names, want) {
		t.Fatalf("groups = %q, want %q", names, want)
	}
	for _, r := range []string{
		"RULE-SET,geosite-netflix,奈飞",
		"RULE-SET,geosite-disney," + groupDisney,
		"RULE-SET,geosite-apple,DIRECT", // off, but still direct
		"MATCH," + groupProxy,
	} {
		if !slices.Contains(cfg.Rules, r) {
			t.Errorf("missing rule %q in %q", r, cfg.Rules)
		}
	}
	if _, ok := cfg.RuleProviders["geosite-ai"]; ok {
		t.Error("AI is off but its list is still downloaded")
	}
	for name := range cfg.RuleProviders {
		if _, ok := ruleFile(name + ".mrs"); !ok {
			t.Errorf("the panel does not serve %s", name)
		}
	}
}

func TestSingBoxCustomGroups(t *testing.T) {
	raw, err := SingBox([]Entry{node("东京 01")}, testRules, Groups{FinalKey: {On: true, Name: "其他"}, "ai": {On: true, Name: "人工智能"}})
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Outbounds []struct{ Tag string }
		Route     struct{ Final string }
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	var tags []string
	for _, o := range cfg.Outbounds {
		tags = append(tags, o.Tag)
	}
	if cfg.Route.Final != "其他" || !slices.Contains(tags, "其他") || !slices.Contains(tags, "人工智能") || slices.Contains(tags, groupFinal) {
		t.Fatalf("final = %q, outbounds = %q", cfg.Route.Final, tags)
	}
}

func TestAnnouncementAvoidsCustomGroupNames(t *testing.T) {
	got := Announcement([]string{"奈飞", "联系 abc"}, nil, testGroups.Names()...)
	if len(got) != 1 || got[0].Name != "联系 abc" {
		t.Fatalf("got %+v", got)
	}
}
