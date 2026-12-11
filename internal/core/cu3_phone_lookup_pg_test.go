package core

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// phoneLookupHidden reads a lookup-phone answer as contact name to has_hidden_matters,
// and fails when a contact leaves the field out.
func phoneLookupHidden(t *testing.T, body string) map[string]bool {
	t.Helper()
	var got struct {
		Data []map[string]any `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatalf("lookup body: %v: %s", err, body)
	}
	out := map[string]bool{}
	for _, c := range got.Data {
		hidden, ok := c["has_hidden_matters"].(bool)
		if !ok {
			t.Fatalf("lookup row without has_hidden_matters: %s", body)
		}
		out[c["name"].(string)] = hidden
	}
	return out
}

// phoneLookupRows reads a lookup-phone answer as contact name to matter numbers.
func phoneLookupRows(t *testing.T, body string) map[string][]string {
	t.Helper()
	var got struct {
		Data []struct {
			ContactID string `json:"contact_id"`
			Name      string `json:"name"`
			PhoneID   string `json:"phone_id"`
			Matters   []struct {
				ID, Number, Name, Status string
			} `json:"matters"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatalf("lookup body: %v: %s", err, body)
	}
	out := map[string][]string{}
	for _, c := range got.Data {
		if c.ContactID == "" || c.PhoneID == "" || c.Matters == nil {
			t.Fatalf("lookup row missing fields: %s", body)
		}
		names := []string{}
		for _, m := range c.Matters {
			if m.Status != "open" && m.Status != "on_hold" {
				t.Fatalf("lookup returned a %s matter: %s", m.Status, body)
			}
			names = append(names, m.Name)
		}
		out[c.Name] = names
	}
	return out
}

