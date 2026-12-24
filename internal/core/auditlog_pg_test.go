package core

import (
	"bytes"
	"crypto/ed25519"
	"database/sql"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/modules"
)

// auditSeed writes synthetic rows straight into the ledger, at times no other row has.
type auditSeed struct {
	t  *testing.T
	db *sql.DB
}

func (s auditSeed) row(at time.Time, actor, entity, entityID, mark string) {
	s.t.Helper()
	id, err := domain.NewID()
	if err != nil {
		s.t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO core.audit_log (id, created_at, updated_at, created_by, actor_id, role, source, entity, entity_id, field, old_value, new_value, reason)
VALUES ($1,$2,$2,$3,$3,'admin','ui',$4,$5,'value','',$6,'why ' || $6)`, string(id), at.UnixMicro(), actor, entity, entityID, mark); err != nil {
		s.t.Fatal(err)
	}
}

func auditMarks(t *testing.T, r resp) string {
	t.Helper()
	var out []string
	for _, row := range items(t, r) {
		out = append(out, fmt.Sprint(row["new_value"]))
	}
	return strings.Join(out, ",")
}

var (
	markCell   = regexp.MustCompile(`<td>why ([^<]*)</td>`)
	auditLinks = regexp.MustCompile(`<a href="(/admin\?[^"]*)">(Older|Newer)</a>`)
)

// auditScreen is the marks the System tab lists and its paging links.
func auditScreen(t *testing.T, c *client, path string) (marks string, links map[string]string, body string) {
	t.Helper()
	body = c.must(http.StatusOK, "GET", path, nil).body
	var out []string
	for _, m := range markCell.FindAllStringSubmatch(body, -1) {
		out = append(out, m[1])
	}
	links = map[string]string{}
	for _, m := range auditLinks.FindAllStringSubmatch(body, -1) {
		links[m[2]] = html.UnescapeString(m[1])
	}
	return strings.Join(out, ","), links, body
}

