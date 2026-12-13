package marketplace

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestMKT07RemovedAuthorRoutes(t *testing.T) {
	e := newEnv(t)
	a := e.author("Publisher", "publisher@example.test")
	before := snapshot(e)
	for _, path := range []string{"/v1/authors/me/domain", "/v1/authors/me/domain/verify"} {
		for _, token := range []string{"", a.token} {
			expectCode(t, e.do("POST", path, token, map[string]string{"domain": "chosen.example.test"}), 404, "")
		}
	}
	if !reflect.DeepEqual(before, snapshot(e)) {
		t.Fatal("removed routes changed marketplace state")
	}
}

func TestMKT07LegacyAuthorStateDiscardsUnknownFields(t *testing.T) {
	e := newEnv(t)
	a := e.author("Publisher", "publisher@example.test")
	e.publish(a, pkg(t, "legacy-author-fields", "1.0.0"), nil)
	before := snapshot(e)
	raw, err := json.Marshal(before)
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]any
	if err = json.Unmarshal(raw, &document); err != nil {
		t.Fatal(err)
	}
	author := document["authors"].([]any)[0].(map[string]any)
	author["domain"] = "earlier.example.test"
	author["domain_token"] = "earlier-test-token"
	author["domain_verified"] = true
	author["unknown_earlier_build_field"] = map[string]any{"value": true}
	raw, err = json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	statePath := filepath.Join(e.dir, stateName)
	if err = os.WriteFile(statePath, raw, 0600); err != nil {
		t.Fatal(err)
	}
	e.open()
	if !reflect.DeepEqual(before, snapshot(e)) {
		t.Fatal("loading unknown fields changed supported state")
	}
	response := e.do("GET", "/v1/authors/me", a.token, nil)
	expectCode(t, response, 200, "")
	var profile map[string]any
	response.json(t, &profile)
	if profile["email"] != "publisher@example.test" || profile["email_verified"] != true {
		t.Fatal("supported author profile changed", profile)
	}
	for _, key := range []string{"domain", "domain_token", "domain_verified", "unknown_earlier_build_field"} {
		if _, ok := profile[key]; ok {
			t.Fatalf("retired field %q in API", key)
		}
	}
	page := e.do("GET", "/listings/legacy-author-fields", "", nil)
	expectCode(t, page, 200, "")
	if strings.Contains(string(page.body), "earlier.example.test") || strings.Contains(string(page.body), "Domain verified:") {
		t.Fatal("retired badge on listing")
	}
	if err = e.m.commit(func(*State) error { return nil }); err != nil {
		t.Fatal(err)
	}
	raw, err = os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"domain", "domain_token", "domain_verified", "unknown_earlier_build_field"} {
		if strings.Contains(string(raw), `"`+key+`"`) {
			t.Fatalf("retired field %q persisted", key)
		}
	}
	e.open()
	if !reflect.DeepEqual(before, snapshot(e)) {
		t.Fatal("rewritten state did not round-trip")
	}
}
