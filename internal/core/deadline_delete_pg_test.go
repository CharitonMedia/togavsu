package core

import (
	"context"
	"crypto/ed25519"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// A deadline a module's row points at can't be deleted, and the answer names the module.
// Once the row is gone the delete goes through, with its event and audit rows.
func TestDeadlineDeletePG(t *testing.T) {
	x := newExt(t)
	ctx := context.Background()
	x.trustKey("Sample module key", x.priv.Public().(ed25519.PublicKey))
	pkg := x.build(func(files map[string][]byte) {
		for k, v := range files {
			if strings.HasPrefix(k, "migrations/") {
				files[k] = append(v, []byte("\nCREATE TABLE deadline_links (deadline_id TEXT PRIMARY KEY REFERENCES core.deadlines (id) ON DELETE RESTRICT);\n")...)
			}
		}
	})
	if _, problem := x.tabForm(x.admin, "install", url.Values{}, pkg); problem != "" {
		t.Fatalf("install: %s", problem)
	}
	x.approveOnTab("matter-clock")
	names, err := x.app.Modules.Names(ctx)
	if err != nil || names["matter-clock"] == "" {
		t.Fatalf("module names: %v %v", names, err)
	}

	matter, _ := x.matter("Rivera Dissolution", "", nil)
	d := str(t, x.staff.must(http.StatusCreated, "POST", "/api/v1/deadlines", map[string]any{"matter_id": matter, "title": "Synthetic answer",
		"due_on": time.Now().Add(72 * time.Hour).UTC().Format(time.DateOnly), "responsible_user_id": x.attyID}).json, "id")
	dep := x.rt.Last("matter-clock")
	mdb := x.moduleDB(dep.Secrets["togavsu_db_role"], dep.Secrets["togavsu_db_password"])
	if _, err := mdb.ExecContext(ctx, `INSERT INTO deadline_links (deadline_id) VALUES ($1)`, d); err != nil {
		t.Fatal(err)
	}
	if r := x.staff.must(http.StatusConflict, "DELETE", "/api/v1/deadlines/"+d, nil); !strings.Contains(r.body, names["matter-clock"]) {
		t.Fatalf("the refusal doesn't name the module: %s", r.body)
	}
	// The same answer when the module's row lands after the first check: the database
	// refuses the delete.
	holders, asked := x.app.Calendar.DeadlineHolders, false
	x.app.Calendar.DeadlineHolders = func(ctx context.Context, id domain.ID) ([]string, error) {
		if !asked {
			asked = true
			return nil, nil
		}
		return holders(ctx, id)
	}
	if r := x.staff.must(http.StatusConflict, "DELETE", "/api/v1/deadlines/"+d, nil); !strings.Contains(r.body, names["matter-clock"]) {
		t.Fatalf("the late refusal doesn't name the module: %s", r.body)
	}
	x.app.Calendar.DeadlineHolders = holders
	x.staff.must(http.StatusOK, "GET", "/api/v1/deadlines/"+d, nil)

	if _, err := mdb.ExecContext(ctx, `DELETE FROM deadline_links`); err != nil {
		t.Fatal(err)
	}
	x.staff.must(http.StatusNoContent, "DELETE", "/api/v1/deadlines/"+d, nil)
	x.staff.must(http.StatusNotFound, "GET", "/api/v1/deadlines/"+d, nil)
	if n := x.count(`SELECT COUNT(*) FROM core.events WHERE action = 'deadline.deleted' AND record_id = $1`, d); n != 1 {
		t.Fatalf("%d deadline.deleted events", n)
	}
	if n := x.count(`SELECT COUNT(*) FROM core.audit_log WHERE entity_id = $1 AND field = 'title' AND old_value = 'Synthetic answer' AND new_value = ''`, d); n != 1 {
		t.Fatalf("%d audit rows keep the old title", n)
	}
}