func TestAuditLogFiltersPG(t *testing.T) {
	d := newDocs(t)
	d.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/firm.time_zone", map[string]any{"value": "America/Chicago"})
	loc, err := time.LoadLocation("America/Chicago")
	if err != nil {
		t.Fatal(err)
	}
	seed := auditSeed{t, d.superuser()}
	matter, _ := d.matter("Rivera Dissolution", "", nil)
	other := string(mustID(t))
	// Clocks go forward on March 9, 2031, so that day has 23 hours.
	at := func(day, hour, minute int) time.Time { return time.Date(2031, 3, day, hour, minute, 0, 0, loc) }
	seed.row(at(8, 23, 59), d.attyID, "setting", "s-1", "a")
	seed.row(at(9, 0, 0), d.attyID, "setting", "s-1", "b")
	seed.row(at(9, 12, 0), d.staffID, "setting", "s-2", "c")
	seed.row(at(9, 23, 59), d.staffID, "matter", matter, "d")
	seed.row(at(10, 0, 0), d.attyID, "matter", matter, "e")
	// A module's own change carries its id as the actor.
	seed.row(at(10, 1, 0), "intake-forms", "setting", "s-3", "m")
	// No practice record has this note, so nobody's log shows it.
	seed.row(at(9, 13, 0), d.staffID, "note", other, "hidden")

	from, to := at(8, 0, 0).UTC().Format(time.RFC3339), at(11, 0, 0).UTC().Format(time.RFC3339)
	window := url.Values{"from_time": {from}, "to_time": {to}}
	for _, c := range []struct {
		name  string
		api   url.Values
		page  url.Values
		marks string
	}{
		{"dates", nil, url.Values{"audit_from": {"2031-03-08"}, "audit_to": {"2031-03-10"}}, "m,e,d,c,b,a"},
		{"one whole day", url.Values{"from_time": {at(9, 0, 0).Format(time.RFC3339)}, "to_time": {at(10, 0, 0).Format(time.RFC3339)}},
			url.Values{"audit_from": {"2031-03-09"}, "audit_to": {"2031-03-09"}}, "d,c,b"},
		{"person", url.Values{"actor_id": {d.staffID}}, url.Values{"audit_who": {"user:" + d.staffID}}, "d,c"},
		{"module", url.Values{"actor_id": {"intake-forms"}}, url.Values{"audit_type": {"setting"}, "audit_record": {"s-3"}}, "m"},
		{"type", url.Values{"entity_type": {"setting"}}, url.Values{"audit_type": {"setting"}}, "m,c,b,a"},
		{"record", url.Values{"entity_id": {"s-1"}}, url.Values{"audit_record": {"s-1"}}, "b,a"},
		{"type and record", url.Values{"entity_type": {"matter"}, "entity_id": {matter}}, url.Values{"audit_type": {"matter"}, "audit_record": {matter}}, "e,d"},
		{"person and type", url.Values{"actor_id": {d.attyID}, "entity_type": {"matter"}}, url.Values{"audit_who": {"user:" + d.attyID}, "audit_type": {"matter"}}, "e"},
	} {
		q := url.Values{}
		for _, src := range []url.Values{window, c.api} {
			for k, v := range src {
				q[k] = v
			}
		}
		if got := auditMarks(t, d.admin.must(http.StatusOK, "GET", "/api/v1/audit-log?"+q.Encode(), nil)); got != c.marks {
			t.Errorf("API by %s: %s, want %s", c.name, got, c.marks)
		}
		q = url.Values{"tab": {"system"}, "audit_from": {"2031-03-08"}, "audit_to": {"2031-03-10"}}
		for k, v := range c.page {
			q[k] = v
		}
		if got, _, body := auditScreen(t, d.admin, "/admin?"+q.Encode()); got != c.marks {
			t.Errorf("screen by %s: %s, want %s\n%s", c.name, got, c.marks, body)
		}
	}
	_, _, body := auditScreen(t, d.admin, "/admin?tab=system&audit_type=matter&audit_from=2031-03-09&audit_to=2031-03-09")
	if !strings.Contains(body, `<a href="/practice/matters/`+matter+`">`) || !strings.Contains(body, `value="2031-03-09"`) {
		t.Fatalf("the matter isn't linked, or the filters weren't kept:\n%s", body)
	}

	for query, field := range map[string]string{
		"from_time=yesterday": "from_time", "to_time=2031-03-09": "to_time", "actor_id=No+body": "actor_id", "cursor=garbage": "cursor",
		"limit=0": "limit", "limit=many": "limit", "limit=100000": "limit",
	} {
		if r := d.admin.do("GET", "/api/v1/audit-log?"+query, nil); r.code != http.StatusBadRequest || r.json["field"] != field {
			t.Errorf("%s: %d %s", query, r.code, r.body)
		}
	}
	for _, query := range []string{"audit_from=yesterday", "audit_who=nobody", "audit_after=garbage"} {
		if marks, _, body := auditScreen(t, d.admin, "/admin?tab=system&"+query); marks != "" || !strings.Contains(body, `class="error" role="alert"`) {
			t.Errorf("screen with %s: %s", query, marks)
		}
	}
}

// Every row a reader may see turns up once while new rows arrive and others are hidden.
func TestAuditLogPagesPG(t *testing.T) {
	d := newDocs(t)
	seed := auditSeed{t, d.superuser()}
	start := time.Date(2031, 1, 1, 0, 0, 0, 0, time.UTC)
	const total = 1000
	want := map[string]int{}
	for i := range total {
		// Pairs share a time, and every seventh row is a note nobody can place.
		at, mark := start.Add(time.Duration(i/2)*time.Second), fmt.Sprintf("n%04d", i)
		if i%7 == 0 {
			seed.row(at, d.attyID, "note", string(mustID(t)), mark)
			continue
		}
		seed.row(at, d.attyID, "setting", "paging", mark)
		want[mark] = 0
	}
	late := 0
	arrive := func() {
		late++
		seed.row(start.Add(time.Hour+time.Duration(late)*time.Second), d.attyID, "setting", "paging", fmt.Sprintf("late%d", late))
	}
	cursor, pages := "", 0
	for {
		q := url.Values{"from_time": {start.Format(time.RFC3339)}, "limit": {"40"}}
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		r := d.admin.must(http.StatusOK, "GET", "/api/v1/audit-log?"+q.Encode(), nil)
		rows := items(t, r)
		for _, row := range rows {
			mark := row["new_value"].(string)
			if _, ok := want[mark]; !ok {
				t.Fatalf("page %d has %s", pages, mark)
			}
			want[mark]++
		}
		pages++
		page := r.json["page"].(map[string]any)
		if page["limit"] != float64(40) {
			t.Fatalf("page: %v", page)
		}
		arrive()
		next, _ := page["next_cursor"].(string)
		if next == "" {
			break
		}
		if len(rows) != 40 {
			t.Fatalf("page %d has %d rows and a next page", pages, len(rows))
		}
		cursor = next
	}
	for mark, n := range want {
		if n != 1 {
			t.Fatalf("%s came up %d times over %d pages", mark, n, pages)
		}
	}

	// The screen: Older twice, then Newer back to the start.
	const first = "/admin?tab=system&audit_type=setting&audit_record=paging"
	one, links, _ := auditScreen(t, d.admin, first)
	if links["Newer"] != "" || links["Older"] == "" || strings.Count(one, ",") != domain.APIPageSizeDefault-1 {
		t.Fatalf("first page: %s %v", one, links)
	}
	two, links, _ := auditScreen(t, d.admin, links["Older"])
	three, links, _ := auditScreen(t, d.admin, links["Older"])
	seen := map[string]bool{}
	for _, mark := range strings.Split(one+","+two+","+three, ",") {
		if seen[mark] {
			t.Fatalf("%s is on two screens", mark)
		}
		seen[mark] = true
	}
	back, links, _ := auditScreen(t, d.admin, links["Newer"])
	if back != two {
		t.Fatalf("Newer went to %s, want %s", back, two)
	}
	if top, links, _ := auditScreen(t, d.admin, links["Newer"]); top != one || links["Newer"] != "" && links["Older"] == "" {
		t.Fatalf("Newer went to %s, want the first page %s", top, one)
	}
}

