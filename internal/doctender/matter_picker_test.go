package doctender

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/practice"
)

// listedMatters answers MatterLister with fixed lists, standing in for practice, which
// checks access and drops closed matters from the pickable list.
type listedMatters struct {
	Matters
	lists practice.MatterLists
	err   error
}

func (l listedMatters) MatterLists(context.Context, domain.Principal) (practice.MatterLists, error) {
	return l.lists, l.err
}

// Assign matter on a review item picks from practice's pickable list and posts the
// matter id as matter_id. A full list says so and takes a typed id; when matters can't be
// listed the form takes a typed id.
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
	base := e.svc.d.Matters
	lists := practice.MatterLists{
		Readable: practice.MatterList{Cap: 5, Choices: []practice.MatterChoice{{ID: e.open, Label: "2026-0001 · Example dissolution"}, {ID: e.closed, Label: "2025-0099 · Old matter"}}},
		Pickable: practice.MatterList{Cap: 5, Choices: []practice.MatterChoice{{ID: e.open, Label: "2026-0001 · Example dissolution"}}},
	}
	e.svc.d.Matters = listedMatters{Matters: base, lists: lists}
	body := e.call(h, e.admin, "GET", path, "").Body.String()
	want := `<option value="` + string(e.open) + `">2026-0001 · Example dissolution</option>`
	if !strings.Contains(body, `<select id="matter_id" name="matter_id"><option value="">Select matter</option>`) || !strings.Contains(body, want) {
		t.Fatalf("no matter picker:\n%s", body)
	}
	if !strings.Contains(body, "Old matter") || strings.Contains(body, "Matter id") {
		t.Fatalf("the picker left out a closed matter or offered a typed id field:\n%s", body)
	}
	lists.Readable.Full = true
	e.svc.d.Matters = listedMatters{Matters: base, lists: lists}
	if body := e.call(h, e.admin, "GET", path, "").Body.String(); !strings.Contains(body, `<input id="matter_id" name="matter_id" list="matter_id-choices"`) || !strings.Contains(body, "The list stops at the API maximum page size, 5.") {
		t.Fatalf("a full list doesn't say so or take a typed id:\n%s", body)
	}
	for _, m := range []Matters{base, listedMatters{Matters: base, err: errors.New("matter list unavailable")}} {
		e.svc.d.Matters = m
		res = e.call(h, e.admin, "GET", path, "")
		if b := res.Body.String(); res.Code != http.StatusOK || strings.Contains(b, `<select id="matter_id"`) || !strings.Contains(b, `<input id="matter_id" name="matter_id"`) {
			t.Fatalf("no typed fallback when matters can't be listed: %d\n%s", res.Code, b)
		}
	}
}

// PracticeMatters lists through practice only when it has the service.
func TestPracticeMattersListsNeedService(t *testing.T) {
	if _, err := (PracticeMatters{}).MatterLists(context.Background(), domain.Principal{}); err == nil {
		t.Fatal("listed matters without the practice service")
	}
}
