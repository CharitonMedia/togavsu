package core

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"net/http"
	"net/url"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/modules"
	"github.com/CharitonMedia/togavsu/internal/practice"
)

// F-00: all public wall writers authorize against the current membership. No wall keeps
// out a signed-in admin, so any admin, on the wall or not, may change it, directly or
// through a module acting for them; a module token acting for no one stays outside.
func TestMatterWallWriters(t *testing.T) {
	x := newExt(t)
	inside, insideID := enrollUser(t, x.app, x.srv.URL, x.admin, "Wall Admin", "wall-admin@firm.example", domain.RoleAdmin)
	clientUser, _ := enrollUser(t, x.app, x.srv.URL, x.admin, "Wall Client", "wall-client@firm.example", domain.RoleClient)
	staffID := str(t, x.staff.must(http.StatusOK, "GET", "/api/v1/me", nil).json, "id")
	x.trustKey("Wall test key", x.priv.Public().(ed25519.PublicKey))
	pkg := x.build(func(f map[string][]byte) {
		f[modules.ManifestFile] = bytes.Replace(f[modules.ManifestFile], []byte("  - scope: matters:read\n"), []byte("  - scope: matters:write\n    reason: Maintain matter walls for administrators.\n  - scope: matters:read\n"), 1)
	})
	if _, problem := x.tabForm(x.admin, "install", nil, pkg); problem != "" {
		t.Fatal(problem)
	}
	x.approveOnTab("matter-clock")
	bot := newClient(t, x.srv.URL)
	bot.bearer = x.rt.Last("matter-clock").Secrets["togavsu_api_token"]
	contextToken := func(c *client) string {
		return str(t, c.must(http.StatusCreated, "POST", "/api/v1/modules/matter-clock/context-tokens", map[string]any{}).json, "token")
	}
	outsideToken, insideToken := contextToken(x.admin), contextToken(inside)
	body := func(ids ...string) map[string]any { return map[string]any{"user_ids": append([]string{}, ids...)} }
	wall := func(t *testing.T, matter string, ids ...string) {
		t.Helper()
		rows, err := x.app.Pool.Query(`SELECT body::jsonb->>'UserID' FROM practice_records WHERE kind = 'wall' AND body::jsonb->>'MatterID' = $1 ORDER BY body::jsonb->>'UserID'`, matter)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		got := []string{}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				t.Fatal(err)
			}
			got = append(got, id)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		want := append([]string{}, ids...)
		sort.Strings(want)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("wall: got %v, want %v", got, want)
		}
		// Check that no extra stored membership rows remain.
		if n := x.count(`SELECT count(*) FROM practice_records WHERE kind = 'wall' AND body::jsonb->>'MatterID' = $1`, matter); n != len(want) {
			t.Fatalf("stored wall has %d rows, want %d", n, len(want))
		}
	}
	// CORE-01 separately audits every module request as service_call, including denials.
	// No record-change audit, event or practice row may be added by a denied write.
	counts := func() [3]int {
		return [3]int{x.count(`SELECT count(*) FROM audit_log WHERE entity <> 'service_call'`), x.count(`SELECT count(*) FROM events`), x.count(`SELECT count(*) FROM practice_records`)}
	}
	for _, transport := range []string{"REST", "MCP", "module REST", "module MCP"} {
		t.Run(transport, func(t *testing.T) {
			matter, _ := x.matter("Synthetic wall "+transport, "", nil)
			path := "/api/v1/matters/" + matter + "/wall"
			// Any administrator can place the first wall, including one that excludes them,
			// and still reads it afterwards.
			x.admin.must(http.StatusOK, "PUT", path, body(string(insideID)))
			wall(t, matter, string(insideID))
			x.admin.must(http.StatusOK, "GET", path, nil)
			call := func(c *client, token string, ids ...string) resp {
				if strings.Contains(transport, "MCP") {
					args := map[string]any{"path": map[string]string{"matter_id": matter}, "body": body(ids...)}
					if token != "" {
						args["context_token"] = token
					}
					r := mcpCall(c, "putMatterWall", args)
					if r.code != http.StatusOK {
						t.Fatalf("MCP HTTP: %d %s", r.code, r.body)
					}
					result, ok := r.json["result"].(map[string]any)
					if !ok {
						t.Fatalf("MCP result: %s", r.body)
					}
					if result["isError"] == true {
						problem, _ := result["structuredContent"].(map[string]any)
						if problem["code"] != "not_found" {
							t.Fatalf("MCP problem: %s", r.body)
						}
						r.code = http.StatusNotFound
					}
					return r
				}
				return c.do("PUT", path, body(ids...), modules.ContextHeader, token)
			}
			outside, onWall := x.admin, inside
			outToken, onToken := "", ""
			if strings.HasPrefix(transport, "module") {
				outside, onWall, outToken, onToken = bot, bot, outsideToken, insideToken
			}
			if strings.HasPrefix(transport, "module") {
				// The module acting for no one is outside the wall and changes nothing.
				before := counts()
				if r := bot.do("PUT", path, body(x.adminID)); r.code != http.StatusNotFound && r.code != http.StatusForbidden {
					t.Errorf("module write for no one: %d %s", r.code, r.body)
				}
				if got := counts(); got != before {
					t.Errorf("denial changed counts: %v -> %v", before, got)
				}
				wall(t, matter, string(insideID))
			}
			// The admin off the wall replaces it.
			if r := call(outside, outToken, string(insideID), x.adminID); r.code != http.StatusOK {
				t.Fatalf("off-wall admin replace: %d %s", r.code, r.body)
			}
			wall(t, matter, string(insideID), x.adminID)
			if r := call(onWall, onToken, string(insideID)); r.code != http.StatusOK {
				t.Fatalf("replace: %d %s", r.code, r.body)
			}
			wall(t, matter, string(insideID))
			inside.must(http.StatusOK, "GET", path, nil)
			if r := call(onWall, onToken); r.code != http.StatusOK {
				t.Fatalf("clear: %d %s", r.code, r.body)
			}
			wall(t, matter)
			x.admin.must(http.StatusOK, "GET", path, nil)
		})
	}
	t.Run("account forms", func(t *testing.T) {
		matter, _ := x.matter("Synthetic account wall", "", nil)
		path := "/api/v1/matters/" + matter + "/wall"
		x.admin.must(http.StatusOK, "PUT", path, body(string(insideID)))
		add := "/admin/users/" + staffID + "/walls"
		remove := add + "/" + matter + "/remove"
		post := func(c *client, path string, denied bool) {
			t.Helper()
			r := c.do("POST", path, url.Values{"matter_id": {matter}, "csrf": {c.csrf}})
			u, err := url.Parse(r.loc)
			if err != nil {
				t.Fatal(err)
			}
			if r.code != http.StatusSeeOther || (u.Query().Get("error") != "") != denied {
				t.Fatalf("wall form: %d %s %s", r.code, r.loc, r.body)
			}
			if denied && u.Query().Get("error") != domain.NotFound("matter").Message {
				t.Fatalf("wrong denial: %s", r.loc)
			}
		}
		// The admin off the wall may add and remove through the account forms.
		post(x.admin, add, false)
		wall(t, matter, string(insideID), staffID)
		post(x.admin, remove, false)
		wall(t, matter, string(insideID))
		post(inside, add, false)
		wall(t, matter, string(insideID), staffID)
		post(inside, remove, false)
		wall(t, matter, string(insideID))
		// The account form still refuses to open a matter by removing its last member.
		r := inside.do("POST", "/admin/users/"+string(insideID)+"/walls/"+matter+"/remove", url.Values{"csrf": {inside.csrf}})
		if r.code != http.StatusSeeOther || !strings.Contains(r.loc, "error=") {
			t.Fatalf("last member: %d %s", r.code, r.loc)
		}
		wall(t, matter, string(insideID))
	})
	t.Run("roles", func(t *testing.T) {
		matter, _ := x.matter("Synthetic role wall", "", nil)
		path := "/api/v1/matters/" + matter + "/wall"
		for _, c := range []*client{x.staff, clientUser} {
			before := counts()
			if r := c.do("PUT", path, body(x.adminID)); r.code != http.StatusForbidden {
				t.Fatalf("role: %d %s", r.code, r.body)
			}
			if got := counts(); got != before {
				t.Fatalf("role denial changed counts: %v -> %v", before, got)
			}
			wall(t, matter)
		}
	})
}

