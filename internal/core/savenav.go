package core

import (
	"bufio"
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/help"
	"github.com/CharitonMedia/togavsu/internal/identity"
	"github.com/CharitonMedia/togavsu/internal/modules"
)

// The shell sends a form save by fetch while a restore could be near
// (web/static/restore-notice.js), so a save that meets the maintenance page keeps
// the page and what was typed in it. A fetch can't follow a redirect to another
// site under the shell's connect-src, though a native submit can: a payment plan's
// card authorization sends staff to the payment provider that way. So a save marked
// with saveHeader gets each redirect back as 204 with saveLocation, and the page
// goes there itself, as the native submit would have.
//
// A save answered with a page of its own, like a bank statement upload's column
// mapping, is held here too: the page is kept for the signed-in session and the
// answer is 204 with saveLocation set to the form's address plus saveAnswerParam.
// The browser fetches that one-time answer before replacing the form, so a
// maintenance page or a restart between the POST and GET cannot destroy the form.
// The answer gets a history entry only once its body has arrived.
//
// The page is shown once, on that load, which comes moments after the save made
// it: it is the save's answer, delivered, and nothing re-reads it later. A reload
// or a later visit to the address goes back to the page the form was on, where
// the form checks access as it always does. Server errors, the restore hold's answer and pages over
// saveAnswerMax pass through as before, and the page shows them in place.
//
// Even that one load needs the same session, still signed in, for the same user
// with the same roles, at the address the save was made to: owner checks it. It also
// needs every matter that session could read when the page was made to be readable
// still, by the same domain.Decide every matter read applies. A change that shuts the
// user out of any of them, after the page was made, keeps the page from them. This is
// the one place a kept page is shown, so every page a save keeps is checked here.
const (
	saveHeader        = "Togavsu-Save"
	saveLocation      = "Togavsu-Location"
	saveAnswerParam   = "togavsu_answer"
	saveAnswerHeader  = "Togavsu-Answer"
	saveAnswerMax     = 8 << 20
	saveAnswerTTL     = domain.SavedAnswerTTL     // from the save's answer to the browser's load
	saveAnswerBack    = domain.SavedAnswerBackTTL // how long a shown answer's address leads back
	saveAnswerEntries = domain.SavedAnswerEntries // bound even empty responses and navigation records
	saveAnswerBytes   = 64 << 20                  // all kept answers together
)

// answerViewer is who a request is signed in as, the user, the session and its roles,
// and every matter it can read now.
type answerViewer struct {
	who      string
	readable map[domain.ID]bool
}

// stillReads reports whether v can read every matter in made, what a page's maker
// could read when the page was made.
func (v answerViewer) stillReads(made map[domain.ID]bool) bool {
	for id := range made {
		if !v.readable[id] {
			return false
		}
	}
	return true
}

// answerOwner names who a request is signed in as and what it can read. ok is false
// when the request is not signed in, its session has ended, or what it can read
// can't be told.
type answerOwner func(r *http.Request) (v answerViewer, ok bool)

// savedAnswer is one held page and the signed-in session it was made for.
type savedAnswer struct {
	session  [32]byte
	path     string             // the address the save was made to, the only one it shows at
	readable map[domain.ID]bool // the matters its maker could read when it was made
	status   int
	header   http.Header
	body     []byte
	expires  time.Time
	back     string // the form's page, for a reload once it has been shown
	shown    bool
}

// saveAnswers keeps held pages in memory. A restart forgets them; the address
// then answers as it would without one.
type saveAnswers struct {
	mu       sync.Mutex
	now      func() time.Time
	byTok    map[string]*savedAnswer
	order    []string // oldest first
	bytes    int      // body storage
	metadata int      // conservative allowance for entries, strings, headers and readable maps
}

func newSaveAnswers() *saveAnswers {
	return &saveAnswers{now: time.Now, byTok: map[string]*savedAnswer{}}
}

func sessionOf(r *http.Request) ([32]byte, bool) {
	c, err := r.Cookie(identity.SessionCookie("").Name)
	if err != nil || c.Value == "" {
		return [32]byte{}, false
	}
	return sha256.Sum256([]byte(c.Value)), true
}

// metadataBytes conservatively accounts for retained strings, map entries and
// per-entry overhead. The entry limit separately bounds small navigation records.
func (k *savedAnswer) metadataBytes() int {
	n := 512 + len(k.path) + len(k.back)
	for id := range k.readable {
		n += 128 + len(id)
	}
	for name, values := range k.header {
		n += 128 + len(name)
		for _, value := range values {
			n += 32 + len(value)
		}
	}
	return n
}

