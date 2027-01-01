package core

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/mail"
	"net/url"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/identity"
)

// grantClientAccessOperation names grantClientAccess answers in core_idempotency.
const grantClientAccessOperation = "grantClientAccess"

// clientAccessRoutes mounts CORE-14 client portal access management.
func (a *App) clientAccessRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/v1/client-access", a.getClientAccessJSON)
	m.HandleFunc("POST /api/v1/client-access", a.grantClientAccessJSON)
	m.HandleFunc("POST /api/v1/client-access/{user_id}/temporary-password", a.tempPasswordClientAccessJSON)
	m.HandleFunc("POST /api/v1/client-access/{user_id}/deactivate", a.deactivateClientAccessJSON)
	m.HandleFunc("POST /api/v1/client-access/{user_id}/reactivate", a.reactivateClientAccessJSON)
}

// changePasswordPath is where the firm's people replace a temporary password an admin
// gave them. Clients do it at /portal/security.
const changePasswordPath = "/change-password"

const codePasswordChange = "password_change_required"

func errPasswordChange() error {
	return &domain.APIError{Code: codePasswordChange, Message: "change your password before continuing"}
}

// passwordChangeGate holds a user with must_change_password at the page that changes it
// and answers 403 password_change_required on every other API or /mcp call (CORE-14).
// Static assets stay open so the security page can load; every other page redirects.
func (a *App) passwordChangeGate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r = memoCaller(r)
		if a.holdPasswordChange(w, r) {
			return
		}
		next.ServeHTTP(w, r)
	})
}

// holdPasswordChange writes the password-change answer and reports true when a
// user signed in with a temporary password may not continue. Callers use it
// before a staff-screen 404 or a replacement module sees the request.
func (a *App) holdPasswordChange(w http.ResponseWriter, r *http.Request) bool {
	path := r.URL.Path
	if path == "/api/v1/me/password" || path == "/api/v1/auth/logout" ||
		path == "/portal/security" || path == "/portal/security/totp" || path == "/portal/security/totp/confirm" ||
		path == "/portal/sign-out" || path == changePasswordPath || path == "/logout" || path == "/recover" || path == "/recover/confirm" || path == firstPasswordPath || passwordChangeStatic(path) ||
		(r.Method == http.MethodGet && passivePath(path)) {
		return false
	}
	c, err := a.caller(r)
	if err != nil || !c.Principal.MustChangePassword {
		return false
	}
	if strings.HasPrefix(path, "/api/") || path == "/mcp" {
		writeErr(w, errPasswordChange())
		return true
	}
	http.Redirect(w, r, afterSignInPath(c.Principal), http.StatusSeeOther)
	return true
}

func passwordChangeStatic(path string) bool {
	if uiOpenPath(path) {
		return true
	}
	for _, p := range staticPrefixes {
		if strings.HasPrefix(path, p) {
			return true
		}
	}
	return false
}

func (a *App) clientAccessCaller(w http.ResponseWriter, r *http.Request, write bool) (domain.Principal, bool) {
	p, err := a.principal(r)
	if err != nil {
		writeErr(w, err)
		return p, false
	}
	return a.clientAccessPrincipal(w, r, p, write)
}

// clientAccessPrincipal checks staff access after the caller has resolved p once.
func (a *App) clientAccessPrincipal(w http.ResponseWriter, r *http.Request, p domain.Principal, write bool) (domain.Principal, bool) {
	if err := clientAccessStaff(p); err != nil {
		writeErr(w, err)
		return p, false
	}
	scope := "client_access:read"
	if write {
		scope = "client_access:write"
	}
	c, err := a.caller(r)
	if err != nil {
		writeErr(w, err)
		return p, false
	}
	if err := c.RequireScopes(scope); err != nil {
		writeErr(w, shared(err))
		return p, false
	}
	return p, true
}

func clientAccessStaff(p domain.Principal) error {
	if p.UserID.IsZero() && p.ModuleID == "" {
		return domain.Unauthenticated("sign in is required")
	}
	if p.HasRole(domain.RoleAdmin) || p.HasRole(domain.RoleAttorney) || p.HasRole(domain.RoleStaff) {
		return nil
	}
	return domain.Forbidden("admin, attorney, or staff role is required")
}

