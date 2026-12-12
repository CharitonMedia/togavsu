// Package smtpsend is net/smtp.SendMail bound to a context. The standard SendMail ignores
// context and sets no I/O deadlines, so a server that accepts the connection and then
// stops answering holds the caller forever; that blocked graceful shutdown (PRD 6, core
// updates self-apply overnight). Callers bound a send with ctx: its deadline becomes the
// connection's, and cancelling it closes the connection.
//
// A send is encrypted by STARTTLS or by implicit TLS (SMTPS), as mail.smtp_security
// says; see ImplicitTLS.
package smtpsend

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/smtp"
	"os"
	"strconv"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/bootstrap"
	"github.com/CharitonMedia/togavsu/internal/demo"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

// ErrNoSTARTTLS is returned, before any address or message is sent, when STARTTLS is
// required and the server does not offer it.
var ErrNoSTARTTLS = errors.New("smtp: the server does not offer STARTTLS, which mail.smtp_starttls requires")

// ErrAuthWithoutTLS is returned, before any credentials, address or message is sent,
// when a send that signs in would do so on an unencrypted connection. Credentials only
// cross an encrypted connection, even to localhost, where net/smtp.PlainAuth would allow
// plaintext. A send with no username (auth nil) may still relay in plaintext when
// mail.smtp_starttls is off. The text keeps net/smtp.PlainAuth's "unencrypted
// connection", which the setup docs name.
var ErrAuthWithoutTLS = errors.New("smtp: unencrypted connection; the mail user name and password are sent only over TLS")

// dialContext opens the TCP connection. Tests point it at a local listener.
var dialContext = (&net.Dialer{}).DialContext

// rootCAs verifies the server's certificate; nil is the system roots. Only tests set it.
var rootCAs *x509.CertPool

// ErrSecurityBlank is returned when mail.smtp_security is saved blank (empty or only
// spaces). The settings page can't save a blank, so one came from a direct database
// edit. It is not read as auto: mail waits, and a No-Go refund doesn't start, until an
// admin picks a value. A setting with no saved row reads as its default, auto.
var ErrSecurityBlank = errors.New("Mail encryption (mail.smtp_security) is saved blank; pick auto, starttls or implicit_tls under Administrative > Notifications and mail")

// ImplicitTLS reports whether a send to port with the mail.smtp_security value security
// starts TLS on connect (SMTPS) instead of upgrading with STARTTLS. auto is implicit TLS
// on port 465 and STARTTLS on any other port, so installs on 587 or 25 keep STARTTLS. A
// blank value returns ErrSecurityBlank.
func ImplicitTLS(security, port string) (bool, error) {
	if strings.TrimSpace(security) == "" {
		return false, ErrSecurityBlank
	}
	switch security {
	case domain.MailSecurityImplicitTLS:
		return true, nil
	case domain.MailSecuritySTARTTLS:
		return false, nil
	case domain.MailSecurityAuto:
		n, err := strconv.Atoi(port)
		return err == nil && n == domain.ModuleSMTPSPort, nil
	}
	return false, fmt.Errorf("smtp: mail.smtp_security %q isn't auto, starttls or implicit_tls", security)
}

func tlsConfig(host string) *tls.Config {
	return &tls.Config{ServerName: host, RootCAs: rootCAs, MinVersion: tls.VersionTLS12}
}

// Send delivers raw from from to every address in to through addr ("host:port") and
// authenticates with auth when non-nil, as net/smtp.SendMail does. security is
// mail.smtp_security (see ImplicitTLS). With implicit TLS the connection is TLS from the
// first byte and verified against host. Otherwise it upgrades to STARTTLS when offered,
// and with requireTLS it sends nothing unless STARTTLS succeeds (mail.smtp_starttls).
// auth is used only on an encrypted connection; otherwise Send returns ErrAuthWithoutTLS.
// It returns once ctx is cancelled or passes its deadline.
func Send(ctx context.Context, addr, security string, requireTLS bool, auth smtp.Auth, from string, to []string, raw []byte) error {
	if demo.Enabled {
		addr, security, requireTLS, auth = bootstrap.DemoSMTP(), domain.MailSecuritySTARTTLS, false, nil
		if addr == "" {
			return errors.New("Demo mail held: TOGAVSU_DEMO_SMTP is empty; not sent")
		}
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return err
	}
	implicit, err := ImplicitTLS(security, port)
	if err != nil {
		return err
	}
	conn, err := dialContext(ctx, "tcp", addr)
	if err != nil {
		return err
	}
	defer conn.Close()
	if dl, ok := ctx.Deadline(); ok {
		if err := conn.SetDeadline(dl); err != nil {
			return err
		}
	}
	// Cancellation before the deadline closes the connection so a blocked read returns.
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	if implicit {
		tc := tls.Client(conn, tlsConfig(host))
		if err = tc.HandshakeContext(ctx); err != nil {
			err = fmt.Errorf("smtp: couldn't start implicit TLS: %w", err)
		} else {
			err = send(tc, host, true, false, auth, from, to, raw)
		}
	} else {
		err = send(conn, host, false, requireTLS, auth, from, to, raw)
	}
	if err != nil && ctx.Err() != nil {
		return errors.Join(ctx.Err(), err)
	}
	// The connection's deadline is ctx's, so a read or write that ran into it means ctx's
	// time is up, even when ctx's own timer has not fired yet.
	if _, ok := ctx.Deadline(); ok && errors.Is(err, os.ErrDeadlineExceeded) {
		return errors.Join(context.DeadlineExceeded, err)
	}
	return err
}

// send speaks SMTP on conn. With implicit, conn is already a *tls.Conn, which
// smtp.NewClient sees as encrypted, so STARTTLS is skipped.
func send(conn net.Conn, host string, implicit, requireTLS bool, auth smtp.Auth, from string, to []string, raw []byte) error {
	c, err := smtp.NewClient(conn, host)
	if err != nil {
		return err
	}
	defer c.Close()
	if err := c.Hello("localhost"); err != nil {
		return err
	}
	if !implicit {
		if ok, _ := c.Extension("STARTTLS"); ok && !demo.Enabled {
			if err := c.StartTLS(tlsConfig(host)); err != nil {
				return err
			}
		} else if requireTLS {
			return ErrNoSTARTTLS
		}
	}
	if auth != nil {
		if _, encrypted := c.TLSConnectionState(); !encrypted {
			return ErrAuthWithoutTLS
		}
		if ok, _ := c.Extension("AUTH"); !ok {
			return errors.New("smtp: server doesn't support AUTH")
		}
		if err := c.Auth(auth); err != nil {
			return err
		}
	}
	if err := c.Mail(from); err != nil {
		return err
	}
	for _, addr := range to {
		if err := c.Rcpt(addr); err != nil {
			return err
		}
	}
	w, err := c.Data()
	if err != nil {
		return err
	}
	if _, err := w.Write(raw); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	// The server accepted the message with its reply to DATA. A QUIT that stalls or is
	// cut off does not undo that, so it is not a failed send: reporting one would undo a
	// sent invoice or send a flag mail twice.
	_ = c.Quit()
	return nil
}
