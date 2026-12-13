package core

import (
	"context"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/modules"
)

// The signing module, the view it publishes with one row per signer per request, and
// the client tab that opens DocuSeal for the viewer's own signer slot (lawpay-docuseal
// SPEC 4.4 and 4.5). The core never opens DocuSeal itself: once the signed-in client is
// a signer on an open request, it hands them to that tab, which the core frames with the
// client's context token as it frames every client tab.
const (
	signingModule    = "lawpay-docuseal"
	signingView      = "signature_requests"
	signingTab       = "sign"
	signingIDColumn  = "signing_request_id"
	signingSignerCol = "signer_contact_id"
)

// signatureRows is the signing module's rows for one signature request that p may read:
// one per signer. Walls and client access apply through the file each row is keyed to.
func (a *App) signatureRows(ctx context.Context, p domain.Principal, id domain.ID) ([]modules.Row, error) {
	if on, err := a.moduleEnabled(ctx, signingModule); err != nil {
		return nil, err
	} else if !on {
		return nil, domain.Conflict("The signing module isn't turned on, so signature requests have no portal page.")
	}
	return a.Modules.ViewRowsWhere(ctx, p, signingModule, signingView, signingIDColumn, string(id))
}

var signingRefusal = template.Must(template.New("signing").Parse(`<!doctype html><html lang="en"><head><meta charset="utf-8"><title>Sign a document</title>
<style>body{font-family:system-ui,sans-serif;margin:2rem;max-width:40rem}h1{font-size:1.4rem}</style>
</head><body><h1>Sign a document</h1><p>{{.}}</p><p><a href="/portal">Go to your portal</a></p></body></html>`))

func writeSigningRefusal(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'")
	w.WriteHeader(code)
	_ = signingRefusal.Execute(w, msg)
}

const (
	signingNotYours = "This signing link isn't for your account. Sign in with the account the firm sent it to, or contact the firm."
	signingOff      = "Online signing isn't available right now. Contact the firm to sign this document."
)

