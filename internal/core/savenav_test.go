package core

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/identity"
	"github.com/CharitonMedia/togavsu/internal/modules"
)

// A save the shell sends by fetch gets a redirect to another site back as 204 with
// the address, so the page can go there; a native submit still gets the 303.
func TestSaveNavigationHandsBackTheRedirect(t *testing.T) {
	h := saveNavigation(nil, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		http.Redirect(w, r, "https://pay.example.test/authorize?plan=9", http.StatusSeeOther)
	}))
	post := func(save bool) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "/practice/plans/9/card", strings.NewReader("token_id=t"))
		if save {
			r.Header.Set(saveHeader, "1")
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	got := post(true)
	if got.Code != http.StatusNoContent || got.Header().Get(saveLocation) != "https://pay.example.test/authorize?plan=9" || got.Header().Get("Location") != "" || got.Body.Len() != 0 {
		t.Fatalf("fetch save: %d %v %q", got.Code, got.Header(), got.Body.String())
	}
	native := post(false)
	if native.Code != http.StatusSeeOther || native.Header().Get("Location") != "https://pay.example.test/authorize?plan=9" || native.Header().Get(saveLocation) != "" {
		t.Fatalf("native submit: %d %v", native.Code, native.Header())
	}
	// Any other answer goes through as it is.
	ok := saveNavigation(nil, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = w.Write([]byte("<p>fix the form</p>"))
	}))
	r := httptest.NewRequest(http.MethodPost, "/x", nil)
	r.Header.Set(saveHeader, "1")
	w := httptest.NewRecorder()
	ok.ServeHTTP(w, r)
	if w.Code != http.StatusUnprocessableEntity || w.Body.String() != "<p>fix the form</p>" {
		t.Fatalf("form error: %d %q", w.Code, w.Body.String())
	}
}