// TestCU304PhoneLookup: CORE-43 phone lookup on the synthetic firm returns Avery Sample
// with matter 2026-0001 Sample v. Placeholder for her number. With the matter walled, a
// caller outside the wall (a staff user, or a module's own token) gets Avery Sample with
// no matter, and a caller inside the wall still sees it. Closed matters never come back,
// on-hold ones do, a number that isn't E.164 is refused on e164, and a module without
// contacts:read is refused. has_hidden_matters is false until the wall goes up, then
// true for the module's own token outside it, false for the attorney inside it, and
// always false for a staff user outside it, who must learn nothing about the walled
// matter, not even that it exists; a closed matter the caller can read never sets it.
func TestCU304PhoneLookup(t *testing.T) {
	x := newExt(t)
	ctx := context.Background()
	x.trustKey("Sample module key", x.priv.Public().(ed25519.PublicKey))
	for id, extra := range map[string]string{"phonebook": "  - scope: contacts:read\n", "nophone": ""} {
		if _, problem := x.tabForm(x.admin, "install", nil, x.build(onlyManifest(watcherManifest(id, extra)))); problem != "" {
			t.Fatalf("install %s: %s", id, problem)
		}
		x.approveOnTab(id)
	}

	sample, _ := x.matter("Sample v. Placeholder", "", nil)
	held, _ := x.matter("Sample Hold v. Placeholder", "", nil)
	closed, _ := x.matter("Sample Closed v. Placeholder", "", nil)
	avery := str(t, x.admin.must(http.StatusCreated, "POST", "/api/v1/contacts", map[string]any{
		"kind": "person", "given_name": "Avery", "family_name": "Sample"}).json, "id")
	x.admin.must(http.StatusCreated, "POST", "/api/v1/contact-phones", map[string]any{
		"contact_id": avery, "label": "mobile", "e164": "+15555550100", "primary": true})
	for _, m := range []string{sample, held, closed} {
		x.admin.must(http.StatusCreated, "POST", "/api/v1/matter-parties", map[string]any{"matter_id": m, "contact_id": avery, "role": "client"})
	}
	x.admin.must(http.StatusOK, "PATCH", "/api/v1/matters/"+held, map[string]any{"status": "on_hold"})
	x.admin.must(http.StatusOK, "POST", "/api/v1/matters/"+closed+"/close", map[string]any{"reason": "done", "acknowledge": true})
	// Another contact on another number is never returned.
	other := str(t, x.admin.must(http.StatusCreated, "POST", "/api/v1/contacts", map[string]any{
		"kind": "person", "given_name": "Riley", "family_name": "Placeholder"}).json, "id")
	x.admin.must(http.StatusCreated, "POST", "/api/v1/contact-phones", map[string]any{
		"contact_id": other, "label": "mobile", "e164": "+15555550199", "primary": true})

	number := x.admin.must(http.StatusOK, "GET", "/api/v1/matters/"+sample, nil).json["number"]
	path := "/api/v1/contacts/lookup-phone?e164=" + url.QueryEscape("+15555550100")

	bot := newClient(t, x.srv.URL)
	bot.bearer = x.rt.Last("phonebook").Secrets["togavsu_api_token"]
	noScope := newClient(t, x.srv.URL)
	noScope.bearer = x.rt.Last("nophone").Secrets["togavsu_api_token"]

	want := []string{"Sample v. Placeholder", "Sample Hold v. Placeholder"}
	for name, c := range map[string]*client{"staff": x.staff, "attorney": x.atty, "module": bot} {
		body := c.must(http.StatusOK, "GET", path, nil).body
		rows := phoneLookupRows(t, body)
		got, ok := rows["Avery Sample"]
		if len(rows) != 1 || !ok || len(got) != 2 || !samePhoneSet(got, want) {
			t.Fatalf("%s before the wall: %v", name, rows)
		}
		if hidden := phoneLookupHidden(t, body); hidden["Avery Sample"] {
			t.Fatalf("%s before the wall: a closed matter it can read set has_hidden_matters: %s", name, body)
		}
	}
	if r := x.staff.must(http.StatusOK, "GET", path, nil); !strings.Contains(r.body, `"number":"`+number.(string)+`"`) {
		t.Fatalf("matter number missing: %s", r.body)
	}
	// An unencoded plus reads as a space; the lookup still matches.
	if rows := phoneLookupRows(t, x.staff.must(http.StatusOK, "GET", "/api/v1/contacts/lookup-phone?e164=+15555550100", nil).body); len(rows["Avery Sample"]) != 2 {
		t.Fatalf("unencoded plus: %v", rows)
	}

	// Wall 2026-0001 with only the attorney inside.
	if err := x.app.Practice.SetWall(ctx, x.adminP(), domain.ID(sample), []domain.ID{domain.ID(x.attyID)}); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]*client{"staff": x.staff, "module": bot} {
		r := c.must(http.StatusOK, "GET", path, nil)
		rows := phoneLookupRows(t, r.body)
		got, ok := rows["Avery Sample"]
		if !ok || len(got) != 1 || got[0] != "Sample Hold v. Placeholder" || strings.Contains(r.body, sample) ||
			strings.Contains(r.body, number.(string)) || strings.Contains(r.body, `"Sample v. Placeholder"`) {
			t.Fatalf("%s outside the wall: %s", name, r.body)
		}
		if hidden := phoneLookupHidden(t, r.body); hidden["Avery Sample"] != (name == "module") {
			t.Fatalf("%s outside the wall: has_hidden_matters %v, want it only for the module's own token: %s", name, hidden["Avery Sample"], r.body)
		}
	}
	inside := x.atty.must(http.StatusOK, "GET", path, nil).body
	if rows := phoneLookupRows(t, inside); !samePhoneSet(rows["Avery Sample"], want) {
		t.Fatalf("attorney inside the wall: %v", rows)
	}
	if hidden := phoneLookupHidden(t, inside); hidden["Avery Sample"] {
		t.Fatalf("attorney inside the wall: has_hidden_matters set: %s", inside)
	}
	// With only the walled matter left, Avery Sample still comes back with no matter.
	x.admin.must(http.StatusOK, "POST", "/api/v1/matters/"+held+"/close", map[string]any{"reason": "done", "acknowledge": true})
	for name, c := range map[string]*client{"staff": x.staff, "module": bot} {
		body := c.must(http.StatusOK, "GET", path, nil).body
		rows := phoneLookupRows(t, body)
		if got, ok := rows["Avery Sample"]; !ok || len(got) != 0 {
			t.Fatalf("%s outside the wall, walled matter only: %v", name, rows)
		}
		if hidden := phoneLookupHidden(t, body); hidden["Avery Sample"] != (name == "module") {
			t.Fatalf("%s outside the wall, walled matter only: has_hidden_matters %v, want it only for the module's own token: %s", name, hidden["Avery Sample"], body)
		}
		if name == "staff" && strings.Contains(body, `"has_hidden_matters":true`) {
			t.Fatalf("staff outside the wall got a wall signal: %s", body)
		}
	}
	// Riley Placeholder, on no matter, never has hidden matters.
	if hidden := phoneLookupHidden(t, bot.must(http.StatusOK, "GET", "/api/v1/contacts/lookup-phone?e164=%2B15555550199", nil).body); hidden["Riley Placeholder"] {
		t.Fatal("contact on no matter has hidden matters")
	}

	// A number with nobody on it returns an empty list.
	if rows := phoneLookupRows(t, x.staff.must(http.StatusOK, "GET", "/api/v1/contacts/lookup-phone?e164=%2B15555550111", nil).body); len(rows) != 0 {
		t.Fatalf("unknown number: %v", rows)
	}
	for _, bad := range []string{"", "5555550100", "%2B1555", "%2B1555555010a"} {
		r := x.staff.do("GET", "/api/v1/contacts/lookup-phone?e164="+bad, nil)
		if r.code != http.StatusBadRequest || r.json["code"] != "validation" {
			t.Fatalf("bad e164 %q: %d %s", bad, r.code, r.body)
		}
	}
	if r := noScope.do("GET", path, nil); r.code != http.StatusForbidden {
		t.Fatalf("module without contacts:read: %d %s", r.code, r.body)
	}
}

func samePhoneSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	seen := map[string]int{}
	for _, s := range a {
		seen[s]++
	}
	for _, s := range b {
		seen[s]--
	}
	for _, n := range seen {
		if n != 0 {
			return false
		}
	}
	return true
}
