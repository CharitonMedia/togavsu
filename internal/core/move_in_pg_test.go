package core

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/calsync"
	"github.com/CharitonMedia/togavsu/internal/calsync/calfake"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/movein"
	"github.com/CharitonMedia/togavsu/internal/movein/madefirm"
)

// moveClient drives the page's own routes, as web/static/move-in.js does.
type moveTester struct {
	*client
	app *App
}

func (c moveTester) state() moveView {
	c.t.Helper()
	var v moveView
	if err := json.Unmarshal([]byte(c.must(http.StatusOK, "GET", moveInPath+"/state", nil).body), &v); err != nil {
		c.t.Fatal(err)
	}
	return v
}

func (c moveTester) do1(act string, more map[string]any) moveView {
	c.t.Helper()
	body := map[string]any{"act": act}
	for k, v := range more {
		body[k] = v
	}
	var v moveView
	if err := json.Unmarshal([]byte(c.must(http.StatusOK, "POST", moveInPath+"/do", body).body), &v); err != nil {
		c.t.Fatal(err)
	}
	return v
}

func (c moveTester) hand(files map[string][]byte) {
	c.t.Helper()
	for name, raw := range files {
		var f moveFile
		if err := json.Unmarshal([]byte(c.must(http.StatusOK, "POST", moveInPath+"/files", map[string]any{"name": name, "size": len(raw)}).body), &f); err != nil {
			c.t.Fatal(err)
		}
		for at := 0; at < len(raw); {
			end := min(at+1000, len(raw)) // pieces, so a list spans several
			r := c.kit().Raw("POST", fmt.Sprintf("%s/files/%s?at=%d", moveInPath, f.ID, at), raw[at:end], "X-CSRF-Token", c.csrf)
			if r.Code != http.StatusOK {
				c.t.Fatalf("send %s: %d %s", name, r.Code, r.Body)
			}
			at = end
		}
	}
}

// settle waits for the step that is going on.
func (c moveTester) settle() moveView {
	c.t.Helper()
	for range 1200 {
		v := c.state()
		if v.Job == nil {
			if v.Failed != "" {
				c.t.Fatalf("the step stopped: %s", v.Failed)
			}
			return v
		}
		time.Sleep(100 * time.Millisecond)
	}
	c.t.Fatal("the step never ended")
	return moveView{}
}

func moveFigures(t *testing.T, r *moveResult, want map[string]int64) {
	t.Helper()
	if r == nil {
		t.Fatal("no result")
	}
	if len(r.Wrong) > 0 {
		t.Errorf("read back wrong: %v", r.Wrong[:min(5, len(r.Wrong))])
	}
	seen := 0
	for _, l := range r.Lines {
		w, ok := want[l.ID]
		if !ok {
			continue
		}
		seen++
		if l.Old != w || l.New != w {
			t.Errorf("%s: old %d, here %d, want %d", l.Name, l.Old, l.New, w)
		}
	}
	if seen != len(want) {
		t.Errorf("%d of %d lines: %+v", seen, len(want), r.Lines)
	}
}