// A module's change shows the module's name, and its API calls show only when asked for.
func TestAuditLogModulesPG(t *testing.T) {
	x := newExt(t)
	x.trustKey("Sample module key", x.priv.Public().(ed25519.PublicKey))
	pkg := x.build(func(f map[string][]byte) {
		f[modules.ManifestFile] = bytes.Replace(f[modules.ManifestFile], []byte("  - scope: events:read\n"),
			[]byte("  - scope: events:write\n    reason: Append a timeline row.\n  - scope: events:read\n"), 1)
	})
	if _, problem := x.tabForm(x.admin, "install", nil, pkg); problem != "" {
		t.Fatalf("install: %s", problem)
	}
	x.approveOnTab("matter-clock")
	names, err := x.app.Modules.Names(t.Context())
	if err != nil || names["matter-clock"] == "" {
		t.Fatalf("module names: %v %v", names, err)
	}
	name := names["matter-clock"]
	matter, _ := x.matter("Rivera Dissolution", "", nil)
	bot := newClient(t, x.srv.URL)
	bot.bearer = x.rt.Last("matter-clock").Secrets["togavsu_api_token"]
	event := map[string]any{"action": "matter-clock.tick", "record_type": "matter", "record_id": matter, "matter_id": matter, "summary": "synthetic tick"}
	bot.must(http.StatusCreated, "POST", "/api/v1/events", event)

	table := func(query string) string {
		t.Helper()
		_, _, body := auditScreen(t, x.admin, "/admin?tab=system"+query)
		_, rows, _ := strings.Cut(body, `<table class="audit">`)
		rows, _, _ = strings.Cut(rows, "</table>")
		return rows
	}
	rows := table("&audit_who=module:matter-clock")
	if !strings.Contains(rows, "<td>"+name+" ") || strings.Contains(rows, "service_call") || strings.Contains(rows, "System") {
		t.Fatalf("the module's change doesn't name it, or its calls show:\n%s", rows)
	}
	if rows := table("&audit_who=module:matter-clock&audit_calls=1"); !strings.Contains(rows, "service_call") {
		t.Fatalf("Show module calls hides them:\n%s", rows)
	}
	if rows := table("&audit_type=service_call"); !strings.Contains(rows, "service_call") {
		t.Fatalf("filtering for module calls hides them:\n%s", rows)
	}
	if r := x.admin.must(http.StatusOK, "GET", "/api/v1/audit-log?limit=200", nil); !strings.Contains(r.body, `"entity_type":"service_call"`) {
		t.Fatal("the API hides module calls")
	}

	// A call for a signed-in person names both.
	ct := x.staff.must(http.StatusCreated, "POST", "/api/v1/modules/matter-clock/context-tokens", map[string]any{})
	if r := bot.do("POST", "/api/v1/events", event, modules.ContextHeader, str(t, ct.json, "token")); r.code != http.StatusCreated {
		t.Fatalf("viewer call: %d %s", r.code, r.body)
	}
	if rows := table("&audit_who=user:" + x.staffID); !strings.Contains(rows, " through "+name) {
		t.Fatalf("a person's change through a module doesn't say so:\n%s", rows)
	}
}