// remove and expire are called under mu. A delivered record has a longer TTL
// than a pending answer, so expiration is not ordered by insertion time.
func (a *saveAnswers) remove(tok string) {
	if old := a.byTok[tok]; old != nil {
		a.bytes -= len(old.body)
		a.metadata -= old.metadataBytes()
		delete(a.byTok, tok)
	}
}

func (a *saveAnswers) expire(now time.Time) {
	kept := a.order[:0]
	for _, tok := range a.order {
		if old := a.byTok[tok]; old != nil && old.expires.After(now) {
			kept = append(kept, tok)
		} else {
			a.remove(tok)
		}
	}
	clear(a.order[len(kept):])
	a.order = kept
}

func (a *saveAnswers) put(ans *savedAnswer) (string, error) {
	cost := ans.metadataBytes()
	if cost+len(ans.body) > saveAnswerBytes {
		return "", errors.New("core: saved answer exceeds cache budget")
	}
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	tok := hex.EncodeToString(raw[:])
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.now()
	a.expire(now)
	// Evict the oldest records until both limits admit the new answer.
	var trim int
	for i, oldest := range a.order {
		if len(a.order)-i < saveAnswerEntries && a.bytes+a.metadata+cost+len(ans.body) <= saveAnswerBytes {
			break
		}
		a.remove(oldest)
		trim = i + 1
	}
	clear(a.order[:trim])
	a.order = a.order[trim:]
	ans.expires = now.Add(saveAnswerTTL)
	a.byTok[tok] = ans
	a.order = append(a.order, tok)
	a.bytes += len(ans.body)
	a.metadata += cost
	return tok, nil
}

// take hands over a kept page once. After that the token only leads back to the
// form's page, for the same session, for saveAnswerBack.
func (a *saveAnswers) take(tok, path string, session [32]byte) (ans *savedAnswer, back string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.now()
	a.expire(now)
	k, ok := a.byTok[tok]
	if !ok || k.path != path || !hmac.Equal(k.session[:], session[:]) {
		return nil, ""
	}
	if k.shown {
		return nil, k.back
	}
	shown := *k
	a.bytes -= len(k.body)
	a.metadata -= k.metadataBytes()
	k.body, k.header, k.readable, k.shown = nil, nil, nil, true
	k.expires = now.Add(saveAnswerBack)
	a.metadata += k.metadataBytes()
	return &shown, ""
}

// sameSiteBack is the page a save's form was on, from its Referer, as a path on
// this site, or "" when that is not known.
func sameSiteBack(r *http.Request) string {
	ref, err := url.Parse(r.Referer())
	if err != nil || ref.Host != r.Host || (ref.Scheme != "https" && ref.Scheme != "http") || !strings.HasPrefix(ref.Path, "/") || strings.HasPrefix(ref.Path, "//") {
		return ""
	}
	q := ref.Query()
	q.Del(saveAnswerParam)
	u := url.URL{Path: ref.Path, RawQuery: q.Encode()}
	return u.RequestURI()
}

func saveNavigation(owner answerOwner, next http.Handler) http.Handler {
	return saveNavigationWith(newSaveAnswers(), owner, next)
}

// ownerKey hashes who is signed in, so a kept page holds no session token, and gives
// what they can read now.
func ownerKey(owner answerOwner, r *http.Request) ([32]byte, answerViewer, bool) {
	if owner == nil {
		return [32]byte{}, answerViewer{}, false
	}
	if _, ok := sessionOf(r); !ok {
		return [32]byte{}, answerViewer{}, false
	}
	// Asked as a page load: a save's own request is a write and carries its form.
	get := r.Clone(context.WithValue(r.Context(), passiveCallKey{}, true))
	var emptyLength int64
	get.Method, get.Body, get.ContentLength = http.MethodGet, http.NoBody, emptyLength
	get.Header = r.Header.Clone()
	get.Header.Del("Content-Type")
	v, ok := owner(get)
	if !ok || v.who == "" {
		return [32]byte{}, answerViewer{}, false
	}
	return sha256.Sum256([]byte(v.who)), v, true
}