// A save answered with a page of its own is kept for the session and handed over
// once, on a real page load, so the answer gets its own history entry and Back
// returns to the form. A reload goes back to the form's page.
func TestSaveNavigationKeepsAPageAnswer(t *testing.T) {
	answers := newSaveAnswers()
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	answers.now = func() time.Time { return now }
	page := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "script-src 'nonce-abc'")
		http.SetCookie(w, &http.Cookie{Name: "togavsu_csrf", Value: "fresh"})
		_, _ = w.Write([]byte("<p>Map the columns</p>"))
	}
	// Who each session is; a session that ends is taken out.
	who := map[string]string{"sess-1": "user-1|s1|staff|false", "sess-2": "user-2|s2|admin|false"}
	// What each user can read now; a change of access takes a matter out.
	reads := map[string]map[domain.ID]bool{"sess-1": {"matter-1": true, "matter-2": true}, "sess-2": {}}
	owner := func(r *http.Request) (answerViewer, bool) {
		if !passiveRead(r) {
			t.Error("ownership check extends session lifetime")
		}
		if r.Method != http.MethodGet || r.Body != http.NoBody && r.ContentLength != 0 {
			t.Errorf("owner asked as %s with a body", r.Method)
		}
		c, err := r.Cookie(identity.SessionCookie("").Name)
		if err != nil {
			return answerViewer{}, false
		}
		w, ok := who[c.Value]
		got := map[domain.ID]bool{}
		for id := range reads[c.Value] {
			got[id] = true
		}
		return answerViewer{who: w, readable: got}, ok
	}
	h := saveNavigationWith(answers, owner, http.HandlerFunc(page))
	session := &http.Cookie{Name: identity.SessionCookie("").Name, Value: "sess-1"}
	save := func(c *http.Cookie, referer string) string {
		t.Helper()
		post := httptest.NewRequest(http.MethodPost, "https://firm.example/trust/bank/acct-1/import?from=list", strings.NewReader("x"))
		post.Header.Set(saveHeader, "1")
		if referer != "" {
			post.Header.Set("Referer", referer)
		}
		post.AddCookie(c)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, post)
		loc := w.Header().Get(saveLocation)
		if w.Code != http.StatusNoContent || w.Header().Get(saveAnswerHeader) != "1" || w.Body.Len() != 0 || !strings.HasPrefix(loc, "/trust/bank/acct-1/import?") || !strings.Contains(loc, "from=list") || !strings.Contains(loc, saveAnswerParam+"=") {
			t.Fatalf("save: %d %v %q", w.Code, w.Header(), w.Body.String())
		}
		if w.Header().Get("Set-Cookie") == "" || w.Header().Get("Content-Security-Policy") != "" {
			t.Fatalf("cookies go with the 204, the page's headers with the page: %v", w.Header())
		}
		return loc
	}
	get := func(loc string, c *http.Cookie) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, "https://firm.example"+loc, nil)
		if c != nil {
			r.AddCookie(c)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	shown := func(g *httptest.ResponseRecorder) bool {
		return g.Code == http.StatusOK && g.Header().Get(saveAnswerHeader) == "1" && g.Body.String() == "<p>Map the columns</p>" && g.Header().Get("Content-Security-Policy") == "script-src 'nonce-abc'" && g.Header().Get("Cache-Control") == "no-store" && g.Header().Get("Set-Cookie") == ""
	}
	backTo := func(g *httptest.ResponseRecorder, want string) bool {
		return g.Code == http.StatusSeeOther && g.Header().Get(saveAnswerHeader) == "" && g.Header().Get("Location") == want && !strings.Contains(g.Body.String(), "Map")
	}
	const form, bare = "/trust/bank?tab=1", "/trust/bank/acct-1/import?from=list"

	// The load shows it once; a reload goes back to the form's page.
	loc := save(session, "https://firm.example"+form+"&"+saveAnswerParam+"=old")
	if g := get(loc, session); !shown(g) {
		t.Fatalf("load: %d %v %q", g.Code, g.Header(), g.Body.String())
	}
	if g := get(loc, session); !backTo(g, form) {
		t.Fatalf("reload: %d %v %q", g.Code, g.Header(), g.Body.String())
	}
	if answers.bytes != 0 {
		t.Fatalf("a shown page is still kept: %d bytes", answers.bytes)
	}

	// Another session, or none, never gets it, and doesn't use it up.
	loc = save(session, "https://elsewhere.example/phish")
	for name, c := range map[string]*http.Cookie{"other": {Name: session.Name, Value: "sess-2"}, "none": nil} {
		if g := get(loc, c); !backTo(g, bare) {
			t.Fatalf("%s: %d %v %q", name, g.Code, g.Header(), g.Body.String())
		}
	}
	// The same user with other roles, or with the session ended, doesn't either.
	who["sess-1"] = "user-1|s1|admin|false"
	if g := get(loc, session); !backTo(g, bare) {
		t.Fatalf("roles changed: %d %q", g.Code, g.Body.String())
	}
	delete(who, "sess-1")
	if g := get(loc, session); !backTo(g, bare) {
		t.Fatalf("session ended: %d %q", g.Code, g.Body.String())
	}
	who["sess-1"] = "user-1|s1|staff|false"
	if g := get(loc, session); !shown(g) {
		t.Fatalf("its own session: %d %q", g.Code, g.Body.String())
	}
	// A Referer from another site is not a way back.
	if g := get(loc, session); !backTo(g, bare) {
		t.Fatalf("reload with no way back: %d %v", g.Code, g.Header())
	}

	// Kept for the address it was made at, and shown at no other.
	loc = save(session, "https://firm.example"+form)
	elsewhere := strings.Replace(loc, "/trust/bank/acct-1/import", "/trust/bank/acct-2/import", 1)
	if g := get(elsewhere, session); g.Code != http.StatusSeeOther || strings.Contains(g.Body.String(), "Map") {
		t.Fatalf("another address: %d %q", g.Code, g.Body.String())
	}
	if g := get(loc, session); !shown(g) {
		t.Fatalf("its own address after another was tried: %d %q", g.Code, g.Body.String())
	}

	// Shut out of a matter it could read when the page was made: never shown, and
	// gone. Let into one more is no reason to hide it.
	loc = save(session, "https://firm.example"+form)
	delete(reads["sess-1"], "matter-2")
	if g := get(loc, session); !backTo(g, form) {
		t.Fatalf("shut out after the save: %d %q", g.Code, g.Body.String())
	}
	reads["sess-1"]["matter-2"] = true
	if g := get(loc, session); !backTo(g, form) {
		t.Fatalf("let back in, the page is still gone: %d %q", g.Code, g.Body.String())
	}
	loc = save(session, "https://firm.example"+form)
	reads["sess-1"]["matter-3"] = true
	if g := get(loc, session); !shown(g) {
		t.Fatalf("let into another matter: %d %q", g.Code, g.Body.String())
	}
	delete(reads["sess-1"], "matter-3")

	// Not loaded in time: gone.
	loc = save(session, "")
	now = now.Add(saveAnswerTTL + time.Second)
	if g := get(loc, session); !backTo(g, bare) {
		t.Fatalf("expired: %d %q", g.Code, g.Body.String())
	}

	// A save whose session is gone by the time it answers shows its page in place.
	gone := saveNavigationWith(answers, owner, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		delete(who, "sess-1")
		page(w, r)
	}))
	post := httptest.NewRequest(http.MethodPost, "/me/password", strings.NewReader("x"))
	post.Header.Set(saveHeader, "1")
	post.AddCookie(session)
	w := httptest.NewRecorder()
	gone.ServeHTTP(w, post)
	if w.Code != http.StatusOK || w.Body.String() != "<p>Map the columns</p>" || w.Header().Get(saveLocation) != "" {
		t.Fatalf("ended by the save: %d %v %q", w.Code, w.Header(), w.Body.String())
	}
}

