package files

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// as serves the files handler, pages included, signed in as who.
func (e *env) as(who domain.Principal) *httptest.Server {
	e.t.Helper()
	h, err := NewHandler(e.svc, os.DirFS("../../web/templates/files"), func(*http.Request) (domain.Principal, error) { return who, nil })
	if err != nil {
		e.t.Fatal(err)
	}
	h.Background = func(f func()) { f() }
	srv := httptest.NewServer(h.Routes())
	e.t.Cleanup(srv.Close)
	return srv
}

// call returns the status and body of one request.
func (e *env) call(srv *httptest.Server, method, path, body string) (int, string) {
	e.t.Helper()
	req, err := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
	if err != nil {
		e.t.Fatal(err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		e.t.Fatal(err)
	}
	return resp.StatusCode, string(b)
}

func downloadPath(f FileView) string {
	return "/api/v1/files/" + string(f.ID) + "/versions/" + string(*f.CurrentVersionID) + "/download"
}

// The switch's PATCH, on then off: the client's list and direct download follow it at
// once, and the history names who changed it and when.
func TestPGShareWithClientOnThenOff(t *testing.T) {
	e := newEnv(t)
	f := e.create(e.staff, NewFile{Name: "engagement.pdf", MatterID: e.open}, "synthetic engagement")
	staff, client := e.as(e.staff), e.as(e.client)
	list := "/api/v1/files?matter_id=" + string(e.open)
	check := func(shared bool) {
		t.Helper()
		code, body := e.call(client, "GET", list, "")
		if code != http.StatusOK || strings.Contains(body, string(f.ID)) != shared {
			t.Fatalf("shared %v: client list = %d %s", shared, code, body)
		}
		want := http.StatusNotFound
		if shared {
			want = http.StatusOK
		}
		if code, body := e.call(client, "GET", downloadPath(f), ""); code != want {
			t.Fatalf("shared %v: client download = %d %s", shared, code, body)
		}
	}
	check(false)
	for _, v := range []string{"true", "false"} {
		if code, body := e.call(staff, "PATCH", "/api/v1/files/"+string(f.ID), `{"shared_with_client":`+v+`}`); code != http.StatusOK {
			t.Fatalf("staff share %s = %d %s", v, code, body)
		}
		check(v == "true")
	}

	h, err := e.svc.History(context.Background(), e.staff, f.ID)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, x := range h {
		if x.Field != "shared_with_client" {
			continue
		}
		if x.ActorID == nil || *x.ActorID != e.staff.UserID || x.ActorKind != "staff" {
			t.Fatalf("sharing change has the wrong actor: %+v", x)
		}
		if at, err := domain.ParseUTC(x.At); err != nil || at.IsZero() {
			t.Fatalf("sharing change has no time: %+v %v", x, err)
		}
		got = append(got, x.OldValue+">"+x.NewValue)
	}
	if strings.Join(got, " ") != "false>true true>false" {
		t.Fatalf("sharing history = %v", got)
	}
}

func TestPGSharedFileOnAnotherMatterIsNotFoundForTheClient(t *testing.T) {
	e := newEnv(t)
	f := e.create(e.staff, NewFile{Name: "other-client.pdf", MatterID: e.second, SharedWithClient: true}, "synthetic")
	if code, body := e.call(e.as(e.client), "GET", downloadPath(f), ""); code != http.StatusNotFound {
		t.Fatalf("another matter's client download = %d %s", code, body)
	}
}

// Shared is the client's one control; attorney-only still blocks accountants and a
// module's own token.
func TestPGSharedAttorneyOnlyFileReadsForItsClientOnly(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	f := e.create(e.attorney, NewFile{Name: "opinion.pdf", MatterID: e.open, AttorneyOnly: true, SharedWithClient: true, FinancialClass: "receipt"}, "synthetic opinion")
	general := e.create(e.attorney, NewFile{Name: "letter.pdf", MatterID: e.open, AttorneyOnly: true, SharedWithClient: true}, "synthetic letter")
	unshared := e.create(e.attorney, NewFile{Name: "memo.pdf", MatterID: e.open, AttorneyOnly: true}, "synthetic memo")
	elsewhere := e.create(e.attorney, NewFile{Name: "elsewhere.pdf", MatterID: e.second, AttorneyOnly: true, SharedWithClient: true}, "synthetic")

	client := e.as(e.client)
	for _, x := range []FileView{f, general} {
		if code, body := e.call(client, "GET", downloadPath(x), ""); code != http.StatusOK {
			t.Fatalf("client on shared %s = %d %s", x.Name, code, body)
		}
	}
	for _, x := range []FileView{unshared, elsewhere} {
		if code, body := e.call(client, "GET", downloadPath(x), ""); code != http.StatusNotFound {
			t.Fatalf("client on %s = %d %s", x.Name, code, body)
		}
	}
	rows, _, err := e.svc.List(ctx, e.client, ListQuery{MatterID: e.open})
	if got := ids(rows); err != nil || !got[f.ID] || !got[general.ID] || got[unshared.ID] {
		t.Fatalf("client list = %v %v", rows, err)
	}

	if _, err := e.svc.Get(ctx, e.accountant, f.ID); !isCode(err, domain.CodeNotFound) {
		t.Fatalf("accountant on a shared attorney-only receipt = %v", err)
	}
	e.svc.SetModuleCheck(func(context.Context, string) (bool, error) { return true, nil })
	module := domain.Principal{Source: domain.SourceService, ModuleID: "synthetic"}
	if _, err := e.svc.Get(ctx, module, general.ID); !isCode(err, domain.CodeNotFound) {
		t.Fatalf("module token on a shared attorney-only file = %v", err)
	}
	plain := e.create(e.staff, NewFile{Name: "plain.pdf", MatterID: e.open}, "synthetic")
	if _, err := e.svc.Get(ctx, module, plain.ID); err != nil {
		t.Fatalf("module token on an ordinary file = %v", err)
	}
}

// Moving a shared file to another matter stops sharing it, even when the same request
// asks for sharing, and the history records that.
func TestPGMovingAFileStopsSharingIt(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	yes := true
	for name, m := range map[string]Metadata{
		"moved.pdf":            {MatterID: &e.open},
		"moved-and-shared.pdf": {MatterID: &e.open, SharedWithClient: &yes},
	} {
		f := e.create(e.staff, NewFile{Name: name, MatterID: e.second, SharedWithClient: true}, "synthetic "+name)
		got, err := e.svc.UpdateMetadata(ctx, e.staff, f.ID, m)
		if err != nil || got.MatterID == nil || *got.MatterID != e.open || got.SharedWithClient {
			t.Fatalf("%s after the move = %+v %v", name, got, err)
		}
		if _, err := e.svc.Get(ctx, e.client, f.ID); !isCode(err, domain.CodeNotFound) {
			t.Fatalf("%s: the new matter's client reads it: %v", name, err)
		}
		h, err := e.svc.History(ctx, e.staff, f.ID)
		if err != nil {
			t.Fatal(err)
		}
		logged := false
		for _, x := range h {
			logged = logged || x.Field == "shared_with_client" && x.OldValue == "true" && x.NewValue == "false"
		}
		if !logged {
			t.Fatalf("%s: the move didn't log the sharing change: %+v", name, h)
		}
		if got, err = e.svc.UpdateMetadata(ctx, e.staff, f.ID, Metadata{MatterID: &e.open, SharedWithClient: &yes}); err != nil || !got.SharedWithClient {
			t.Fatalf("%s: sharing on the same matter = %+v %v", name, got, err)
		}
	}
}

// The Files tab and the file page draw the switch in its current state for people who
// can edit the file, and never for a client or an accountant.
func TestPGShareSwitchOnFilePages(t *testing.T) {
	e := newEnv(t)
	on := e.create(e.staff, NewFile{Name: "on.pdf", MatterID: e.open, SharedWithClient: true, FinancialClass: "receipt"}, "on")
	off := e.create(e.staff, NewFile{Name: "off.pdf", MatterID: e.open}, "off")
	input := func(body string, f FileView) string {
		i := strings.Index(body, `data-share="/api/v1/files/`+string(f.ID)+`"`)
		if i < 0 {
			return ""
		}
		start, end := strings.LastIndex(body[:i], "<input"), strings.Index(body[i:], ">")
		return body[start : i+end+1]
	}
	tab := "/practice/matters/" + string(e.open) + "/files"
	for _, who := range []domain.Principal{e.staff, e.attorney, e.admin} {
		srv := e.as(who)
		for _, f := range []FileView{on, off} {
			for _, path := range []string{tab, "/files/" + string(f.ID)} {
				code, body := e.call(srv, "GET", path, "")
				got := input(body, f)
				if code != http.StatusOK || !strings.Contains(got, `role="switch"`) || strings.Contains(got, " checked") != f.SharedWithClient || !strings.Contains(body, "Share with Client") {
					t.Fatalf("%v %s for %s (%d): switch %q", who.Roles, path, f.Name, code, got)
				}
			}
		}
	}
	for _, who := range []domain.Principal{e.client, e.accountant} {
		code, body := e.call(e.as(who), "GET", "/files/"+string(on.ID), "")
		if code != http.StatusOK || strings.Contains(body, "data-share") {
			t.Fatalf("%v file page = %d, switch shown %v", who.Roles, code, strings.Contains(body, "data-share"))
		}
	}
}
