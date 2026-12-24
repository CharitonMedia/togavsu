package core

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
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

// Editing a user publishes user.updated once per save that changes something, in the
// save's own transaction: a save that changes nothing or fails publishes nothing, and an
// event that can't be written undoes the save.
func TestUpdateUserPublishesUserUpdatedPG(t *testing.T) {
	x := newExt(t)
	_, id := enrollUser(t, x.app, x.srv.URL, x.admin, "Edited User", "edited@firm.example", "staff")
	enrollUser(t, x.app, x.srv.URL, x.admin, "Taken Email", "taken@firm.example", "staff")
	path := "/api/v1/users/" + string(id)
	save := func(body map[string]any, code, want int) {
		t.Helper()
		if r := x.admin.do("PATCH", path, body); r.code != code {
			t.Fatalf("save %v = %d %s, want %d", body, r.code, r.body, code)
		}
		if got := x.count(`SELECT COUNT(*) FROM core.events WHERE action = 'user.updated' AND record_type = 'user' AND record_id = $1 AND actor_id = $2`, string(id), x.adminID); got != want {
			t.Fatalf("after %v: %d user.updated events, want %d", body, got, want)
		}
	}
	save(map[string]any{"name": "Edited Twice", "default_hourly_rate_cents": 25000}, http.StatusOK, 1)
	save(map[string]any{"name": "Edited Twice"}, http.StatusOK, 1)
	save(map[string]any{"email": "taken@firm.example"}, http.StatusConflict, 1)
	save(map[string]any{"name": ""}, http.StatusBadRequest, 1)
	// A field kept on the user's profile, not the users row, counts too.
	save(map[string]any{"initials": "ET"}, http.StatusOK, 2)

	su := x.superuser()
	defer su.Close()
	if _, err := su.Exec(`ALTER TABLE core.events ADD CONSTRAINT synthetic_no_user_updated CHECK (action <> 'user.updated') NOT VALID`); err != nil {
		t.Fatal(err)
	}
	save(map[string]any{"name": "Never Saved"}, http.StatusInternalServerError, 2)
	if got := str(t, x.admin.must(http.StatusOK, "GET", path, nil).json, "name"); got != "Edited Twice" {
		t.Fatalf("the save stayed without its event: %s", got)
	}
}

// Saving your own profile publishes user.updated once per save that changes something, in
// the save's own transaction, whether the change is a name, a phone or the picture, and
// whichever form or route made it.
func TestMyProfilePublishesUserUpdatedPG(t *testing.T) {
	x := newExt(t)
	me := x.principal(x.staff)
	id := string(me.UserID)
	acc, err := x.app.accounts()
	if err != nil {
		t.Fatal(err)
	}
	events := func(step string, want int) {
		t.Helper()
		if got := x.count(`SELECT COUNT(*) FROM core.events WHERE action = 'user.updated' AND record_type = 'user' AND record_id = $1 AND actor_id = $1`, id); got != want {
			t.Fatalf("%s: %d user.updated events, want %d", step, got, want)
		}
	}
	save := func(body map[string]any, code, want int) {
		t.Helper()
		if r := x.staff.do("PATCH", "/api/v1/me", body); r.code != code {
			t.Fatalf("save %v = %d %s, want %d", body, r.code, r.body, code)
		}
		events(fmt.Sprint(body), want)
	}
	save(map[string]any{"name": "Sam Renamed", "phone": "314 555 0100"}, http.StatusOK, 1)
	save(map[string]any{"name": "Sam Renamed", "phone": "314 555 0100"}, http.StatusOK, 1)
	save(map[string]any{"phone": "not a phone"}, http.StatusBadRequest, 1)

	var pic bytes.Buffer
	if err := png.Encode(&pic, image.NewGray(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		step string
		data []byte
		want int
	}{{"nothing to remove", nil, 1}, {"picture set", pic.Bytes(), 2}, {"picture removed", nil, 3}} {
		if err := acc.SetPicture(t.Context(), me, c.data); err != nil {
			t.Fatal(err)
		}
		events(c.step, c.want)
	}
	if err := acc.SetPicture(t.Context(), me, []byte("not a picture")); err == nil {
		t.Fatal("a text file was saved as a picture")
	}
	events("a refused picture", 3)

	su := x.superuser()
	defer su.Close()
	if _, err := su.Exec(`ALTER TABLE core.events ADD CONSTRAINT synthetic_no_user_updated CHECK (action <> 'user.updated') NOT VALID`); err != nil {
		t.Fatal(err)
	}
	save(map[string]any{"name": "Never Saved"}, http.StatusInternalServerError, 3)
	if err := acc.SetPicture(t.Context(), me, pic.Bytes()); err == nil {
		t.Fatal("the picture was saved without its event")
	}
	mine := x.staff.must(http.StatusOK, "GET", "/api/v1/me", nil)
	if str(t, mine.json, "name") != "Sam Renamed" {
		t.Fatalf("the save stayed without its event: %s", mine.body)
	}
	if data, _, err := acc.Picture(t.Context(), me, me.UserID); err == nil {
		t.Fatalf("a %d-byte picture stayed without its event", len(data))
	}
}
