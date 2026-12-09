package practice

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// The notes Author filter picks a firm user by name when the staff list is wired, and
// falls back to a user id field when it isn't.
func TestNotesAuthorPicker(t *testing.T) {
	svc, db := newSvc(t)
	staff := person(tid(4), domain.RoleStaff)
	if page := getHTML(t, svc, staff, "/practice/notes"); !strings.Contains(page, "Author user id") {
		t.Fatal("no fallback without a staff list")
	}
	ada := tid(2)
	h := testHandler(t, svc)
	h.Staff = func(context.Context) ([]StaffChoice, error) {
		return []StaffChoice{{ID: ada, Name: "Ada Attorney", Attorney: true}}, nil
	}
	res := httptest.NewRecorder()
	h.Routes().ServeHTTP(res, authReq(http.MethodGet, "/practice/notes?author="+string(ada), nil, staff))
	page := res.Body.String()
	if res.Code != http.StatusOK || strings.Contains(page, "Author user id") ||
		!strings.Contains(page, `<option value="`+string(ada)+`" selected>Ada Attorney</option>`) {
		t.Fatalf("author picker %d: %s", res.Code, page)
	}

	// A filter on a user the staff list leaves out (inactive) stays selected, by name.
	gone := tid(7)
	if err := db.PutUser(context.Background(), domain.User{Meta: domain.Meta{ID: gone}, Name: "Gus Gone", Active: false}); err != nil {
		t.Fatal(err)
	}
	for id, label := range map[domain.ID]string{gone: "Gus Gone", tid(8): string(tid(8))} {
		res = httptest.NewRecorder()
		h.Routes().ServeHTTP(res, authReq(http.MethodGet, "/practice/notes?author="+string(id), nil, staff))
		page = res.Body.String()
		if res.Code != http.StatusOK || !strings.Contains(page, `<option value="`+string(id)+`" selected>`+label+`</option>`) ||
			strings.Contains(page, `<option value="" selected>`) {
			t.Fatalf("author filter %s not kept %d: %s", id, res.Code, page)
		}
	}
}
