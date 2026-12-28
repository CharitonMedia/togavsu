package practice

import (
	"context"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"reflect"
	"strings"
	"testing"
)

func TestConflictFormatsAndEdits(t *testing.T) {
	svc, db := newSvc(t)
	ctx := context.Background()
	admin := person(tid(1), domain.RoleAdmin)
	att := person(tid(2), domain.RoleAttorney)
	putUser(t, db, admin, "Ann Admin")
	putUser(t, db, att, "Ada Attorney")
	area := makeArea(t, svc, admin, "Family")
	m := makeMatter(t, svc, att, area, "First Estate", att.UserID)
	other := makeMatter(t, svc, att, area, "Second Estate", att.UserID)
	const root = "/api/v1/conflict-records"
	var path string
	var id domain.ID
	for _, rel := range []string{"prior_client", "opposing_party", "related_party"} {
		name := "Morgan " + rel
		var score int
		for i, form := range []string{strings.ReplaceAll(rel, "_", " "), rel} {
			code, body := postJSON(t, svc, att, root, map[string]any{"name": name, "relationship": form, "matter_id": m.ID, "scope": "client"}, "format-"+rel)
			if code != 201 || decodeJSONMap(t, body)["relationship"] != rel {
				t.Fatalf("create %s: %d %s", form, code, body)
			}
			got := domain.ID(decodeJSONMap(t, body)["id"].(string))
			if i == 1 && got != id {
				t.Fatal("cross-format retry duplicated record")
			}
			id = got
			path = root + "/" + string(id)
			code, body = patchJSON(t, svc, att, path, map[string]any{"relationship": form})
			if code != 200 || decodeJSONMap(t, body)["relationship"] != rel {
				t.Fatalf("patch %s: %d %s", form, code, body)
			}
			run, err := svc.RunConflictCheck(ctx, att, m.ID, name)
			if err != nil {
				t.Fatal(err)
			}
			found := false
			for _, hit := range run.Hits {
				if hit.MatchedID == id {
					if i == 1 && score != hit.Score {
						t.Fatal("format changed score")
					}
					score = hit.Score
					found = true
				}
			}
			if !found {
				t.Fatalf("missing match for %s", form)
			}
		}
	}
	fields := map[string]any{"name": "Drew Palmer", "relationship": "opposing party", "scope": "matter", "aliases": []string{"Jordan Wells", "Fox, Sam", "Example; Inc."}, "date_of_birth": "1970-01-02", "from_date": "2020-02-03", "to_date": "2025-03-04", "source": "intake", "reason": "Former matter", "matter_id": other.ID}
	code, body := patchJSON(t, svc, att, path, fields)
	if code != 200 {
		t.Fatalf("edit %d %s", code, body)
	}
	fields["relationship"] = "opposing_party"
	fields["matter_id"] = string(other.ID)
	fields["aliases"] = []any{"Jordan Wells", "Fox, Sam", "Example; Inc."}
	for k, v := range map[string]any{"relationship": "bogus", "scope": "bogus", "from_date": "2025-02-30", "name": " ", "matter_id": tid(999)} {
		if code, _ := patchJSON(t, svc, att, path, map[string]any{k: v, "source": "bad"}); code < 400 || code >= 500 {
			t.Errorf("invalid %s: %d", k, code)
		}
	}
	check := func() {
		t.Helper()
		code, body := getAPI(t, svc, att, path)
		if code != 200 {
			t.Fatal(body)
		}
		got := decodeJSONMap(t, body)
		for k, v := range fields {
			if !reflect.DeepEqual(got[k], v) {
				t.Errorf("%s got %v want %v", k, got[k], v)
			}
		}
		if d, ok := svc.db.(*Durable); ok {
			fresh, err := OpenDurable(ctx, d.db, nil)
			if err != nil {
				t.Fatal(err)
			}
			row, err := fresh.Conflict(ctx, id)
			want, e := d.Conflict(ctx, id)
			if err != nil || e != nil || !reflect.DeepEqual(row, want) {
				t.Fatalf("reopen: %+v vs %+v %v %v", row, want, err, e)
			}
		}
	}
	check()
	run, err := svc.RunConflictCheck(ctx, att, other.ID, "Jordan Wells")
	if err != nil {
		t.Fatal(err)
	}
	matched := false
	for _, hit := range run.Hits {
		if hit.MatchedID == id {
			matched = true
		}
	}
	if !matched {
		t.Fatal("edited alias missing")
	}
	clear := map[string]any{"aliases": []string{}, "date_of_birth": nil, "from_date": nil, "to_date": nil, "source": "", "reason": "", "matter_id": nil}
	if code, body := patchJSON(t, svc, att, path, clear); code != 200 {
		t.Fatal(body)
	}
	for k, v := range clear {
		fields[k] = v
	}
	fields["aliases"] = []any{}
	fields["reason"] = nil
	for _, k := range []string{"date_of_birth", "from_date", "to_date"} {
		fields[k] = ""
	}
	check()
}

func TestConflictLegacyRetry(t *testing.T) {
	svc, db := newSvc(t)
	ctx := context.Background()
	att := person(tid(2), domain.RoleAttorney)
	putUser(t, db, att, "Ada Attorney")
	for old, alternate := range map[string]string{"prior client": "prior_client", "opposing party": "opposing_party", "related_party": "related party"} {
		in := ConflictInput{Name: "Morgan", Relationship: old}
		key := "old-" + old
		saved, err := once(ctx, svc, att, key, opCreateConflict, in, func(ctx context.Context) (domain.ConflictRecord, error) {
			row, err := svc.CreateConflict(ctx, att, in)
			row.Relationship = old
			return row, err
		})
		if err != nil {
			t.Fatal(err)
		}
		in.Relationship = alternate
		got, err := svc.CreateConflictOnce(ctx, att, key, in)
		if err != nil || got.ID != saved.ID || conflictDoc(got)["relationship"] != canonicalRelationship(old) {
			t.Fatalf("legacy retry %s: %+v %v", old, got, err)
		}
	}
}
