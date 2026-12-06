package marketplace

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestOutboxBackoffAndIdleState(t *testing.T) {
	e := newEnv(t)
	_ = e.author("Mail", "mail@example.test")
	e.m.now = func() time.Time { return e.now }
	calls := 0
	e.m.SetMailSender(func(context.Context, Message) error { calls++; return errors.New("SMTP failed") })
	for _, delay := range []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 16 * time.Minute, 32 * time.Minute, 60 * time.Minute, 60 * time.Minute} {
		if err := e.m.MailTick(context.Background()); err == nil {
			t.Fatal("expected delivery failure")
		}
		next := snapshot(e).Outbox[0].NextAttempt
		if next.Sub(e.now) != delay {
			t.Fatalf("retry delay: %v, want %v", next.Sub(e.now), delay)
		}
		beforeInfo, err := os.Stat(filepath.Join(e.dir, "state.json"))
		if err != nil {
			t.Fatal(err)
		}
		before, _ := os.ReadFile(filepath.Join(e.dir, "state.json"))
		beforeCalls := calls
		if err := e.m.MailTick(context.Background()); err != nil {
			t.Fatal(err)
		}
		after, _ := os.ReadFile(filepath.Join(e.dir, "state.json"))
		afterInfo, err := os.Stat(filepath.Join(e.dir, "state.json"))
		if err != nil {
			t.Fatal(err)
		}
		if calls != beforeCalls || string(before) != string(after) || !os.SameFile(beforeInfo, afterInfo) {
			t.Fatal("idle tick retried or rewrote state")
		}
		e.now = e.now.Add(delay)
	}
}
func TestSMTPNeedsOperatorAndSender(t *testing.T) {
	for _, missing := range []string{"operator", "sender"} {
		c := Defaults()
		c.SMTPHost = "smtp.example.test"
		c.OperatorEmail = "op@example.test"
		c.MailFrom = "mail@example.test"
		if missing == "operator" {
			c.OperatorEmail = ""
		} else {
			c.MailFrom = ""
		}
		if validateConfig(c) == nil {
			t.Fatalf("accepted missing %s", missing)
		}
	}
}

func TestOutboxBackoffIsPerMessageAndConfigurable(t *testing.T) {
	e := newEnv(t)
	configure(t, e, func(c *Config) { c.MailRetryMinutes = 2; c.MailRetryMaxMinutes = 5 })
	e.m.now = func() time.Time { return e.now }
	if err := e.m.commit(func(st *State) error { e.m.queueMail(st, "first@example.test", "first", "first"); return nil }); err != nil {
		t.Fatal(err)
	}
	calls := map[string]int{}
	e.m.SetMailSender(func(_ context.Context, msg Message) error {
		calls[msg.Subject]++
		if msg.Subject == "first" {
			return errors.New("failed")
		}
		return nil
	})
	for _, delay := range []time.Duration{2 * time.Minute, 4 * time.Minute, 5 * time.Minute} {
		if e.m.MailTick(context.Background()) == nil {
			t.Fatal("missing failure")
		}
		if next := snapshot(e).Outbox[0].NextAttempt; next.Sub(e.now) != delay {
			t.Fatalf("configured retry: %v", next.Sub(e.now))
		}
		if err := e.m.commit(func(st *State) error { e.m.queueMail(st, "second@example.test", "second", "second"); return nil }); err != nil {
			t.Fatal(err)
		}
		before := calls["first"]
		if err := e.m.MailTick(context.Background()); err != nil {
			t.Fatal(err)
		}
		if calls["first"] != before || len(snapshot(e).Outbox) != 1 {
			t.Fatal("backoff blocked new mail or retried early")
		}
		e.now = e.now.Add(delay)
	}
	if calls["second"] != 3 {
		t.Fatal("eligible messages were not delivered")
	}
}