func clientOnlyUser(u domain.User) error {
	roles, err := domain.ParseRoles(u.Roles)
	if err != nil {
		return err
	}
	if len(roles) != 1 || roles[0] != domain.RoleClient {
		return domain.Conflict("user holds a role besides client")
	}
	return nil
}

func (a *App) getClientAccessJSON(w http.ResponseWriter, r *http.Request) {
	p, ok := a.clientAccessCaller(w, r, false)
	if !ok {
		return
	}
	contact := domain.ID(strings.TrimSpace(r.URL.Query().Get("contact_id")))
	if contact.IsZero() {
		writeErr(w, domain.Invalid("contact_id", "contact_id is required"))
		return
	}
	if err := a.Practice.AssertReadableClientParty(r.Context(), p, contact); err != nil {
		writeErr(w, err)
		return
	}
	u, found, err := a.Identity.UserByContact(r.Context(), contact)
	if err != nil {
		writeErr(w, err)
		return
	}
	if !found {
		writeErr(w, domain.NotFound("client_access"))
		return
	}
	if err := clientOnlyUser(u); err != nil {
		writeErr(w, err)
		return
	}
	last, err := a.Identity.LastSignInAt(r.Context(), u.ID)
	if err != nil {
		writeErr(w, err)
		return
	}
	out := map[string]any{
		"user_id": u.ID, "email": u.Email, "active": u.Active,
		"must_change_password": u.MustChangePassword,
		"granted_at":           u.CreatedAt.UTC().Format(time.RFC3339),
	}
	if last != nil {
		out["last_sign_in_at"] = last.UTC().Format(time.RFC3339)
	} else {
		out["last_sign_in_at"] = nil
	}
	writeJSON(w, http.StatusOK, out)
}