// An access change during rendering must not disappear from the saved answer's
// readable matter set. The subsequent GET cannot disclose the old page.
func TestSaveNavigationAccessChangesDuringRendering(t *testing.T) {
	readable := true
	owner := func(*http.Request) (answerViewer, bool) {
		v := answerViewer{who: "staff-session", readable: map[domain.ID]bool{}}
		if readable {
			v.readable["matter-1"] = true
		}
		return v, true
	}
	h := saveNavigation(owner, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<p>Restricted matter</p>"))
		readable = false
	}))
	c := &http.Cookie{Name: identity.SessionCookie("").Name, Value: "sess-1"}
	post := httptest.NewRequest(http.MethodPost, "https://firm.example/form", strings.NewReader("x"))
	post.Header.Set(saveHeader, "1")
	post.Header.Set("Referer", "https://firm.example/form")
	post.AddCookie(c)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, post)
	if w.Code != http.StatusNoContent || w.Header().Get(saveLocation) == "" {
		t.Fatalf("save: %d %s", w.Code, w.Body)
	}
	get := httptest.NewRequest(http.MethodGet, "https://firm.example"+w.Header().Get(saveLocation), nil)
	get.AddCookie(c)
	out := httptest.NewRecorder()
	h.ServeHTTP(out, get)
	if out.Code != http.StatusSeeOther || strings.Contains(out.Body.String(), "Restricted matter") {
		t.Fatalf("held page disclosed: %d %s", out.Code, out.Body)
	}
}

// Answers the page shows in place still come back as they are: server errors, the
// restore hold's answer, files, and pages too big to keep.
func TestSaveNavigationPassesOtherAnswers(t *testing.T) {
	session := &http.Cookie{Name: identity.SessionCookie("").Name, Value: "sess-1"}
	big := strings.Repeat("a", saveAnswerMax+1)
	cases := map[string]struct {
		code int
		hdr  map[string]string
		body string
	}{
		"server error": {http.StatusInternalServerError, map[string]string{"Content-Type": "text/html"}, "<p>broke</p>"},
		"handler 502":  {http.StatusBadGateway, map[string]string{"Content-Type": "text/html"}, "<p>Contact the firm</p>"},
		"handler 503":  {http.StatusServiceUnavailable, map[string]string{"Content-Type": "text/html"}, "<p>Contact the firm</p>"},
		"handler 504":  {http.StatusGatewayTimeout, map[string]string{"Content-Type": "text/html"}, "<p>Contact the firm</p>"},
		"restore hold": {http.StatusServiceUnavailable, map[string]string{"Content-Type": "text/html", "Togavsu-Unavailable": "held"}, "<p>held</p>"},
		"held 4xx":     {http.StatusConflict, map[string]string{"Content-Type": "text/html", "Togavsu-Unavailable": "held"}, "<p>held</p>"},
		"file":         {http.StatusOK, map[string]string{"Content-Type": "text/html", "Content-Disposition": "attachment; filename=a.html"}, "<p>file</p>"},
		"json":         {http.StatusOK, map[string]string{"Content-Type": "application/json"}, `{"ok":true}`},
		"too big":      {http.StatusOK, map[string]string{"Content-Type": "text/html"}, big},
	}
	for name, c := range cases {
		h := saveNavigationWith(newSaveAnswers(), func(*http.Request) (answerViewer, bool) { return answerViewer{who: "user-1|s1|staff|false"}, true }, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			for k, v := range c.hdr {
				w.Header().Set(k, v)
			}
			w.WriteHeader(c.code)
			// Written in pieces, as a template would.
			for b := c.body; b != ""; {
				n := min(len(b), 1<<20)
				_, _ = w.Write([]byte(b[:n]))
				b = b[n:]
			}
		}))
		r := httptest.NewRequest(http.MethodPost, "/x", nil)
		r.Header.Set(saveHeader, "1")
		r.AddCookie(session)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != c.code || w.Body.String() != c.body || w.Header().Get(saveLocation) != "" {
			t.Fatalf("%s: %d %v (%d bytes)", name, w.Code, w.Header(), w.Body.Len())
		}
		marked := w.Header().Get("Togavsu-Save-Response") == "1"
		if marked != strings.HasPrefix(name, "handler ") {
			t.Fatalf("%s: unexpected save response marker: %v", name, w.Header())
		}
	}
}

