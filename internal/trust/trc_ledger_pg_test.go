package trust

import (
	"bytes"
	"encoding/json"
	"log"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/html"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// details reads the trust_ledger_details row for a ledger id. ok is false when there is
// none, as for an entry made before the table existed.
func (e *env) details(ledger domain.ID) (check, effective string, ok bool) {
	e.t.Helper()
	err := e.db.QueryRowContext(e.ctx, `SELECT check_number, effective_on FROM trust_ledger_details WHERE ledger_id = $1`, string(ledger)).Scan(&check, &effective)
	if err != nil {
		return "", "", false
	}
	return check, effective, true
}

// TRC-01: a new trust withdrawal or refund by check without a check number is refused and
// stores nothing; with one, the details row is written with the ledger row. A check
// deposit may carry a number, other methods can't, and effective_on defaults to today in
// the firm's time zone or takes the date given.
func TestPGTRC01CheckNumberRules(t *testing.T) {
	e := newEnv(t)
	// 23:30 Chicago on Nov 30 is Dec 1 in UTC: the default date is the firm's day.
	at := time.Date(2026, 12, 1, 5, 30, 0, 0, time.UTC)
	e.svc.now = func() time.Time { return at }
	if _, err := e.reg.Set(e.ctx, "firm.time_zone", "America/Chicago", e.admin); err != nil {
		t.Fatal(err)
	}
	e.post(e.staff, e.in(TypeDeposit, 500_00))

	for _, typ := range []string{TypeWithdrawal, TypeRefund} {
		in := e.in(typ, 10_00)
		in.CheckNumber = "   "
		ledger, details := e.count("trust_ledger"), e.count("trust_ledger_details")
		_, err := e.svc.Post(e.ctx, e.attorney, in, "")
		api, ok := err.(*domain.APIError)
		if !ok || api.Code != domain.CodeValidation || api.Field != "check_number" || !strings.Contains(api.Message, "Type the check number") {
			t.Fatalf("%s by check with no number: %v", typ, err)
		}
		if e.count("trust_ledger") != ledger || e.count("trust_ledger_details") != details {
			t.Fatalf("%s refused but stored a row", typ)
		}
	}

	// With a number: both rows, the number trimmed, today's date in Chicago.
	in := e.in(TypeWithdrawal, 25_00)
	in.CheckNumber = " 1042 "
	wd := e.post(e.attorney, in)
	if wd.Entry.CheckNumber != "1042" || wd.Entry.EffectiveOn != "2026-11-30" {
		t.Fatalf("posted entry details %q %q", wd.Entry.CheckNumber, wd.Entry.EffectiveOn)
	}
	if check, eff, ok := e.details(wd.Entry.ID); !ok || check != "1042" || eff != "2026-11-30" {
		t.Fatalf("details row %q %q %v", check, eff, ok)
	}

	// A refund by check with a number and its own date.
	in = e.in(TypeRefund, 5_00)
	in.CheckNumber, in.EffectiveOn = "1043", "2026-11-28"
	ref := e.post(e.attorney, in)
	if check, eff, ok := e.details(ref.Entry.ID); !ok || check != "1043" || eff != "2026-11-28" {
		t.Fatalf("refund details %q %q %v", check, eff, ok)
	}

	// A check deposit may carry a number, or not.
	dep := e.in(TypeDeposit, 1_00)
	dep.CheckNumber = "77"
	if r := e.post(e.staff, dep); r.Entry.CheckNumber != "77" {
		t.Fatalf("deposit check number %q", r.Entry.CheckNumber)
	}
	plain := e.post(e.staff, e.in(TypeDeposit, 1_00))
	if check, eff, ok := e.details(plain.Entry.ID); !ok || check != "" || eff != "2026-11-30" {
		t.Fatalf("deposit without number %q %q %v", check, eff, ok)
	}

	// Other methods: no number needed, and one given is refused.
	ach := e.in(TypeWithdrawal, 1_00)
	ach.Method, ach.CheckNumber = "ach", ""
	e.post(e.attorney, ach)
	ach.CheckNumber = "1044"
	if _, err := e.svc.Post(e.ctx, e.attorney, ach, ""); code(err) != domain.CodeValidation || !strings.Contains(err.Error(), "only on an entry paid by check") {
		t.Fatalf("ach with a check number: %v", err)
	}

	// A bad date is refused with the format to use.
	bad := e.in(TypeDeposit, 1_00)
	bad.EffectiveOn = "11/30/2026"
	if _, err := e.svc.Post(e.ctx, e.staff, bad, ""); code(err) != domain.CodeValidation || !strings.Contains(err.Error(), "YYYY-MM-DD") {
		t.Fatalf("bad effective_on: %v", err)
	}

	// Every ledger row made here has exactly one details row.
	var missing int
	if err := e.db.QueryRowContext(e.ctx, `SELECT COUNT(*) FROM trust_ledger l LEFT JOIN trust_ledger_details d ON d.ledger_id = l.id WHERE d.ledger_id IS NULL`).Scan(&missing); err != nil || missing != 0 {
		t.Fatalf("ledger rows without details: %d %v", missing, err)
	}

	// A reversal carries the original's check number and today's date.
	rev, err := e.svc.Reverse(e.ctx, e.attorney, wd.Entry.ID, ReverseInput{Reason: "check voided"}, "")
	if err != nil {
		t.Fatal(err)
	}
	if check, eff, ok := e.details(rev.Entry.ID); !ok || check != "1042" || eff != "2026-11-30" {
		t.Fatalf("reversal details %q %q %v", check, eff, ok)
	}
	got, err := e.svc.Entry(e.ctx, e.admin, rev.Entry.ID)
	if err != nil || got.CheckNumber != "1042" || got.EffectiveOn != "2026-11-30" {
		t.Fatalf("read reversal %+v %v", got, err)
	}
}

// TRC-01: the details row commits or rolls back with its ledger row. A bulk post whose
// second item fails inside the transaction (an inactive account) leaves neither the
// first item's ledger row nor its details row.
func TestPGTRC01DetailsSameTransaction(t *testing.T) {
	e := newEnv(t)
	off, err := e.svc.CreateAccount(e.ctx, e.admin, AccountInput{Bank: "Synthetic Bank", Name: "Closed IOLTA", IOLTA: true, LastFour: "9090"}, "")
	if err != nil {
		t.Fatal(err)
	}
	no := false
	if _, err := e.svc.UpdateAccount(e.ctx, e.admin, off.ID, AccountPatch{Active: &no}); err != nil {
		t.Fatal(err)
	}
	first := e.in(TypeDeposit, 10_00)
	first.CheckNumber = "501"
	second := e.in(TypeDeposit, 10_00)
	second.TrustAccountID = off.ID
	ledger, details := e.count("trust_ledger"), e.count("trust_ledger_details")
	if _, err := e.svc.PostBulk(e.ctx, e.staff, []PostInput{first, second}, ""); err == nil {
		t.Fatal("bulk with an inactive account posted")
	}
	if e.count("trust_ledger") != ledger || e.count("trust_ledger_details") != details {
		t.Fatal("a rolled-back post left a ledger or details row")
	}
	res, err := e.svc.PostBulk(e.ctx, e.staff, []PostInput{first, first}, "")
	if err != nil || len(res) != 2 {
		t.Fatal(res, err)
	}
	if e.count("trust_ledger") != ledger+2 || e.count("trust_ledger_details") != details+2 {
		t.Fatal("bulk post did not write one details row per entry")
	}
}

// TRC-01: the application role can't update, delete or truncate a details row, as with
// the ledger itself. ledgerseal.Tables lists the table, so a sealed install hands it to
// the ledger owner (internal/core's seal test covers every sealed table); this
// unsealed database relies on InstallPrivileges.
func TestPGTRC01DetailsAppendOnly(t *testing.T) {
	e := newEnv(t)
	in := e.in(TypeWithdrawal, 1_00)
	r := e.post(e.attorney, in)
	for _, stmt := range []string{
		`UPDATE trust_ledger_details SET check_number = '9999'`,
		`UPDATE trust_ledger_details SET effective_on = '2001-01-01'`,
		`DELETE FROM trust_ledger_details`,
		`TRUNCATE trust_ledger_details`,
	} {
		if _, err := e.db.ExecContext(e.ctx, stmt); err == nil {
			t.Fatalf("application role ran %s", stmt)
		}
	}
	if check, _, ok := e.details(r.Entry.ID); !ok || check != "1001" {
		t.Fatalf("details row changed: %q %v", check, ok)
	}
	// A second details row for the same entry is refused (ledger_id unique).
	if _, err := e.db.ExecContext(e.ctx, `INSERT INTO trust_ledger_details (id, created_at, created_by, ledger_id, check_number, effective_on) VALUES ($1, 1, $2, $3, '1', '2026-01-01')`,
		string(mustID(t)), string(e.admin.UserID), string(r.Entry.ID)); err == nil {
		t.Fatal("a second details row for one entry was accepted")
	}
	// InstallPrivileges is safe to run again.
	if err := InstallPrivileges(e.ctx, e.db); err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.ExecContext(e.ctx, `UPDATE trust_ledger_details SET check_number = '9999'`); err == nil {
		t.Fatal("update allowed after a second InstallPrivileges")
	}
}

// TRC-01: an entry made before this update has no details row and keeps working: it
// reads, lists, shows on the ledger page and in the exports, and reverses. Its row is
// not changed and none is added for it.
func TestPGTRC01EntriesBeforeDetails(t *testing.T) {
	e := newEnv(t)
	old := mustID(t)
	created := time.Date(2026, 1, 15, 15, 0, 0, 0, time.UTC).UnixMicro()
	if _, err := e.db.ExecContext(e.ctx, `INSERT INTO trust_ledger (id, created_at, updated_at, created_by, trust_account_id, client_id, matter_id, entry_type, amount_cents, method, description)
		VALUES ($1,$2,$2,$3,$4,$5,$6,'deposit',300000,'check','Retainer before check details')`,
		string(old), created, string(e.staff.UserID), string(e.account), string(e.clientID), string(e.matter.ID)); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.RebuildBalances(e.ctx); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := e.details(old); ok {
		t.Fatal("an older entry has a details row")
	}
	got, err := e.svc.Entry(e.ctx, e.staff, old)
	if err != nil || got.CheckNumber != "" || got.EffectiveOn != "" || got.AmountCents != 300000 {
		t.Fatalf("read older entry %+v %v", got, err)
	}
	srv := e.server(t)
	admin := e.as(t, srv, "admin")
	code, body, _ := admin.do("GET", "/api/v1/trust-ledger/"+string(old), nil)
	if code != http.StatusOK || strings.Contains(string(body), "check_number") || strings.Contains(string(body), "effective_on") {
		t.Fatalf("API older entry %d %s", code, body)
	}
	if code, body, _ := admin.do("GET", "/trust/ledger", nil); code != http.StatusOK || !strings.Contains(string(body), "Retainer before check details") {
		t.Fatalf("ledger page %d %s", code, body)
	}
	q := url.Values{"trust_account_id": {string(e.account)}, "format": {"csv"}}
	code, body, _ = admin.do("GET", "/api/v1/reports/trust-account-ledger?"+q.Encode(), nil)
	if code != http.StatusOK || !strings.Contains(string(body), "check_number,effective_on") || !strings.Contains(string(body), "Retainer before check details") {
		t.Fatalf("account ledger CSV %d %s", code, body)
	}
	rev, err := e.svc.Reverse(e.ctx, e.attorney, old, ReverseInput{Reason: "returned"}, "")
	if err != nil {
		t.Fatal(err)
	}
	if check, eff, ok := e.details(rev.Entry.ID); !ok || check != "" || eff == "" {
		t.Fatalf("reversal of an older entry: %q %q %v", check, eff, ok)
	}
	if _, _, ok := e.details(old); ok {
		t.Fatal("reversing an older entry added a details row for it")
	}
}

// TRC-01 over /api/v1: the single and bulk posts take check_number and effective_on,
// refuse a check withdrawal without a number with a plain message, and return both
// fields; the ledger list, the entry read and both ledger exports show them.
func TestPGTRC01API(t *testing.T) {
	e := newEnv(t)
	e.post(e.staff, e.in(TypeDeposit, 500_00))
	srv := e.server(t)
	attorney, accountant := e.as(t, srv, "attorney"), e.as(t, srv, "accountant")
	body := map[string]any{"trust_account_id": e.account, "client_id": e.clientID, "matter_id": e.matter.ID, "entry_type": "withdrawal",
		"amount_cents": 12_00, "method": "check", "description": "Filing fee"}
	code, out, _ := attorney.do("POST", "/api/v1/trust-ledger", body)
	if code != http.StatusBadRequest || !strings.Contains(string(out), `"field":"check_number"`) || !strings.Contains(string(out), "Type the check number") {
		t.Fatalf("no number: %d %s", code, out)
	}
	if code, out, _ := attorney.do("POST", "/api/v1/trust-ledger:bulk", map[string]any{"items": []any{body}}); code != http.StatusUnprocessableEntity || !strings.Contains(string(out), `"field":"items[0].check_number"`) {
		t.Fatalf("bulk no number: %d %s", code, out)
	}
	body["check_number"], body["effective_on"] = "3301", "2026-12-01"
	code, out, _ = attorney.do("POST", "/api/v1/trust-ledger", body, "Idempotency-Key", "trc01-api")
	var res struct{ Entry map[string]any }
	if err := json.Unmarshal(out, &res); code != http.StatusCreated || err != nil || res.Entry["check_number"] != "3301" || res.Entry["effective_on"] != "2026-12-01" {
		t.Fatalf("post with number: %d %s", code, out)
	}
	id := res.Entry["id"].(string)
	// A replay returns the same entry and writes nothing new.
	n := e.count("trust_ledger_details")
	if code, again, _ := attorney.do("POST", "/api/v1/trust-ledger", body, "Idempotency-Key", "trc01-api"); code != http.StatusCreated || !strings.Contains(string(again), id) || e.count("trust_ledger_details") != n {
		t.Fatalf("replay %d %s", code, again)
	}
	body["check_number"] = "3302"
	if code, out, _ := attorney.do("POST", "/api/v1/trust-ledger:bulk", map[string]any{"items": []any{body}}); code != http.StatusCreated && code != http.StatusOK || !strings.Contains(string(out), `"check_number":"3302"`) {
		t.Fatalf("bulk with number: %d %s", code, out)
	}
	if code, out, _ := accountant.do("GET", "/api/v1/trust-ledger/"+id, nil); code != http.StatusOK || !strings.Contains(string(out), `"check_number":"3301"`) || !strings.Contains(string(out), `"effective_on":"2026-12-01"`) {
		t.Fatalf("get entry %d %s", code, out)
	}
	if code, out, _ := accountant.do("GET", "/api/v1/trust-ledger?matter_id="+string(e.matter.ID), nil); code != http.StatusOK || !strings.Contains(string(out), `"check_number":"3302"`) {
		t.Fatalf("list %d %s", code, out)
	}
	cq := url.Values{"client_id": {string(e.clientID)}, "matter_id": {string(e.matter.ID)}, "format": {"csv"}}
	if code, out, _ := accountant.do("GET", "/api/v1/reports/trust-client-ledger?"+cq.Encode(), nil); code != http.StatusOK || !strings.Contains(string(out), "3301,2026-12-01") {
		t.Fatalf("client ledger CSV %d %s", code, out)
	}
	aq := url.Values{"trust_account_id": {string(e.account)}}
	if code, out, _ := accountant.do("GET", "/api/v1/reports/trust-account-ledger?"+aq.Encode(), nil); code != http.StatusOK || !strings.Contains(string(out), `"check_number":"3302"`) {
		t.Fatalf("account ledger JSON %d %s", code, out)
	}
}

// TRC-01 walls: a staff user outside a matter's wall can't post to it, with or without a
// check number, and can't read its entries' check numbers; nothing is stored. A user on
// the wall posts and reads as before.
func TestPGTRC01Walls(t *testing.T) {
	e := newEnv(t)
	walled := e.newMatter("2026-0002", "Walled Synthetic", "hourly", 0, e.clientID)
	e.wall(walled.ID, e.other.UserID, e.admin.UserID)
	dep := e.in(TypeDeposit, 100_00)
	dep.MatterID = walled.ID
	e.post(e.other, dep)
	wd := e.in(TypeWithdrawal, 10_00)
	wd.MatterID, wd.CheckNumber = walled.ID, "8812"
	inside := e.post(e.other, wd)

	ledger, details := e.count("trust_ledger"), e.count("trust_ledger_details")
	for _, who := range []domain.Principal{e.staff, e.attorney} {
		if _, err := e.svc.Post(e.ctx, who, wd, ""); code(err) != domain.CodeNotFound {
			t.Fatalf("outside the wall, post with a number: %v", err)
		}
		if _, err := e.svc.Entry(e.ctx, who, inside.Entry.ID); code(err) != domain.CodeNotFound {
			t.Fatalf("outside the wall, read: %v", err)
		}
	}
	if e.count("trust_ledger") != ledger || e.count("trust_ledger_details") != details {
		t.Fatal("a refused walled post stored a row")
	}
	srv := e.server(t)
	staff, other := e.as(t, srv, "staff"), e.as(t, srv, "other")
	for _, path := range []string{"/api/v1/trust-ledger", "/trust/ledger", "/api/v1/reports/trust-account-ledger?trust_account_id=" + string(e.account)} {
		if _, out, _ := staff.do("GET", path, nil); strings.Contains(string(out), "8812") {
			t.Fatalf("%s shows the walled check number to staff outside the wall", path)
		}
	}
	if code, out, _ := staff.do("GET", "/api/v1/trust-ledger/"+string(inside.Entry.ID), nil); code != http.StatusNotFound || strings.Contains(string(out), "8812") {
		t.Fatalf("staff read of a walled entry %d %s", code, out)
	}
	if code, out, _ := other.do("GET", "/api/v1/trust-ledger/"+string(inside.Entry.ID), nil); code != http.StatusOK || !strings.Contains(string(out), `"check_number":"8812"`) {
		t.Fatalf("wall member read %d %s", code, out)
	}
	if _, out, _ := other.do("GET", "/trust/ledger", nil); !strings.Contains(string(out), "<td>8812</td>") {
		t.Fatal("wall member's ledger page lacks the check number")
	}
}

// TRC-01: the check number shows on the API and the ledger screens, and nowhere it
// shouldn't: no commit event, no log line, and no bank account number in the details
// table, which holds only the entry id, the check number and the date.
func TestPGTRC01NoNumbersLeak(t *testing.T) {
	e := newEnv(t)
	var logs bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(prev) })
	e.sinkFail = true // a balance sink failure logs; the line must not carry the number
	in := e.in(TypeWithdrawal, 1_00)
	in.CheckNumber = "CHK-551177"
	e.post(e.attorney, in)
	for _, ev := range e.events.events {
		raw, _ := json.Marshal(ev)
		if strings.Contains(string(raw), "551177") {
			t.Fatalf("event %s carries the check number", ev.Name)
		}
	}
	if strings.Contains(logs.String(), "551177") {
		t.Fatalf("log carries the check number: %s", logs.String())
	}
	rows, err := e.db.QueryContext(e.ctx, `SELECT column_name FROM information_schema.columns WHERE table_schema = 'core' AND table_name = 'trust_ledger_details' ORDER BY ordinal_position`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var cols []string
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			t.Fatal(err)
		}
		cols = append(cols, c)
	}
	if strings.Join(cols, ",") != "id,created_at,created_by,ledger_id,check_number,effective_on" {
		t.Fatalf("trust_ledger_details columns %v", cols)
	}
	var hits int
	if err := e.db.QueryRowContext(e.ctx, `SELECT COUNT(*) FROM trust_ledger_details WHERE check_number LIKE '%4242%' OR effective_on LIKE '%4242%'`).Scan(&hits); err != nil || hits != 0 {
		t.Fatalf("account digits in details: %d %v", hits, err)
	}
}

