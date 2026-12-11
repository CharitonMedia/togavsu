package marketplace

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/mail"
	"net/smtp"
	"os"
	"strings"
	"time"
)

// Message stays in state until the sender succeeds. Delivery is at least once.
type Message struct {
	ID          string    `json:"id"`
	To          string    `json:"to"`
	Subject     string    `json:"subject"`
	Body        string    `json:"body"`
	CreatedAt   time.Time `json:"created_at"`
	NextAttempt time.Time `json:"next_attempt,omitempty"`
	Attempts    int       `json:"attempts"`
	LastError   string    `json:"last_error,omitempty"`
}

func (m *Market) queueMail(st *State, to, subject, body string) {
	now := m.now()
	st.Outbox = append(st.Outbox, Message{ID: hashToken(fmt.Sprint(now, to, subject, len(st.Outbox))), To: to, Subject: subject, Body: body, CreatedAt: now})
}
func (m *Market) SetMailSender(send func(context.Context, Message) error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sendMail = send
}

// MailTick attempts each queued message once without holding the state lock while sending.
func (m *Market) MailTick(ctx context.Context) error {
	m.mailMu.Lock()
	defer m.mailMu.Unlock()
	var pending []Message
	var send func(context.Context, Message) error
	var cfg Config
	m.read(func(st *State) { pending = append(pending, st.Outbox...); send = m.sendMail; cfg = m.cfg })
	if send == nil {
		if cfg.SMTPHost == "" {
			return nil
		}
		send = func(_ context.Context, msg Message) error { return sendSMTP(cfg, msg) }
	}
	var failures []error
	for _, msg := range pending {
		if m.now().Before(msg.NextAttempt) {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if msg.To == "" {
			msg.To = cfg.OperatorEmail
		}
		delivery := send(ctx, msg)
		err := m.commit(func(st *State) error {
			for i := range st.Outbox {
				if st.Outbox[i].ID == msg.ID {
					if delivery == nil {
						st.Outbox = append(st.Outbox[:i], st.Outbox[i+1:]...)
					} else {
						st.Outbox[i].Attempts++
						st.Outbox[i].LastError = delivery.Error()
						delay := cfg.MailRetryMinutes
						for n := 1; n < st.Outbox[i].Attempts && delay < cfg.MailRetryMaxMinutes; n++ {
							if delay > cfg.MailRetryMaxMinutes/2 {
								delay = cfg.MailRetryMaxMinutes
							} else {
								delay *= 2
							}
						}
						if delay > cfg.MailRetryMaxMinutes {
							delay = cfg.MailRetryMaxMinutes
						}
						st.Outbox[i].NextAttempt = m.now().Add(dur("m", delay))
					}
					break
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
		if delivery != nil {
			failures = append(failures, delivery)
		}
	}
	return errors.Join(failures...)
}

// sendSMTP requires TLS on both supported ports. Passwords are loaded from files only.
func sendSMTP(cfg Config, msg Message) error {
	from, err := mail.ParseAddress(cfg.MailFrom)
	if err != nil {
		return err
	}
	to, err := mail.ParseAddress(msg.To)
	if err != nil {
		return err
	}
	if strings.ContainsAny(msg.Subject, "\r\n") {
		return errors.New("mail subject contains a newline")
	}
	address := net.JoinHostPort(cfg.SMTPHost, fmt.Sprint(cfg.SMTPPort))
	tlsConfig := &tls.Config{ServerName: cfg.SMTPHost, MinVersion: tls.VersionTLS12}
	var conn net.Conn
	if cfg.SMTPPort == 465 {
		conn, err = tls.Dial("tcp", address, tlsConfig)
	} else if cfg.SMTPPort == 587 {
		conn, err = net.Dial("tcp", address)
	} else {
		return errors.New("SMTP port must be 465 or 587")
	}
	if err != nil {
		return err
	}
	defer conn.Close()
	c, err := smtp.NewClient(conn, cfg.SMTPHost)
	if err != nil {
		return err
	}
	defer c.Close()
	if cfg.SMTPPort == 587 {
		if err = c.StartTLS(tlsConfig); err != nil {
			return err
		}
	}
	if cfg.SMTPUser != "" {
		password, e := os.ReadFile(cfg.SMTPPasswordFile)
		if e != nil {
			return e
		}
		if err = c.Auth(smtp.PlainAuth("", cfg.SMTPUser, strings.TrimSpace(string(password)), cfg.SMTPHost)); err != nil {
			return err
		}
	}
	if err = c.Mail(from.Address); err != nil {
		return err
	}
	if err = c.Rcpt(to.Address); err != nil {
		return err
	}
	w, err := c.Data()
	if err != nil {
		return err
	}
	body := strings.ReplaceAll(strings.ReplaceAll(msg.Body, "\r\n", "\n"), "\n", "\r\n")
	head, err := mailHeader(from, to, msg.Subject, time.Now())
	if err != nil {
		w.Close()
		return err
	}
	_, err = fmt.Fprintf(w, "%s\r\n%s\r\n", head, body)
	if err != nil {
		w.Close()
		return err
	}
	if err = w.Close(); err != nil {
		return err
	}
	return c.Quit()
}

// mailHeader writes the message header. Date and Message-ID are required by RFC 5322,
// and large providers such as Gmail refuse mail without a Message-ID.
func mailHeader(from, to *mail.Address, subject string, now time.Time) (string, error) {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return "", err
	}
	domain := "localhost"
	if at := strings.LastIndex(from.Address, "@"); at >= 0 && at < len(from.Address)-1 {
		domain = from.Address[at+1:]
	}
	return fmt.Sprintf("Date: %s\r\nMessage-ID: <%s@%s>\r\nFrom: %s\r\nTo: %s\r\nSubject: %s\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=utf-8\r\n",
		now.Format(time.RFC1123Z), hex.EncodeToString(id[:]), domain, from.String(), to.String(), subject), nil
}
