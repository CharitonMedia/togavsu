package marketplace

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/mail"
	"net/smtp"
	"os"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/smtpsend"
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
	// Match the core's default SMTP send limit, per message rather than per tick.
	return m.mailTick(ctx, 60*time.Second)
}

func (m *Market) mailTick(ctx context.Context, limit time.Duration) error {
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
		send = func(ctx context.Context, msg Message) error { return sendSMTP(ctx, cfg, msg) }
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
		sendCtx, cancel := context.WithTimeout(ctx, limit)
		delivery := send(sendCtx, msg)
		cancel()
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

// sendSMTP requires TLS on both supported ports: implicit TLS or STARTTLS, as
// smtp_security says (auto is implicit TLS on 465 and STARTTLS on 587), through the
// core's internal/smtpsend. Passwords are loaded from files only.
func sendSMTP(ctx context.Context, cfg Config, msg Message) error {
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
	var auth smtp.Auth
	if cfg.SMTPUser != "" {
		password, e := os.ReadFile(cfg.SMTPPasswordFile)
		if e != nil {
			return e
		}
		auth = smtp.PlainAuth("", cfg.SMTPUser, strings.TrimSpace(string(password)), cfg.SMTPHost)
	}
	body := strings.ReplaceAll(strings.ReplaceAll(msg.Body, "\r\n", "\n"), "\n", "\r\n")
	head, err := mailHeader(from, to, msg.Subject, time.Now())
	if err != nil {
		return err
	}
	raw := []byte(head + "\r\n" + body + "\r\n")
	address := net.JoinHostPort(cfg.SMTPHost, fmt.Sprint(cfg.SMTPPort))
	return smtpsend.Send(ctx, address, cfg.SMTPSecurity, true, auth, from.Address, []string{to.Address}, raw)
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
