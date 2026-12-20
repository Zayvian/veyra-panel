package web

import (
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Zayvian/veyra-panel/internal/service"
	"github.com/Zayvian/veyra-panel/internal/store"
)

// The 续费 button end to end: the form row opens, submitting it brings a
// lapsed account back, and without a CSRF token nothing changes.
func TestRenewThroughAdminForm(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	svc := service.New(st)
	if err := svc.SetAdmin("admin", "correct-horse-battery"); err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-48 * time.Hour)
	user, err := svc.CreateUser(service.NewUser{Name: "alice", ExpiresAt: &past})
	if err != nil {
		t.Fatal(err)
	}
	srv, err := New(svc, &fakeChannel{}, slog.New(slog.NewTextHandler(io.Discard, nil)), false)
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()
	session, csrf := loginForTest(t, h)

	// The form row.
	req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/users/%d/renew", user.ID), nil)
	req.Header.Set("HX-Request", "true")
	req.AddCookie(session)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `name="count"`) {
		t.Fatalf("renew form: %d %s", rec.Code, rec.Body)
	}

	post := func(withCSRF bool, form url.Values) int {
		req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/users/%d/renew", user.ID),
			strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("HX-Request", "true")
		req.AddCookie(session)
		if withCSRF {
			req.Header.Set("X-CSRF-Token", csrf.Value)
			req.AddCookie(csrf)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}

	if code := post(false, url.Values{"days": {"30"}}); code == http.StatusOK {
		t.Fatal("renewal accepted without a CSRF token")
	}
	if u, _ := svc.User(user.ID); u.Active(time.Now()) {
		t.Fatal("a refused request still renewed the account")
	}

	if code := post(true, url.Values{"days": {"abc"}}); code != http.StatusBadRequest {
		t.Fatalf("non-numeric days: %d, want 400", code)
	}

	if code := post(true, url.Values{"days": {"30"}}); code != http.StatusOK {
		t.Fatalf("renew: %d", code)
	}
	u, err := svc.User(user.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !u.Active(time.Now()) {
		t.Fatal("renewed account is not active")
	}
	if left := time.Until(*u.ExpiresAt); left < 29*24*time.Hour || left > 31*24*time.Hour {
		t.Fatalf("expiry %v is not about 30 days out", u.ExpiresAt)
	}

	// The form as it is now: count and unit. An early renewal by one month
	// lands on the same day of the next calendar month.
	from := *u.ExpiresAt
	if code := post(true, url.Values{"count": {"1"}, "unit": {"month"}}); code != http.StatusOK {
		t.Fatalf("renew by month: %d", code)
	}
	if u, _ = svc.User(user.ID); !u.ExpiresAt.Equal(store.AddMonths(from.In(time.Local), 1)) {
		t.Fatalf("expiry %v, want one calendar month after %v", u.ExpiresAt, from)
	}
	from = *u.ExpiresAt
	if code := post(true, url.Values{"count": {"10"}, "unit": {"day"}}); code != http.StatusOK {
		t.Fatalf("renew by day: %d", code)
	}
	if u, _ = svc.User(user.ID); !u.ExpiresAt.Equal(from.In(time.Local).AddDate(0, 0, 10)) {
		t.Fatalf("expiry %v, want ten days after %v", u.ExpiresAt, from)
	}
	if code := post(true, url.Values{"count": {"1"}, "unit": {"year"}}); code != http.StatusBadRequest {
		t.Fatalf("unknown unit: %d, want 400", code)
	}

	// 流量用完，从今天重新开始: the expiry counts from now, not from the
	// current one, and the form offers it already ticked once the traffic is
	// used up.
	if _, err := st.DB().Exec(`UPDATE users SET traffic_limit = 100, traffic_used = 100 WHERE id = ?`, user.ID); err != nil {
		t.Fatal(err)
	}
	req = httptest.NewRequest(http.MethodGet, fmt.Sprintf("/users/%d/renew", user.ID), nil)
	req.Header.Set("HX-Request", "true")
	req.AddCookie(session)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if !strings.Contains(rec.Body.String(), `name="restart" value="1"
               checked`) {
		t.Fatalf("restart box not ticked for an exhausted account: %s", rec.Body)
	}
	if code := post(true, url.Values{"count": {"1"}, "unit": {"month"}, "restart": {"1"}}); code != http.StatusOK {
		t.Fatalf("restart: %d", code)
	}
	u, _ = svc.User(user.ID)
	if left := time.Until(*u.ExpiresAt); left < 27*24*time.Hour || left > 32*24*time.Hour {
		t.Fatalf("restart expiry %v is not about a month from now", u.ExpiresAt)
	}
	if u.TrafficUsed != 0 || !u.Active(time.Now()) {
		t.Fatalf("restart left used %d, active %v", u.TrafficUsed, u.Active(time.Now()))
	}
}
