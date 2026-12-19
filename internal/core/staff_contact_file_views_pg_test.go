package core

import (
	"context"
	"crypto/ed25519"
	"net/http"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/files"
	"github.com/CharitonMedia/togavsu/internal/modules"
)

// A module view keyed to a file with only a contact follows that contact's access, as
// the files service does: staff outside the wall around the contact's only matter get
// no rows, the attorney on the wall does.
func TestStaffContactOnlyFileViewFollowsTheContact(t *testing.T) {
	x := newExt(t)
	ctx := context.Background()
	x.rt.Handle("matter-clock", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }))
	x.trustKey("Synthetic file views", x.priv.Public().(ed25519.PublicKey))
	pkg := x.build(func(files map[string][]byte) {
		files[modules.ManifestFile] = []byte(strings.NewReplacer("record: matter", "record: file", "matter_id", "file_id").Replace(string(files[modules.ManifestFile])))
		path := "migrations/0001_matter_targets.sql"
		files[path] = []byte(strings.NewReplacer("core.matters", "core.files", "matter_id", "file_id").Replace(string(files[path])))
	})
	if r := x.admin.upload("/api/v1/modules", nil, pkg); r.code != 202 {
		t.Fatalf("install file extensions: %d %s", r.code, r.body)
	}
	x.approveOnTab("matter-clock")
	contact := x.admin.must(201, "POST", "/api/v1/contacts", map[string]any{"kind": "person", "given_name": "Synthetic", "family_name": "Walled"})
	contactID := domain.ID(str(t, contact.json, "id"))
	matter, _ := x.matter("Synthetic walled placement", "", nil)
	x.admin.must(201, "POST", "/api/v1/matter-parties", map[string]any{"matter_id": matter, "contact_id": contactID, "role": "client"})
	x.admin.must(200, "PUT", "/api/v1/matters/"+matter+"/wall", map[string]any{"user_ids": []string{x.attyID}})
	file, err := x.app.Files.Create(ctx, x.principal(x.admin), files.NewFile{Name: "contact-only.txt", ContactID: contactID}, strings.NewReader("x"), 1)
	if err != nil {
		t.Fatal(err)
	}
	dep := x.rt.Last("matter-clock")
	db := x.moduleDB(dep.Secrets["togavsu_db_role"], dep.Secrets["togavsu_db_password"])
	defer db.Close()
	if _, err := db.ExecContext(ctx, `INSERT INTO mod_matter_clock.matter_targets (file_id, monthly_target_tenths, updated_at) VALUES ($1,37,0)`, string(file.ID)); err != nil {
		t.Fatal(err)
	}
	scope := []string{modules.ViewScope("matter-clock", "monthly_targets")}
	for _, who := range []*client{x.staff, x.atty} {
		want := who == x.atty
		p := x.principal(who)
		rows, err := x.app.Modules.ReadView(ctx, p, scope, true, "matter-clock", "monthly_targets", []domain.ID{file.ID})
		if err != nil {
			t.Fatal(err)
		}
		if (len(rows) == 1) != want {
			t.Errorf("user=%s view rows=%d want visible=%v", p.UserID, len(rows), want)
		}
		inc, err := x.app.Modules.Include(ctx, p, nil, "file", []domain.ID{file.ID}, []string{"matter-clock.targets"})
		if err != nil {
			t.Fatal(err)
		}
		if got := len(inc[file.ID]["matter-clock.targets"]); (got == 1) != want {
			t.Errorf("user=%s Include rows=%d want visible=%v", p.UserID, got, want)
		}
	}
}
