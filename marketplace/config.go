package marketplace

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/netpolicy"
	"github.com/CharitonMedia/togavsu/internal/smtpsend"
)

// Config is the service's own configuration, read from a JSON file named on the command
// line (config.example.json). Fields left out keep the defaults in fixed.json. The
// operator token is read from a file, a Docker secret, never from the config itself.
// Mail and the one-time author fee are separate from module sales and licensing.
// docs/decisions/2026-12-06-marketplace-safety.md supersedes the Nov 17, 2026
// no-Stripe/SMTP/platform-fee note.
type Config struct {
	AllowedInsecureRegistries []string `json:"allowed_insecure_registries"`
	PublicURL                 string   `json:"public_url"`
	TrustedProxies            []string `json:"trusted_proxies"`
	MailRetryMinutes          int      `json:"mail_retry_minutes"`
	MailRetryMaxMinutes       int      `json:"mail_retry_max_minutes"`
	SMTPHost                  string   `json:"smtp_host"`
	SMTPPort                  int      `json:"smtp_port"`
	SMTPSecurity              string   `json:"smtp_security"`
	SMTPUser                  string   `json:"smtp_user"`
	SMTPPasswordFile          string   `json:"smtp_password_file"`
	MailFrom                  string   `json:"mail_from"`
	OperatorEmail             string   `json:"operator_email"`
	AuthorFeeCents            int64    `json:"author_fee_cents"`
	AuthorFeeCurrency         string   `json:"author_fee_currency"`
	AuthorFeePeriod           string   `json:"author_fee_period"`
	FeeMode                   string   `json:"fee_mode"`
	StripeURL                 string   `json:"stripe_url"`
	StripeSecretFile          string   `json:"stripe_secret_file"`
	StripeWebhookSecretFile   string   `json:"stripe_webhook_secret_file"`
	StripeWebhookSkewSeconds  int      `json:"stripe_webhook_skew_seconds"`
	ScannerURL                string   `json:"scanner_url"`
	ScannerTokenFile          string   `json:"scanner_token_file"`
	RescanHours               int      `json:"rescan_hours"`
	RejectSeverities          []string `json:"reject_severities"`
	FlagSeverities            []string `json:"flag_severities"`
	RejectSecrets             bool     `json:"reject_secrets"`
	ReportThreshold           int      `json:"report_threshold"`
	ReportWindowDays          int      `json:"report_window_days"`
	ReportsPerIPPerDay        int      `json:"reports_per_ip_per_day"`
	LoginMaxFailures          int      `json:"login_max_failures"`
	LoginLockoutMinutes       int      `json:"login_lockout_minutes"`
	ReportRequestsPerMinute   int      `json:"report_requests_per_minute"`
	IPRequestsPerMinute       int      `json:"ip_requests_per_minute"`
	EmailTokenHours           int      `json:"email_token_hours"`

	Listen                   string `json:"listen"`
	DataDir                  string `json:"data_dir"`
	OperatorTokenFile        string `json:"operator_token_file"`
	SecureCookies            bool   `json:"secure_cookies"`
	AuthorSessionHours       int    `json:"author_session_hours"`
	OperatorSessionMinutes   int    `json:"operator_session_minutes"`
	ReadHeaderTimeoutSeconds int    `json:"read_header_timeout_seconds"`
	MaxJSONBytes             int64  `json:"max_json_bytes"`
	MinOperatorTokenBytes    int    `json:"min_operator_token_bytes"`
	// CurrencyCodeLength is the required ISO-4217 alphabetic currency width.
	CurrencyCodeLength int `json:"currency_code_length"`
	// CentsPerMajorUnit converts amount_cents to major currency units for display.
	CentsPerMajorUnit int64 `json:"cents_per_major_unit"`
	// MaxSalesURLRunes caps an author's sales page link on a listing.
	MaxSalesURLRunes int `json:"max_sales_url_runes"`
}

//go:embed fixed.json
var fixedJSON []byte

// Defaults is the configuration with nothing overridden.
func Defaults() Config {
	var c Config
	if err := json.Unmarshal(fixedJSON, &c); err != nil {
		panic(fmt.Sprintf("marketplace: fixed.json: %v", err))
	}
	return c
}

