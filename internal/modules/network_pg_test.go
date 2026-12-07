package modules_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/db"
	"github.com/CharitonMedia/togavsu/internal/modules"
	"github.com/CharitonMedia/togavsu/internal/testkit"
)

const clockNetwork = "network:\n  - host: api.example.com\n    reason: Sync invoices."

func setNetwork(f map[string][]byte, network string) {
	f[modules.ManifestFile] = []byte(strings.Replace(string(f[modules.ManifestFile]), "network: []", network, 1))
}
func TestPGNetworkApprovalUpdateAndRollback(t *testing.T) {
	e := newEnv(t)
	raw := e.build(func(f map[string][]byte) { setNetwork(f, clockNetwork) })
	if r := e.do("POST", "/api/v1/modules", raw, e.as("admin")...); r.code != 202 {
		t.Fatal(r.body)
	}
	if r := e.approveAll("matter-clock"); r.code != 200 {
		t.Fatal(r.body)
	}
	assertNetwork := func(version string, count int) {
		t.Helper()
		in, err := e.svc.Installed(e.ctx, "matter-clock")
		if err != nil {
			t.Fatal(err)
		}
		if in.Version != version || len(in.ApprovedNetwork) != count {
			t.Fatalf("installed: %+v", in)
		}
		view, err := e.svc.Get(e.ctx, e.admin, "matter-clock")
		if err != nil || !view.Enabled || e.rt.Last("matter-clock").Version != version {
			t.Fatalf("running version: %+v %v", view, err)
		}
		res, err := http.Get(e.rt.BaseURL("matter-clock"))
		if err != nil {
			t.Fatalf("old module runtime stopped: %v", err)
		}
		res.Body.Close()
		for scope := range in.Approved {
			if strings.HasPrefix(scope, "network:") {
				t.Fatal("network became an API scope")
			}
		}
	}
	assertNetwork("1.0.0", 1)
	if e.rt.Last("matter-clock").Egress != "proxy" {
		t.Fatal("scoped module has direct egress")
	}
	candidate := func(fail bool) []byte {
		return e.build(func(f map[string][]byte) {
			withVersion(f, "1.1.0")
			setNetwork(f, clockNetwork+"\n  - host: second.example.com\n    reason: Sign in.")
			if fail {
				f["migrations/0002_failing.sql"] = []byte("CREATE TABLE half_done (id TEXT PRIMARY KEY);\nCREATE INDEX missing_idx ON no_such_table (id);")
			}
		})
	}
	for _, fail := range []bool{true, false} {
		r := e.do("POST", "/api/v1/modules/matter-clock/update", candidate(fail), e.as("admin")...)
		if r.code != 202 || r.json["outcome"] != "awaiting_approval" {
			t.Fatalf("candidate: %s", r.body)
		}
		assertNetwork("1.0.0", 1)
		r = e.approveAll("matter-clock")
		if r.code != 200 {
			t.Fatal(r.body)
		}
		if fail {
			assertNetwork("1.0.0", 1)
		} else {
			assertNetwork("1.1.0", 2)
		}
	}
	// A required wildcard is a new approval, even for a previously scoped module.
	wildcard := e.build(func(f map[string][]byte) {
		withVersion(f, "1.2.0")
		setNetwork(f, "network:\n  - host: \"*\"\n    reason: Connect to your mail server.")
	})
	r := e.do("POST", "/api/v1/modules/matter-clock/update", wildcard, e.as("admin")...)
	if r.json["outcome"] != "awaiting_approval" {
		t.Fatal(r.body)
	}
	r = e.do("POST", "/api/v1/modules/matter-clock/permissions", map[string]any{"decisions": []modules.Decision{{Scope: "network:*:0", Decision: "decline"}}}, e.as("admin")...)
	if r.json["code"] != modules.CodeDeclined {
		t.Fatal(r.body)
	}
	assertNetwork("1.1.0", 2)
	r = e.do("POST", "/api/v1/modules/matter-clock/update", wildcard, e.as("admin")...)
	if r.code != 202 {
		t.Fatal(r.body)
	}
	r = e.approveAll("matter-clock")
	if r.code != 200 {
		t.Fatal(r.body)
	}
	if e.rt.Last("matter-clock").Egress != "proxy" {
		t.Fatal("approved wildcard must use the public internet proxy")
	}
}

func TestPGOptionalNetworkDecline(t *testing.T) {
	e := newEnv(t)
	raw := e.build(func(f map[string][]byte) { setNetwork(f, clockNetwork+"\n    required: false") })
	if r := e.do("POST", "/api/v1/modules", raw, e.as("admin")...); r.code != 202 {
		t.Fatal(r.body)
	}
	v, err := e.svc.Get(e.ctx, e.admin, "matter-clock")
	if err != nil {
		t.Fatal(err)
	}
	var ds []modules.Decision
	for _, p := range v.Permissions {
		decision := "approve"
		if p.Network != nil {
			decision = "decline"
		}
		ds = append(ds, modules.Decision{Scope: p.Scope, Decision: decision})
	}
	if _, err = e.svc.DecidePermissions(e.ctx, e.admin, "matter-clock", ds); err != nil {
		t.Fatal(err)
	}
	in, err := e.svc.Installed(e.ctx, "matter-clock")
	if err != nil || len(in.ApprovedNetwork) != 0 || e.rt.Last("matter-clock").Egress != "proxy" {
		t.Fatalf("optional approval: %+v %v", in, err)
	}
}