func saveNavigationWith(answers *saveAnswers, owner answerOwner, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Query().Has(saveAnswerParam) {
			if sess, viewer, ok := ownerKey(owner, r); ok {
				ans, back := answers.take(r.URL.Query().Get(saveAnswerParam), r.URL.Path, sess)
				if ans != nil && !viewer.stillReads(ans.readable) {
					// Shut out of a matter the page may show: it goes, unshown.
					ans, back = nil, ans.back
				}
				if back != "" {
					w.Header().Set("Cache-Control", "no-store")
					http.Redirect(w, r, back, http.StatusSeeOther)
					return
				}
				if ans != nil {
					h := w.Header()
					for k, v := range ans.header {
						h[k] = append([]string(nil), v...)
					}
					h.Set("Cache-Control", "no-store")
					h.Set(saveAnswerHeader, "1")
					w.WriteHeader(ans.status)
					_, _ = w.Write(ans.body)
					return
				}
			}
			// Not kept, or another session's: the address without the answer.
			q := r.URL.Query()
			q.Del(saveAnswerParam)
			u := *r.URL
			u.RawQuery = q.Encode()
			target := u.RequestURI()
			if !strings.HasPrefix(target, "/") || strings.HasPrefix(u.Path, "//") || strings.Contains(u.Path, "\\") {
				target = "/"
			}
			http.Redirect(w, r, target, http.StatusSeeOther)
			return
		}
		if r.Method != http.MethodPost || r.Header.Get(saveHeader) != "1" {
			next.ServeHTTP(w, r)
			return
		}
		ctx, proxyErr := modules.WithProxyError(r.Context())
		r = r.WithContext(ctx)
		s := &saveWriter{ResponseWriter: w, proxyErr: proxyErr}
		if sess, viewer, ok := ownerKey(owner, r); ok {
			s.answers, s.owner, s.req = answers, owner, r
			s.beforeSession, s.beforeReadable = sess, viewer.readable
		}
		next.ServeHTTP(s, r)
		s.finish()
	})
}

// saveWriter turns a redirect into 204 with saveLocation and drops its body, and
// holds a page answer as savedAnswer.
type saveWriter struct {
	http.ResponseWriter
	proxyErr *modules.ProxyError
	wrote    bool
	moved    bool

	answers        *saveAnswers
	owner          answerOwner
	req            *http.Request
	beforeSession  [32]byte
	beforeReadable map[domain.ID]bool
	holding        bool // a page answer is being kept, not sent
	status         int
	header         http.Header
	buf            bytes.Buffer
}

// holdable tells whether a save's answer is a page to keep for its own load.
func (s *saveWriter) holdable(code int) bool {
	h := s.Header()
	if s.answers == nil || code < http.StatusOK || code >= http.StatusInternalServerError || code == http.StatusNoContent {
		return false
	}
	if h.Get("Togavsu-Unavailable") != "" || strings.HasPrefix(strings.ToLower(strings.TrimSpace(h.Get("Content-Disposition"))), "attachment") {
		return false
	}
	return strings.HasPrefix(strings.ToLower(h.Get("Content-Type")), "text/html")
}