func (a *App) grantClientAccessJSON(w http.ResponseWriter, r *http.Request) {
	p, ok := a.clientInvitationCaller(w, r)
	if !ok {
		return
	}
	var body struct {
		ContactID domain.ID `json:"contact_id"`
		Email     string    `json:"email"`
		// ChooseUntil asks for a link the client can choose their own password with.
		ChooseUntil *time.Time `json:"choose_password_until,omitempty"`
	}
	if err := decode(r, &body); err != nil {
		writeErr(w, err)
		return
	}
	if body.ContactID.IsZero() {
		writeErr(w, domain.Invalid("contact_id", "contact_id is required"))
		return
	}
	// A repeat with the same Idempotency-Key answers the first grant: no second
	// temporary password and no second email.
	idemKey := r.Header.Get("Idempotency-Key")
	idemBody, err := json.Marshal(body)
	if err != nil {
		writeErr(w, err)
		return
	}
	if idemKey != "" && a.Pool != nil {
		if res, ok, err := a.idemStored(r.Context(), p, grantClientAccessOperation, idemKey, idemBody); err != nil {
			writeErr(w, err)
			return
		} else if ok {
			writeJSON(w, res.Status, res.Body)
			return
		}
	}
	moduleGrant := p.ModuleID != "" && p.UserID.IsZero()
	if until := body.ChooseUntil; until != nil {
		if moduleGrant {
			writeErr(w, domain.Forbidden("only a staff member can keep a choose-a-password link open"))
			return
		}
		if now := time.Now(); !until.After(now) || until.After(now.Add(domain.FirstPasswordMax)) {
			writeErr(w, domain.Invalid("choose_password_until", "choose a time within the next 60 days"))
			return
		}
	}
	if moduleGrant {
		id, err := domain.ParseID(string(body.ContactID))
		if err != nil {
			writeErr(w, domain.Invalid("contact_id", "enter a valid contact id"))
			return
		}
		body.ContactID = id
	}
	var eligibility error
	if moduleGrant {
		eligibility = a.Practice.AssertModuleClientInvitation(r.Context(), p, body.ContactID)
	} else {
		eligibility = a.Practice.AssertReadableClientParty(r.Context(), p, body.ContactID)
	}
	if eligibility != nil {
		writeErr(w, eligibility)
		return
	}
	if moduleGrant {
		if _, found, err := a.Identity.UserByContact(r.Context(), body.ContactID); err != nil {
			writeErr(w, err)
			return
		} else if found {
			writeErr(w, domain.Conflict("contact already has portal access"))
			return
		}
	}
	email := strings.TrimSpace(body.Email)
	if moduleGrant || email == "" {
		email = a.Practice.PrimaryContactEmail(r.Context(), body.ContactID)
	}
	if email == "" {
		writeErr(w, domain.Invalid("email", "contact has no primary email"))
		return
	}
	if moduleGrant {
		if addr, err := mail.ParseAddress(email); err != nil || addr.Address != email {
			writeErr(w, domain.Invalid("email", "set a valid primary email for the contact"))
			return
		}
	}
	temp, err := identity.TemporaryPassword()
	if err != nil {
		writeErr(w, err)
		return
	}
	u, found, err := a.Identity.UserByContact(r.Context(), body.ContactID)
	if err != nil {
		writeErr(w, err)
		return
	}
	created := false
	if found {
		if moduleGrant {
			writeErr(w, domain.Conflict("contact already has portal access"))
			return
		}
		if err := clientOnlyUser(u); err != nil {
			writeErr(w, err)
			return
		}
		if err := a.Identity.SetTemporaryPassword(r.Context(), p, u.ID, temp); err != nil {
			writeErr(w, err)
			return
		}
		u, err = a.Identity.GetUser(r.Context(), u.ID)
		if err != nil {
			writeErr(w, err)
			return
		}
	} else {
		name, err := a.Practice.ContactDisplayName(r.Context(), body.ContactID)
		if err != nil {
			writeErr(w, err)
			return
		}
		u, err = a.Identity.CreateClientPortalUser(r.Context(), p, name, email, body.ContactID, temp)
		if err != nil {
			writeErr(w, err)
			return
		}
		created = true
	}
	mailStatus := a.mailClientAccess(r.Context(), u.Name, u.Email, temp, moduleGrant || body.ChooseUntil != nil)
	_ = a.publish(r.Context(), p, "client_access.granted", "user", u.ID, "Client portal access granted")
	answer := map[string]any{
		"user_id": u.ID, "created": created, "email": u.Email, "mail_status": mailStatus,
	}
	if idemKey != "" && a.Pool != nil {
		// The grant is already made, so the answer is kept after it, not with it. A
		// crash in between leaves no saved answer, and a repeat then sets a new password.
		if _, _, err := a.idempotentTx(context.WithoutCancel(r.Context()), p, grantClientAccessOperation, idemKey, idemBody, func(context.Context) (idemResult, error) {
			return idemResult{Status: http.StatusOK, Body: answer}, nil
		}); err != nil {
			log.Printf("client access: the answer for an Idempotency-Key was not saved: %v", err)
		}
	}
	// The link goes to the visitor who is on the page now. It is never kept: a repeat of
	// this request answers without one.
	if moduleGrant {
		if link := a.firstPasswordLink(r, u.ID); link != "" {
			answer["choose_password_path"] = link
		}
	} else if created && body.ChooseUntil != nil {
		// Staff can already read a client's temporary password, so this tells them no more.
		if token, err := a.Identity.OfferFirstPassword(r.Context(), u.ID, body.ChooseUntil); err == nil {
			answer["choose_password_path"] = firstPasswordPath + "?" + url.Values{"token": {token}}.Encode()
		}
	}
	writeJSON(w, http.StatusOK, answer)
}

func (a *App) tempPasswordClientAccessJSON(w http.ResponseWriter, r *http.Request) {
	p, ok := a.clientAccessCaller(w, r, true)
	if !ok {
		return
	}
	u, err := a.loadClientAccessUser(r.Context(), p, domain.ID(r.PathValue("user_id")))
	if err != nil {
		writeErr(w, err)
		return
	}
	temp, err := identity.TemporaryPassword()
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := a.Identity.SetTemporaryPassword(r.Context(), p, u.ID, temp); err != nil {
		writeErr(w, err)
		return
	}
	_ = a.publish(r.Context(), p, "client_access.password_reset", "user", u.ID, "Client portal temporary password set")
	writeJSON(w, http.StatusOK, map[string]any{"temporary_password": temp})
}