func TestPGNetworkMigrationBackfill(t *testing.T) {
	dsn := testkit.NewDatabase(t, "net", "network-migration")
	pool, err := db.OpenPostgres(dsn, "")
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	base, err := db.Embedded()
	if err != nil {
		t.Fatal(err)
	}
	mods, err := modules.Migrations()
	if err != nil {
		t.Fatal(err)
	}
	var before, after []db.Migration
	before = append(before, base...)
	for _, m := range mods {
		if m.Version < 1900 {
			before = append(before, m)
		} else {
			after = append(after, m)
		}
	}
	ctx := context.Background()
	if err = db.Apply(ctx, pool, db.ApplySpec{Owner: db.CoreOwner, Schema: "core", Dialect: "postgres", Migrations: before}); err != nil {
		t.Fatal(err)
	}
	m, err := modules.ParseManifest(sampleManifest(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		id      string
		network []modules.NetworkEntry
		want    string
	}{
		{"legacy", nil, "network:*:0"}, {"none", []modules.NetworkEntry{}, ""}, {"scoped", []modules.NetworkEntry{{Host: "api.example.com", Reason: "Sync."}}, "network:api.example.com:443"},
	} {
		m.ID = tc.id
		m.Network = tc.network
		raw, _ := json.Marshal(m)
		// Reproduce a pre-change stored manifest with no network key.
		if tc.id == "legacy" {
			var obj map[string]any
			json.Unmarshal(raw, &obj)
			delete(obj, "network")
			raw, _ = json.Marshal(obj)
		}
		_, err = pool.ExecContext(ctx, `INSERT INTO core.module_packages (id,created_at,updated_at,created_by,module_id,version,digest,key_id,manifest,archive) VALUES ($1,1,1,'admin',$1,'1.0.0','','',$2,'')`, tc.id, string(raw))
		if err != nil {
			t.Fatal(err)
		}
		_, err = pool.ExecContext(ctx, `INSERT INTO core.modules (id,created_at,updated_at,created_by,name,version,status,enabled,source,package_id,pending_package_id,token_id,token_secret,webhook_secret,db_role,db_password,schema_state,last_error) VALUES ($1,1,1,'admin',$1,'1.0.0','installed',1,'local',$1,'','','','','','','none','')`, tc.id)
		if err != nil {
			t.Fatal(err)
		}
	}
	if err = db.Apply(ctx, pool, db.ApplySpec{Owner: db.CoreOwner, Schema: "core", Dialect: "postgres", Migrations: after}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		id, scope string
		count     int
	}{{"legacy", "network:*:0", 1}, {"none", "", 0}, {"scoped", "network:api.example.com:443", 1}} {
		var count int
		err = pool.QueryRowContext(ctx, `SELECT COUNT(*) FROM core.module_permissions WHERE module_id=$1 AND decision='approved'`, tc.id).Scan(&count)
		if err != nil || count != tc.count {
			t.Fatalf("%s count %d err %v", tc.id, count, err)
		}
		if count > 0 {
			var scope string
			pool.QueryRowContext(ctx, `SELECT scope FROM core.module_permissions WHERE module_id=$1`, tc.id).Scan(&scope)
			if scope != tc.scope {
				t.Fatalf("%s scope %s", tc.id, scope)
			}
		}
	}
}

// Mail entries use the same install/update/rollback transactions as fixed hosts.
func TestPGMailNetworkApprovalUpdateAndRollback(t *testing.T) {
	e := newEnv(t)
	build := func(version string, port int, fail bool) []byte {
		return e.build(func(f map[string][]byte) {
			withVersion(f, version)
			setNetwork(f, "network:\n  - host_setting: mail_host\n    port: "+strconv.Itoa(port)+"\n    reason: Read firm mail.")
			f[modules.ManifestFile] = []byte(strings.Replace(string(f[modules.ManifestFile]), "settings:", "settings:\n  - key: mail_host\n    label: Firm mail host\n    type: string", 1))
			if fail {
				f["migrations/0002_failing.sql"] = []byte("CREATE INDEX missing_idx ON no_such_table (id);")
			}
		})
	}
	if r := e.do("POST", "/api/v1/modules", build("1.0.0", 993, false), e.as("admin")...); r.code != 202 {
		t.Fatal(r.body)
	}
	v, err := e.svc.Get(e.ctx, e.admin, "matter-clock")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, p := range v.Permissions {
		if p.Scope == "network-setting:mail_host:993" {
			found = true
			if p.Network == nil || !strings.Contains(p.NetworkLabel, "Firm mail host") {
				t.Fatalf("permission: %+v", p)
			}
		}
	}
	if !found {
		t.Fatal("missing setting scope")
	}
	if r := e.approveAll("matter-clock"); r.code != 200 {
		t.Fatal(r.body)
	}
	for _, fail := range []bool{true, false} {
		if r := e.do("POST", "/api/v1/modules/matter-clock/update", build("1.1.0", 587, fail), e.as("admin")...); r.code != 202 {
			t.Fatal(r.body)
		}
		if r := e.approveAll("matter-clock"); r.code != 200 {
			t.Fatal(r.body)
		}
		in, err := e.svc.Installed(e.ctx, "matter-clock")
		if err != nil {
			t.Fatal(err)
		}
		want := 587
		if fail {
			want = 993
		}
		if len(in.ApprovedNetwork) != 1 || in.ApprovedNetwork[0].Port != want {
			t.Fatalf("network: %+v", in.ApprovedNetwork)
		}
		for scope := range in.Approved {
			if strings.HasPrefix(scope, "network-setting:") {
				t.Fatal("network became token scope")
			}
		}
	}
}