func (s *saveWriter) WriteHeader(code int) {
	if s.wrote {
		return
	}
	s.wrote = true
	// A handler's own gateway error can carry important payment instructions.
	// Distinguish that response from a legacy proxy's unmarked gateway error.
	switch code {
	case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		if s.proxyErr != nil && s.proxyErr.Err != nil {
			s.Header().Del("Togavsu-Save-Response")
		} else if s.Header().Get("Togavsu-Unavailable") == "" {
			s.Header().Set("Togavsu-Save-Response", "1")
		}
	}
	// Let fetch follow method-preserving redirects with the original body.
	if code == http.StatusTemporaryRedirect || code == http.StatusPermanentRedirect {
		s.ResponseWriter.WriteHeader(code)
		return
	}
	if code >= http.StatusMultipleChoices && code < http.StatusBadRequest && code != http.StatusNotModified {
		if loc := s.Header().Get("Location"); loc != "" {
			h := s.Header()
			h.Del("Location")
			h.Del("Content-Type")
			h.Del("Content-Length")
			h.Set(saveLocation, loc)
			h.Set("Cache-Control", "no-store")
			s.moved = true
			s.ResponseWriter.WriteHeader(http.StatusNoContent)
			return
		}
	}
	if s.holdable(code) {
		s.holding, s.status = true, code
		// The page's headers go with the page; cookies go now, with the 204.
		s.header = http.Header{}
		for k, v := range s.Header() {
			if k == "Set-Cookie" {
				continue
			}
			s.header[k] = append([]string(nil), v...)
		}
		s.header.Del("Content-Length")
		// Bare area pages do not always declare a policy. A kept answer is
		// same-origin HTML and must not be replayed under a weaker policy.
		// Keep any explicit policy unchanged.
		if s.header.Get("Content-Security-Policy") == "" {
			s.header.Set("Content-Security-Policy", help.CSP)
		}
		return
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *saveWriter) Write(b []byte) (int, error) {
	if !s.wrote {
		s.WriteHeader(http.StatusOK)
	}
	if s.moved {
		return len(b), nil
	}
	if s.holding {
		if s.buf.Len()+len(b) <= saveAnswerMax {
			return s.buf.Write(b)
		}
		// Too big to keep: send it as it came, and the page shows it in place.
		s.release()
	}
	return s.ResponseWriter.Write(b)
}

// release sends a held answer as it came.
func (s *saveWriter) release() {
	s.holding = false
	s.ResponseWriter.WriteHeader(s.status)
	_, _ = s.ResponseWriter.Write(s.buf.Bytes())
	s.buf.Reset()
}

// finish keeps a held page and answers 204 with its address.
func (s *saveWriter) finish() {
	if !s.holding {
		return
	}
	// Who is signed in once the save is done: a save that ends the session, or
	// starts another, shows its answer in place.
	sess, viewer, ok := ownerKey(s.owner, s.req)
	if !ok || sess != s.beforeSession {
		s.release()
		return
	}
	// Include matters visible before the handler rendered the response. A matter
	// that becomes unreadable during rendering must not disappear from the held page's checks.
	readable := make(map[domain.ID]bool, len(s.beforeReadable)+len(viewer.readable))
	for id := range s.beforeReadable {
		readable[id] = true
	}
	for id := range viewer.readable {
		readable[id] = true
	}
	tok, err := s.answers.put(&savedAnswer{session: sess, path: s.req.URL.Path, readable: readable, status: s.status, header: s.header, body: append([]byte(nil), s.buf.Bytes()...), back: sameSiteBack(s.req)})
	if err != nil {
		s.release()
		return
	}
	s.holding = false
	q := s.req.URL.Query()
	q.Set(saveAnswerParam, tok)
	u := url.URL{Path: s.req.URL.Path, RawQuery: q.Encode()}
	h := s.Header()
	for k := range h {
		if k != "Set-Cookie" {
			h.Del(k)
		}
	}
	h.Set(saveLocation, u.RequestURI())
	h.Set(saveAnswerHeader, "1")
	// Load sandboxed module HTML as a real document so the browser enforces
	// every response policy, including the proxy's opaque-origin sandbox.
	for _, policy := range s.header.Values("Content-Security-Policy") {
		for _, part := range strings.FieldsFunc(policy, func(r rune) bool { return r == ';' || r == ',' }) {
			if words := strings.Fields(part); len(words) > 0 && strings.EqualFold(words[0], "sandbox") {
				h.Set("Togavsu-Frame-Answer", "1")
			}
		}
	}
	h.Set("Cache-Control", "no-store")
	s.ResponseWriter.WriteHeader(http.StatusNoContent)
}

func (s *saveWriter) Flush() {
	if s.holding {
		return
	}
	if f, ok := s.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (s *saveWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if h, ok := s.ResponseWriter.(http.Hijacker); ok {
		return h.Hijack()
	}
	return nil, nil, errors.New("core: the save response can't be taken over")
}

func (s *saveWriter) Unwrap() http.ResponseWriter { return s.ResponseWriter }

// answerOwner authenticates r as a page load and names its signed-in session:
// the user, the session, its roles and whether it must change its password.
// Any other caller, such as a bearer token or a module, is not one.
func (a *App) answerOwner(r *http.Request) (answerViewer, bool) {
	if r.Header.Get("Authorization") != "" {
		return answerViewer{}, false
	}
	c, err := a.authenticate(r)
	p := c.Principal
	if err != nil || p.UserID == "" || p.SessionID == "" || p.TokenID != "" || p.ModuleID != "" {
		return answerViewer{}, false
	}
	readable, err := a.Practice.ReadableMatters(r.Context(), p)
	if err != nil {
		return answerViewer{}, false
	}
	roles := make([]string, 0, len(p.Roles))
	for _, role := range p.Roles {
		roles = append(roles, string(role))
	}
	sort.Strings(roles)
	who := fmt.Sprintf("%s|%s|%s|%t", p.UserID, p.SessionID, strings.Join(roles, ","), p.MustChangePassword)
	// Bind both sides of the save and its later replay to the live module,
	// version and grants. A disabled or replaced module cannot replay old HTML.
	if a.Modules != nil {
		id := ""
		if d := modules.DomainOf(r.URL.Path); d != "" {
			id, err = a.Modules.Replacement(r.Context(), d)
			if err != nil {
				return answerViewer{}, false
			}
		} else if strings.HasPrefix(r.URL.Path, "/m/") {
			id, _, _ = strings.Cut(strings.TrimPrefix(r.URL.Path, "/m/"), "/")
		}
		if id != "" {
			in, err := a.Modules.Installed(r.Context(), id)
			if err != nil || !in.Enabled {
				return answerViewer{}, false
			}
			grants, err := a.Modules.IssueContext(r.Context(), p, id, "")
			if err != nil {
				return answerViewer{}, false
			}
			who += fmt.Sprintf("|module:%q:%q:%q:%q", id, in.Version, in.TokenID, grants.AllowedOperations)
		}
	}
	return answerViewer{who: who, readable: readable}, true
}
