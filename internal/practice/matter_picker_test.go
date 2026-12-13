package practice

import (
	"context"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// PickerMatters reads walls once for every matter and gives the same readable list
// ListMattersPage does. Pickable drops closed, archived and no-go matters; each list stops
// at api.max_page_size and says so.
func TestPickerMattersWallsPickableAndCap(t *testing.T) {
	svc, db := newSvc(t)
	ctx := context.Background()
	admin := person(tid(1), domain.RoleAdmin)
	attorney := person(tid(2), domain.RoleAttorney)
	staff := person(tid(3), domain.RoleStaff)
	putUser(t, db, attorney, "Ada Attorney")
	putUser(t, db, staff, "Sam Staff")
	area := makeArea(t, svc, admin, "Probate")
	open := makeMatter(t, svc, staff, area, "Open estate", staff.UserID)
	set := func(name string, change func(*domain.Matter)) domain.Matter {
		m := makeMatter(t, svc, staff, area, name, staff.UserID)
		change(&m)
		if err := svc.db.UpdateMatter(ctx, m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	closed := set("Closed estate", func(m *domain.Matter) { m.Status = StatusClosed })
	archived := set("Archived estate", func(m *domain.Matter) { m.Archived = true })
	noGo := set("No-go estate", func(m *domain.Matter) { m.Status = StatusConflictNoGo })
	walled := makeMatter(t, svc, staff, area, "Walled estate", staff.UserID)
	if err := svc.SetWall(ctx, admin, walled.ID, []domain.ID{attorney.UserID}); err != nil {
		t.Fatal(err)
	}
	ids := func(l MatterList) map[domain.ID]bool {
		out := map[domain.ID]bool{}
		for _, c := range l.Choices {
			out[c.ID] = true
		}
		return out
	}
	lists, err := svc.PickerMatters(ctx, staff)
	if err != nil {
		t.Fatal(err)
	}
	rows, _, err := svc.ListMattersPage(ctx, staff, MatterQuery{Bare: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(lists.Readable.Choices) != len(rows) || lists.Readable.Full || lists.Pickable.Full {
		t.Fatalf("readable list differs from the matter list: %+v vs %d rows", lists.Readable, len(rows))
	}
	for i, row := range rows {
		if lists.Readable.Choices[i].ID != row.Matter.ID {
			t.Fatalf("row %d: %s, want %s", i, lists.Readable.Choices[i].ID, row.Matter.ID)
		}
	}
	read, pick := ids(lists.Readable), ids(lists.Pickable)
	for _, m := range []domain.Matter{open, closed, archived, noGo} {
		if !read[m.ID] {
			t.Fatalf("%s missing from the readable list", m.Name)
		}
	}
	if read[walled.ID] || pick[walled.ID] {
		t.Fatal("staff off the wall got the walled matter")
	}
	if !pick[open.ID] || pick[closed.ID] || pick[archived.ID] || pick[noGo.ID] || len(pick) != 1 {
		t.Fatalf("pickable list: %+v", lists.Pickable)
	}
	if lists, _ := svc.PickerMatters(ctx, attorney); !ids(lists.Pickable)[walled.ID] {
		t.Fatal("the attorney on the wall can't pick the walled matter")
	}
	if _, err := svc.settings.Set(ctx, "api.max_page_size", "2", admin); err != nil {
		t.Fatal(err)
	}
	lists, _ = svc.PickerMatters(ctx, staff)
	if len(lists.Readable.Choices) != 2 || !lists.Readable.Full || lists.Pickable.Full || len(lists.Pickable.Choices) != 1 {
		t.Fatalf("capped lists: %+v", lists)
	}
}

// Field draws a select until the list is full, then a matter id box with the list as
// suggestions and a plain note, posting a matter id either way.
func TestMatterListField(t *testing.T) {
	l := MatterList{Cap: 2, Choices: []MatterChoice{{ID: "m-1", Label: "2026-0001 · Estate <A>"}, {ID: "m-2", Label: "2026-0002 · B"}}}
	got := string(l.Field("matter_id", "pick", "Select matter", true, "m-2"))
	want := `<select id="pick" name="matter_id" required><option value="">Select matter</option><option value="m-1">2026-0001 · Estate &lt;A&gt;</option><option value="m-2" selected>2026-0002 · B</option></select>`
	if got != want {
		t.Fatalf("select:\n%s\nwant\n%s", got, want)
	}
	l.Full = true
	got = string(l.Field("matter", "", "All matters", false, "m-9"))
	for _, part := range []string{`<input name="matter" list="matter-choices" value="m-9" placeholder="All matters"`, `<datalist id="matter-choices"><option value="m-1">`,
		"The list stops at the API maximum page size, 2. For a matter that isn't listed, type its id"} {
		if !strings.Contains(got, part) {
			t.Fatalf("full list lacks %q:\n%s", part, got)
		}
	}
	if strings.Contains(got, "<select") {
		t.Fatalf("a full list drew a select:\n%s", got)
	}
}

// A chosen matter that isn't listed stays chosen, and an empty list takes a typed id.
func TestMatterListFieldKeepsUnlistedChoice(t *testing.T) {
	l := MatterList{Cap: 5, Choices: []MatterChoice{{ID: "m-open", Label: "2026-0001 · Open"}}}
	got := string(l.Field("matter_id", "event-matter", "No matter", false, "m-closed"))
	if !strings.Contains(got, `<option value="m-closed" selected>Matter m-closed</option>`) || strings.Contains(got, `value="m-open" selected`) {
		t.Fatalf("unlisted choice dropped: %s", got)
	}
	if got := string(l.Field("matter_id", "event-matter", "No matter", false, "m-open")); strings.Contains(got, "Matter m-open") || !strings.Contains(got, `value="m-open" selected`) {
		t.Fatalf("listed choice: %s", got)
	}
	empty := MatterList{Cap: 5}
	got = string(empty.Field("matter_id", "deadline-matter", "Select matter", true, ""))
	if !strings.Contains(got, `<input id="deadline-matter" name="matter_id" required list="deadline-matter-choices"`) || strings.Contains(got, "maximum page size") {
		t.Fatalf("empty list: %s", got)
	}
}

// Form ties a field that sits outside its form, as an inline table edit does, in both
// the select and the matter id box.
func TestMatterListFieldForm(t *testing.T) {
	l := MatterList{Cap: 5, Form: "edit-t1", Choices: []MatterChoice{{ID: "m-1", Label: "2026-0001 · A"}}}
	if got := string(l.Field("matter_id", "", "Matter", true, "m-1")); !strings.HasPrefix(got, `<select name="matter_id" form="edit-t1" required>`) {
		t.Fatalf("select: %s", got)
	}
	l.Choices = nil
	if got := string(l.Field("matter_id", "", "Matter", true, "")); !strings.HasPrefix(got, `<input name="matter_id" form="edit-t1" required list=`) {
		t.Fatalf("id box: %s", got)
	}
}

// NoBlank leaves the blank choice off a select but not the typed id box.
func TestMatterListFieldNoBlank(t *testing.T) {
	l := MatterList{Cap: 5, NoBlank: true, Choices: []MatterChoice{{ID: "m-1", Label: "2026-0001 · A"}}}
	if got := string(l.Field("matter_id", "", "No matter yet", true, "m-1")); got != `<select name="matter_id" required><option value="m-1" selected>2026-0001 · A</option></select>` {
		t.Fatalf("select: %s", got)
	}
	l.Full = true
	if got := string(l.Field("matter_id", "", "No matter yet", true, "m-1")); !strings.Contains(got, `value="m-1" placeholder="No matter yet"`) {
		t.Fatalf("id box: %s", got)
	}
}