// Kept answers stay within their total; the oldest go first.
func TestSaveAnswersStayWithinTheirTotal(t *testing.T) {
	a := newSaveAnswers()
	var sess [32]byte
	body := make([]byte, saveAnswerMax)
	var toks []string
	for i := 0; i < saveAnswerBytes/saveAnswerMax+2; i++ {
		tok, err := a.put(&savedAnswer{session: sess, status: 200, header: http.Header{}, body: body})
		if err != nil {
			t.Fatal(err)
		}
		toks = append(toks, tok)
	}
	if a.bytes > saveAnswerBytes {
		t.Fatalf("kept %d bytes", a.bytes)
	}
	if ans, _ := a.take(toks[0], "", sess); ans != nil {
		t.Fatal("the oldest is still kept")
	}
	if ans, _ := a.take(toks[len(toks)-1], "", sess); ans == nil {
		t.Fatal("the newest is gone")
	}
}

// Delivered records retain only navigation metadata, and a long-lived record
// must not keep expired pending answers alive behind it.
func TestSaveAnswersBoundMetadataAndExpireOutOfOrder(t *testing.T) {
	a := newSaveAnswers()
	now := time.Now()
	a.now = func() time.Time { return now }
	var sess [32]byte
	first, err := a.put(&savedAnswer{session: sess, back: "/form", readable: map[domain.ID]bool{"matter": true}, header: http.Header{"X-Test": {"value"}}, body: []byte("answer")})
	if err != nil {
		t.Fatal(err)
	}
	shown, _ := a.take(first, "", sess)
	if shown == nil || !shown.readable["matter"] || a.byTok[first].readable != nil || a.byTok[first].header != nil || a.bytes != 0 {
		t.Fatal("delivery did not release retained response metadata or preserve the handed-over readable check")
	}
	pending, err := a.put(&savedAnswer{session: sess, body: []byte("pending")})
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(saveAnswerTTL + time.Second)
	if _, back := a.take(first, "", sess); back != "/form" {
		t.Fatal("navigation record expired early")
	}
	if _, ok := a.byTok[pending]; ok {
		t.Fatal("expired answer retained behind shown record")
	}
	for i := 0; i < saveAnswerEntries+10; i++ {
		tok, err := a.put(&savedAnswer{session: sess, back: "/form"})
		if err != nil {
			t.Fatal(err)
		}
		if ans, _ := a.take(tok, "", sess); ans == nil {
			t.Fatal("newest answer lost")
		}
	}
	if len(a.byTok) != saveAnswerEntries || len(a.order) != saveAnswerEntries || a.metadata != saveAnswerEntries*(512+len("/form")) {
		t.Fatalf("unbounded or miscounted navigation records: %d %d %d", len(a.byTok), len(a.order), a.metadata)
	}
}

