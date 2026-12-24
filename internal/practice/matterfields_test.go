package practice

import (
	"context"
	"net/http"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// fakeEvergreen stands in for trust, which owns the evergreen minimum.
type fakeEvergreen map[domain.ID]domain.Cents

func (f fakeEvergreen) MatterEvergreens(_ context.Context, matters []domain.ID) (map[domain.ID]domain.Cents, error) {
	out := map[domain.ID]domain.Cents{}
	for _, id := range matters {
		if v, ok := f[id]; ok {
			out[id] = v
		}
	}
	return out, nil
}

func (f fakeEvergreen) SaveMatterEvergreen(_ context.Context, _ domain.Principal, matter domain.ID, cents *domain.Cents) error {
	if cents == nil {
		delete(f, matter)
	} else {
		f[matter] = *cents
	}
	return nil
}

// TestMatterFieldsFullUpdate covers PUT: a sent field is saved, an omitted one is kept.
func TestMatterFieldsFullUpdate(t *testing.T) {
	svc, db := newSvc(t)
	svc.SetEvergreenStore(fakeEvergreen{})
	admin, staff := person(tid(1), domain.RoleAdmin), person(tid(2), domain.RoleStaff)
	putUser(t, db, admin, "Ann Admin")
	putUser(t, db, staff, "Sam Staff")
	area, other := makeArea(t, svc, admin, "Probate"), makeArea(t, svc, admin, "Guardianship")
	if _, err := svc.CreateField(context.Background(), admin, FieldDef{RecordType: RecordMatter, Key: "venue", Label: "Venue", FieldType: FieldText, Required: true}); err != nil {
		t.Fatal(err)
	}
	venue := func(v string) []any { return []any{map[string]any{"key": "venue", "text": v}} }
	base := map[string]any{"name": "Estate of Put", "practice_area_id": area, "billing_type": BillingHourly, "custom_fields": venue("Room 1")}

	code, body := postJSON(t, svc, staff, "/api/v1/matters", base, "")
	if code != http.StatusCreated {
		t.Fatalf("create: %d %s", code, body)
	}
	path := "/api/v1/matters/" + decodeJSONMap(t, body)["id"].(string)
	check := func(what, body string, room string, want map[string]any) {
		t.Helper()
		got := decodeJSONMap(t, body)
		for k, v := range want {
			if got[k] != v {
				t.Fatalf("%s: %s = %v, want %v", what, k, got[k], v)
			}
		}
		if v := got["custom_fields"].([]any)[0].(map[string]any)["value"]; v != room {
			t.Fatalf("%s: venue = %v, want %s", what, v, room)
		}
	}
	set := map[string]any{"state_case_number": "24-SC-1", "pro_bono": true, "zero_fee": true, "evergreen_minimum_cents": 50000,
		"also_asked_about_practice_area_id": other, "custom_fields": venue("Room 2")}
	want := map[string]any{"state_case_number": "24-SC-1", "pro_bono": true, "zero_fee": true, "evergreen_minimum_cents": float64(50000),
		"also_asked_about_practice_area_id": string(other), "billing_type": BillingHourly}
	for k, v := range base {
		if _, ok := set[k]; !ok {
			set[k] = v
		}
	}
	if code, body = putJSON(t, svc, staff, path, set); code != http.StatusOK {
		t.Fatalf("put: %d %s", code, body)
	}
	check("put", body, "Room 2", want)

	delete(base, "custom_fields")
	if code, body = putJSON(t, svc, staff, path, base); code != http.StatusOK {
		t.Fatalf("put without the fields: %d %s", code, body)
	}
	check("put without the fields", body, "Room 2", want)
	if code, body = getAPI(t, svc, staff, path); code != http.StatusOK {
		t.Fatalf("read: %d %s", code, body)
	}
	check("read", body, "Room 2", want)
}

// TestMatterFieldsRefused: a field the core can't save is refused by name, never dropped.
func TestMatterFieldsRefused(t *testing.T) {
	svc, db := newSvc(t)
	admin := person(tid(1), domain.RoleAdmin)
	putUser(t, db, admin, "Ann Admin")
	area := makeArea(t, svc, admin, "Probate")
	matter := makeMatter(t, svc, admin, area, "Estate of Refusal", "")
	path := "/api/v1/matters/" + string(matter.ID)
	refused := func(field string, value any) {
		t.Helper()
		code, body := patchJSON(t, svc, admin, path, map[string]any{field: value})
		if code != http.StatusBadRequest || decodeJSONMap(t, body)["field"] != field {
			t.Fatalf("%s: %d %s", field, code, body)
		}
	}
	// No trust service is connected here.
	refused("evergreen_minimum_cents", 100)
	// The firm turned the marker off.
	if err := svc.ensureMarkers(context.Background()); err != nil {
		t.Fatal(err)
	}
	def, ok := svc.db.MarkerByLabel(MarkerProBono)
	if !ok {
		t.Fatal("no pro bono marker")
	}
	def.Inactive = true
	if err := svc.db.PutMarker(context.Background(), def); err != nil {
		t.Fatal(err)
	}
	refused("pro_bono", true)
}

// TestAlsoAskedKeepsOlderPins: the markers API can pin several areas. The field reads the
// newest, and changing it leaves the older pins alone.
func TestAlsoAskedKeepsOlderPins(t *testing.T) {
	ctx := context.Background()
	svc, db := newSvc(t)
	admin := person(tid(1), domain.RoleAdmin)
	putUser(t, db, admin, "Ann Admin")
	area := makeArea(t, svc, admin, "Probate")
	a, b, c := makeArea(t, svc, admin, "Area A"), makeArea(t, svc, admin, "Area B"), makeArea(t, svc, admin, "Area C")
	matter := makeMatter(t, svc, admin, area, "Estate of Pins", "")
	for _, id := range []domain.ID{a, b} {
		if _, err := svc.PinMarker(ctx, admin, matter.ID, MarkerAlsoAsked, id); err != nil {
			t.Fatal(err)
		}
	}
	for _, step := range []struct {
		send domain.ID
		pins int
	}{{b, 2}, {c, 2}, {a, 1}, {"", 0}} {
		var want *domain.ID
		if step.send != "" {
			want = &step.send
		}
		if _, err := svc.PatchMatter(ctx, admin, matter.ID, MatterPatch{AlsoAskedAboutAreaID: &want}); err != nil {
			t.Fatal(err)
		}
		pins := svc.db.MatterMarkers(matter.ID)
		if alsoAskedArea(pins) != step.send || len(pins) != step.pins {
			t.Fatalf("after %q: reads %q with %d pins, want %d", step.send, alsoAskedArea(pins), len(pins), step.pins)
		}
	}
}