// A made-up firm moves in from three programs' exports, one of them with no headings:
// the practice copy first, then people and cases on one yes and money on another, then
// every record read back. A second try doubles nothing, and taking it out asks for the
// backup from before it.
func TestMoveIn(t *testing.T) {
	firm := madefirm.Make()
	for _, style := range madefirm.Styles {
		t.Run(style, func(t *testing.T) {
			outside := calfake.New()
			app, sup, _, admin, staff := backupsAdminApp(t, func(c *Config) {
				c.CalendarProviders = map[string]calsync.Connector{calsync.ProviderGoogle: outside.Connector()}
			})
			ctx := context.Background()
			// A linked outside calendar gets an ordinary date, and none of the old ones.
			acct := admin.must(http.StatusOK, "POST", "/api/v1/calendar/accounts", map[string]any{"provider": "google", "secret": googleKey, "delegated_admin": "admin@firm.example"})
			link := admin.must(http.StatusCreated, "POST", "/api/v1/calendar/links", map[string]any{"account_id": str(t, acct.json, "id"), "calendar_id": firmCalendar})
			admin.must(http.StatusOK, "POST", "/api/v1/calendar/links/"+str(t, link.json, "id")+"/sync", map[string]any{})
			admin.must(http.StatusCreated, "POST", "/api/v1/calendar-events", map[string]any{"title": "Lunch", "kind": "other", "starts_at": "2027-03-01T18:00:00Z", "ends_at": "2027-03-01T19:00:00Z"})
			if staff.do("GET", moveInPath+"/state", nil).code != http.StatusForbidden {
				t.Error("staff can see the move")
			}
			c := moveTester{admin, app}
			if r := admin.do("POST", moveInPath+"/do", map[string]any{"act": "ready"}); r.code != http.StatusConflict {
				t.Errorf("ready with no files: %d", r.code)
			}
			if err := EnsurePracticeDatabase(ctx, app.moveIn.dsn, app.moveIn.dsn); err != nil {
				t.Fatal(err)
			}
			c.hand(firm.Export(style))
			v := c.do1("ready", nil)
			for range 8 {
				if v = c.settle(); len(v.Questions) == 0 {
					break
				}
				if v.Practice != nil {
					t.Fatal("it practiced with questions still open")
				}
				for _, q := range v.Questions {
					a := firm.Answer(style, q)
					if a == "" {
						t.Fatalf("nobody is ready for %s %q", q.ID, q.Text)
					}
					if v = c.do1("answer", map[string]any{"id": q.ID, "value": a}); v.Job != nil {
						break
					}
				}
			}
			v = c.settle()
			w := firm.Want()
			people := map[string]int64{"people": int64(w.People), "cases": int64(w.Cases), "docs": int64(w.Docs), "events": int64(w.Events)}
			money := map[string]int64{"trust": w.Trust, "owed": w.Owed, "time": w.Unbilled}
			both := map[string]int64{}
			for k, n := range people {
				both[k] = n
			}
			for k, n := range money {
				both[k] = n
			}
			moveFigures(t, v.Practice, both)
			if v.Stage != "people" {
				t.Fatalf("stage %q after the practice run", v.Stage)
			}
			if n := len(c.list("/api/v1/matters")); n != 0 {
				t.Fatalf("the practice run put %d cases in the real Togavsu", n)
			}
			if r := admin.do("POST", moveInPath+"/do", map[string]any{"act": "money"}); r.code != http.StatusConflict {
				t.Errorf("money before people: %d", r.code)
			}

			c.do1("people", nil)
			v = c.settle()
			moveFigures(t, v.People, people)
			if v.Stage != "money" || !v.Backup {
				t.Fatalf("stage %q, backup %v", v.Stage, v.Backup)
			}
			if n := len(c.list("/api/v1/trust-ledger")); n != 0 {
				t.Fatalf("%d trust entries before anyone said yes to money", n)
			}
			if r := admin.do("POST", moveInPath+"/do", map[string]any{"act": "money"}); r.code != http.StatusConflict {
				t.Errorf("money with no bank: %d %s", r.code, r.body)
			}
			c.do1("bank", map[string]any{"bank": map[string]any{"bank": "First Bank of Edina", "name": "IOLTA", "last_four": "4321", "as_of": "2026-12-31"}})
			c.do1("money", nil)
			v = c.settle()
			moveFigures(t, v.Money, money)
			if v.Stage != "done" || !v.Same {
				t.Fatalf("stage %q, same %v, %+v %+v", v.Stage, v.Same, v.People, v.Money)
			}
			if got := outside.Events(firmCalendar); len(got) != 1 {
				t.Errorf("the outside calendar has %d dates, want only the ordinary one", len(got))
			}
			if n, err := app.DocTender.Sweep(ctx); n != 0 || err != nil {
				t.Errorf("Doc Tender's nightly check took %d old documents: %v", n, err)
			}
			var jobs int
			if err := app.Pool.QueryRowContext(ctx, "SELECT count(*) FROM core.doc_tender_jobs").Scan(&jobs); err != nil || jobs != 0 {
				t.Errorf("%d old documents wait for an AI to read them: %v", jobs, err)
			}
			if got := len(c.list("/api/v1/matters")); got != w.Cases {
				t.Errorf("%d cases, want %d", got, w.Cases)
			}
			var held int64
			for _, e := range c.list("/api/v1/trust-ledger") {
				held += toInt64(e["amount_cents"])
			}
			if held != w.Trust {
				t.Errorf("trust ledger holds %d, want %d", held, w.Trust)
			}

			// Every op again, as after a lost answer: the same ids, nothing new.
			st := app.moveIn.st
			p := domain.Principal{UserID: domain.ID(st.By), Roles: []domain.Role{domain.RoleAdmin}, Source: domain.SourceUI}
			again := &moveTarget{app: app, p: p, run: st.Run, ids: map[string]string{}, sums: map[string]string{},
				open: func(path string) (io.ReadCloser, error) { return app.moveIn.read.open[path]() }}
			ops, err := again.moneyOps(ctx, &app.moveIn.read.found.Plan, st.Bank)
			if err != nil {
				t.Fatal(err)
			}
			if err := again.openLog(filepath.Join(app.moveIn.dir, "loads")); err != nil {
				t.Fatal(err)
			}
			defer again.log.Close()
			at := slices.IndexFunc(ops, func(o moveOp) bool { return o.adds == "trust" })
			id, err := again.make(ctx, ops[at])
			if err != nil || id != again.id(ops[at].key) {
				t.Errorf("the same deposit again: %s, want %s: %v", id, again.id(ops[at].key), err)
			}

			// A document that was stored but never written down is found, not stored twice.
			docs, err := again.peopleOps(ctx, &app.moveIn.read.found.Plan)
			if err != nil {
				t.Fatal(err)
			}
			doc := docs[slices.IndexFunc(docs, func(o moveOp) bool { return o.doc != nil })]
			was := again.id(doc.key)
			delete(again.ids, moveKey(doc.key))
			if id, err = again.make(ctx, doc); err != nil || id != was {
				t.Errorf("the same document again: %s, want %s: %v", id, was, err)
			}

			// What came in later is counted before it is taken out.
			c.must(http.StatusCreated, "POST", "/api/v1/contacts", map[string]any{"kind": "person", "given_name": "Late", "family_name": "Arrival"})
			if v = c.state(); v.Since["contacts"] != 1 || len(v.Since) != 1 {
				t.Errorf("added since: %v", v.Since)
			}
			if r := admin.do("GET", moveInPath+"/report", nil); r.code != http.StatusOK || !strings.Contains(r.body, movein.Dollars(w.Trust)) {
				t.Errorf("report: %d %s", r.code, r.body)
			}
			c.do1("out", map[string]any{"passphrase": "wrong"})
			for range 100 {
				if v = c.state(); v.Job == nil {
					break
				}
				time.Sleep(50 * time.Millisecond)
			}
			if !strings.Contains(v.Failed, "passphrase") {
				t.Errorf("a wrong passphrase: %q", v.Failed)
			}
			_ = sup
			// The restore puts back a database from before the load, which has no record of it.
			if err := app.Settings.PutMoveIn(ctx, "", p); err != nil {
				t.Fatal(err)
			}
			app.moveIn.st = nil
			if v = c.state(); v.Stage != "people" || v.People != nil || v.Money != nil || len(v.Files) == 0 {
				t.Errorf("after a restore: stage %q people %v money %v", v.Stage, v.People, v.Money)
			}
		})
	}
}

// list is every row of a collection.
func (c moveTester) list(path string) []map[string]any {
	c.t.Helper()
	var out []map[string]any
	for cursor := ""; ; {
		q := url.Values{"limit": {"100"}}
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		var got struct {
			Data []map[string]any `json:"data"`
			Page struct {
				Next string `json:"next_cursor"`
			} `json:"page"`
		}
		if err := json.Unmarshal([]byte(c.must(http.StatusOK, "GET", path+"?"+q.Encode(), nil).body), &got); err != nil {
			c.t.Fatal(err)
		}
		out = append(out, got.Data...)
		if cursor = got.Page.Next; cursor == "" {
			return out
		}
	}
}
