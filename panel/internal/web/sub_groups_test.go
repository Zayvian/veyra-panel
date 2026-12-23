package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/Zayvian/veyra-panel/internal/service"
	"github.com/Zayvian/veyra-panel/internal/store"
)

// Groups chosen on the settings page are the ones a Clash subscription offers.
func TestSubGroupsShapeTheClashSubscription(t *testing.T) {
	svc, c := newAdminClient(t)
	n, _, err := svc.CreateNode("tokyo", "jp.example.com", "JP")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreateInbound(n.ID, service.InboundSpec{Protocol: store.ProtoShadowsocks, Port: 8388, Tag: "东京 01"}); err != nil {
		t.Fatal(err)
	}
	u, err := svc.CreateUser(service.NewUser{Name: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	clash := func() string {
		t.Helper()
		rec := httptest.NewRecorder()
		c.h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/sub/"+u.SubToken+"?format=clash", nil))
		return rec.Body.String()
	}
	if body := clash(); !strings.Contains(body, "name: AI") || strings.Contains(body, "Disney+") {
		t.Fatalf("defaults:\n%s", body)
	}

	// Only Netflix (renamed) and Disney+; the page shows the choice back.
	rec := c.do(http.MethodPost, "/settings/sub-groups", url.Values{
		"on_netflix": {"1"}, "name_netflix": {"奈飞"}, "on_disney": {"1"}, "name_ai": {"  AI  "},
	})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "分组已保存") || !strings.Contains(rec.Body.String(), `value="奈飞"`) {
		t.Fatalf("save: %d %s", rec.Code, rec.Body)
	}
	body := clash()
	for _, s := range []string{"name: 奈飞", "name: Disney+", "MATCH,节点选择"} {
		if !strings.Contains(body, s) {
			t.Errorf("missing %q", s)
		}
	}
	for _, s := range []string{"name: AI", "name: 谷歌", "name: 漏网之鱼"} {
		if strings.Contains(body, s) {
			t.Errorf("still has %q", s)
		}
	}

	for _, bad := range []url.Values{
		{"on_netflix": {"1"}, "name_netflix": {"a,b"}},
		{"on_netflix": {"1"}, "name_netflix": {"谷歌"}, "on_google": {"1"}},
		{"on_ai": {"1"}, "name_ai": {"DIRECT"}},
	} {
		if rec := c.do(http.MethodPost, "/settings/sub-groups", bad); rec.Code != http.StatusBadRequest {
			t.Errorf("%v: %d", bad, rec.Code)
		}
	}
}