// LoadConfig reads path over the defaults. The retired email verification switch is
// ignored with a log message; other unknown fields are refused so a typo is not ignored.
func LoadConfig(path string) (Config, error) {
	c := Defaults()
	b, err := os.ReadFile(path)
	if err != nil {
		return c, err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	legacy := struct {
		*Config
		RequireEmailVerification json.RawMessage `json:"require_email_verification"`
	}{Config: &c}
	if err := dec.Decode(&legacy); err != nil {
		return c, fmt.Errorf("marketplace: %s: %w", path, err)
	}
	if err := validateConfig(c); err != nil {
		return c, err
	}
	if legacy.RequireEmailVerification != nil {
		log.Print("marketplace: require_email_verification is ignored; author email verification is always required")
	}
	return c, nil
}

// validateConfig refuses incomplete session settings and non-positive price/sales tunables.
func validateConfig(c Config) error {
	if err := netpolicy.ValidateInsecureRegistries(c.AllowedInsecureRegistries); err != nil {
		return err
	}
	if strings.TrimSpace(c.SMTPHost) == "" {
		return errors.New("marketplace: author email verification needs SMTP; configure smtp_host")
	}
	for _, cidr := range c.TrustedProxies {
		if _, _, err := net.ParseCIDR(cidr); err != nil {
			return fmt.Errorf("marketplace: invalid trusted proxy: %w", err)
		}
	}
	if c.FeeMode != "off" && c.FeeMode != "dummy" && c.FeeMode != "stripe" {
		return errors.New("marketplace: fee_mode must be off, dummy or stripe")
	}
	if c.AuthorFeePeriod != "once" || c.AuthorFeeCents < 0 || len(c.AuthorFeeCurrency) != 3 {
		return errors.New("marketplace: the author fee needs a currency, nonnegative cents and period once")
	}
	if c.SMTPHost != "" && (c.SMTPPort != 465 && c.SMTPPort != 587 || strings.TrimSpace(c.MailFrom) == "" || strings.TrimSpace(c.OperatorEmail) == "") {
		return errors.New("marketplace: mail needs operator_email, mail_from and port 465 or 587")
	}
	if _, err := smtpsend.ImplicitTLS(c.SMTPSecurity, "0"); err != nil {
		return errors.New("marketplace: smtp_security must be auto, starttls or implicit_tls")
	}
	// Port 465 is SMTP over TLS. A STARTTLS send there waits for a plain greeting while the
	// server waits for the TLS handshake, and that send would hold the outbox, so the pair
	// is refused here.
	if c.SMTPHost != "" && c.SMTPPort == 465 && c.SMTPSecurity == domain.MailSecuritySTARTTLS {
		return errors.New("marketplace: smtp_security starttls can't be used on port 465; use auto or implicit_tls")
	}
	for _, address := range []string{c.PublicURL, c.ScannerURL, c.StripeURL} {
		if address != "" {
			u, e := url.Parse(address)
			if e != nil || u.Host == "" || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") {
				return errors.New("marketplace: service URLs must be absolute HTTP or HTTPS addresses")
			}
		}
	}
	if c.MailRetryMinutes <= 0 || c.MailRetryMaxMinutes < c.MailRetryMinutes {
		return errors.New("marketplace: mail retry minutes must be positive and the cap must be at least the initial delay")
	}
	if c.RescanHours <= 0 || c.ReportThreshold <= 0 || c.ReportWindowDays <= 0 || c.ReportsPerIPPerDay <= 0 || c.LoginMaxFailures <= 0 || c.LoginLockoutMinutes <= 0 || c.IPRequestsPerMinute <= 0 || c.ReportRequestsPerMinute <= 0 || c.EmailTokenHours <= 0 || c.StripeWebhookSkewSeconds <= 0 {
		return errors.New("marketplace: safety settings must be positive")
	}

	if c.DataDir == "" || c.Listen == "" || c.AuthorSessionHours <= int(0) || c.OperatorSessionMinutes <= int(0) {
		return errors.New("marketplace: listen, data_dir and positive session lengths are required")
	}
	if c.CentsPerMajorUnit <= int64(0) {
		return errors.New("marketplace: cents_per_major_unit must be at least 1")
	}
	if c.CurrencyCodeLength <= int(0) {
		return errors.New("marketplace: currency_code_length must be at least 1")
	}
	if c.MaxSalesURLRunes <= int(0) {
		return errors.New("marketplace: max_sales_url_runes must be at least 1")
	}
	return nil
}

// OperatorToken reads the operator's bearer token from its file. A short token is
// refused.
func (c Config) OperatorToken() (string, error) {
	b, err := os.ReadFile(c.OperatorTokenFile)
	if err != nil {
		return "", fmt.Errorf("marketplace: operator token: %w", err)
	}
	t := strings.TrimSpace(string(b))
	if len(t) < c.MinOperatorTokenBytes {
		return "", fmt.Errorf("marketplace: the operator token must be at least %d bytes", c.MinOperatorTokenBytes)
	}
	return t, nil
}

func dur(unit string, n int) time.Duration {
	d, _ := time.ParseDuration(fmt.Sprintf("%d%s", n, unit))
	return d
}

// AuthorSession is how long an author's bearer token lasts.
func (c Config) AuthorSession() time.Duration { return dur("h", c.AuthorSessionHours) }

// OperatorSession is how long an operator's browser sign-in lasts.
func (c Config) OperatorSession() time.Duration { return dur("m", c.OperatorSessionMinutes) }

// ReadHeaderTimeout bounds a slow client.
func (c Config) ReadHeaderTimeout() time.Duration { return dur("s", c.ReadHeaderTimeoutSeconds) }
