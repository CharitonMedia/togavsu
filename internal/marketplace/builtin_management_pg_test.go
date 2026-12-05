package marketplace_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	matterclock "github.com/CharitonMedia/togavsu/examples/matter-clock"
	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/dashboard"
	"github.com/CharitonMedia/togavsu/internal/db"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/marketplace"
	"github.com/CharitonMedia/togavsu/internal/trust"
)

func TestPGBuiltInKeyLifecycle(t *testing.T) {
	w := newWorld(t)
	ctx := w.ctx
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	marketplace.SetBuiltInKeyForTest(t, w.svc, pub)
	file, err := matterclock.Build(priv, nil)
	if err != nil {
		t.Fatal(err)
	}
	keys, err := w.svc.Keys(ctx, w.admin)
	if err != nil || len(keys) != 1 || !keys[0].BuiltIn || keys[0].Removed {
		t.Fatalf("default key: %+v %v", keys, err)
	}
	key := keys[0]
	check := func(wantTrusted bool) {
		t.Helper()
		v, err := w.svc.VerifyLocalFile(ctx, w.admin, file)
		if wantTrusted {
			if err != nil || v.Signer.KeyID != key.KeyID {
				t.Fatalf("trusted package: %+v %v", v, err)
			}
		} else {
			var problem *marketplace.Error
			if !errors.As(err, &problem) || problem.Code != "unsigned_module" {
				t.Fatalf("removed key accepted: %+v %v", v, err)
			}
		}
	}
	check(true)
	who := w.admin
	who.Source = domain.SourceAPIToken
	request := func(method, path string, body any, status int) string {
		t.Helper()
		raw, _ := json.Marshal(body)
		handler := (&marketplace.Handler{Svc: w.svc, Principal: func(*http.Request) (domain.Principal, error) { return who, nil }}).Routes()
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, httptest.NewRequest(method, path, bytes.NewReader(raw)))
		if res.Code != status {
			t.Fatalf("%s %s: %d %s", method, path, res.Code, res.Body.String())
		}
		return res.Body.String()
	}
	path := "/api/v1/trusted-signing-keys/" + string(key.ID)
	request("PATCH", path, map[string]any{"name": "Changed"}, http.StatusForbidden)
	who = w.staff
	request("DELETE", path, nil, http.StatusForbidden)
	request("POST", "/api/v1/trusted-signing-keys", map[string]any{"name": key.Name, "public_key_pem": key.PublicKeyPEM}, http.StatusForbidden)
	who = w.admin
	who.Source = domain.SourceAPIToken
	request("DELETE", path, nil, http.StatusNoContent)
	request("DELETE", path, nil, http.StatusNoContent) // Idempotent; one audit row.
	if body := request("GET", path, nil, http.StatusOK); !strings.Contains(body, `"removed":true`) || !strings.Contains(body, `"built_in":true`) {
		t.Fatal(body)
	}
	check(false)

	// Updating the shared singleton for successful and failed catalog checks must
	// never reset the admin's trust choice.
	w.inst.m = []marketplace.InstalledModule{{ID: "matter-clock", Version: "0.1.0"}}
	if _, err := w.svc.Check(ctx); err != nil {
		t.Fatal(err)
	}
	check(false)
	address, _ := w.set.Get(ctx, "modules.marketplace_address")
	w.set.set("modules.marketplace_address", "")
	if _, err := w.svc.Check(ctx); err == nil {
		t.Fatal("unconfigured check unexpectedly succeeded")
	}
	check(false)
	w.set.set("modules.marketplace_address", address)

	// Close the pool, apply upgrade migrations again and construct a new service on a
	// fresh connection. No in-process trust state can supply the removal decision.
	var database, role string
	if err := w.db.QueryRowContext(ctx, `SELECT current_database(), current_user`).Scan(&database, &role); err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(os.Getenv("TOGAVSU_TEST_DATABASE_URL"))
	u.Path = "/" + database
	u.User = url.UserPassword(role, "synthetic-marketplace-app-password")
	if err := w.db.Close(); err != nil {
		t.Fatal(err)
	}
	pool, err := db.OpenPostgres(u.String(), "core")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	w.db = pool
	var migrations []db.Migration
	for _, load := range []func() ([]db.Migration, error){db.Embedded, trust.Migrations, dashboard.Migrations, marketplace.Migrations} {
		ms, err := load()
		if err != nil {
			t.Fatal(err)
		}
		migrations = append(migrations, ms...)
	}
	if err := db.Apply(ctx, pool, db.ApplySpec{Owner: db.CoreOwner, Schema: "core", Dialect: "postgres", Migrations: migrations}); err != nil {
		t.Fatal(err)
	}
	au, err := audit.New(audit.NewPostgres(pool), w.clock)
	if err != nil {
		t.Fatal(err)
	}
	w.svc, err = marketplace.New(marketplace.Deps{DB: pool, Audit: au, Settings: w.set, Users: users{w.adminA}, Now: w.clock})
	if err != nil {
		t.Fatal(err)
	}
	marketplace.SetBuiltInKeyForTest(t, w.svc, pub)
	check(false)
	request("PATCH", path, map[string]any{"public_key_pem": key.PublicKeyPEM}, http.StatusForbidden)
	request("POST", "/api/v1/trusted-signing-keys", map[string]any{"name": "Ignored alias", "public_key_pem": key.PublicKeyPEM}, http.StatusCreated)
	if body := request("GET", path, nil, http.StatusOK); !strings.Contains(body, `"removed":false`) || !strings.Contains(body, key.Name) {
		t.Fatal(body)
	}
	check(true)
	request("POST", "/api/v1/trusted-signing-keys", map[string]any{"name": key.Name, "public_key_pem": key.PublicKeyPEM}, http.StatusCreated)
	rows, err := au.Rows(ctx, audit.RowQuery{Entity: "trusted_signing_keys", EntityID: key.ID})
	if err != nil || len(rows) != 2 {
		t.Fatalf("lifecycle audit: %+v %v", rows, err)
	}
	for i, row := range rows {
		old, next := key.KeyID, ""
		if i == 1 {
			old, next = next, old
		}
		if row.ActorID != w.admin.UserID || row.Source != string(domain.SourceAPIToken) || row.Field != "key_id" || row.OldValue != old || row.NewValue != next {
			t.Fatalf("audit %d: %+v", i, row)
		}
	}

	// A row from before the key was built in remains a normal local key. It can
	// independently authorize the same bytes while built-in trust is removed.
	id, _ := domain.NewID()
	if _, err := pool.ExecContext(ctx, `INSERT INTO trusted_signing_keys (id,created_at,updated_at,created_by,name,key_id,public_key_pem) VALUES ($1,1,1,$2,'Existing local key',$3,$4)`, string(id), string(w.admin.UserID), key.KeyID, key.PublicKeyPEM); err != nil {
		t.Fatal(err)
	}
	keys, err = w.svc.Keys(ctx, w.admin)
	if err != nil || len(keys) != 2 || keys[1].ID != id || keys[1].BuiltIn || keys[1].Removed {
		t.Fatalf("duplicate local row hidden: %+v %v", keys, err)
	}
	request("DELETE", path, nil, http.StatusNoContent)
	check(true)
	name := "Renamed local key"
	if _, err := w.svc.UpdateKey(ctx, w.admin, id, marketplace.KeyInput{Name: &name, PublicKeyPEM: &key.PublicKeyPEM}); err != nil {
		t.Fatal(err)
	}
	request("DELETE", "/api/v1/trusted-signing-keys/"+string(id), nil, http.StatusNoContent)
	check(false)
	if _, err := w.svc.RestoreKey(ctx, w.admin, key.ID); err != nil {
		t.Fatal(err)
	}
	check(true)
}

