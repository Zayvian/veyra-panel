package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"unicode"

	"github.com/Zayvian/veyra-panel/internal/sub"
)

// settingSubGroups holds the operator's choice of the routing groups Clash and
// sing-box subscriptions offer, as JSON sub.Groups. Unset means the defaults.
const settingSubGroups = "subscription.groups"

// maxGroupNameRunes keeps a group name short enough to read in a client's
// group list.
const maxGroupNameRunes = 20

func (s *Server) subGroups() (sub.Groups, error) {
	raw, err := s.svc.Store().Setting(settingSubGroups)
	if err != nil || raw == "" {
		return nil, err
	}
	var g sub.Groups
	if err := json.Unmarshal([]byte(raw), &g); err != nil {
		// A setting the panel cannot read must not take subscriptions down
		// with it: fall back to the defaults.
		return nil, nil
	}
	return g, nil
}

// subGroupRow is one line of the settings card.
type subGroupRow struct {
	Key, Default, Desc, Name string
	On, DirectFirst, Final   bool
}

func subGroupRows(g sub.Groups) []subGroupRow {
	rows := make([]subGroupRow, 0, len(sub.GroupCatalog)+1)
	for _, d := range sub.GroupCatalog {
		c := g.Choice(d.Key)
		rows = append(rows, subGroupRow{Key: d.Key, Default: d.Name, Desc: d.Desc, Name: c.Name, On: c.On, DirectFirst: d.DirectFirst})
	}
	c := g.Choice(sub.FinalKey)
	rows = append(rows, subGroupRow{Key: sub.FinalKey, Default: "漏网之鱼", Desc: "其他所有没匹配到的流量", Name: c.Name, On: c.On, Final: true})
	return rows
}

// parseSubGroups reads the settings form: a checkbox "on_<key>" and a text
// field "name_<key>" per group.
func parseSubGroups(r *http.Request) (sub.Groups, error) {
	if err := r.ParseForm(); err != nil {
		return nil, err
	}
	g := sub.Groups{}
	seen := map[string]string{}
	for _, row := range subGroupRows(nil) {
		on := r.PostForm.Get("on_"+row.Key) != ""
		name := strings.TrimSpace(r.PostForm.Get("name_" + row.Key))
		if name == row.Default {
			name = ""
		}
		if name != "" {
			if err := checkGroupName(name); err != nil {
				return nil, err
			}
		}
		shown := name
		if shown == "" {
			shown = row.Default
		}
		if on {
			if other, ok := seen[shown]; ok {
				return nil, fmt.Errorf("「%s」和「%s」用了同一个名字「%s」，分组名字不能重复", other, row.Default, shown)
			}
			seen[shown] = row.Default
		}
		g[row.Key] = sub.GroupChoice{On: on, Name: name}
	}
	return g, nil
}

func checkGroupName(name string) error {
	if n := len([]rune(name)); n > maxGroupNameRunes {
		return fmt.Errorf("分组名字最多 %d 个字（「%s」有 %d 个）", maxGroupNameRunes, name, n)
	}
	// A comma would end the name early in a Clash rule line.
	if strings.ContainsAny(name, ",，") {
		return fmt.Errorf("分组名字「%s」里不能有逗号", name)
	}
	for _, r := range name {
		if unicode.IsControl(r) {
			return fmt.Errorf("分组名字「%s」里有控制字符", name)
		}
	}
	switch strings.ToUpper(name) {
	case "DIRECT", "REJECT", "节点选择", "‼️ 必看公告 ‼️":
		return fmt.Errorf("「%s」是保留名字，换一个", name)
	}
	return nil
}

func (s *Server) postSubGroups(w http.ResponseWriter, r *http.Request) {
	g, err := parseSubGroups(r)
	if err != nil {
		s.errorBanner(w, http.StatusBadRequest, err.Error())
		return
	}
	raw, err := json.Marshal(g)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if err := s.svc.Store().SetSetting(settingSubGroups, string(raw)); err != nil {
		s.fail(w, r, err)
		return
	}
	s.renderSettings(w, r, "Clash / sing-box 分组已保存，客户更新订阅后生效")
}
