package modules_test

import (
	"context"
	"errors"
	"strings"
	"testing"
)

type egressMailSender func(context.Context, string, string, string) error

func (f egressMailSender) Send(ctx context.Context, to, subject, body string) error {
	return f(ctx, to, subject, body)
}

func TestPGEgressMailAfterSentIncludesOnlyNewHosts(t *testing.T) {
	e := newEnv(t)
	notify := func(host string) {
		t.Helper()
		if err := e.app.Market.NotifyEgressDenied(e.ctx, "followup", "Followup Module", host); err != nil {
			t.Fatal(err)
		}
	}
	notify("first.example")
	var bodies []string
	sender := egressMailSender(func(_ context.Context, to, subject, body string) error { bodies = append(bodies, body); return nil })
	deliver := func() {
		t.Helper()
		if n, err := e.app.Trust.DeliverMail(e.ctx, sender); err != nil || n != 1 {
			t.Fatalf("sent=%d err=%v", n, err)
		}
	}
	deliver()
	notify("first.example")
	if n := e.count(`SELECT COUNT(*) FROM mail_outbox WHERE kind='module_egress_denied' AND sent_at=0`); n != 0 {
		t.Fatal("emailed host was requeued")
	}
	notify("second.example")
	notify("third.example")
	notify("first.example")
	notify("second.example")
	if n := e.count(`SELECT COUNT(*) FROM mail_outbox WHERE kind='module_egress_denied' AND sent_at=0`); n != 1 {
		t.Fatalf("pending=%d", n)
	}
	// A failed send retains the same batch, and another host joins that retry.
	if n, err := e.app.Trust.DeliverMail(e.ctx, egressMailSender(func(context.Context, string, string, string) error { return errors.New("SMTP unavailable") })); err != nil || n != 0 {
		t.Fatalf("failed send=%d err=%v", n, err)
	}
	notify("fourth.example")
	deliver()
	if len(bodies) != 2 || !strings.Contains(bodies[0], "first.example") {
		t.Fatal(bodies)
	}
	for _, h := range []string{"second.example", "third.example", "fourth.example"} {
		if !strings.Contains(bodies[1], h) {
			t.Fatalf("missing %s in %s", h, bodies[1])
		}
	}
	if strings.Contains(bodies[1], "first.example") {
		t.Fatal("resent first host", bodies[1])
	}
	notify("fifth.example")
	deliver()
	for _, h := range []string{"first.example", "second.example", "third.example", "fourth.example"} {
		if strings.Contains(bodies[2], h) {
			t.Fatalf("resent %s in %s", h, bodies[2])
		}
	}
	if !strings.Contains(bodies[2], "fifth.example") {
		t.Fatal(bodies)
	}
	if n := e.count(`SELECT COUNT(*) FROM mail_outbox WHERE kind='module_egress_denied' AND sent_at=0`); n != 0 {
		t.Fatalf("pending=%d", n)
	}
}

func TestPGEgressMailRefreshesPendingSnapshot(t *testing.T) {
	e := newEnv(t)
	for _, module := range []string{"first-mail", "second-mail"} {
		if err := e.app.Market.NotifyEgressDenied(e.ctx, module, module, "original.example"); err != nil {
			t.Fatal(err)
		}
	}
	var laterModule string
	if err := e.app.Pool.QueryRowContext(e.ctx, `SELECT record_id FROM mail_outbox WHERE kind='module_egress_denied' ORDER BY id OFFSET 1 LIMIT 1`).Scan(&laterModule); err != nil {
		t.Fatal(err)
	}
	var bodies []string
	sender := egressMailSender(func(ctx context.Context, to, subject, body string) error {
		bodies = append(bodies, body)
		if len(bodies) == 1 {
			// DeliverMail already fetched the second outbox row. Update its batch
			// before it is delivered; a snapshot-only sender would lose this host.
			return e.app.Market.NotifyEgressDenied(ctx, laterModule, laterModule, "added.example")
		}
		return nil
	})
	if n, err := e.app.Trust.DeliverMail(e.ctx, sender); err != nil || n != 2 {
		t.Fatalf("sent=%d err=%v", n, err)
	}
	if len(bodies) != 2 || !strings.Contains(bodies[1], "added.example") {
		t.Fatal(bodies)
	}
}

func TestPGEgressMailAdoptsLegacyPendingBatch(t *testing.T) {
	e := newEnv(t)
	if err := e.app.Market.NotifyEgressDenied(e.ctx, "legacy-mail", "Legacy Module", "old.example"); err != nil {
		t.Fatal(err)
	}
	// Removing batch metadata leaves the stable daily outbox row from before
	// migration 1904. The next host must join it rather than queue a second row.
	var id string
	if err := e.app.Pool.QueryRowContext(e.ctx, `SELECT mail_id FROM module_egress_mail_batches`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if _, err := e.app.Pool.ExecContext(e.ctx, `DELETE FROM module_egress_mail_batches`); err != nil {
		t.Fatal(err)
	}
	if err := e.app.Market.NotifyEgressDenied(e.ctx, "legacy-mail", "Legacy Module", "new.example"); err != nil {
		t.Fatal(err)
	}
	var body string
	if err := e.app.Pool.QueryRowContext(e.ctx, `SELECT body FROM mail_outbox WHERE id=$1`, id).Scan(&body); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(body, "old.example") || !strings.Contains(body, "new.example") {
		t.Fatal(body)
	}
	if n := e.count(`SELECT COUNT(*) FROM mail_outbox WHERE kind='module_egress_denied'`); n != 1 {
		t.Fatalf("legacy pending batches=%d", n)
	}
}

func TestPGEgressMailAcceptedBeforeCancellationStaysSent(t *testing.T) {
	e := newEnv(t)
	for _, module := range []string{"cancel-one", "cancel-two"} {
		if err := e.app.Market.NotifyEgressDenied(e.ctx, module, module, "blocked.example"); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(e.ctx)
	defer cancel()
	var first string
	n, err := e.app.Trust.DeliverMail(ctx, egressMailSender(func(_ context.Context, to, subject, body string) error { first = body; cancel(); return nil }))
	if n != 1 || !errors.Is(err, context.Canceled) {
		t.Fatalf("sent=%d err=%v", n, err)
	}
	if n := e.count(`SELECT COUNT(*) FROM mail_outbox WHERE kind='module_egress_denied' AND sent_at<>0 AND attempts=1 AND last_error=''`); n != 1 {
		t.Fatalf("accepted sent markers=%d", n)
	}
	n, err = e.app.Trust.DeliverMail(e.ctx, egressMailSender(func(_ context.Context, to, subject, body string) error {
		if body == first {
			t.Error("accepted email sent twice")
		}
		return nil
	}))
	if n != 1 || err != nil {
		t.Fatalf("remaining sent=%d err=%v", n, err)
	}
}