// formField is one named control in a rendered form.
type formField struct{ name, typ, value string }

// pageForms parses every form on a page: its action and its named controls with the
// value a browser would send untouched (an input's value, a select's selected or first
// option).
func pageForms(t *testing.T, page []byte) map[string][][]formField {
	t.Helper()
	doc, err := html.Parse(bytes.NewReader(page))
	if err != nil {
		t.Fatal(err)
	}
	attr := func(n *html.Node, k string) (string, bool) {
		for _, a := range n.Attr {
			if a.Key == k {
				return a.Val, true
			}
		}
		return "", false
	}
	out := map[string][][]formField{}
	var inForm func(n *html.Node, fields *[]formField)
	inForm = func(n *html.Node, fields *[]formField) {
		if n.Type == html.ElementNode {
			name, named := attr(n, "name")
			switch n.Data {
			case "input":
				typ, _ := attr(n, "type")
				val, _ := attr(n, "value")
				if named {
					*fields = append(*fields, formField{name, typ, val})
				}
			case "textarea":
				var text string
				if n.FirstChild != nil {
					text = n.FirstChild.Data
				}
				if named {
					*fields = append(*fields, formField{name, "textarea", text})
				}
			case "select":
				var first, chosen string
				var found bool
				for o := n.FirstChild; o != nil; o = o.NextSibling {
					if o.Type != html.ElementNode || o.Data != "option" {
						continue
					}
					v, ok := attr(o, "value")
					if !ok && o.FirstChild != nil {
						v = o.FirstChild.Data
					}
					if !found && first == "" {
						first = v
					}
					if _, sel := attr(o, "selected"); sel {
						chosen, found = v, true
					}
				}
				if !found {
					chosen = first
				}
				if named {
					*fields = append(*fields, formField{name, "select", chosen})
				}
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			inForm(c, fields)
		}
	}
	var walk func(n *html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "form" {
			action, _ := attr(n, "action")
			var fields []formField
			inForm(n, &fields)
			out[action] = append(out[action], fields)
			return
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
	return out
}

// fill sends exactly the form's fields, with set's values over the rendered ones. A
// key in set that the form lacks fails the test.
func fill(t *testing.T, fields []formField, set map[string]string) url.Values {
	t.Helper()
	v := url.Values{}
	have := map[string]bool{}
	for _, f := range fields {
		have[f.name] = true
		val := f.value
		if s, ok := set[f.name]; ok {
			val = s
		}
		v.Set(f.name, val)
	}
	for k := range set {
		if !have[k] {
			t.Fatalf("the form has no %s field: %v", k, fields)
		}
	}
	return v
}

// TRC-01 in the browser: the ledger screen's New entry form and the matter screen's
// post form carry check_number and effective_on (defaulting to the firm's today). A
// withdrawal by check sent without a number comes back with the plain message; with one
// it posts, and the ledger table shows the number and the date.
func TestPGTRC01Forms(t *testing.T) {
	e := newEnv(t)
	at := time.Date(2026, 12, 1, 5, 30, 0, 0, time.UTC)
	e.svc.now = func() time.Time { return at }
	if _, err := e.reg.Set(e.ctx, "firm.time_zone", "America/Chicago", e.admin); err != nil {
		t.Fatal(err)
	}
	e.post(e.staff, e.in(TypeDeposit, 500_00))
	srv := e.server(t)
	attorney := e.as(t, srv, "attorney")

	for _, page := range []string{"/trust/ledger", "/trust/matters/" + string(e.matter.ID)} {
		code, body, _ := attorney.do("GET", page, nil)
		if code != http.StatusOK {
			t.Fatalf("GET %s %d", page, code)
		}
		forms := pageForms(t, body)["/trust/ledger"]
		if len(forms) != 1 {
			t.Fatalf("%s: %d entry forms", page, len(forms))
		}
		fields := forms[0]
		var sawDate bool
		for _, f := range fields {
			if f.name == "effective_on" {
				sawDate = f.typ == "date" && f.value == "2026-11-30"
			}
		}
		if !sawDate {
			t.Fatalf("%s: effective_on should default to the firm's today: %v", page, fields)
		}
		set := map[string]string{"entry_type": "withdrawal", "amount": "12.50", "method": "check", "description": "Recording fee"}
		if page == "/trust/ledger" {
			set["matter_id"] = string(e.matter.ID)
		}
		code, _, h := attorney.do("POST", "/trust/ledger", fill(t, fields, set))
		if code != http.StatusSeeOther || !strings.Contains(h.Get("Location"), "error=Type+the+check+number") {
			t.Fatalf("%s without a number: %d %v", page, code, h)
		}
		set["check_number"], set["effective_on"] = "4410", "2026-11-29"
		code, _, h = attorney.do("POST", "/trust/ledger", fill(t, fields, set))
		if code != http.StatusSeeOther || !strings.Contains(h.Get("Location"), "notice=Posted") {
			t.Fatalf("%s with a number: %d %v", page, code, h)
		}
		if _, body, _ := attorney.do("GET", page, nil); !strings.Contains(string(body), "<td>4410</td>") || !strings.Contains(string(body), "<td>2026-11-29</td>") {
			t.Fatalf("%s does not show the check number and date: %s", page, body)
		}
		if _, body, _ := attorney.do("GET", page, nil); !strings.Contains(string(body), "<th>Check number</th>") {
			t.Fatalf("%s lacks the check number column", page)
		}
	}
}
