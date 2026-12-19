package modules_test

import (
	"net/http"
	"strings"
	"testing"

	matterclock "github.com/CharitonMedia/togavsu/examples/matter-clock"
	"github.com/CharitonMedia/togavsu/internal/modules"
)

// The installed module service reports a signed opt-in declaration and does not
// turn it into a permission or a running module.
func TestPGInstalledPortabilityIsDiscoveryOnly(t *testing.T) {
	e := newEnv(t)
	signed := e.build(func(f map[string][]byte) {
		f[modules.PortabilityFile] = []byte(`{"module_id":"matter-clock","module_version":"1.0.0","capabilities":[{"role":"exporter","capability_version":1,"enabled":true,"scopes":["firm","matter"],"schemas":[{"entity":"matter-clock.targets","schema_version":1}]}]}`)
	})
	r := e.do("POST", "/api/v1/modules", signed, e.as("admin")...)
	if r.code != http.StatusAccepted || r.json["status"] != modules.StatusAwaiting {
		t.Fatalf("install: %d %s", r.code, r.body)
	}
	if _, ok := r.json["portability"]; ok {
		t.Fatalf("public module document: %s", r.body)
	}
	if err := shapeOf(t, "Module", r.json); err != nil {
		t.Fatal(err)
	}
	perms, _ := r.json["permissions"].([]any)
	if len(perms) != 3 {
		t.Fatalf("permissions: %s", r.body)
	}
	if len(e.rt.Deployments()) != 0 {
		t.Fatal("reading the declaration started the module")
	}
	v, err := e.svc.Get(e.ctx, e.admin, "matter-clock")
	if err != nil || v.Portability == nil || v.Portability.ModuleID != "matter-clock" || v.Portability.ModuleVersion != "1.0.0" || len(v.Portability.Capabilities) != 1 {
		t.Fatalf("awaiting discovery: %+v %v", v.Portability, err)
	}
	if len(v.Permissions) != 3 {
		t.Fatalf("permissions: %+v", v.Permissions)
	}
	e.approveAll("matter-clock")
	in, err := e.svc.Installed(e.ctx, "matter-clock")
	if err != nil || in.Portability == nil || in.Portability.ModuleID != "matter-clock" || in.Portability.ModuleVersion != "1.0.0" {
		t.Fatalf("installed discovery: %+v %v", in, err)
	}
	if len(in.Approved) != 3 {
		t.Fatalf("approved scopes: %#v", in.Approved)
	}
	for scope := range in.Approved {
		switch scope {
		case "matters:read", "time:read", "events:read":
		default:
			t.Fatalf("declaration granted %s", scope)
		}
	}

	raw, err := matterclock.Archive(func(f map[string][]byte) {
		f[modules.PortabilityFile] = []byte(`{"module_id":"matter-clock","module_version":"1.0.0","capabilities":true}`)
	})
	if err != nil {
		t.Fatal(err)
	}
	bad, err := matterclock.SignFile(e.priv, raw)
	if err != nil {
		t.Fatal(err)
	}
	refused := e.do("POST", "/api/v1/modules", bad, e.as("admin")...)
	if refused.code < http.StatusBadRequest || !strings.Contains(refused.body, "not valid") {
		t.Fatalf("malformed declaration installed: %d %s", refused.code, refused.body)
	}
}