func TestSaveAnswersAccountForLargeMetadata(t *testing.T) {
	a := newSaveAnswers()
	large := strings.Repeat("x", saveAnswerBytes/2)
	first, err := a.put(&savedAnswer{back: large})
	if err != nil {
		t.Fatal(err)
	}
	second, err := a.put(&savedAnswer{back: large})
	if err != nil {
		t.Fatal(err)
	}
	if a.byTok[first] != nil || a.byTok[second] == nil || a.bytes+a.metadata > saveAnswerBytes {
		t.Fatal("metadata did not count against the cache budget")
	}
	if _, err := a.put(&savedAnswer{back: large, path: large}); err == nil {
		t.Fatal("accepted an individually oversized entry")
	}
}

func TestMissingSaveAnswerReturnsToLocalPage(t *testing.T) {
	h := saveNavigationWith(newSaveAnswers(), nil, http.NotFoundHandler())
	for _, path := range []string{"//example.invalid/page", "/%2Fexample.invalid/page", "/%5Cexample.invalid/page"} {
		r := httptest.NewRequest(http.MethodGet, "https://firm.example"+path+"?togavsu_answer=missing", nil)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if got := w.Header().Get("Location"); got != "/" {
			t.Fatalf("unexpected fallback %q", got)
		}
	}
}

func TestSaveNavigationProxyFailureIsNotAHandlerAnswer(t *testing.T) {
	w := httptest.NewRecorder()
	s := saveWriter{ResponseWriter: w, proxyErr: &modules.ProxyError{Err: http.ErrAbortHandler}}
	s.WriteHeader(http.StatusBadGateway)
	if w.Header().Get("Togavsu-Save-Response") != "" {
		t.Fatal("proxy failure marked as handler answer")
	}
}

func TestSaveNavigationModuleAnswerKeepsSandbox(t *testing.T) {
	const sandbox = "sandbox allow-forms allow-scripts"
	grant := "log_time"
	h := saveNavigationWith(newSaveAnswers(), func(*http.Request) (answerViewer, bool) {
		return answerViewer{who: "user-1|s1|staff|false|module:" + grant}, true
	}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Header().Add("Content-Security-Policy", sandbox)
		w.WriteHeader(422)
		_, _ = w.Write([]byte("<form></form>"))
	}))
	post := httptest.NewRequest("POST", "https://firm.example/billing/timer", nil)
	post.Header.Set(saveHeader, "1")
	cookie := &http.Cookie{Name: identity.SessionCookie("").Name, Value: "sess-1"}
	post.AddCookie(cookie)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, post)
	if w.Header().Get("Togavsu-Frame-Answer") != "1" {
		t.Fatalf("no module marker: %v", w.Header())
	}
	get := httptest.NewRequest("GET", w.Header().Get(saveLocation), nil)
	get.AddCookie(cookie)
	grant = "revoked"
	w = httptest.NewRecorder()
	h.ServeHTTP(w, get)
	if w.Code != http.StatusSeeOther || w.Header().Get(saveAnswerHeader) != "" || strings.Contains(w.Body.String(), "<form>") {
		t.Fatalf("revoked grant exposed module answer: %d", w.Code)
	}
	grant = "log_time"
	w = httptest.NewRecorder()
	h.ServeHTTP(w, get)
	if w.Code != 422 || w.Header().Get("Content-Security-Policy") != sandbox {
		t.Fatalf("module replay %d %v", w.Code, w.Header())
	}
}

func TestSaveNavigationPreservesModuleRedirectBody(t *testing.T) {
	for _, code := range []int{307, 308} {
		h := saveNavigation(nil, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/billing/timer" {
				http.Redirect(w, r, "/billing/moved", code)
				return
			}
			body, _ := io.ReadAll(r.Body)
			if r.Method != "POST" || string(body) != "hours=2" {
				t.Errorf("redirect %d: %s %q", code, r.Method, body)
			}
			w.WriteHeader(201)
		}))
		srv := httptest.NewServer(h)
		req, _ := http.NewRequest("POST", srv.URL+"/billing/timer", strings.NewReader("hours=2"))
		req.Header.Set(saveHeader, "1")
		res, err := srv.Client().Do(req)
		srv.Close()
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != 201 {
			t.Fatal(res.Status)
		}
	}
}
