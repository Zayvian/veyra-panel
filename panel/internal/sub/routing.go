package sub

import "strings"

// The routing both full-config formats share: which proxy groups a client sees
// and which traffic each one carries. Clash and sing-box spell it differently;
// this is the one place that says what it is.
//
// The rule data is MetaCubeX/meta-rules-dat, compiled from the v2fly domain
// list and the usual China IP list. The panel relays it (rulefiles.go) and
// clients refresh it daily; nobody maintains lists by hand.

const (
	groupNotice   = "‼️ 必看公告 ‼️"
	groupProxy    = "节点选择"
	groupAI       = "AI"
	groupYouTube  = "YouTube"
	groupNetflix  = "Netflix"
	groupDisney   = "Disney+"
	groupTikTok   = "TikTok"
	groupTelegram = "Telegram"
	groupSpotify  = "Spotify"
	groupGoogle   = "谷歌"
	groupApple    = "苹果"
	groupMS       = "微软"
	groupFinal    = "漏网之鱼"
)

// ruleSet is one list from meta-rules-dat. kind is "geosite" (domains) or
// "geoip" (addresses).
type ruleSet struct {
	kind, name string
}

// tag names the list in the generated file: "geosite-ai" rather than the
// upstream "category-ai-!cn", whose '!' is awkward in a file name.
func (r ruleSet) tag() string {
	return r.kind + "-" + strings.TrimSuffix(strings.TrimPrefix(r.name, "category-"), "-!cn")
}

// GroupDef is one optional group the operator can turn on or off and rename
// on the settings page. Key is what the choice is stored under; Name is the
// group's default name.
//
// directFirst groups default to going direct; the rest default to following
// the main group. A group that is off keeps that default with no choice
// offered: a direct-first one's traffic still goes direct, the rest's falls to
// the next rule that matches it (Gemini to 谷歌 when AI is off) or, failing
// that, to groupFinal.
type GroupDef struct {
	Key, Name   string
	Desc        string
	DirectFirst bool
	DefaultOn   bool
	sets        []ruleSet
}

// GroupCatalog is every optional group, in the order traffic is matched,
// first match wins.
//
// Order matters where lists overlap: AI before Google (Gemini is in both),
// YouTube before Google, GitHub (a fixed rule, see fixedBefore) before
// Microsoft. Only lists named here are served by the panel (ruleFile).
var GroupCatalog = []GroupDef{
	{"ai", groupAI, "ChatGPT、Claude、Gemini 等", false, true, []ruleSet{{"geosite", "category-ai-!cn"}}},
	{"youtube", groupYouTube, "", false, true, []ruleSet{{"geosite", "youtube"}}},
	{"netflix", groupNetflix, "", false, true, []ruleSet{{"geosite", "netflix"}, {"geoip", "netflix"}}},
	{"disney", groupDisney, "", false, false, []ruleSet{{"geosite", "disney"}}},
	{"tiktok", groupTikTok, "", false, false, []ruleSet{{"geosite", "tiktok"}}},
	{"telegram", groupTelegram, "", false, false, []ruleSet{{"geosite", "telegram"}, {"geoip", "telegram"}}},
	{"spotify", groupSpotify, "", false, false, []ruleSet{{"geosite", "spotify"}}},
	{"google", groupGoogle, "", false, true, []ruleSet{{"geosite", "google"}, {"geoip", "google"}}},
	{"apple", groupApple, "", true, true, []ruleSet{{"geosite", "apple"}}},
	{"microsoft", groupMS, "", true, true, []ruleSet{{"geosite", "microsoft"}}},
}

// FinalKey is the choice for groupFinal, which can be turned off (unmatched
// traffic then follows the main group) or renamed like the others.
const FinalKey = "final"

// fixedBefore are rules with no group of their own, placed just before the
// catalog entry with the given key. GitHub is in Microsoft's list, which goes
// direct by default; it should not.
var fixedBefore = map[string][]routeRule{
	"microsoft": {{[]ruleSet{{"geosite", "github"}}, groupProxy}},
}

// chinaRules come last because checking the address list means resolving the
// name first.
var chinaRules = []routeRule{
	{[]ruleSet{{"geosite", "cn"}}, targetDirect},
	{[]ruleSet{{"geoip", "cn"}}, targetDirect},
}

// GroupChoice is the operator's setting for one GroupDef: on or off, and a
// name in place of the default (empty for the default).
type GroupChoice struct {
	On   bool   `json:"on"`
	Name string `json:"name,omitempty"`
}

// Groups is the operator's choices by GroupDef key. A key with no choice —
// every key, before the settings page is first saved — takes the default.
type Groups map[string]GroupChoice

