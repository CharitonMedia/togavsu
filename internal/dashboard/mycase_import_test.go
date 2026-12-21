package dashboard

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// The MyCase import screen changes nothing except on POST. ServeMux's "GET"
// pattern also matches HEAD, so HEAD must render the read-only form without
// calling the import, and any other method must be refused without calling
// it. The HEAD case is the regression: HEAD used to reach the mutation
// branch and run the import.
func TestMyCaseImportPageIsPOSTOnly(t *testing.T) {
	var calls int
	h := &Handler{MyCaseImport: func(r *http.Request, p domain.Principal) (MyCaseResult, error) {
		calls++
		return MyCaseResult{}, nil
	}}
	call := func(method string) (*httptest.ResponseRecorder, string, any, error) {
		t.Helper()
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(method, MyCaseImportPath, strings.NewReader(""))
		name, _, page, err := h.myCasePage(rec, req, adminP)
		return rec, name, page, err
	}
	readOnly := func(method string) {
		t.Helper()
		before := calls
		rec, name, page, err := call(method)
		if err != nil {
			t.Fatalf("%s: %v", method, err)
		}
		if name != "mycase_import.html" {
			t.Fatalf("%s: page %q, want the read-only form", method, name)
		}
		if res, ok := page.(myCasePageData); !ok || res.Result != nil {
			t.Fatalf("%s: page %+v, want a nil result", method, page)
		}
		if calls != before {
			t.Fatalf("%s: the import ran %d time(s), want 0", method, calls-before)
		}
		if rec.Body.Len() != 0 {
			t.Fatalf("%s: wrote %q", method, rec.Body.String())
		}
	}
	readOnly(http.MethodGet)
	readOnly(http.MethodHead)
	if calls != 0 {
		t.Fatalf("the import ran %d time(s) on read-only methods, want 0", calls)
	}

	_, name, page, err := call(http.MethodPost)
	if err != nil {
		t.Fatal(err)
	}
	if name != "mycase_import.html" {
		t.Fatalf("POST: page %q", name)
	}
	if res, ok := page.(myCasePageData); !ok || res.Result == nil {
		t.Fatalf("POST: page %+v, want a result", page)
	}
	if calls != 1 {
		t.Fatalf("POST: the import ran %d time(s), want 1", calls)
	}

	rec, _, _, _ := call(http.MethodPut)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("PUT: %d, want 405", rec.Code)
	}
	if got := rec.Header().Get("Allow"); got != "GET, HEAD, POST" {
		t.Fatalf("PUT: Allow %q, want GET, HEAD, POST", got)
	}
	if calls != 1 {
		t.Fatalf("PUT: the import ran %d time(s), want 1", calls)
	}
}