// Audit failures must roll back the persisted trust choice, in both directions.
type failedKeyAudit struct {
	audit.Store
	pool *sql.DB
}

func (failedKeyAudit) Append(context.Context, domain.AuditEntry) error {
	return errors.New("synthetic audit failure")
}
func (s failedKeyAudit) Atomic(ctx context.Context, f func(context.Context) error) error {
	return audit.WithTx(ctx, s.pool, f)
}

func TestPGBuiltInTrustAuditRollback(t *testing.T) {
	w := newWorld(t)
	keys, err := w.svc.Keys(w.ctx, w.admin)
	if err != nil {
		t.Fatal(err)
	}
	au, err := audit.New(failedKeyAudit{Store: audit.NewPostgres(w.db), pool: w.db}, w.clock)
	if err != nil {
		t.Fatal(err)
	}
	failing, err := marketplace.New(marketplace.Deps{DB: w.db, Audit: au, Settings: w.set, Users: users{w.adminA}})
	if err != nil {
		t.Fatal(err)
	}
	if err := failing.DeleteKey(w.ctx, w.admin, keys[0].ID); err == nil {
		t.Fatal("audit failure ignored")
	}
	k, err := w.svc.Key(w.ctx, w.admin, keys[0].ID)
	if err != nil || k.Removed {
		t.Fatalf("failed remove committed: %+v %v", k, err)
	}
	if err := w.svc.DeleteKey(w.ctx, w.admin, k.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := failing.RestoreKey(w.ctx, w.admin, k.ID); err == nil {
		t.Fatal("restore audit failure ignored")
	}
	k, err = w.svc.Key(w.ctx, w.admin, k.ID)
	if err != nil || !k.Removed {
		t.Fatalf("failed restore committed: %+v %v", k, err)
	}
}
