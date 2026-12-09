package files

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// A file list refuses a limit over api.max_page_size the way calendar lists do, and a limit
// within the cap is used as given.
func TestPGFileListRefusesLimitOverCap(t *testing.T) {
	e := newEnv(t)
	e.set("api.max_page_size", "3")
	for i := 0; i < 4; i++ {
		e.create(e.attorney, NewFile{Name: "note-" + string(rune('a'+i)) + ".txt", MatterID: e.open}, "x")
	}
	srv := e.server(func(*http.Request) (domain.Principal, error) { return e.attorney, nil })
	get := func(q string) (int, map[string]any) {
		t.Helper()
		res, err := http.Get(srv.URL + "/api/v1/files?matter_id=" + string(e.open) + q)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var body map[string]any
		_ = json.NewDecoder(res.Body).Decode(&body)
		return res.StatusCode, body
	}
	code, body := get("&limit=4")
	if code != http.StatusUnprocessableEntity && code != http.StatusBadRequest {
		t.Fatalf("limit over the cap answered %d %v", code, body)
	}
	if body["code"] != domain.CodeValidation || body["field"] != "limit" || body["message"] != "limit must not exceed api.max_page_size (3)" {
		t.Fatalf("refusal body: %v", body)
	}
	code, body = get("&limit=2")
	if rows, _ := body["data"].([]any); code != http.StatusOK || len(rows) != 2 {
		t.Fatalf("limit within the cap: %d %v", code, body)
	}
	code, body = get("")
	if rows, _ := body["data"].([]any); code != http.StatusOK || len(rows) != 3 {
		t.Fatalf("default limit above the cap is cut to it: %d %v", code, body)
	}
}
