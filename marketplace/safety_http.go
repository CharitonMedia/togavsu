package marketplace

import (
	"crypto/hmac"
	"io"
	"net"
	"net/http"
	"strings"
	"time"
)

type ipWindow struct {
	Start time.Time
	Count int
}

func (s *Server) clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return host
	}
	for _, cidr := range s.M.config().TrustedProxies {
		_, network, e := net.ParseCIDR(cidr)
		if e == nil && network.Contains(ip) {
			entries := strings.Split(r.Header.Get("X-Forwarded-For"), ",")
			if last := net.ParseIP(strings.TrimSpace(entries[len(entries)-1])); last != nil {
				return last.String()
			}
			break
		}
	}
	return ip.String()
}
func (s *Server) rateLimits(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		report := r.URL.Path == "/v1/reports" || (strings.HasPrefix(r.URL.Path, "/listings/") && strings.HasSuffix(r.URL.Path, "/report"))
		limited := r.Method == http.MethodPost && (r.URL.Path == "/v1/sessions" || r.URL.Path == "/v1/authors" || r.URL.Path == "/operator/login" || report)
		if limited {
			ip := s.clientIP(r)
			now := s.now()
			limit := s.M.config().IPRequestsPerMinute
			key := "auth:" + ip
			if report {
				limit = s.M.config().ReportRequestsPerMinute
				key = "report:" + ip
			}
			s.mu.Lock()
			for key, window := range s.ipWindows {
				if !now.Before(window.Start.Add(time.Minute)) {
					delete(s.ipWindows, key)
				}
			}
			entry := s.ipWindows[key]
			if entry.Start.IsZero() {
				entry.Start = now
			}
			entry.Count++
			s.ipWindows[key] = entry
			s.mu.Unlock()
			if entry.Count > limit {
				writeErr(w, ErrRateLimited)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}
func (s *Server) safetyRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /v1/authors/me", s.apiMe)
	m.HandleFunc("POST /v1/authors/me/verify-email", s.apiResendEmail)
	m.HandleFunc("GET /verify-email", s.pageVerifyEmail)
	m.HandleFunc("POST /v1/authors/me/fee", s.apiFee)
	m.HandleFunc("GET /fee/{id}", s.pageFee)
	m.HandleFunc("POST /fee/{id}", s.formFee)
	m.HandleFunc("POST /v1/stripe/webhook", s.apiStripeWebhook)
	m.HandleFunc("POST /v1/authors/me/domain", s.apiDomain)
	m.HandleFunc("POST /v1/authors/me/domain/verify", s.apiVerifyDomain)
	m.HandleFunc("GET /v1/authors/me/listings/{listing_id}/versions/{version}", s.apiVersionStatus)
	m.HandleFunc("POST /v1/reports", s.apiReport)
	m.HandleFunc("POST /listings/{listing_id}/report", s.formReport)
	m.HandleFunc("POST /operator/listings/{listing_id}/restore", s.formRestore)
	m.HandleFunc("POST /operator/authors/{author_id}/unban", s.formUnban)
	m.HandleFunc("POST /v1/operator/listings/{listing_id}/restore", s.apiRestore)
	m.HandleFunc("POST /v1/operator/authors/{author_id}/unban", s.apiUnban)
}
func (s *Server) apiMe(w http.ResponseWriter, r *http.Request) {
	a, ok := s.author(w, r)
	if ok {
		writeJSON(w, http.StatusOK, authorView(a))
	}
}
func (s *Server) apiResendEmail(w http.ResponseWriter, r *http.Request) {
	a, ok := s.author(w, r)
	if !ok {
		return
	}
	if err := s.M.ResendVerification(a); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]bool{"queued": true})
}
func (s *Server) pageVerifyEmail(w http.ResponseWriter, r *http.Request) {
	if err := s.M.VerifyEmail(r.URL.Query().Get("token")); err != nil {
		writeErr(w, err)
		return
	}
	s.render(w, http.StatusOK, "message.html", map[string]string{"Title": "Email verified", "Message": "Your email is verified. You can return to your marketplace account."})
}
func (s *Server) apiFee(w http.ResponseWriter, r *http.Request) {
	a, ok := s.author(w, r)
	if !ok {
		return
	}
	address, err := s.M.Fee(r.Context(), a)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"checkout_url": address})
}
func (s *Server) pageFee(w http.ResponseWriter, r *http.Request) {
	c, err := s.M.Checkout(r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	s.render(w, http.StatusOK, "fee.html", map[string]any{"C": c, "Dummy": s.M.config().FeeMode == "dummy" && c.Mode == "dummy"})
}
func (s *Server) formFee(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, s.maxJSON)
	if r.ParseForm() != nil || !hmac.Equal([]byte(r.PostForm.Get("csrf")), []byte(r.PathValue("id"))) {
		writeErr(w, ErrForbidden)
		return
	}
	err := s.M.PayDummy(r.PathValue("id"), r.PostForm.Get("card"))
	r.PostForm.Del("card")
	r.Form.Del("card")
	if err != nil {
		writeErr(w, err)
		return
	}
	http.Redirect(w, r, "/fee/"+r.PathValue("id"), http.StatusSeeOther)
}
func (s *Server) apiStripeWebhook(w http.ResponseWriter, r *http.Request) {
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, s.maxJSON))
	if err != nil {
		writeErr(w, invalid("body", "webhook body invalid"))
		return
	}
	if err = s.M.StripeWebhook(r.Header.Get("Stripe-Signature"), b); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