// Choice is the setting in effect for key.
func (g Groups) Choice(key string) GroupChoice {
	if c, ok := g[key]; ok {
		return c
	}
	if key == FinalKey {
		return GroupChoice{On: true}
	}
	for _, d := range GroupCatalog {
		if d.Key == key {
			return GroupChoice{On: d.DefaultOn}
		}
	}
	return GroupChoice{}
}

// Names are the custom names in use, which an announcement line may not take.
func (g Groups) Names() []string {
	var out []string
	for k := range g {
		if c := g.Choice(k); c.On && c.Name != "" {
			out = append(out, c.Name)
		}
	}
	return out
}

// routeGroup is a selectable group for one kind of traffic.
type routeGroup struct {
	name        string
	directFirst bool
}

// routeRule sends what a set of lists matches to a target: a group name, or
// targetDirect.
type routeRule struct {
	sets   []ruleSet
	target string
}

const targetDirect = "DIRECT"

// routingPlan is what Groups works out to for one subscription: the service
// groups to offer, in order, the rules in matching order (private addresses
// go direct before them), and the name of the catch-all group, or groupProxy
// when that is off.
type routingPlan struct {
	groups []routeGroup
	rules  []routeRule
	final  string
}

// plan resolves the operator's choices. taken are the subscription's entry
// names: a custom name that would clash with one (or with another group)
// falls back to the default name, since clients refuse a file with a
// duplicate name outright.
func (g Groups) plan(taken []string) routingPlan {
	used := map[string]bool{groupNotice: true, groupProxy: true, targetDirect: true, "REJECT": true}
	for _, n := range taken {
		used[n] = true
	}
	name := func(def string, c GroupChoice) string {
		n := def
		if c.Name != "" && !used[c.Name] {
			n = c.Name
		}
		used[n] = true
		return n
	}

	var p routingPlan
	for _, d := range GroupCatalog {
		p.rules = append(p.rules, fixedBefore[d.Key]...)
		c := g.Choice(d.Key)
		switch {
		case c.On:
			n := name(d.Name, c)
			p.groups = append(p.groups, routeGroup{n, d.DirectFirst})
			p.rules = append(p.rules, routeRule{d.sets, n})
		case d.DirectFirst:
			p.rules = append(p.rules, routeRule{d.sets, targetDirect})
		}
	}
	p.rules = append(p.rules, chinaRules...)
	p.final = groupProxy
	if c := g.Choice(FinalKey); c.On {
		p.final = name(groupFinal, c)
	}
	return p
}

// allRuleSets is every list any choice of groups can use: the ones the panel
// serves.
func allRuleSets() []ruleSet {
	var out []ruleSet
	for _, d := range GroupCatalog {
		for _, r := range fixedBefore[d.Key] {
			out = append(out, r.sets...)
		}
		out = append(out, d.sets...)
	}
	for _, r := range chinaRules {
		out = append(out, r.sets...)
	}
	return out
}

// reservedNames are names a proxy may not take: they are groups (or, for
// DIRECT, built in) and a clash between the two fails the whole file.
var reservedNames = func() map[string]bool {
	m := map[string]bool{groupNotice: true, groupProxy: true, groupFinal: true, "DIRECT": true, "REJECT": true}
	for _, d := range GroupCatalog {
		m[d.Name] = true
	}
	return m
}()

// ruleSetURL is where the panel fetches a list. Branch "meta" holds mihomo's
// .mrs files, "sing" sing-box's .srs. GitHub itself rather than a mirror:
// jsDelivr refuses the sing branch as too large.
func ruleSetURL(branch, ext string, r ruleSet) string {
	return "https://raw.githubusercontent.com/MetaCubeX/meta-rules-dat/" +
		branch + "/geo/" + r.kind + "/" + r.name + "." + ext
}

// groupMembers lists a service group's choices: the main group or direct
// first, depending on its default, then every node.
func groupMembers(g routeGroup, nodes []string) []string {
	first := []string{groupProxy, targetDirect}
	if g.directFirst {
		first = []string{targetDirect, groupProxy}
	}
	return append(first, nodes...)
}

// entryNames are the names of a subscription's entries.
func entryNames(kept []Entry) []string {
	out := make([]string, len(kept))
	for i, e := range kept {
		out[i] = e.Name
	}
	return out
}

// splitInfo separates real nodes from info entries (announcements, notices).
// With no real nodes — an inactive account — the info entries stand in, so
// the main group still has members to show the notice in.
func splitInfo(kept []Entry) (nodes, info []string) {
	for _, e := range kept {
		if e.Info {
			info = append(info, e.Name)
		} else {
			nodes = append(nodes, e.Name)
		}
	}
	if len(nodes) == 0 {
		return info, nil
	}
	return nodes, info
}
