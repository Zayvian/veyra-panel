package web

import (
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Zayvian/veyra-panel/internal/service"
	"github.com/Zayvian/veyra-panel/internal/store"
)

func TestShowNodeToken(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := service.New(st)
	n, token, err := svc.CreateNode("香港nexroute", "hk.example.com", "HK", 1000)
	if err != nil {
		t.Fatal(err)
	}
	srv, err := New(svc, &fakeChannel{}, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	show := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", "/nodes/1/token", nil)
		req.Header.Set("HX-Request", "true")
		req.SetPathValue("id", "1")
		rec := httptest.NewRecorder()
		srv.showNodeToken(rec, req)
		return rec
	}
	rec := show()
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), token) {
		t.Fatalf("token not shown: %d %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "every 10s") {
		t.Fatal("list keeps polling while the token is on screen")
	}

	// A node whose token predates the column: nothing to show, say how to fix.
	if err := st.RotateNodeToken(n.ID, "x", "y", ""); err != nil {
		t.Fatal(err)
	}
	if rec := show(); rec.Code != 409 || !strings.Contains(rec.Body.String(), "换 token") {
		t.Fatalf("legacy node: %d %s", rec.Code, rec.Body.String())
	}

	// Rotating stores the new token, and the old one is gone.
	fresh, err := svc.RotateNodeToken(n.ID)
	if err != nil {
		t.Fatal(err)
	}
	if rec := show(); rec.Code != 200 || !strings.Contains(rec.Body.String(), fresh) || strings.Contains(rec.Body.String(), token) {
		t.Fatalf("rotated token not shown: %d", rec.Code)
	}
	if _, err := svc.AuthenticateNode(fresh, nil); err != nil {
		t.Fatal(err)
	}
}