func (s *Server) apiDomain(w http.ResponseWriter, r *http.Request) {
	a, ok := s.author(w, r)
	if !ok {
		return
	}
	var in struct {
		Domain string `json:"domain"`
	}
	if err := decode(r, s.maxJSON, &in); err != nil {
		writeErr(w, err)
		return
	}
	out, err := s.M.SetDomain(a, in.Domain)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}
func (s *Server) apiVerifyDomain(w http.ResponseWriter, r *http.Request) {
	a, ok := s.author(w, r)
	if !ok {
		return
	}
	if err := s.M.VerifyDomain(r.Context(), a); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"domain_verified": true})
}
func (s *Server) apiVersionStatus(w http.ResponseWriter, r *http.Request) {
	a, ok := s.author(w, r)
	if !ok {
		return
	}
	v, err := s.M.VersionStatus(a, r.PathValue("listing_id"), r.PathValue("version"))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"listing_id": r.PathValue("listing_id"), "version": v.Version, "scan_status": v.ScanStatus, "reasons": v.ScanReasons, "scan_errors": v.ScanErrors})
}
func (s *Server) apiReport(w http.ResponseWriter, r *http.Request) {
	var in struct {
		ModuleID     string `json:"module_id"`
		Version      string `json:"version"`
		Reason       string `json:"reason"`
		ContactEmail string `json:"contact_email"`
		Source       string `json:"source"`
	}
	if err := decode(r, s.maxJSON, &in); err != nil {
		writeErr(w, err)
		return
	}
	if err := s.M.Report(s.clientIP(r), Report{ModuleID: in.ModuleID, Version: in.Version, Reason: in.Reason, ContactEmail: in.ContactEmail, Source: in.Source}); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"status": "under_review"})
}

const reportCookie = "togavsu_marketplace_report_csrf"

func (s *Server) formReport(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, s.maxJSON)
	c, err := r.Cookie(reportCookie)
	if err != nil || c.Value == "" || !hmac.Equal([]byte(c.Value), []byte(r.PostFormValue("csrf"))) {
		writeErr(w, ErrForbidden)
		return
	}
	if err = s.M.Report(s.clientIP(r), Report{ModuleID: r.PathValue("listing_id"), Reason: r.PostFormValue("reason"), ContactEmail: r.PostFormValue("contact_email"), Source: "web"}); err != nil {
		writeErr(w, err)
		return
	}
	http.Redirect(w, r, "/listings/"+r.PathValue("listing_id"), http.StatusSeeOther)
}
func (s *Server) formRestore(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.formOperator(w, r); !ok {
		return
	}
	if err := s.M.Restore(r.PathValue("listing_id")); err != nil {
		s.formFailed(w, err)
		return
	}
	http.Redirect(w, r, "/operator?done=restored", http.StatusSeeOther)
}
func (s *Server) formUnban(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.formOperator(w, r); !ok {
		return
	}
	if err := s.M.Unban(r.PathValue("author_id")); err != nil {
		s.formFailed(w, err)
		return
	}
	http.Redirect(w, r, "/operator?done=unbanned", http.StatusSeeOther)
}
func (s *Server) apiRestore(w http.ResponseWriter, r *http.Request) {
	if !s.operator(r) {
		writeErr(w, ErrUnauthorized)
		return
	}
	if err := s.M.Restore(r.PathValue("listing_id")); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"restored": true})
}
func (s *Server) apiUnban(w http.ResponseWriter, r *http.Request) {
	if !s.operator(r) {
		writeErr(w, ErrUnauthorized)
		return
	}
	if err := s.M.Unban(r.PathValue("author_id")); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"unbanned": true})
}
