package core

import (
	"bufio"
	"errors"
	"net"
	"net/http"
)

// The shell sends a form save by fetch while a restore could be near
// (web/static/restore-notice.js), so a save that meets the maintenance page keeps
// the page and what was typed in it. A fetch can't follow a redirect to another
// site under the shell's connect-src, though a native submit can: a payment plan's
// card authorization sends staff to the payment provider that way. So a save marked
// with saveHeader gets each redirect back as 204 with saveLocation, and the page
// goes there itself, as the native submit would have.
const (
	saveHeader   = "Togavsu-Save"
	saveLocation = "Togavsu-Location"
)

func saveNavigation(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.Header.Get(saveHeader) != "1" {
			next.ServeHTTP(w, r)
			return
		}
		next.ServeHTTP(&saveWriter{ResponseWriter: w}, r)
	})
}

// saveWriter turns a redirect into 204 with saveLocation and drops its body.
type saveWriter struct {
	http.ResponseWriter
	wrote bool
	moved bool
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
	s.ResponseWriter.WriteHeader(code)
}

func (s *saveWriter) Write(b []byte) (int, error) {
	if !s.wrote {
		s.WriteHeader(http.StatusOK)
	}
	if s.moved {
		return len(b), nil
	}
	return s.ResponseWriter.Write(b)
}

func (s *saveWriter) Flush() {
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
