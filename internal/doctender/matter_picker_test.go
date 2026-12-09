package doctender

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
)

// unlistedMatters reads one matter at a time but can't list them.
type unlistedMatters struct{ Matters }

func (unlistedMatters) All(context.Context) ([]MatterInfo, error) {
	return nil, errors.New("matter list unavailable")
}

// Assign matter on a review item picks the matter by name and posts its id as matter_id.
// A walled matter is left out for a reviewer off the wall, and a typed id is the fallback
// when matters can't be listed.
func TestReviewItemPicksMatterByName(t *testing.T) {
	e := newEnv(t)
	h := e.handler(t)
	e.upload(e.staff, e.open, "d.pdf", "application/pdf", damagedPDF())
	e.drain()
	res := e.call(h, e.admin, "GET", "/api/v1/doc-tender/exceptions?status=open", "")
	var page struct {
		Data []Exception `json:"data"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &page); err != nil || len(page.Data) != 1 {
		t.Fatalf("admin queue %d %s", res.Code, res.Body)
	}
	path := "/doc-tender/review/" + string(page.Data[0].ID)
	body := e.call(h, e.admin, "GET", path, "").Body.String()
	want := `<option value="` + string(e.open) + `">2026-0001 Example dissolution</option>`
	if !strings.Contains(body, `<select id="matter_id" name="matter_id"><option value="">Select matter</option>`) || !strings.Contains(body, want) {
		t.Fatalf("no matter picker:\n%s", body)
	}
	if strings.Contains(body, "Sealed matter") || strings.Contains(body, string(e.walled)) || strings.Contains(body, "Matter id") {
		t.Fatalf("the admin off the wall saw the walled matter or a typed id field:\n%s", body)
	}
	if body := e.call(h, e.attorney, "GET", path, "").Body.String(); !strings.Contains(body, "2026-0002 Sealed matter</option>") {
		t.Fatal("the attorney on the wall can't pick the walled matter")
	}
	e.svc.d.Matters = unlistedMatters{e.svc.d.Matters}
	res = e.call(h, e.admin, "GET", path, "")
	if b := res.Body.String(); res.Code != http.StatusOK || strings.Contains(b, `<select id="matter_id"`) || !strings.Contains(b, `<input id="matter_id" name="matter_id"`) {
		t.Fatalf("no typed fallback when matters can't be listed: %d\n%s", res.Code, b)
	}
}
