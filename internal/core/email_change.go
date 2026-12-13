package core

import (
	"context"
	"log"
	"net/http"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/billing"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/identity"
)

// emailChangeRoutes mount the caller's verified email change (PRD 8.7 users; contract
// requestEmailChange and confirmEmailChange). updateMe still refuses an email.
func (a *App) emailChangeRoutes(m *http.ServeMux) {
	m.HandleFunc("POST /api/v1/me/email-change", a.requestEmailChangeJSON)
	m.HandleFunc("POST /api/v1/me/email-change/confirm", a.confirmEmailChangeJSON)
}

func (a *App) requestEmailChangeJSON(w http.ResponseWriter, r *http.Request) {
	c, err := a.caller(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	var body struct {
		Email string `json:"email"`
	}
	raw, err := readStrict(w, r, &body)
	if err != nil {
		writeErr(w, err)
		return
	}
	res, _, err := a.idempotentTx(r.Context(), c.Principal, "requestEmailChange", r.Header.Get("Idempotency-Key"), raw, func(ctx context.Context) (idemResult, error) {
		email, err := a.requestEmailChange(ctx, c, body.Email)
		if err != nil {
			return idemResult{}, err
		}
		return idemResult{Status: http.StatusOK, Body: map[string]any{"status": "verification_sent", "email": email}}, nil
	})
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, res.Status, res.Body)
}

func (a *App) confirmEmailChangeJSON(w http.ResponseWriter, r *http.Request) {
	c, err := a.caller(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	var body struct {
		Token string `json:"token"`
	}
	raw, err := readStrict(w, r, &body)
	if err != nil {
		writeErr(w, err)
		return
	}
	if body.Token == "" {
		writeErr(w, domain.Invalid("token", "token is required"))
		return
	}
	var old, next string
	res, replay, err := a.idempotentTx(r.Context(), c.Principal, "confirmEmailChange", r.Header.Get("Idempotency-Key"), raw, func(ctx context.Context) (idemResult, error) {
		u, was, err := a.confirmEmailChange(ctx, c, body.Token)
		if err != nil {
			return idemResult{}, err
		}
		old, next = was, u.Email
		return idemResult{Status: http.StatusOK, Body: userJSON(u)}, nil
	})
	if err != nil {
		writeErr(w, err)
		return
	}
	if !replay {
		a.noticeEmailChanged(old, next)
	}
	writeJSON(w, res.Status, res.Body)
}

// requestEmailChange asks identity for the change and publishes its event. The API runs
// it in its idempotent transaction; My profile runs it through emailChangeTx.
func (a *App) requestEmailChange(ctx context.Context, c identity.Caller, raw string) (string, error) {
	email, err := a.Identity.RequestEmailChange(ctx, c, raw)
	if err != nil {
		return "", err
	}
	if err := a.publish(ctx, c.Principal, "user.email_change_requested", "user", c.Principal.UserID, "Asked to change the account email"); err != nil {
		return "", err
	}
	return email, nil
}

// confirmEmailChange applies the token and publishes user.updated. It also returns the
// old email, which gets the change notice once the transaction commits.
func (a *App) confirmEmailChange(ctx context.Context, c identity.Caller, token string) (domain.User, string, error) {
	var old string
	if before, err := a.Users.Get(ctx, c.Principal.UserID); err == nil {
		old = before.Email
	}
	u, err := a.Identity.ConfirmEmailChange(ctx, c, token)
	if err != nil {
		return domain.User{}, "", err
	}
	if err := a.publish(ctx, c.Principal, "user.updated", "user", c.Principal.UserID, "Changed the account email"); err != nil {
		return domain.User{}, "", err
	}
	return u, old, nil
}

// noticeEmailChanged mails the old address that the account email changed. It runs
// after the change commits, and a failed send doesn't undo the change.
func (a *App) noticeEmailChanged(old, next string) {
	if old == "" || next == "" || old == next || a.sysMail == nil {
		return
	}
	resetMailer{mail: a.sysMail}.SendEmailChanged(old, next)
}

// emailChangeTx gives My profile the same two steps, each in one transaction with its
// event.
func (a *App) emailChangeTx() (request, confirm func(ctx context.Context, p domain.Principal, v string) (string, error)) {
	request = func(ctx context.Context, p domain.Principal, raw string) (out string, err error) {
		err = audit.WithTx(ctx, a.Pool, func(ctx context.Context) error {
			out, err = a.requestEmailChange(ctx, identity.Caller{Principal: p}, raw)
			return err
		})
		return out, err
	}
	confirm = func(ctx context.Context, p domain.Principal, token string) (out string, err error) {
		var old string
		err = audit.WithTx(ctx, a.Pool, func(ctx context.Context) error {
			u, was, err := a.confirmEmailChange(ctx, identity.Caller{Principal: p}, token)
			out, old = u.Email, was
			return err
		})
		if err == nil {
			a.noticeEmailChanged(old, out)
		}
		return out, err
	}
	return request, confirm
}

// SendEmailChange mails the verification token to the new address. Unlike a password
// reset, a failed send is the caller's error: they asked for this change and must know
// the message did not go.
func (m resetMailer) SendEmailChange(email, token string) error {
	err := m.mail.Send(context.Background(), billing.Message{
		To:      []string{email},
		Subject: "Confirm your new Togavsu email",
		Text: "Someone asked to move a Togavsu account to this email address.\n\n" +
			"Confirmation token: " + token + "\n\n" +
			"To confirm, sign in to that account. Staff paste the token under Change email on My profile; " +
			"an app or agent sends it to POST /api/v1/me/email-change/confirm. " +
			"The token works once and expires after 15 minutes, or the lockout length an admin set. Until it's confirmed, the account keeps its old email. " +
			"If you didn't ask for this, ignore this message.",
	})
	if err != nil {
		return domain.Conflict("the verification message was not sent; check system mail")
	}
	return nil
}

// SendEmailChanged tells the old address that the account email changed. A failed send
// is only logged: the change already stands.
func (m resetMailer) SendEmailChanged(old, next string) {
	err := m.mail.Send(context.Background(), billing.Message{
		To:      []string{old},
		Subject: "Your Togavsu email changed",
		Text: "The email on your Togavsu account changed from " + old + " to " + next + ". " +
			"Sign in with the new address from now on.\n\n" +
			"If you didn't make this change, contact your Togavsu admin right away.",
	})
	if err != nil {
		// Logged without the addresses.
		log.Printf("core: email change notice was not sent: %v", err)
	}
}