// Pause immediately before entering the durable unit. On the old account path,
// the form has already read membership here; its later replacement is stale.
type queuedWallStore struct {
	*practice.Durable
	once             sync.Once
	arrived, proceed chan struct{}
}

func (s *queuedWallStore) Begin(ctx context.Context) (context.Context, func(error) error) {
	s.once.Do(func() { close(s.arrived); <-s.proceed })
	return s.Durable.Begin(ctx)
}

func TestMatterWallAccountConcurrentChange(t *testing.T) {
	f := newFin(t)
	inside, id := enrollUser(t, f.app, f.srv.URL, f.admin, "Second Admin", "second-wall@firm.example", domain.RoleAdmin)
	staffID := str(t, f.staff.must(http.StatusOK, "GET", "/api/v1/me", nil).json, "id")
	for _, mode := range []string{"add after change", "remove after change", "preserve member"} {
		t.Run(mode, func(t *testing.T) {
			matter, _ := f.matter("Concurrent wall "+mode, "", nil)
			path := "/api/v1/matters/" + matter + "/wall"
			initial := []string{f.adminID, string(id)}
			if mode == "remove after change" {
				initial = append(initial, staffID)
			}
			f.admin.must(http.StatusOK, "PUT", path, map[string]any{"user_ids": initial})
			store := &queuedWallStore{Durable: f.app.Store, arrived: make(chan struct{}), proceed: make(chan struct{})}
			f.app.UI.Accounts.WallSvc = practice.NewWithKey(store, f.app.Settings, testKey)
			defer func() { f.app.UI.Accounts.WallSvc = f.app.Practice }()
			var releaseOnce sync.Once
			release := func() { releaseOnce.Do(func() { close(store.proceed) }) }
			defer release()
			form := "/admin/users/" + staffID + "/walls"
			if mode == "remove after change" {
				form += "/" + matter + "/remove"
			}
			finished := make(chan resp, 1)
			go func() { finished <- inside.do("POST", form, url.Values{"matter_id": {matter}, "csrf": {inside.csrf}}) }()
			<-store.arrived
			// Commit another writer while the form is paused, before its unit starts. The
			// second admin drops off the wall, but no wall keeps out a signed-in admin, so
			// the form still goes through, against the wall as it stands now.
			latest := []string{f.adminID}
			if mode == "preserve member" {
				latest = append(latest, string(id), f.attyID)
			}
			f.admin.must(http.StatusOK, "PUT", path, map[string]any{"user_ids": latest})
			beforeAudit := f.count(`SELECT count(*) FROM audit_log`)
			beforeEvents := f.count(`SELECT count(*) FROM events`)
			release()
			r := <-finished
			if r.code != http.StatusSeeOther {
				t.Fatalf("form: %d %s", r.code, r.body)
			}
			if mode != "remove after change" {
				latest = append(latest, staffID)
				if !strings.Contains(r.loc, "notice=") {
					t.Fatalf("add: %s", r.loc)
				}
				if f.count(`SELECT count(*) FROM audit_log`) == beforeAudit || f.count(`SELECT count(*) FROM events`) == beforeEvents {
					t.Error("the add wrote no audit or events")
				}
			}
			got := []string{}
			for _, w := range f.app.Store.Walls(domain.ID(matter)) {
				got = append(got, string(w.UserID))
			}
			sort.Strings(got)
			sort.Strings(latest)
			if !reflect.DeepEqual(got, latest) {
				t.Fatalf("concurrent wall: got %v, want %v", got, latest)
			}
		})
	}
}
