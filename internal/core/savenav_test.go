package core

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/identity"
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

// A save answered with a page of its own is kept for the session and reached by a
// real page load, so Back returns to the form and a reload shows the answer again.
func TestSaveNavigationKeepsAPageAnswer(t *testing.T) {
	answers := newSaveAnswers()
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	answers.now = func() time.Time { return now }
	var page = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "script-src 'nonce-abc'")
		http.SetCookie(w, &http.Cookie{Name: "togavsu_csrf", Value: "fresh"})
		_, _ = w.Write([]byte("<p>Map the columns</p>"))
	}
	// Who each session is; a session that ends is taken out.
	who := map[string]string{"sess-1": "user-1|s1|staff|false", "sess-2": "user-2|s2|admin|false"}
	owner := func(r *http.Request) (string, bool) {
		if r.Method != http.MethodGet || r.Body != http.NoBody && r.ContentLength != 0 {
			t.Errorf("owner asked as %s with a body", r.Method)
		}
		c, err := r.Cookie(identity.SessionCookie("").Name)
		if err != nil {
			return "", false
		}
		w, ok := who[c.Value]
		return w, ok
	}
	h := saveNavigationWith(answers, owner, http.HandlerFunc(page))
	session := &http.Cookie{Name: identity.SessionCookie("").Name, Value: "sess-1"}
	post := httptest.NewRequest(http.MethodPost, "/trust/bank/acct-1/import?from=list", strings.NewReader("x"))
	post.Header.Set(saveHeader, "1")
	post.AddCookie(session)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, post)
	loc := w.Header().Get(saveLocation)
	if w.Code != http.StatusNoContent || w.Body.Len() != 0 || !strings.HasPrefix(loc, "/trust/bank/acct-1/import?") || !strings.Contains(loc, "from=list") || !strings.Contains(loc, saveAnswerParam+"=") {
		t.Fatalf("save: %d %v %q", w.Code, w.Header(), w.Body.String())
	}
	if w.Header().Get("Set-Cookie") == "" || w.Header().Get("Content-Security-Policy") != "" {
		t.Fatalf("cookies go with the 204, the page's headers with the page: %v", w.Header())
	}
	get := func(c *http.Cookie) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, loc, nil)
		if c != nil {
			r.AddCookie(c)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	for i := 0; i < 2; i++ { // the load, then a reload
		g := get(session)
		if g.Code != http.StatusOK || g.Body.String() != "<p>Map the columns</p>" || g.Header().Get("Content-Security-Policy") != "script-src 'nonce-abc'" || g.Header().Get("Cache-Control") != "no-store" || g.Header().Get("Set-Cookie") != "" {
			t.Fatalf("load %d: %d %v %q", i, g.Code, g.Header(), g.Body.String())
		}
	}
	// Another session, no session, or once it has expired: the address without it.
	for name, c := range map[string]*http.Cookie{"other": {Name: session.Name, Value: "sess-2"}, "none": nil} {
		g := get(c)
		if g.Code != http.StatusSeeOther || g.Header().Get("Location") != "/trust/bank/acct-1/import?from=list" || strings.Contains(g.Body.String(), "Map") {
			t.Fatalf("%s: %d %v %q", name, g.Code, g.Header(), g.Body.String())
		}
	}
	// The same user with other roles, then with the session ended.
	who["sess-1"] = "user-1|s1|admin|false"
	if g := get(session); g.Code != http.StatusSeeOther {
		t.Fatalf("roles changed: %d %q", g.Code, g.Body.String())
	}
	who["sess-1"] = "user-1|s1|staff|false"
	if g := get(session); g.Code != http.StatusOK {
		t.Fatalf("roles back: %d %q", g.Code, g.Body.String())
	}
	delete(who, "sess-1")
	if g := get(session); g.Code != http.StatusSeeOther {
		t.Fatalf("session ended: %d %q", g.Code, g.Body.String())
	}
	who["sess-1"] = "user-1|s1|staff|false"
	now = now.Add(saveAnswerTTL + time.Second)
	if g := get(session); g.Code != http.StatusSeeOther {
		t.Fatalf("expired: %d %q", g.Code, g.Body.String())
	}

	// A save whose session is gone by the time it answers shows its page in place.
	gone := saveNavigationWith(answers, owner, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		delete(who, "sess-1")
		page(w, r)
	}))
	post = httptest.NewRequest(http.MethodPost, "/me/password", strings.NewReader("x"))
	post.Header.Set(saveHeader, "1")
	post.AddCookie(session)
	w = httptest.NewRecorder()
	gone.ServeHTTP(w, post)
	if w.Code != http.StatusOK || w.Body.String() != "<p>Map the columns</p>" || w.Header().Get(saveLocation) != "" {
		t.Fatalf("ended by the save: %d %v %q", w.Code, w.Header(), w.Body.String())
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
		"restore hold": {http.StatusServiceUnavailable, map[string]string{"Content-Type": "text/html", "Togavsu-Unavailable": "held"}, "<p>held</p>"},
		"held 4xx":     {http.StatusConflict, map[string]string{"Content-Type": "text/html", "Togavsu-Unavailable": "held"}, "<p>held</p>"},
		"file":         {http.StatusOK, map[string]string{"Content-Type": "text/html", "Content-Disposition": "attachment; filename=a.html"}, "<p>file</p>"},
		"json":         {http.StatusOK, map[string]string{"Content-Type": "application/json"}, `{"ok":true}`},
		"too big":      {http.StatusOK, map[string]string{"Content-Type": "text/html"}, big},
	}
	for name, c := range cases {
		h := saveNavigationWith(newSaveAnswers(), func(*http.Request) (string, bool) { return "user-1|s1|staff|false", true }, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
	if _, ok := a.get(toks[0], sess); ok {
		t.Fatal("the oldest is still kept")
	}
	if _, ok := a.get(toks[len(toks)-1], sess); !ok {
		t.Fatal("the newest is gone")
	}
}
