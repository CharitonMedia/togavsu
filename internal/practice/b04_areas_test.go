package practice

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// TestB04EmptyPracticeAreaGuidesFirstMatter: a fresh install has no practice area, so
// New matter names that prerequisite and an admin can add one from the UI.
func TestB04EmptyPracticeAreaGuidesFirstMatter(t *testing.T) {
	svc, db := newSvc(t)
	admin := person(tid(1), domain.RoleAdmin)
	staff := person(tid(2), domain.RoleStaff)
	putUser(t, db, admin, "Ann Admin")
	putUser(t, db, staff, "Sam Staff")

	page := getHTML(t, svc, admin, "/practice/matters/new")
	if !strings.Contains(strings.ToLower(page), "add a practice area") {
		t.Fatalf("new matter page does not name the missing practice area:\n%s", page)
	}
	if strings.Contains(page, `id="new-matter-area"`) && !strings.Contains(page, "<option") {
		t.Fatalf("new matter still offers an empty required practice area list:\n%s", page)
	}
	if !strings.Contains(page, `action="/practice/areas"`) && !strings.Contains(page, `href="/practice/areas"`) {
		t.Fatalf("new matter does not guide the admin to create a practice area:\n%s", page)
	}

	staffPage := getHTML(t, svc, staff, "/practice/matters/new")
	if !strings.Contains(strings.ToLower(staffPage), "practice area") || !strings.Contains(strings.ToLower(staffPage), "admin") {
		t.Fatalf("staff new matter page does not name the missing practice area:\n%s", staffPage)
	}

	token, cookie := csrf(t, svc, admin, "/practice/areas")
	form := url.Values{"csrf": {token}, "name": {"Family"}, "stages": {"Intake"}}
	code, body := postForm(t, svc, admin, "/practice/areas", form, cookie)
	if code != http.StatusSeeOther {
		t.Fatalf("admin create practice area: %d %s", code, body)
	}
	areas := db.Areas()
	if len(areas) != 1 || areas[0].Name != "Family" {
		t.Fatalf("practice areas after UI create: %+v", areas)
	}

	listed := getHTML(t, svc, admin, "/practice/areas")
	if !strings.Contains(listed, "Family") {
		t.Fatalf("practice area list lacks Family:\n%s", listed)
	}
	ready := getHTML(t, svc, admin, "/practice/matters/new")
	if !strings.Contains(ready, `id="new-matter-area"`) || !strings.Contains(ready, ">Family<") {
		t.Fatalf("new matter does not offer the created practice area:\n%s", ready)
	}

	staffToken, staffCookie := csrf(t, svc, staff, "/practice/matters/new")
	code, body = postForm(t, svc, staff, "/practice/areas", url.Values{"csrf": {staffToken}, "name": {"Probate"}}, staffCookie)
	if code == http.StatusSeeOther || len(db.Areas()) != 1 {
		t.Fatalf("staff created a practice area: %d %s areas=%d", code, body, len(db.Areas()))
	}
}

// TestB04PracticeAreaReplayKeepsOneRow: submitting Family twice, including a
// case-and-space variant, stores exactly one Family row.
func TestB04PracticeAreaReplayKeepsOneRow(t *testing.T) {
	svc, db := newSvc(t)
	admin := person(tid(1), domain.RoleAdmin)
	putUser(t, db, admin, "Ann Admin")

	token, cookie := csrf(t, svc, admin, "/practice/areas")
	form := url.Values{"csrf": {token}, "name": {"Family"}, "stages": {"Intake"}}
	code, body := postForm(t, svc, admin, "/practice/areas", form, cookie)
	if code != http.StatusSeeOther {
		t.Fatalf("first Family create: %d %s", code, body)
	}
	code, body = postForm(t, svc, admin, "/practice/areas", form, cookie)
	if code != http.StatusSeeOther && code != http.StatusUnprocessableEntity {
		t.Fatalf("replayed Family create: %d %s", code, body)
	}
	code, body = postForm(t, svc, admin, "/practice/areas", url.Values{"csrf": {token}, "name": {" family "}, "stages": {"Intake"}}, cookie)
	if code != http.StatusSeeOther && code != http.StatusUnprocessableEntity {
		t.Fatalf("trimmed Family create: %d %s", code, body)
	}

	var family int
	for _, area := range db.Areas() {
		if strings.EqualFold(strings.TrimSpace(area.Name), "Family") {
			family++
		}
	}
	if family != 1 {
		t.Fatalf("Family rows after replay: %d areas=%+v", family, db.Areas())
	}
}

// TestPGB04ConcurrentPracticeAreaKeepsOneRow: submitting Family and " family "
// at the same time stores exactly one practice-area row in PostgreSQL.
func TestPGB04ConcurrentPracticeAreaKeepsOneRow(t *testing.T) {
	pool := requirePG(t)
	store, err := OpenDurable(context.Background(), pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	svc, err := NewWithSettings(store)
	if err != nil {
		t.Fatal(err)
	}
	admin := person(tid(1), domain.RoleAdmin)
	putUser(t, store.Memory, admin, "Ann Admin")

	token, cookie := csrf(t, svc, admin, "/practice/areas")
	h := testHandler(t, svc)
	names := []string{"Family", " family "}
	codes := make([]int, len(names))
	var wg sync.WaitGroup
	start := make(chan struct{})
	wg.Add(len(names))
	for i, name := range names {
		go func(i int, name string) {
			defer wg.Done()
			<-start
			form := url.Values{"csrf": {token}, "name": {name}, "stages": {"Intake"}}
			req := authReq(http.MethodPost, "/practice/areas", strings.NewReader(form.Encode()), admin)
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.AddCookie(&http.Cookie{Name: csrfCookie, Value: cookie})
			res := httptest.NewRecorder()
			h.Routes().ServeHTTP(res, req)
			codes[i] = res.Code
		}(i, name)
	}
	close(start)
	wg.Wait()

	for i, code := range codes {
		if code != http.StatusSeeOther {
			t.Fatalf("concurrent practice area %q: HTTP %d", names[i], code)
		}
	}

	rows, err := pool.QueryContext(context.Background(), `SELECT body FROM practice_records WHERE kind = $1`, "area")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var family int
	var stored []string
	for rows.Next() {
		var body string
		if err := rows.Scan(&body); err != nil {
			t.Fatal(err)
		}
		var area domain.PracticeArea
		if err := json.Unmarshal([]byte(body), &area); err != nil {
			t.Fatal(err)
		}
		stored = append(stored, area.Name)
		if strings.EqualFold(strings.TrimSpace(area.Name), "Family") {
			family++
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if family != 1 {
		t.Fatalf("PostgreSQL Family rows after concurrent create: %d names=%v", family, stored)
	}
}
