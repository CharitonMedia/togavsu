package dashboard

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pagelayout"
)

func TestLayoutReplayChecksCurrentPageRole(t *testing.T) {
	svc, _, _ := newTestService(t, nil)
	if err := svc.RegisterPage(pagelayout.Page{
		ID: "pasu", Title: "Pasu", Roles: []domain.Role{domain.RoleAdmin, domain.RoleAttorney, domain.RoleStaff},
		Panels: []pagelayout.Panel{{ID: "my-board", Title: "My Board"}},
	}); err != nil {
		t.Fatal(err)
	}
	current := staffP
	h := &Handler{Svc: svc, Principal: func(*http.Request) (domain.Principal, error) { return current, nil }}
	type entry struct {
		request []byte
		status  int
		result  json.RawMessage
	}
	cache := map[string]entry{}
	mutations := 0
	h.Idem = func(ctx context.Context, p domain.Principal, op, key string, body []byte, run func(context.Context) (int, any, error)) (int, any, bool, error) {
		k := string(p.UserID) + "/" + op + "/" + key
		if stored, ok := cache[k]; ok && key != "" {
			if !bytes.Equal(stored.request, body) {
				t.Fatalf("test changed the original request for %s", k)
			}
			return stored.status, stored.result, true, nil
		}
		mutations++
		status, result, err := run(ctx)
		if err == nil && key != "" {
			raw, marshalErr := json.Marshal(result)
			if marshalErr != nil {
				t.Fatal(marshalErr)
			}
			cache[k] = entry{bytes.Clone(body), status, raw}
		}
		return status, result, false, err
	}
	mux := h.Routes()
	send := func(method, path, body, key string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Idempotency-Key", key)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}
	const widgets = `[{"widget_id":"my-board","x":0,"y":0,"w":5,"h":3}]`
	saved := send("POST", "/api/v1/me/layouts?page=pasu", `{"name":"My Pasu setup","widgets":`+widgets+`}`, "create")
	var layout Layout
	if saved.Code != http.StatusCreated || json.Unmarshal(saved.Body.Bytes(), &layout) != nil || layout.ID.IsZero() {
		t.Fatalf("create setup: %d %s", saved.Code, saved.Body.String())
	}
	setup := "/api/v1/me/layouts/" + string(layout.ID)
	for _, tc := range []struct {
		key, method, path, body string
		firstStatus             int
	}{
		{"create", "POST", "/api/v1/me/layouts?page=pasu", `{"name":"My Pasu setup","widgets":` + widgets + `}`, http.StatusCreated},
		{"working", "PUT", "/api/v1/me/layout?page=pasu", `{"widgets":` + widgets + `}`, http.StatusOK},
		{"patch", "PATCH", setup, `{"name":"Renamed Pasu setup"}`, http.StatusOK},
		{"default", "POST", setup + "/default", "", http.StatusOK},
		{"apply", "POST", setup + "/apply", "", http.StatusOK},
		{"apply-page", "POST", setup + "/apply?page=pasu", "", http.StatusOK},
		{"reset", "POST", "/api/v1/me/layouts/" + string(RoleOptionID) + "/apply?page=pasu", "", http.StatusOK},
		{"move", "POST", "/api/v1/me/layout/panels/my-board/hide?page=pasu", "", http.StatusOK},
	} {
		t.Run(tc.key, func(t *testing.T) {
			current = staffP
			first := send(tc.method, tc.path, tc.body, tc.key)
			if first.Code != tc.firstStatus || !strings.Contains(first.Body.String(), `"my-board"`) {
				t.Fatalf("first answer: %d %s", first.Code, first.Body.String())
			}
			before := mutations
			current.Roles = []domain.Role{domain.RoleAccountant}
			denied := send(tc.method, tc.path, tc.body, tc.key)
			if denied.Code != http.StatusNotFound || strings.Contains(denied.Body.String(), `"widgets"`) || strings.Contains(denied.Body.String(), "Pasu setup") {
				t.Fatalf("cached answer after role removal: %d %s", denied.Code, denied.Body.String())
			}
			current.Roles = []domain.Role{domain.RoleAttorney}
			replay := send(tc.method, tc.path, tc.body, tc.key)
			if replay.Code != first.Code || replay.Body.String() != first.Body.String() || mutations != before {
				t.Fatalf("allowed replay changed the stored answer or reran the write: %d %s", replay.Code, replay.Body.String())
			}
		})
	}
	// Losing access to Pasu must not cost the same user their ordinary layouts.
	current = staffP
	first := send("PUT", "/api/v1/me/layout", `{"widgets":[]}`, "home")
	before := mutations
	current.Roles = []domain.Role{domain.RoleAccountant}
	replay := send("PUT", "/api/v1/me/layout", `{"widgets":[]}`, "home")
	if first.Code != http.StatusOK || replay.Code != first.Code || replay.Body.String() != first.Body.String() || mutations != before {
		t.Fatalf("accountant home replay: first %d, replay %d %s", first.Code, replay.Code, replay.Body.String())
	}
	// Unlike an arrangement replay, a successful deletion replay sends no setup.
	current = staffP
	first = send("DELETE", setup, "", "delete")
	before = mutations
	current.Roles = []domain.Role{domain.RoleAccountant}
	replay = send("DELETE", setup, "", "delete")
	if first.Code != http.StatusNoContent || replay.Code != http.StatusNoContent || replay.Body.Len() != 0 || mutations != before {
		t.Fatalf("empty deletion replay: first %d, replay %d %s", first.Code, replay.Code, replay.Body.String())
	}
	// A former admin may still use Pasu as staff, but cannot read a cached role write.
	current = adminP
	path := "/api/v1/role-layouts/staff?page=pasu"
	body := `{"widgets":` + widgets + `}`
	first = send("PUT", path, body, "role")
	if first.Code != http.StatusOK {
		t.Fatalf("set role default: %d %s", first.Code, first.Body.String())
	}
	before = mutations
	current.Roles = []domain.Role{domain.RoleStaff}
	replay = send("PUT", path, body, "role")
	if replay.Code != http.StatusForbidden || strings.Contains(replay.Body.String(), `"widgets"`) || mutations != before {
		t.Fatalf("former admin role replay: %d %s", replay.Code, replay.Body.String())
	}
}
