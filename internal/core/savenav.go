package core

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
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

	"github.com/CharitonMedia/togavsu/internal/identity"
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
// The browser then goes there as a real page load, so the answer gets its own
// history entry, Back returns to the form, and a reload shows the answer again
// while it is kept. Server errors, the restore hold's answer and pages over
// saveAnswerMax pass through as before, and the page shows them in place.
//
// A kept page is shown again only to the same signed-in session, still signed in,
// for the same user with the same roles: owner checks that on every load, so a
// session that has ended or a user whose roles changed gets the address without it.
const (
	saveHeader      = "Togavsu-Save"
	saveLocation    = "Togavsu-Location"
	saveAnswerParam = "togavsu_answer"
	saveAnswerMax   = 8 << 20
	saveAnswerTTL   = time.Hour
	saveAnswerBytes = 64 << 20 // all kept answers together
)

// answerOwner names who a request is signed in as: the user, the session and its
// roles. ok is false when the request is not signed in or its session has ended.
type answerOwner func(r *http.Request) (who string, ok bool)

// savedAnswer is one held page and the signed-in session it was made for.
type savedAnswer struct {
	session [32]byte
	status  int
	header  http.Header
	body    []byte
	expires time.Time
}

// saveAnswers keeps held pages in memory. A restart forgets them; the address
// then answers as it would without one.
type saveAnswers struct {
	mu    sync.Mutex
	now   func() time.Time
	byTok map[string]*savedAnswer
	order []string // oldest first
	bytes int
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

func (a *saveAnswers) put(ans *savedAnswer) (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	tok := hex.EncodeToString(raw[:])
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.now()
	ans.expires = now.Add(saveAnswerTTL)
	a.byTok[tok] = ans
	a.order = append(a.order, tok)
	a.bytes += len(ans.body)
	// Drop what has expired, then the oldest while over the total.
	for len(a.order) > 0 {
		old := a.byTok[a.order[0]]
		if old != nil && old.expires.After(now) && a.bytes <= saveAnswerBytes {
			break
		}
		if old != nil {
			a.bytes -= len(old.body)
			delete(a.byTok, a.order[0])
		}
		a.order = a.order[1:]
	}
	return tok, nil
}

func (a *saveAnswers) get(tok string, session [32]byte) (*savedAnswer, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	ans, ok := a.byTok[tok]
	if !ok || !ans.expires.After(a.now()) || subtle.ConstantTimeCompare(ans.session[:], session[:]) != 1 {
		return nil, false
	}
	return ans, true
}

func saveNavigation(owner answerOwner, next http.Handler) http.Handler {
	return saveNavigationWith(newSaveAnswers(), owner, next)
}

// ownerKey hashes who is signed in, so a kept page holds no session token.
func ownerKey(owner answerOwner, r *http.Request) ([32]byte, bool) {
	if owner == nil {
		return [32]byte{}, false
	}
	if _, ok := sessionOf(r); !ok {
		return [32]byte{}, false
	}
	// Asked as a page load: a save's own request is a write and carries its form.
	get := r.Clone(r.Context())
	get.Method, get.Body, get.ContentLength = http.MethodGet, http.NoBody, 0
	get.Header = r.Header.Clone()
	get.Header.Del("Content-Type")
	who, ok := owner(get)
	if !ok || who == "" {
		return [32]byte{}, false
	}
	return sha256.Sum256([]byte(who)), true
}

func saveNavigationWith(answers *saveAnswers, owner answerOwner, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Query().Has(saveAnswerParam) {
			if sess, ok := ownerKey(owner, r); ok {
				if ans, ok := answers.get(r.URL.Query().Get(saveAnswerParam), sess); ok {
					h := w.Header()
					for k, v := range ans.header {
						h[k] = append([]string(nil), v...)
					}
					h.Set("Cache-Control", "no-store")
					w.WriteHeader(ans.status)
					_, _ = w.Write(ans.body)
					return
				}
			}
			// Kept no longer, or another session's: the address without the
			// answer, as a reload of a native submit's address would be.
			q := r.URL.Query()
			q.Del(saveAnswerParam)
			u := *r.URL
			u.RawQuery = q.Encode()
			http.Redirect(w, r, u.RequestURI(), http.StatusSeeOther)
			return
		}
		if r.Method != http.MethodPost || r.Header.Get(saveHeader) != "1" {
			next.ServeHTTP(w, r)
			return
		}
		s := &saveWriter{ResponseWriter: w}
		if _, ok := sessionOf(r); ok && owner != nil {
			s.answers, s.owner, s.req = answers, owner, r
		}
		next.ServeHTTP(s, r)
		s.finish()
	})
}

// saveWriter turns a redirect into 204 with saveLocation and drops its body, and
// holds a page answer as savedAnswer.
type saveWriter struct {
	http.ResponseWriter
	wrote bool
	moved bool

	answers *saveAnswers
	owner   answerOwner
	req     *http.Request
	holding bool // a page answer is being kept, not sent
	status  int
	header  http.Header
	buf     bytes.Buffer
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
	sess, ok := ownerKey(s.owner, s.req)
	if !ok {
		s.release()
		return
	}
	tok, err := s.answers.put(&savedAnswer{session: sess, status: s.status, header: s.header, body: append([]byte(nil), s.buf.Bytes()...)})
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
func (a *App) answerOwner(r *http.Request) (string, bool) {
	if r.Header.Get("Authorization") != "" {
		return "", false
	}
	c, err := a.authenticate(r)
	p := c.Principal
	if err != nil || p.UserID == "" || p.SessionID == "" || p.TokenID != "" || p.ModuleID != "" {
		return "", false
	}
	roles := make([]string, 0, len(p.Roles))
	for _, role := range p.Roles {
		roles = append(roles, string(role))
	}
	sort.Strings(roles)
	return fmt.Sprintf("%s|%s|%s|%t", p.UserID, p.SessionID, strings.Join(roles, ","), p.MustChangePassword), true
}