func (a *App) deactivateClientAccessJSON(w http.ResponseWriter, r *http.Request) {
	p, ok := a.clientAccessCaller(w, r, true)
	if !ok {
		return
	}
	u, err := a.loadClientAccessUser(r.Context(), p, domain.ID(r.PathValue("user_id")))
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := a.Identity.SetUserActive(r.Context(), p, u.ID, false); err != nil {
		writeErr(w, err)
		return
	}
	_ = a.publish(r.Context(), p, "client_access.deactivated", "user", u.ID, "Client portal access deactivated")
	u, err = a.Identity.GetUser(r.Context(), u.ID)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, clientAccessStatus(u))
}

func (a *App) reactivateClientAccessJSON(w http.ResponseWriter, r *http.Request) {
	p, ok := a.clientAccessCaller(w, r, true)
	if !ok {
		return
	}
	u, err := a.loadClientAccessUser(r.Context(), p, domain.ID(r.PathValue("user_id")))
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := a.Identity.SetUserActive(r.Context(), p, u.ID, true); err != nil {
		writeErr(w, err)
		return
	}
	_ = a.publish(r.Context(), p, "client_access.reactivated", "user", u.ID, "Client portal access reactivated")
	u, err = a.Identity.GetUser(r.Context(), u.ID)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, clientAccessStatus(u))
}

func clientAccessStatus(u domain.User) map[string]any {
	return map[string]any{
		"user_id": u.ID, "email": u.Email, "active": u.Active,
		"must_change_password": u.MustChangePassword,
	}
}

func (a *App) loadClientAccessUser(ctx context.Context, p domain.Principal, userID domain.ID) (domain.User, error) {
	u, err := a.Identity.GetUser(ctx, userID)
	if err != nil {
		return domain.User{}, err
	}
	if err := clientOnlyUser(u); err != nil {
		return domain.User{}, err
	}
	if u.ContactID.IsZero() {
		return domain.User{}, domain.NotFound("user")
	}
	if err := a.Practice.AssertReadableClientParty(ctx, p, u.ContactID); err != nil {
		return domain.User{}, domain.NotFound("user")
	}
	return u, nil
}

// mailClientAccess sends a client their sign-in. online is true while they are booking,
// when the firm's own note isn't for them.
func (a *App) mailClientAccess(ctx context.Context, name, to, temporaryPassword string, online bool) string {
	if a.sysMail == nil {
		return "skipped"
	}
	firm := a.firmFront(ctx)
	subject, text := "Your "+firm.Name+" client portal sign-in details", ""
	if name = strings.TrimSpace(name); name != "" && !strings.Contains(name, "@") {
		text = name + ",\n\n"
	}
	if note, _ := a.Settings.Get(ctx, "client_access.invitation_note"); !online && strings.TrimSpace(note) != "" {
		text += strings.TrimSpace(note) + "\n\n"
	}
	text += "You can see your documents, messages and invoices in the " + firm.Name + " client portal. Here is how to sign in.\n\n"
	if url := a.clientAccessSignInURL(); url != "" {
		text += "Sign-in address: " + url + "\n"
	}
	text += "Email: " + to + "\nTemporary password: " + temporaryPassword + "\n\n" +
		"You'll choose your own password the first time you sign in."
	if online {
		text += " If you already chose one when you booked, use that one instead."
	}
	text += "\n\n" + firm.helpLine() + firm.Name
	err := a.sysMail.deliver(ctx, systemMail{
		Kind: "client_access", To: []string{to},
		Subject: subject, Text: text,
	})
	if err == nil {
		return "sent"
	}
	if errors.Is(err, errMailNotConfigured) {
		return "skipped"
	}
	return "failed"
}

// clientAccessSignInURL is the absolute portal sign-in link (CORE-14 / CORE-04 style).
func (a *App) clientAccessSignInURL() string {
	if a == nil || a.Trust == nil {
		return ""
	}
	return siteURL(a.Trust.FirmDomain, "/login", nil)
}
