package core

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/practice"
	"github.com/CharitonMedia/togavsu/internal/testkit"
)

// keptSave sends v to path the way the shell's script sends a form save, as c, from
// the form's page back, and gives the address its kept answer is shown at.
func keptSave(t *testing.T, f *fin, c *client, path, back string, v url.Values) string {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(v.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set(saveHeader, "1")
	req.Header.Set("Referer", "http://"+req.Host+back)
	addCookies(t, req, c)
	w := httptest.NewRecorder()
	f.app.Handler().ServeHTTP(w, req)
	loc := w.Header().Get(saveLocation)
	if w.Code != http.StatusNoContent || !strings.HasPrefix(loc, path+"?"+saveAnswerParam+"=") {
		t.Fatalf("save to %s: %d %v %s", path, w.Code, w.Header(), w.Body.String())
	}
	return loc
}

// addCookies gives req every cookie c's browser holds for the core.
func addCookies(t *testing.T, req *http.Request, c *client) {
	t.Helper()
	u, err := url.Parse(c.kit().Base)
	if err != nil {
		t.Fatal(err)
	}
	for _, ck := range c.kit().HTTP.Jar.Cookies(u) {
		req.AddCookie(ck)
	}
}

// keptLoad loads a kept answer's address as c.
func keptLoad(t *testing.T, f *fin, c *client, loc string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, loc, nil)
	addCookies(t, req, c)
	w := httptest.NewRecorder()
	f.app.Handler().ServeHTTP(w, req)
	return w
}

// Every page a save keeps goes through the one check before it is shown: someone
// walled out of the matter after the save never sees it. One case for each page a
// save keeps that shows matter details.
func TestKeptPagesCheckTheMatterWallWhenShown(t *testing.T) {
	f, _ := pmsCore(t)
	wallOut := func(matter string) {
		t.Helper()
		f.admin.must(http.StatusOK, "PUT", "/api/v1/matters/"+matter+"/wall", map[string]any{"user_ids": []string{f.adminID}})
	}

	t.Run("payment plan preview", func(t *testing.T) {
		preview := func(matter string) string {
			t.Helper()
			back := "/billing/plans/new?matter_id=" + matter
			page := f.staff.must(http.StatusOK, "GET", back, nil)
			v := planPageForms(t, page.body, "/billing/plans/new")[0]
			for k, val := range map[string]string{"total": "900.00", "down_payment": "0", "installment_count": "3", "interval": "month", "first_on": planDay(3)} {
				v.Set(k, val)
			}
			return keptSave(t, f, f.staff, "/billing/plans/new", back, v)
		}
		open, _ := f.matter("Synthetic kept preview", "kept-open@example.test", nil)
		if g := keptLoad(t, f, f.staff, preview(open)); g.Code != http.StatusOK || !strings.Contains(g.Body.String(), `id="plan-schedule"`) {
			t.Fatalf("kept preview: %d %s", g.Code, g.Body.String())
		}
		walled, _ := f.matter("Synthetic walled preview", "kept-walled@example.test", nil)
		loc := preview(walled)
		wallOut(walled)
		if g := keptLoad(t, f, f.staff, loc); g.Code != http.StatusSeeOther || strings.Contains(g.Body.String(), "plan-schedule") || strings.Contains(g.Body.String(), "Synthetic walled preview") {
			t.Fatalf("walled out after the preview: %d %s", g.Code, g.Body.String())
		}
	})

	t.Run("conflict No-Go result", func(t *testing.T) {
		ctx := context.Background()
		p := testkit.Caller(t, f.app.Identity, f.atty.kit()).Principal
		matter, _ := f.matter("Synthetic kept No-Go", "kept-nogo@example.test", nil)
		if _, err := f.app.Practice.CreateConflict(ctx, p, practice.ConflictInput{Name: "Synthetic kept No-Go", Reason: "Synthetic conflict", Scope: "matter"}); err != nil {
			t.Fatal(err)
		}
		run, err := f.app.Practice.RunConflictCheck(ctx, p, domain.ID(matter), "Synthetic kept No-Go")
		if err != nil || len(run.Hits) == 0 {
			t.Fatal("no conflict hit", err)
		}
		path := "/practice/conflict-checks/" + string(run.ID) + "/decisions"
		loc := keptSave(t, f, f.atty, path, "/practice/matters/"+matter, url.Values{"hit_id": {string(run.Hits[0].ID)}, "decision": {"no_go"}, "reason": {"Synthetic no-go"}, "csrf": {f.atty.csrf}})
		wallOut(matter)
		if g := keptLoad(t, f, f.atty, loc); g.Code != http.StatusSeeOther || strings.Contains(g.Body.String(), "No-Go succeeded") || strings.Contains(g.Body.String(), "Synthetic no-go") {
			t.Fatalf("walled out after the decision: %d %s", g.Code, g.Body.String())
		}
	})
}
