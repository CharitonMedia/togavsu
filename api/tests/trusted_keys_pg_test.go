package api_test

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/core"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/testkit"
)

// Exercise the published routes through real authentication, persistence and audit.
// The Python contract suite runs this test when its CI Postgres URL is present.
func TestTrustedKeyAPIContract(t *testing.T) {
	ctx := context.Background()
	dsn := testkit.AppRole(t, testkit.NewDatabase(t, "apikey", "api/"+t.Name()))
	cfg := core.Config{DatabaseURL: dsn, Key: bytes.Repeat([]byte{7}, 32),
		SetupLog: testkit.SetupLog(t), DataDir: t.TempDir(), Domain: "firm.example", NoBackground: true}
	var app *core.App
	var server *httptest.Server
	start := func() {
		t.Helper()
		var err error
		app, err = core.Open(ctx, cfg)
		if err != nil {
			t.Fatal(err)
		}
		server = httptest.NewServer(app.Handler())
	}
	start()
	t.Cleanup(func() { server.Close(); _ = app.Close() })
	admin := testkit.FirstRun(t, server.URL)
	adminID := testkit.Caller(t, app.Identity, admin).Principal.UserID
	const collection = "/api/v1/trusted-signing-keys"
	flags := func(row map[string]any, builtIn, removed bool) {
		t.Helper()
		if row["built_in"] != builtIn || row["removed"] != removed {
			t.Fatalf("wrong or missing key flags: %+v", row)
		}
	}
	list := admin.Must(http.StatusOK, "GET", collection, nil).JSON["data"].([]any)
	if len(list) != 1 {
		t.Fatalf("default keys: %+v", list)
	}
	key := list[0].(map[string]any)
	flags(key, true, false)
	id := testkit.Str(t, key, "id")
	path := collection + "/" + id
	flags(admin.Must(http.StatusOK, "GET", path, nil).JSON, true, false)
	input := map[string]any{"name": "Ignored alias", "public_key_pem": key["public_key_pem"]}
	assertFixed := func(row map[string]any, removed bool) {
		t.Helper()
		flags(row, true, removed)
		for _, field := range []string{"id", "name", "public_key_pem"} {
			if row[field] != key[field] {
				t.Fatalf("built-in %s changed: %+v", field, row)
			}
		}
	}
	contact := admin.Must(http.StatusCreated, "POST", "/api/v1/contacts", map[string]any{
		"kind": "person", "given_name": "Synthetic", "family_name": "Client",
	}).JSON
	for _, role := range []domain.Role{domain.RoleAttorney, domain.RoleStaff, domain.RoleAccountant, domain.RoleClient} {
		contactID := domain.ID("")
		if role == domain.RoleClient {
			contactID = domain.ID(testkit.Str(t, contact, "id"))
		}
		caller, _ := testkit.EnrollUser(t, app.Identity, server.URL, admin, string(role), string(role)+"@example.test", contactID, role)
		t.Run(string(role), func(t *testing.T) {
			caller.Must(http.StatusForbidden, "GET", collection, nil)
			caller.Must(http.StatusForbidden, "GET", path, nil)
			caller.Must(http.StatusForbidden, "DELETE", path, nil)
			assertFixed(admin.Must(http.StatusOK, "GET", path, nil).JSON, false)
			admin.Must(http.StatusNoContent, "DELETE", path, nil)
			caller.Must(http.StatusForbidden, "POST", collection, input)
			caller.Must(http.StatusForbidden, "POST", path+"/restore", nil)
			caller.Must(http.StatusForbidden, "PATCH", path, map[string]any{"name": "Changed"})
			assertFixed(admin.Must(http.StatusOK, "GET", path, nil).JSON, true)
			assertFixed(admin.Must(http.StatusOK, "POST", path+"/restore", nil).JSON, false)
		})
	}
	// Admin PATCH refuses both editable fields, including while trust is removed.
	patches := []map[string]any{{"name": "Changed"}, {"public_key_pem": key["public_key_pem"]}}
	for _, patch := range patches {
		admin.Must(http.StatusForbidden, "PATCH", path, patch)
	}
	admin.Must(http.StatusNoContent, "DELETE", path, nil)
	admin.Must(http.StatusNoContent, "DELETE", path, nil)
	assertFixed(admin.Must(http.StatusOK, "GET", path, nil).JSON, true)
	// A new process connection and another migration pass must preserve removal.
	server.Close()
	if err := app.Close(); err != nil {
		t.Fatal(err)
	}
	start()
	admin = testkit.SignIn(t, server.URL, testkit.AdminEmail, testkit.AdminPassword)
	assertFixed(admin.Must(http.StatusOK, "GET", path, nil).JSON, true)
	list = admin.Must(http.StatusOK, "GET", collection, nil).JSON["data"].([]any)
	assertFixed(list[0].(map[string]any), true)
	for _, patch := range patches {
		admin.Must(http.StatusForbidden, "PATCH", path, patch)
	}
	// restoreTrustedKey restores the built-in; a second restore or a POST of the same key changes nothing.
	assertFixed(admin.Must(http.StatusOK, "POST", path+"/restore", nil).JSON, false)
	assertFixed(admin.Must(http.StatusOK, "POST", path+"/restore", nil).JSON, false)
	assertFixed(admin.Must(http.StatusCreated, "POST", collection, input).JSON, false)
	rows, err := app.Audit.Rows(ctx, audit.RowQuery{Entity: "trusted_signing_keys", EntityID: domain.ID(id)})
	if err != nil || len(rows) != 10 { // Four role checks plus one restart lifecycle, two rows each.
		t.Fatalf("remove/restore audit rows: %+v %v", rows, err)
	}
	for i, row := range rows {
		old, next := testkit.Str(t, key, "key_id"), ""
		if i%2 == 1 {
			old, next = next, old
		}
		if row.ActorID != adminID || row.Source != string(domain.SourceUI) || row.Field != "key_id" || row.OldValue != old || row.NewValue != next {
			t.Fatalf("audit provenance or transition %d: %+v", i, row)
		}
	}
	// Seed a pre-existing ordinary row; POST with these bytes restores the built-in.
	localID, err := domain.NewID()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := app.Pool.ExecContext(ctx, `INSERT INTO core.trusted_signing_keys
		(id,created_at,updated_at,created_by,name,key_id,public_key_pem)
		VALUES ($1,1,1,$2,'Existing local key',$3,$4)`, string(localID), string(adminID), key["key_id"], key["public_key_pem"]); err != nil {
		t.Fatal(err)
	}
	admin.Must(http.StatusNoContent, "DELETE", path, nil)
	list = admin.Must(http.StatusOK, "GET", collection, nil).JSON["data"].([]any)
	if len(list) != 2 {
		t.Fatalf("same-key local row hidden: %+v", list)
	}
	assertFixed(list[0].(map[string]any), true)
	local := list[1].(map[string]any)
	flags(local, false, false)
	if local["id"] != string(localID) || local["public_key_pem"] != key["public_key_pem"] {
		t.Fatalf("same-key local row changed: %+v", local)
	}
	localPath := collection + "/" + string(localID)
	flags(admin.Must(http.StatusOK, "GET", localPath, nil).JSON, false, false)
	flags(admin.Must(http.StatusOK, "PATCH", localPath, map[string]any{"name": "Renamed local key"}).JSON, false, false)
	admin.Must(http.StatusNotFound, "POST", localPath+"/restore", nil) // only the built-in key has a restore
	admin.Must(http.StatusNoContent, "DELETE", localPath, nil)
	admin.Must(http.StatusNotFound, "GET", localPath, nil)
	assertFixed(admin.Must(http.StatusOK, "GET", path, nil).JSON, true)
	assertFixed(admin.Must(http.StatusCreated, "POST", collection, input).JSON, false)
	list = admin.Must(http.StatusOK, "GET", collection, nil).JSON["data"].([]any)
	if len(list) != 1 {
		t.Fatalf("restore created a local duplicate: %+v", list)
	}
	// Each effective change writes its declared core event; no-op repeats write none.
	for _, want := range []struct {
		record domain.ID
		action string
		n      int
	}{
		{domain.ID(id), "signing_key.removed", 6},
		{domain.ID(id), "signing_key.restored", 6},
		{localID, "signing_key.updated", 1},
		{localID, "signing_key.removed", 1},
	} {
		var n int
		var actor string
		if err := app.Pool.QueryRowContext(ctx, `SELECT count(*), coalesce(max(actor_id),'') FROM core.events
			WHERE record_type = 'trusted_signing_key' AND record_id = $1 AND action = $2`, string(want.record), want.action).Scan(&n, &actor); err != nil {
			t.Fatal(err)
		}
		if n != want.n || actor != string(adminID) {
			t.Fatalf("%s events for %s: got %d by %q, want %d by admin", want.action, want.record, n, actor, want.n)
		}
	}
}
