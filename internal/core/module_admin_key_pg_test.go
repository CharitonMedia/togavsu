package core

import (
	"context"
	"crypto/ed25519"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/identity"
	"github.com/CharitonMedia/togavsu/internal/modules"
)

// askingModule is a module that asks for scopes and runs a container.
func askingModule(version string, scopes ...string) func(map[string][]byte) {
	return onlyManifest(`id: asks-a-lot
name: Asks a lot
network: []
version: "` + version + `"
author: Synthetic author
container:
  image: ghcr.io/example/asks-a-lot
  digest: sha256:3333333333333333333333333333333333333333333333333333333333333333
  port: 8080
permissions:
  - scope: ` + strings.Join(scopes, "\n  - scope: ") + "\n")
}

func approveAll(scopes ...string) map[string]any {
	var out []map[string]string
	for _, s := range scopes {
		out = append(out, map[string]string{"scope": s, "decision": "approve"})
	}
	return map[string]any{"decisions": out}
}

// An admin's API token with modules:write installs, updates, switches off and on, and
// removes a module whatever the module asks for, as the admin can on screen. The audit
// log names the token on each approval. A token without modules:write, a token the admin
// can't give module-only scopes, a staff token and the module's own token still can't.
func TestAdminKeyApprovesAModule(t *testing.T) {
	x := newExt(t)
	ctx := context.Background()
	x.trustKey("Sample module key", x.priv.Public().(ed25519.PublicKey))
	x.rt.Handle("asks-a-lot", http.NotFoundHandler())
	adminID := string(x.adminP().UserID)

	// Everything a module may ask for, less the one scope the update adds.
	var asks []string
	for _, s := range identity.Scopes() {
		if s != "tokens:write" && s != "modules:write" && s != "ai:admin" && s != "trust:withdraw" {
			asks = append(asks, s)
		}
	}
	key := func(name, owner string, scopes ...string) (*client, string) {
		t.Helper()
		r := x.admin.must(http.StatusCreated, "POST", "/api/v1/api-tokens", map[string]any{"name": name, "owner_user_id": owner, "scopes": scopes})
		c := newClient(t, x.srv.URL)
		c.bearer = str(t, r.json, "secret")
		return c, str(t, r.json["token"].(map[string]any), "id")
	}
	installer, installerID := key("installer", adminID, "modules:read", "modules:write")
	reader, _ := key("reader", adminID, "modules:read", "tokens:write", "trust:withdraw")
	staffID := string(x.principal(x.staff).UserID)
	staffKey, _ := key("staff", staffID, "modules:read", "matters:read")

	const path = "/api/v1/modules/asks-a-lot"
	first := x.build(askingModule("1.0.0", asks...))
	for name, c := range map[string]*client{"no modules:write": reader, "staff": staffKey} {
		if r := c.upload("/api/v1/modules", nil, first); r.code != http.StatusForbidden {
			t.Fatalf("%s installed a module: %d %s", name, r.code, r.body)
		}
	}
	if r := installer.upload("/api/v1/modules", nil, first); r.code != http.StatusAccepted {
		t.Fatalf("upload with the admin's token: %d %s", r.code, r.body)
	}
	for name, c := range map[string]*client{"no modules:write": reader, "staff": staffKey} {
		if r := c.do("POST", path+"/permissions", approveAll(asks...)); r.code != http.StatusForbidden {
			t.Fatalf("%s approved a module: %d %s", name, r.code, r.body)
		}
	}
	if len(x.rt.Deployments()) != 0 {
		t.Fatal("the module ran before an approval that counts")
	}

	installer.must(http.StatusOK, "POST", path+"/permissions", approveAll(asks...))
	secret := func() string { return x.rt.Last("asks-a-lot").Secrets["togavsu_api_token"] }
	holds := func(want ...string) {
		t.Helper()
		v, err := x.app.Modules.Get(ctx, x.adminP(), "asks-a-lot")
		if err != nil || v.Status != modules.StatusInstalled || !v.Enabled {
			t.Fatalf("module after the token's approval: %+v %v", v, err)
		}
		c, err := x.app.Identity.Authenticate(ctx, identity.Presented{Bearer: secret()})
		if err != nil || c.Principal.ModuleID != "asks-a-lot" || !c.Principal.UserID.IsZero() {
			t.Fatalf("the module's token: %+v %v", c, err)
		}
		got := slices.Sorted(slices.Values(c.Scopes))
		if !slices.Equal(got, slices.Sorted(slices.Values(want))) {
			t.Fatalf("the module's token holds %v, want %v", got, want)
		}
	}
	holds(asks...)

	// The log says which token approved each permission.
	rows, err := x.app.Audit.Rows(ctx, audit.RowQuery{Entity: "module:asks-a-lot"})
	if err != nil {
		t.Fatal(err)
	}
	named := map[string]bool{}
	for _, row := range rows {
		if scope, ok := strings.CutPrefix(row.Field, "permission:"); ok && row.NewValue == "approved" &&
			row.Source == "api_token" && string(row.ActorID) == adminID && strings.Contains(row.Reason, "token="+installerID) {
			named[scope] = true
		}
	}
	for _, s := range asks {
		if !named[s] {
			t.Fatalf("the audit log does not name the token that approved %s", s)
		}
	}

	// The module can't approve itself, and the admin's token can't make a wider token for
	// a person or, through the token route, for a module.
	self := newClient(t, x.srv.URL)
	self.bearer = secret()
	if r := self.do("POST", path+"/permissions", approveAll(asks...)); r.code != http.StatusForbidden {
		t.Fatalf("a module approved itself: %d %s", r.code, r.body)
	}
	minter, _ := key("minter", adminID, "modules:write", "tokens:write")
	for name, body := range map[string]map[string]any{
		"a person's token": {"name": "wide", "owner_user_id": adminID, "scopes": []string{"trust:withdraw"}},
		"a module's token": {"name": "wide", "module_id": "asks-a-lot", "scopes": []string{"mail:send"}, "approved_scopes": []string{"mail:send"}},
	} {
		if r := minter.do("POST", "/api/v1/api-tokens", body); r.code != http.StatusForbidden || !strings.Contains(r.body, "scope_denied") {
			t.Fatalf("%s past the issuer's scopes: %d %s", name, r.code, r.body)
		}
	}

	// An update that asks for more waits, then takes the token's approval; the old token
	// stops.
	old := secret()
	if r := installer.upload(path+"/update", nil, x.build(askingModule("1.1.0", append([]string{"trust:withdraw"}, asks...)...))); r.code != http.StatusAccepted {
		t.Fatalf("update with the admin's token: %d %s", r.code, r.body)
	}
	if r := reader.do("POST", path+"/permissions", approveAll("trust:withdraw")); r.code != http.StatusForbidden {
		t.Fatalf("a token without modules:write approved the update: %d %s", r.code, r.body)
	}
	installer.must(http.StatusOK, "POST", path+"/permissions", approveAll("trust:withdraw"))
	holds(append([]string{"trust:withdraw"}, asks...)...)
	if _, err := x.app.Identity.Authenticate(ctx, identity.Presented{Bearer: old}); err == nil {
		t.Fatal("the module's old token still works after the update")
	}

	// Off, on and removed, with modules:write alone.
	old = secret()
	installer.must(http.StatusOK, "POST", path+"/disable", nil)
	if _, err := x.app.Identity.Authenticate(ctx, identity.Presented{Bearer: old}); err == nil {
		t.Fatal("the module's token still works after it was disabled")
	}
	installer.must(http.StatusOK, "POST", path+"/enable", nil)
	holds(append([]string{"trust:withdraw"}, asks...)...)
	old = secret()
	installer.must(http.StatusOK, "POST", path+"/uninstall", map[string]any{"data": "keep", "confirmation": "asks-a-lot"})
	if _, err := x.app.Identity.Authenticate(ctx, identity.Presented{Bearer: old}); err == nil {
		t.Fatal("the module's token still works after it was removed")
	}
}
