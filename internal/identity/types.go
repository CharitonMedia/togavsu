package identity

import (
	"context"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

const (
	statusTOTP            = "totp_required"
	statusEnroll          = "enrollment_required"
	statusAuthenticated   = "authenticated"
	statusEnrollChallenge = "totp_enrollment_required"
	statusReset           = "totp_reset_pending"

	purposeTOTP     = "totp"
	purposeEnroll   = "enroll"
	purposeReset    = "reset"
	purposePassword = "password"
	purposeReauth   = "reauth"
	cookieName      = "togavsu_session"
	signInField     = "sign_in"
	// passwordSkippedAction marks a purposeTOTP challenge issued after a skipped password check.
	passwordSkippedAction = "password_skipped"
)

// LoginResult is the password or second-factor outcome. SessionToken is set only
// when Status is authenticated. The HTTP layer copies it into SessionCookie.
type LoginResult struct {
	Status          string
	TOTPToken       string
	EnrollmentToken string
	User            domain.User
	CSRFToken       string
	SessionToken    string
	SessionID       domain.ID
	RecoveryCodes   []string
}

// Enrollment is the TOTP secret shown once, before a session exists.
type Enrollment struct {
	Status          string
	EnrollmentToken string
	OTPAuthURI      string
	Secret          string
	ExpiresAt       time.Time
	// Optional is true when the user may skip this enrollment and sign in with a password.
	Optional bool
}

// Caller is an authenticated session or bearer token.
type Caller struct {
	// CSRFToken is derived only from a successfully authenticated browser session.
	CSRFToken string
	Principal domain.Principal
	Scopes    []string
}

// Presented is what the HTTP layer extracted. A write from a cookie needs CSRF.
type Presented struct {
	SessionToken string
	Bearer       string
	CSRF         string
	FrameModule  string // Set only for the /m/{id}/ cookie write path.
	Write        bool
	// Passive marks a read that is not user activity, such as a page polling for
	// notices: a session must still be live, but its idle time does not slide.
	Passive bool
}

// Cookie is the browser session cookie the HTTP layer sets.
type Cookie struct {
	Name     string
	Value    string
	Path     string
	SameSite string
	HTTPOnly bool
	Secure   bool
}

// SetupInput is the first-run firm and admin.
type SetupInput struct {
	FirmName         string
	TimeZone         string
	AdminName        string
	AdminEmail       string
	Password         string
	BackupPassphrase string
}

// Factor is one recent proof. Exactly one field is set.
type Factor struct {
	Password    string
	TOTPCode    string
	Recovery    string
	ReauthToken string
}

// Issue is a request to mint a bearer token.
type Issue struct {
	Name     string
	UserID   domain.ID
	ModuleID string
	Scopes   []string
	Approved []string
}

// TokenView is token metadata. The secret is not included.
type TokenView struct {
	ID        domain.ID
	Name      string
	UserID    domain.ID
	ModuleID  string
	Scopes    []string
	Revoked   bool
	CreatedAt time.Time
}

// SessionView is session metadata. The cookie value is not included.
type SessionView struct {
	ID            domain.ID
	UserID        domain.ID
	ExpiresAt     time.Time
	IdleExpiresAt time.Time
	Revoked       bool
	Current       bool
}

// ResetMailer receives a password-reset token. Production mail is a later package.
type ResetMailer interface {
	SendPasswordReset(ctx context.Context, email, token string) error
}

// SessionCookie describes the cookie for a session token.
func SessionCookie(token string) Cookie {
	return Cookie{Name: cookieName, Value: token, Path: "/", SameSite: "Lax", HTTPOnly: true, Secure: true}
}
