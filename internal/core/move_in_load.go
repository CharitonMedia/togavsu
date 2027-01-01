package core

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/calendar"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/files"
	"github.com/CharitonMedia/togavsu/internal/identity"
	"github.com/CharitonMedia/togavsu/internal/movein"
)

// Loading a plan. Every record goes through the API's own handler as the administrator
// who said yes, so it is checked, permitted and audited as if they had typed it. Each
// carries an Idempotency-Key made from the load and the record, and is written down once
// it is in, so a load that is cut off goes on where it stopped and never doubles one.

// moveTarget is where a plan goes: this Togavsu, or the practice copy.
type moveTarget struct {
	app  *App
	p    domain.Principal
	run  string
	ids  map[string]string // the plan's keys to the ids here, by moveKey
	log  *os.File          // nil for the practice copy, which is thrown away
	open func(path string) (io.ReadCloser, error)
	// sums is each document's fingerprint as it was read from the export.
	sums map[string]string
	// looked says the check for a document that an earlier try didn't write down is done.
	looked bool
}

// moveOp is one record to make, and to read back.
type moveOp struct {
	step string // what the page says is going on
	key  string
	path string // the collection it is posted to; its record is under path/id
	post string // where it is posted, when that isn't path
	body func(t *moveTarget) map[string]any
	doc  *movein.CaseDoc
	kept *movein.Kept
	// says names the record to a person when it reads back differently.
	says string
	// adds is what the record counts toward, and amount how much, as read back.
	adds   string
	amount func(got map[string]any) int64
}

func moveKey(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:16])
}

func (t *moveTarget) id(key string) string { return t.ids[moveKey(key)] }

// openMoveLog reads what an earlier try of this load put in.
func (t *moveTarget) openLog(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(dir, t.run+".log"), os.O_CREATE|os.O_RDWR|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	lines := bufio.NewScanner(f)
	for lines.Scan() {
		if k, id, ok := strings.Cut(lines.Text(), " "); ok && len(id) == len("00000000-0000-0000-0000-000000000000") {
			t.ids[k] = id
		}
	}
	t.log = f
	return lines.Err()
}

func (t *moveTarget) keep(key, id string) error {
	t.ids[moveKey(key)] = id
	if t.log == nil {
		return nil
	}
	_, err := fmt.Fprintf(t.log, "%s %s\n", moveKey(key), id)
	return err
}

