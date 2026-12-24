package core

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/CharitonMedia/togavsu/api"
)

// answerSchema is what the API description says an operation returns with code, and
// whether it lists that code.
func answerSchema(t *testing.T, method, path, code string) (map[string]any, bool) {
	t.Helper()
	var doc struct {
		Paths map[string]map[string]struct {
			Responses map[string]struct {
				Content map[string]struct {
					Schema map[string]any `json:"schema"`
				} `json:"content"`
			} `json:"responses"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(api.OpenAPI, &doc); err != nil {
		t.Fatal(err)
	}
	r, ok := doc.Paths[path][method].Responses[code]
	return r.Content["application/json"].Schema, ok
}

// Removing a matter's marker answers 200 with a body, and the contract links come as a
// list. The description says both.
func TestDescribedAnswersMatchPG(t *testing.T) {
	x := newExt(t)
	matter, _ := x.matter("Marked", "", nil)
	def := x.admin.must(http.StatusCreated, "POST", "/api/v1/marker-definitions", map[string]any{"label": "VIP", "color": "#aa0000", "active": true})
	pin := x.staff.must(http.StatusCreated, "POST", "/api/v1/matter-markers", map[string]any{"matter_id": matter, "marker_id": str(t, def.json, "id")})
	if r := x.staff.must(http.StatusOK, "DELETE", "/api/v1/matter-markers/"+str(t, pin.json, "id"), nil); r.json["removed"] != true || len(r.json) != 1 {
		t.Fatalf("removing a marker answered %s", r.body)
	}
	const item = "/api/v1/matter-markers/{matter_marker_id}"
	schema, ok := answerSchema(t, "delete", item, "200")
	if props, _ := schema["properties"].(map[string]any); !ok || props["removed"] == nil {
		t.Fatalf("the description of removing a marker: %v", schema)
	}
	if _, ok := answerSchema(t, "delete", item, "204"); ok {
		t.Fatal("the description still promises 204")
	}

	if r := x.admin.must(http.StatusOK, "GET", "/api/v1/modules/contract-links", nil); r.json["page"] == nil {
		t.Fatalf("contract links answered %s", r.body)
	}
	schema, _ = answerSchema(t, "get", "/api/v1/modules/contract-links", "200")
	if props, _ := schema["properties"].(map[string]any); props["data"] == nil || props["page"] == nil {
		t.Fatalf("the description of the contract links isn't a list: %v", schema)
	}
}

// Deactivating and reactivating a user each publish user.updated once, from the API and
// from the admin page. A repeat that changes nothing publishes nothing.
func TestUserActivePublishesUserUpdatedPG(t *testing.T) {
	x := newExt(t)
	_, id := enrollUser(t, x.app, x.srv.URL, x.admin, "On And Off", "on-off@firm.example", "staff")
	events := func() int {
		return x.count(`SELECT COUNT(*) FROM core.events WHERE action = 'user.updated' AND record_type = 'user' AND record_id = $1 AND actor_id = $2`, string(id), x.adminID)
	}
	for i, step := range []struct {
		path string
		want int
	}{{"deactivate", 1}, {"deactivate", 1}, {"reactivate", 2}, {"reactivate", 2}, {"deactivate", 3}} {
		x.admin.must(http.StatusOK, "POST", "/api/v1/users/"+string(id)+"/"+step.path, nil)
		if got := events(); got != step.want {
			t.Fatalf("step %d, %s: %d user.updated events, want %d", i+1, step.path, got, step.want)
		}
	}
}
