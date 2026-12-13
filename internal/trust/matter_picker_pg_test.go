package trust

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/practice"
)

type failLister struct{}

func (failLister) PickerMatters(context.Context, domain.Principal) (practice.MatterLists, error) {
	return practice.MatterLists{}, errors.New("matters unavailable")
}

// The New entry form draws practice's shared picker from the readable list, so a closed
// matter stays in: a refund or withdrawal of what's left in trust often comes after the
// matter closes. Lists that can't be read leave a typed matter id box.
func TestLedgerNewEntryMatterPicker(t *testing.T) {
	e := newEnv(t)
	closed := e.newMatter("2026-0002", "Closed estate", "hourly", 0, e.clientID)
	closed.Status = practice.StatusClosed
	if err := e.practice.UpdateMatter(e.ctx, closed); err != nil {
		t.Fatal(err)
	}
	ps, err := practice.NewWithSettings(e.practice)
	if err != nil {
		t.Fatal(err)
	}
	h, err := NewHandler(e.svc, os.DirFS("../../web/templates/trust"), func(*http.Request) (domain.Principal, error) { return e.admin, nil })
	if err != nil {
		t.Fatal(err)
	}
	h.Matters = ps
	srv := httptest.NewServer(h.Routes())
	t.Cleanup(srv.Close)
	field := regexp.MustCompile(`<select id="trust-entry-matter".*?</select>|<input id="trust-entry-matter"[^>]*>`)

	_, body, _ := e.as(t, srv, "admin").do("GET", "/trust/ledger", nil)
	got := field.FindString(string(body))
	if !strings.HasPrefix(got, `<select id="trust-entry-matter" name="matter_id" required><option value="">Select matter</option>`) ||
		!strings.Contains(got, `value="`+string(e.matter.ID)+`">2026-0001 · Client v. Synthetic</option>`) ||
		!strings.Contains(got, `value="`+string(closed.ID)+`">2026-0002 · Closed estate</option>`) {
		t.Fatalf("new entry picker: %q", got)
	}

	h.Matters = failLister{}
	_, body, _ = e.as(t, srv, "admin").do("GET", "/trust/ledger", nil)
	if got := field.FindString(string(body)); !strings.HasPrefix(got, `<input id="trust-entry-matter" name="matter_id" required list=`) {
		t.Fatalf("fallback: %q", got)
	}
}