// call runs one API call in this process as the administrator. A date it makes stays off
// any linked outside calendar.
func (t *moveTarget) call(ctx context.Context, method, path, key string, body, out any) error {
	raw := []byte(nil)
	if body != nil {
		var err error
		if raw, err = json.Marshal(body); err != nil {
			return err
		}
	}
	memo := &callerMemo{done: true, c: identity.Caller{Principal: t.p}}
	r, err := http.NewRequestWithContext(context.WithValue(calendar.KeepHere(ctx), callerKey{}, memo), method, path, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	if body != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	if key != "" {
		r.Header.Set("Idempotency-Key", t.run+"-"+moveKey(key))
	}
	rec := httptest.NewRecorder()
	t.app.Handler().ServeHTTP(rec, r)
	if rec.Code >= http.StatusBadRequest {
		return apiFailure(rec)
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(rec.Body.Bytes(), out)
}

// load makes every record that isn't in yet.
func (t *moveTarget) load(ctx context.Context, ops []moveOp, tell func(step string, done int)) error {
	for i, op := range ops {
		if err := ctx.Err(); err != nil {
			return err
		}
		tell(op.step, i)
		if t.id(op.key) != "" {
			continue
		}
		id, err := t.make(ctx, op)
		if err != nil {
			return fmt.Errorf("%s: %w", op.says, err)
		}
		if err := t.keep(op.key, id); err != nil {
			return err
		}
	}
	return nil
}

const moveRehearsed = "00000000-0000-0000-0000-000000000000"

func (t *moveTarget) make(ctx context.Context, op moveOp) (string, error) {
	if op.doc != nil || op.kept != nil {
		return t.makeFile(ctx, op)
	}
	var got struct {
		ID   string `json:"id"`
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
		Entry struct {
			ID string `json:"id"`
		} `json:"entry"`
	}
	to := op.post
	if to == "" {
		to = op.path
	}
	if err := t.call(ctx, http.MethodPost, to, op.key, op.body(t), &got); err != nil {
		return "", err
	}
	switch {
	case got.ID != "":
		return got.ID, nil
	case got.Entry.ID != "":
		return got.Entry.ID, nil
	case len(got.Data) == 1:
		return got.Data[0].ID, nil
	}
	return "", errors.New("the record has no id")
}

// makeFile stores one document on its case. The practice copy reads every byte of it and
// stores nothing, since the files are the same ones both times.
func (t *moveTarget) makeFile(ctx context.Context, op moveOp) (string, error) {
	var src io.ReadCloser
	var nf files.NewFile
	size := int64(none)
	if op.kept != nil {
		raw := keptCSV(op.kept)
		src, size = io.NopCloser(bytes.NewReader(raw)), int64(len(raw))
		nf = files.NewFile{Name: op.kept.Name + ".csv", MatterID: domain.ID(t.id(op.kept.Case)), Source: files.SourceMoved}
	} else {
		var err error
		if src, err = t.open(op.doc.Path); err != nil {
			return "", err
		}
		size = op.doc.Size
		nf = files.NewFile{Name: op.doc.Name, MatterID: domain.ID(t.id(op.doc.Case)), Source: files.SourceMoved}
	}
	defer src.Close()
	sum := sha256.New()
	in := io.TeeReader(src, sum)
	if t.log == nil {
		n, err := io.Copy(io.Discard, in)
		if err == nil && n != size {
			err = errors.New("the file is cut short")
		}
		t.sums[op.key] = hex.EncodeToString(sum.Sum(nil))
		return moveRehearsed, err
	}
	if !t.looked {
		t.looked = true
		if id, err := t.unlogged(ctx, string(nf.MatterID)); id != "" || err != nil {
			return id, err
		}
	}
	f, err := t.app.Files.Create(ctx, t.p, nf, in, size)
	if err != nil {
		return "", err
	}
	t.sums[op.key] = hex.EncodeToString(sum.Sum(nil))
	return string(f.ID), nil
}

// unlogged finds the one document that an earlier try stored on this case and was cut off
// before writing down. Only the first document of a try can be it.
func (t *moveTarget) unlogged(ctx context.Context, matter string) (string, error) {
	rows, err := t.app.Pool.QueryContext(ctx, "SELECT id FROM core.files WHERE source = $1 AND matter_id = $2", files.SourceMoved, matter)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	logged := map[string]bool{}
	for _, id := range t.ids {
		logged[id] = true
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return "", err
		}
		if !logged[id] {
			return id, nil
		}
	}
	return "", rows.Err()
}

// keptCSV writes old history as a spreadsheet. A cell that a spreadsheet program would
// run as a formula is kept as text.
func keptCSV(k *movein.Kept) []byte {
	var b bytes.Buffer
	w := csv.NewWriter(&b)
	_ = w.Write(k.Head)
	for _, row := range k.Rows {
		out := slices.Clone(row)
		for i, v := range out {
			if v != "" && strings.ContainsRune("=+@\t", rune(v[0])) || strings.HasPrefix(v, "-") && !moveNumber.MatchString(v) {
				out[i] = "'" + v
			}
		}
		_ = w.Write(out)
	}
	w.Flush()
	return b.Bytes()
}

var moveNumber = regexp.MustCompile(`^-?\$?[\d,.]+$`)

// moveTally is what a load adds up to once it is read back.
type moveTally struct {
	count map[string]int64
	sum   map[string]int64
	wrong []string
}

// prove reads every record back out and holds it against what was sent.
func (t *moveTarget) prove(ctx context.Context, ops []moveOp, tell func(step string, done int)) (moveTally, error) {
	out := moveTally{count: map[string]int64{}, sum: map[string]int64{}}
	for i, op := range ops {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		tell("Reading it all back", i)
		id := t.id(op.key)
		if id == "" {
			out.wrong = append(out.wrong, op.says+" isn't there.")
			continue
		}
		if op.doc != nil || op.kept != nil {
			same, err := t.sameFile(ctx, op, id)
			if err != nil {
				return out, err
			}
			if !same {
				out.wrong = append(out.wrong, op.says+" isn't the same file.")
				continue
			}
			out.count[op.adds]++
			continue
		}
		var got map[string]any
		if err := t.call(ctx, http.MethodGet, op.path+"/"+id, "", nil, &got); err != nil {
			var api *domain.APIError
			if errors.As(err, &api) && api.Code == domain.CodeNotFound {
				out.wrong = append(out.wrong, op.says+" isn't there.")
				continue
			}
			return out, err
		}
		if d := moveDiffers(op.body(t), got); len(d) > none {
			out.wrong = append(out.wrong, op.says+": "+strings.Join(d, ", ")+" came back different.")
		}
		out.count[op.adds]++
		if op.amount != nil {
			out.sum[op.adds] += op.amount(got)
		}
	}
	return out, nil
}

func (t *moveTarget) sameFile(ctx context.Context, op moveOp, id string) (bool, error) {
	if t.log == nil {
		return t.sums[op.key] != "", nil
	}
	f, err := t.app.Files.Get(ctx, t.p, domain.ID(id))
	if err != nil {
		return false, err
	}
	if f.CurrentVersionID == nil {
		return false, nil
	}
	d, err := t.app.Files.OpenForProcessing(ctx, systemPrincipal(), f.ID, *f.CurrentVersionID)
	if err != nil {
		return false, err
	}
	defer d.Close()
	sum := sha256.New()
	if _, err := io.Copy(sum, d.Body); err != nil {
		return false, err
	}
	want := t.sums[op.key]
	if want == "" { // loaded before this process started, so read the export's copy again
		var src io.ReadCloser
		if op.kept != nil {
			src = io.NopCloser(bytes.NewReader(keptCSV(op.kept)))
		} else if src, err = t.open(op.doc.Path); err != nil {
			return false, err
		}
		defer src.Close()
		again := sha256.New()
		if _, err := io.Copy(again, src); err != nil {
			return false, err
		}
		want = hex.EncodeToString(again.Sum(nil))
	}
	return hex.EncodeToString(sum.Sum(nil)) == want, nil
}

// moveDiffers names the fields that came back other than they were sent. An invoice is
// sent as a list of one and read back as itself.
func moveDiffers(sent, got map[string]any) []string {
	if items, ok := sent["items"].([]map[string]any); ok && len(items) == 1 {
		sent = items[0]
	}
	var out []string
	for k, want := range sent {
		have, there := got[k]
		if !there || want == nil {
			continue
		}
		switch w := want.(type) {
		case string:
			h, _ := have.(string)
			if k == "identifier" && len(w) > 4 { // read back with all but the last digits hidden
				w, h = w[len(w)-4:], h[max(none, len(h)-4):]
			}
			if h != w && !sameTime(w, h) && strings.Join(strings.Fields(h), " ") != strings.Join(strings.Fields(w), " ") {
				out = append(out, strings.ReplaceAll(k, "_", " "))
			}
		case bool:
			if have != w {
				out = append(out, strings.ReplaceAll(k, "_", " "))
			}
		case int64, int:
			if h, ok := have.(float64); !ok || int64(h) != toInt64(w) {
				out = append(out, strings.ReplaceAll(k, "_", " "))
			}
		}
	}
	slices.Sort(out)
	return out
}

func toInt64(v any) int64 {
	switch n := v.(type) {
	case int:
		return int64(n)
	case int64:
		return n
	case float64:
		return int64(math.Round(n))
	}
	return 0
}

func sameTime(a, b string) bool {
	x, err := time.Parse(time.RFC3339, a)
	y, err2 := time.Parse(time.RFC3339, b)
	return err == nil && err2 == nil && x.Equal(y)
}

var moveTags = regexp.MustCompile(`<([^<>]*)>`)

// movedText keeps text like "<call first>" that a note would otherwise drop as markup.
func movedText(s string) string { return moveTags.ReplaceAllString(s, "($1)") }

const fromOld = "From the old program"

// put drops the empty fields of a body.
func put(m map[string]any) map[string]any {
	for k, v := range m {
		if v == "" || v == nil {
			delete(m, k)
		}
	}
	return m
}

// peopleOps is everything but the money, in the order each needs the ones before it.
func (t *moveTarget) peopleOps(ctx context.Context, p *movein.Plan) ([]moveOp, error) {
	var ops []moveOp
	areas, err := t.app.Practice.ListAreas(ctx, t.p)
	if err != nil {
		return nil, err
	}
	users, err := ListUsers(ctx, t.app)
	if err != nil {
		return nil, err
	}
	areaKey := func(name string) string { return "area|" + strings.ToLower(name) }
	needed := slices.Clone(p.Areas)
	if slices.ContainsFunc(p.Cases, func(c *movein.Case) bool { return c.Area == "" }) {
		needed = append(needed, moveNoArea)
	}
	for _, name := range needed {
		at := slices.IndexFunc(areas, func(a domain.PracticeArea) bool { return strings.EqualFold(a.Name, name) })
		if at >= none {
			t.ids[moveKey(areaKey(name))] = string(areas[at].ID)
		}
		if at < none || slices.ContainsFunc(ops, func(o moveOp) bool { return o.key == areaKey(name) }) {
			ops = append(ops, moveOp{step: "Kinds of cases", key: areaKey(name), path: "/api/v1/practice-areas", says: "The kind of case " + name, adds: "areas",
				body: func(*moveTarget) map[string]any { return map[string]any{"name": name} }})
		}
	}
	for _, v := range p.People {
		name, key := v.Name(), v.Key
		contact := func(t *moveTarget) string { return t.id(key) }
		ops = append(ops, moveOp{step: "People and companies", key: key, path: "/api/v1/contacts", says: name, adds: "people", body: func(*moveTarget) map[string]any {
			b := map[string]any{"kind": "person", "given_name": v.First, "middle_name": v.Middle, "family_name": v.Last, "suffix": v.Suffix, "date_of_birth": v.Birthday, "source": "import"}
			if v.Org {
				b = map[string]any{"kind": "organization", "organization_name": v.Company, "source": "import"}
			}
			if v.TaxID != "" {
				b["identifier"], b["identifier_kind"] = v.TaxID, v.TaxKind
			}
			return put(b)
		}})
		for i, e := range v.Emails {
			ops = append(ops, moveOp{step: "People and companies", key: key + "|email|" + e, path: "/api/v1/contact-emails", says: name + "'s email", adds: "email",
				body: func(t *moveTarget) map[string]any {
					return map[string]any{"contact_id": contact(t), "email": e, "label": "main", "primary": i == none}
				}})
		}
		for i, e := range v.Phones {
			ops = append(ops, moveOp{step: "People and companies", key: key + "|phone|" + e, path: "/api/v1/contact-phones", says: name + "'s phone", adds: "phone",
				body: func(t *moveTarget) map[string]any {
					return map[string]any{"contact_id": contact(t), "e164": e, "label": "main", "primary": i == none}
				}})
		}
		if v.Street != "" || v.City != "" {
			ops = append(ops, moveOp{step: "People and companies", key: key + "|address", path: "/api/v1/contact-addresses", says: name + "'s address", adds: "address",
				body: func(t *moveTarget) map[string]any {
					line := v.Street
					if line == "" {
						line = v.City
					}
					return put(map[string]any{"contact_id": contact(t), "label": "main", "primary": true, "line1": line, "line2": v.Street2, "city": v.City, "region": v.State, "postal_code": v.ZIP})
				}})
		}
		if v.Notes != "" {
			ops = append(ops, moveOp{step: "People and companies", key: key + "|note", path: "/api/v1/notes", says: "The note on " + name, adds: "kept notes",
				body: func(t *moveTarget) map[string]any {
					return map[string]any{"contact_id": contact(t), "title": fromOld, "body": movedText(v.Notes), "imported": true}
				}})
		}
	}
	for _, c := range p.Cases {
		name, key := c.Number+" "+c.Name, c.Key
		ops = append(ops, moveOp{step: "Cases", key: key, path: "/api/v1/matters", says: "Case " + name, adds: "cases", body: func(t *moveTarget) map[string]any {
			area := c.Area
			if area == "" {
				area = moveNoArea
			}
			b := map[string]any{"imported": true, "number": c.Number, "name": c.Name, "practice_area_id": t.id(areaKey(area)), "status": c.Status, "opened_on": c.Opened,
				"opposing_party": c.Other, "court": c.Court, "case_number": c.CourtNumber, "statute_of_limitations_on": c.Limitations}
			if c.Status == "closed" {
				b["closed_on"] = c.Closed
			}
			if u := moveUser(users, c.Attorney); u != nil && strings.Contains(u.Roles, string(domain.RoleAttorney)) {
				b["responsible_attorney_user_id"] = string(u.ID)
			}
			return put(b)
		}})
		for i, who := range c.Clients {
			ops = append(ops, moveOp{step: "Cases", key: key + "|client|" + who, path: "/api/v1/matter-parties", says: "The client on " + name, adds: "clients",
				body: func(t *moveTarget) map[string]any {
					return map[string]any{"matter_id": t.id(key), "contact_id": t.id(who), "role": "client", "primary": i == none}
				}})
		}
		if c.Other != "" {
			ops = append(ops, moveOp{step: "Cases", key: key + "|other", path: "/api/v1/conflict-records", says: "The other side on " + name, adds: "conflicts",
				body: func(t *moveTarget) map[string]any {
					return map[string]any{"name": c.Other, "relationship": "opposing_party", "scope": "matter", "matter_id": t.id(key), "source": fromOld}
				}})
		}
		notes := c.Notes
		if c.Attorney != "" && moveUser(users, c.Attorney) == nil {
			notes = strings.TrimSpace("Attorney in the old program: " + c.Attorney + "\n" + notes)
		}
		if notes != "" {
			ops = append(ops, moveOp{step: "Cases", key: key + "|note", path: "/api/v1/notes", says: "The note on " + name, adds: "kept notes",
				body: func(t *moveTarget) map[string]any {
					return map[string]any{"matter_id": t.id(key), "title": fromOld, "body": movedText(notes), "imported": true}
				}})
		}
	}
	zone := t.app.firmTime(ctx, t.app.now()).Location()
	in := func(v time.Time) string {
		return time.Date(v.Year(), v.Month(), v.Day(), v.Hour(), v.Minute(), 0, 0, zone).Format(time.RFC3339)
	}
	for _, e := range p.Events {
		ops = append(ops, moveOp{step: "Dates", key: e.Key, path: "/api/v1/calendar-events", says: "The date " + e.Title + ", " + e.Start.Format("January 2, 2006"), adds: "events",
			body: func(t *moveTarget) map[string]any {
				end := e.End
				if end.IsZero() {
					if end = e.Start.Add(domain.MoveEventLength); e.AllDay {
						end = e.Start.AddDate(0, 0, 1)
					}
				}
				return put(map[string]any{"title": e.Title, "kind": moveEventKind(e.Title), "starts_at": in(e.Start), "ends_at": in(end), "all_day": e.AllDay,
					"matter_id": t.id(e.Case), "location": e.Place, "notes": e.Notes})
			}})
	}
	for _, n := range p.Notes {
		ops = append(ops, moveOp{step: "Notes", key: n.Key, path: "/api/v1/notes", says: "A note from " + n.Date, adds: "notes", body: func(t *moveTarget) map[string]any {
			title := n.Subject
			if title == "" {
				title = fromOld
			}
			return put(map[string]any{"matter_id": t.id(n.Case), "title": title, "body": movedText(n.Text), "imported": true, "original_date": n.Date, "source_author": n.Author})
		}})
	}
	for _, k := range p.Kept {
		ops = append(ops, moveOp{step: "Old history", key: k.Key, kept: k, says: k.Name, adds: "kept files"})
	}
	for _, d := range p.Docs {
		ops = append(ops, moveOp{step: "Documents", key: d.Key, doc: d, says: "The document " + d.Path, adds: "docs"})
	}
	return ops, nil
}

// moveNoArea is the kind of case given to the ones whose list doesn't say.
const moveNoArea = "General"

func moveUser(users []domain.User, name string) *domain.User {
	if strings.TrimSpace(name) == "" {
		return nil
	}
	for i := range users {
		if users[i].Active && movein.SameName(users[i].Name, name) {
			return &users[i]
		}
	}
	return nil
}

var moveEventKinds = []struct {
	words *regexp.Regexp
	kind  string
}{
	{regexp.MustCompile(`(?i)\b(hearing|trial|court|arraignment|docket|motion|sentencing|pretrial)\b`), "court_date"},
	{regexp.MustCompile(`(?i)\b(deadline|due|expires|statute|answer|response)\b`), "deadline"},
	{regexp.MustCompile(`(?i)\b(client|consult|consultation|meeting|signing|intake)\b`), "client_meeting"},
}

func moveEventKind(title string) string {
	for _, k := range moveEventKinds {
		if k.words.MatchString(title) {
			return k.kind
		}
	}
	return "other"
}

func field(name string) func(map[string]any) int64 {
	return func(got map[string]any) int64 { return toInt64(got[name]) }
}

// moneyOps is the balances: one deposit for each client's trust money, each open invoice
// for what is still owed on it, and the time that hasn't been billed.
func (t *moveTarget) moneyOps(ctx context.Context, p *movein.Plan, bank moveBank) ([]moveOp, error) {
	var ops []moveOp
	people := map[string]*movein.Person{}
	for _, v := range p.People {
		people[v.Key] = v
	}
	cases := map[string]*movein.Case{}
	for _, c := range p.Cases {
		cases[c.Key] = c
	}
	asOf := bank.AsOf
	if asOf == "" {
		asOf = t.app.firmTime(ctx, t.app.now()).Format(time.DateOnly)
	}
	const account = "trust account"
	if len(p.Trust) > none {
		if bank.Account != "" {
			t.ids[moveKey(account)] = bank.Account
		} else {
			ops = append(ops, moveOp{step: "Trust", key: account, path: "/api/v1/trust-accounts", says: "The trust account", adds: "accounts", body: func(*moveTarget) map[string]any {
				return map[string]any{"bank": bank.Bank, "name": bank.Name, "last_four": bank.LastFour, "iolta": true}
			}})
		}
	}
	for _, v := range p.Trust {
		ops = append(ops, moveOp{step: "Trust", key: v.Key, path: "/api/v1/trust-ledger", says: people[v.Client].Name() + "'s trust money", adds: "trust", amount: field("amount_cents"),
			body: func(t *moveTarget) map[string]any {
				return map[string]any{"trust_account_id": t.id(account), "client_id": t.id(v.Client), "matter_id": t.id(v.Case), "entry_type": "deposit", "method": "other",
					"amount_cents": v.Cents, "effective_on": asOf, "description": "Balance brought over from the old program"}
			}})
	}
	for _, v := range p.Invoices {
		ops = append(ops, moveOp{step: "Open invoices", key: v.Key, path: "/api/v1/invoices", post: "/api/v1/invoices:bulk", says: "Invoice " + v.Number, adds: "owed", amount: field("balance_due_cents"),
			body: func(t *moveTarget) map[string]any {
				issued := v.Date
				if issued == "" {
					issued = asOf
				}
				return map[string]any{"items": []map[string]any{put(map[string]any{"matter_id": t.id(v.Case), "number": v.Number, "issued_on": issued, "due_on": v.Due, "status": "sent",
					"lines":          []map[string]any{{"kind": "adjustment", "description": "Balance forward as of " + asOf, "amount_cents": v.Owed}},
					"subtotal_cents": v.Owed, "adjustment_cents": 0, "interest_cents": 0, "total_cents": v.Owed, "amount_paid_cents": 0, "balance_due_cents": v.Owed, "write_off_cents": 0,
					"source": "old program", "external_ref": t.run + ":" + moveKey(v.Key)})}}
			}})
	}
	if len(p.Time) == none {
		return ops, nil
	}
	users, err := ListUsers(ctx, t.app)
	if err != nil {
		return nil, err
	}
	var types struct {
		Data []struct {
			ID     string `json:"id"`
			Active bool   `json:"active"`
		} `json:"data"`
	}
	if err := t.call(ctx, http.MethodGet, "/api/v1/activity-types", "", nil, &types); err != nil {
		return nil, err
	}
	const activity = "activity type"
	types.Data = slices.DeleteFunc(types.Data, func(v struct {
		ID     string `json:"id"`
		Active bool   `json:"active"`
	}) bool {
		return !v.Active
	})
	if len(types.Data) > none && t.id(activity) == "" {
		t.ids[moveKey(activity)] = types.Data[none].ID
	} else {
		ops = append(ops, moveOp{step: "Time not billed yet", key: activity, path: "/api/v1/activity-types", says: "The kind of work", adds: "types",
			body: func(*moveTarget) map[string]any { return map[string]any{"name": "Legal work"} }})
	}
	per := int64(domain.BillingTimeIncrementMinutes)
	if v, err := t.app.Settings.Get(ctx, "billing.time_increment_minutes"); err == nil {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > 0 {
			per = n
		}
	}
	for _, v := range p.Time {
		units, rate, text := moveTime(v, per)
		ops = append(ops, moveOp{step: "Time not billed yet", key: v.Key, path: "/api/v1/time-entries", says: "Time on " + v.Date + " for " + cases[v.Case].Name, adds: "time",
			amount: func(got map[string]any) int64 {
				if b, _ := got["billable"].(bool); !b {
					return 0
				}
				return (toInt64(got["increments"])*per*toInt64(got["rate_cents"]) + 30) / 60
			},
			body: func(t *moveTarget) map[string]any {
				b := map[string]any{"matter_id": t.id(v.Case), "worked_on": v.Date, "increments": units, "description": text, "activity_type_id": t.id(activity), "billable": !v.NoCharge}
				if rate >= 0 {
					b["rate_cents"] = rate
				}
				if u := moveUser(users, v.Who); u != nil {
					b["user_id"] = string(u.ID)
				}
				return b
			}})
	}
	return ops, nil
}

// moveTime fits time into the firm's billing units without changing what it is worth. When
// the hours and the rate can't say the amount exactly, the entry is one hour at the whole
// amount, with the real hours in its words.
func moveTime(v *movein.Work, per int64) (units, rate int64, text string) {
	text = v.Text
	minutes := v.Hundredths * 60
	if minutes%(per*100) == 0 && minutes > 0 {
		units = minutes / (per * 100)
		if v.Amount < 0 {
			return units, v.Rate, text
		}
		if total := v.Amount * 60; total%(units*per) == 0 {
			return units, total / (units * per), text
		}
	}
	hours := strings.TrimSuffix(strings.TrimRight(fmt.Sprintf("%.2f", float64(v.Hundredths)/100), "0"), ".")
	amount := max(v.Amount, 0)
	return 60 / per, amount, fmt.Sprintf("%s (%s hours in the old program)", text, hours)
}

// floor sets the number new invoices start from above the old ones, which is what Togavsu
// uses to tell them apart. It only ever goes up.
func (t *moveTarget) floor(ctx context.Context, p *movein.Plan) error {
	const key = "billing.invoice_number_start"
	highest := none
	for _, v := range p.Invoices {
		if d := regexp.MustCompile(`\d+`).FindAllString(v.Number, -1); len(d) > none {
			if n, err := strconv.Atoi(d[len(d)-1]); err == nil {
				highest = max(highest, n)
			}
		}
	}
	now, err := t.app.Settings.Get(ctx, key)
	if err != nil {
		return err
	}
	if n, err := strconv.Atoi(now); err == nil && n > highest || highest == none {
		return nil
	}
	_, err = t.app.Settings.Set(ctx, key, strconv.Itoa(highest+1), t.p)
	return err
}

// moveLines sets the old program's figures beside the ones read back.
func moveLines(f *movein.Found, kind string, got moveTally) []moveLine {
	old := f.Plan.Old
	var out []moveLine
	add := func(id, name string, was, now int64, money bool) {
		if was != 0 || now != 0 {
			out = append(out, moveLine{id, name, was, now, money})
		}
	}
	if kind != moveMoney {
		add("people", "People and companies", int64(old.People), got.count["people"], false)
		add("cases", "Cases", int64(old.Cases), got.count["cases"], false)
		add("docs", "Documents", int64(old.Docs), got.count["docs"], false)
		add("events", "Dates coming up", int64(old.Events), got.count["events"], false)
		add("notes", "Notes", int64(old.Notes), got.count["notes"], false)
	}
	if kind != movePeople {
		add("trust", "Trust, "+moveMany(old.TrustClients, "client", "clients"), old.Trust, got.sum["trust"], true)
		add("owed", moveMany(old.Invoices, "open invoice", "open invoices"), old.Owed, got.sum["owed"], true)
		add("time", "Time not billed yet", old.Unbilled, got.sum["time"], true)
	}
	return out
}