// portalSignaturePage serves the CORE-42 signature address. It needs the portal sign-in
// (a signed-out browser goes to the sign-in page), checks that the signed-in client is a
// signer on the request, and only then opens signing through the signing module's sign
// tab. Anyone else, and any request that is finished, voided or expired, gets a plain
// page that says so.
func (a *App) portalSignaturePage(w http.ResponseWriter, r *http.Request) {
	p, err := a.principal(r)
	if err != nil {
		rememberSigning(w, r)
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	if !modules.ClientOnly(p) {
		writeSigningRefusal(w, http.StatusNotFound, "This page is for clients signing a document. Staff can see the request on the matter.")
		return
	}
	ctx := r.Context()
	id := domain.ID(r.PathValue("request_id"))
	if _, err := domain.ParseID(string(id)); err != nil {
		writeSigningRefusal(w, http.StatusNotFound, signingNotYours)
		return
	}
	rows, err := a.signatureRows(ctx, p, id)
	if err != nil {
		var api *domain.APIError
		if errors.As(err, &api) && api.Code == domain.CodeConflict {
			writeSigningRefusal(w, http.StatusConflict, signingOff)
			return
		}
		writeSigningRefusal(w, status(err), signingNotYours)
		return
	}
	me, err := a.Practice.GetMeContact(ctx, p)
	if err != nil || me.ContactID.IsZero() {
		writeSigningRefusal(w, http.StatusNotFound, signingNotYours)
		return
	}
	var mine []modules.Row
	for _, row := range rows {
		if fmt.Sprint(row[signingSignerCol]) == string(me.ContactID) {
			mine = append(mine, row)
		}
	}
	if len(mine) == 0 {
		writeSigningRefusal(w, http.StatusNotFound, signingNotYours)
		return
	}
	row := mine[0]
	for _, x := range mine {
		if fmt.Sprint(x["status"]) == "awaiting_client" {
			row = x
			break
		}
	}
	st := fmt.Sprint(row["status"])
	if st == "awaiting_client" && expired(row["expires_at"], a.now().Unix()) {
		st = "expired"
	}
	switch st {
	case "awaiting_client":
	case "client_signed":
		writeSigningRefusal(w, http.StatusGone, "You've already signed this document. There's nothing more to do here.")
		return
	case "completed":
		writeSigningRefusal(w, http.StatusGone, "Everyone has signed this document, so it's finished. There's nothing to sign.")
		return
	case "declined":
		writeSigningRefusal(w, http.StatusGone, "This signature request was declined, so it can't be signed. Contact the firm if you have questions.")
		return
	case "expired":
		writeSigningRefusal(w, http.StatusGone, "This signing link has expired. Contact the firm for a new one.")
		return
	default:
		writeSigningRefusal(w, http.StatusGone, "The firm canceled this signature request, so it can't be signed. Contact the firm if you have questions.")
		return
	}
	in, err := a.Modules.Installed(ctx, signingModule)
	if err != nil || !in.Enabled {
		writeSigningRefusal(w, http.StatusConflict, signingOff)
		return
	}
	if tab, ok := in.Manifest.Tab(signingTab); !ok || tab.Placement != "client" {
		writeSigningRefusal(w, http.StatusConflict, signingOff)
		return
	}
	q := url.Values{signingIDColumn: {string(id)}}
	http.Redirect(w, r, "/portal/"+signingModule+"/"+signingTab+"?"+q.Encode(), http.StatusSeeOther)
}

// signingReturnCookie holds the signing address a signed-out client opened, so that
// sign-in, a two-factor step and the required password change bring them back to it
// rather than to the portal home. It only ever holds a /portal/signatures/{id} path.
const signingReturnCookie = "togavsu_signing_return"

// rememberSigning keeps r's signing address for after sign-in, for the browser session.
// It is used once and cleared, and it only ever leads back to a page the client must
// still be allowed to open.
func rememberSigning(w http.ResponseWriter, r *http.Request) {
	if !signingReturnPath(r.URL.Path) {
		return
	}
	http.SetCookie(w, &http.Cookie{Name: signingReturnCookie, Value: r.URL.Path, Path: "/",
		HttpOnly: true, Secure: secure(r), SameSite: http.SameSiteLaxMode})
}

// signingReturn is where a signed-in client goes instead of fallback: the signing
// address kept by rememberSigning, once, when there is one and fallback is the portal
// home. Anything else is left alone, so a temporary password still goes to the
// security page first and the signing address waits for the change.
func signingReturn(w http.ResponseWriter, r *http.Request, fallback string) string {
	c, err := r.Cookie(signingReturnCookie)
	if err != nil || fallback != "/portal" {
		return fallback
	}
	http.SetCookie(w, &http.Cookie{Name: signingReturnCookie, Value: "", Path: "/", MaxAge: -1,
		HttpOnly: true, Secure: secure(r), SameSite: http.SameSiteLaxMode})
	if !signingReturnPath(c.Value) {
		return fallback
	}
	return c.Value
}

// signingReturnPath reports a local signing address: /portal/signatures/ and an id.
func signingReturnPath(path string) bool {
	id, ok := strings.CutPrefix(path, "/portal/signatures/")
	if !ok {
		return false
	}
	_, err := domain.ParseID(id)
	return err == nil
}

// expired reports a view's expires_at (unix seconds or null) at or before now.
func expired(v any, now int64) bool {
	var at int64
	switch t := v.(type) {
	case nil:
		return false
	case int64:
		at = t
	case int32:
		at = int64(t)
	case int:
		at = int64(t)
	case float64:
		at = int64(t)
	case string:
		n, err := strconv.ParseInt(t, 10, 64)
		if err != nil {
			return false
		}
		at = n
	default:
		return false
	}
	return at <= now
}
