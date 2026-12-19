package billing

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

// userRace is the practice store a second core reads through. The first time it is asked
// for the autopay client, it runs race: the second core is then inside its callback for
// the payment, past its read that found no autopay for it and before it saves one.
type userRace struct {
	Practice
	client domain.ID
	race   func()
}

func (u *userRace) User(ctx context.Context, id domain.ID) (domain.User, error) {
	if id == u.client && u.race != nil {
		race := u.race
		u.race = nil
		race()
	}
	return u.Practice.User(ctx, id)
}

// sourceRig is one database with two core processes on it, both with autopay, and a
// completed module payment whose initialization asked for autopay.
type sourceRig struct {
	f      *fx
	pool   *sql.DB
	other  *Service
	race   *userRace
	grant  ProcessorInit
	pay    Payment
	client domain.Principal
	first  domain.ID
}

func newSourceRig(t *testing.T) *sourceRig {
	f, pool := pgFx(t)
	plans := PlanDeps{Module: func(context.Context, string) PlanModule {
		return PlanModule{Name: "Synthetic Plans", Ready: true, Checkout: true, Destinations: []string{"trust", "operating"}}
	}}
	f.svc.SetAutopayStore(pool)
	f.svc.SetPlans(plans)

	m, contact := f.matter("Two cores autopay", billingHourly, 0, 250_00)
	client := person(f.id(), domain.RoleClient)
	enc, _ := domain.MarshalRoles(client.Roles)
	f.pm.PutUser(f.ctx, domain.User{Meta: domain.Meta{ID: client.UserID}, Name: "Cora", Roles: enc, Active: true, ContactID: contact})
	pay, err := f.svc.CreatePayment(f.ctx, f.staff, PaymentInput{ContactID: contact, MatterID: m.ID, AmountCents: 50_00, Destination: DestOperating,
		Method: "card", ReferenceNumber: "synthetic-two-cores-charge"})
	if err != nil || pay.Status != PayCompleted {
		t.Fatalf("payment %+v %v", pay, err)
	}
	grant := ProcessorInit{ProcessorModuleID: "synthetic-plans", MatterID: m.ID, ContactID: contact, PaymentID: pay.ID,
		Autopay: &ProcessorAutopay{ClientUserID: client.UserID, CapCents: 1000_00, AuthorizationText: "I authorize autopay", AuthorizedIP: "192.0.2.10"}}

	// The second core: its own billing service and store on the same database.
	aud, err := audit.New(audit.NewPostgres(pool), func() time.Time { return f.now })
	if err != nil {
		t.Fatal(err)
	}
	race := &userRace{Practice: f.pm, client: client.UserID}
	other, err := New(Deps{Store: NewPostgres(pool), Practice: race, Matters: f.ps.Policy.Matters, Audit: aud, Trust: f.trust,
		Mail: f.mail, Mirror: f.pm, Now: func() time.Time { return f.now }})
	if err != nil {
		t.Fatal(err)
	}
	other.SetAutopayStore(pool)
	other.SetPlans(plans)
	return &sourceRig{f: f, pool: pool, other: other, race: race, grant: grant, pay: pay, client: client}
}

// firstCoreSaves is the first core's callback for the payment saving its autopay: the
// activation transaction autopayFromProcessor runs once its checks pass. It is called
// directly because the two services here share one process, and a lock held in one
// process is no lock for the other core of a real update.
func (r *sourceRig) firstCoreSaves(t *testing.T) {
	t.Helper()
	capCents := r.grant.Autopay.CapCents
	ask := autopayAsk{On: true, CapCents: &capCents, Text: r.grant.Autopay.AuthorizationText, IP: r.grant.Autopay.AuthorizedIP}
	var err error
	if r.first, err = r.f.svc.turnOnAutopay(context.Background(), r.grant.Autopay.ClientUserID, ask, r.grant.ContactID, r.grant.MatterID,
		autopaySource{Processor: r.grant.ProcessorModuleID, ChargeID: r.pay.ReferenceNumber, PaymentID: r.pay.ID}); err != nil {
		t.Errorf("the first core's autopay: %v", err)
	}
}

// autopays are the payment's autopays: how many, and how many are active.
func (r *sourceRig) autopays(t *testing.T) (all, active int) {
	t.Helper()
	if err := r.pool.QueryRow(`SELECT count(*), count(*) FILTER (WHERE status = 'active') FROM invoice_autopay WHERE source_payment_id = $1`, string(r.pay.ID)).Scan(&all, &active); err != nil {
		t.Fatal(err)
	}
	return all, active
}

// saveErrors counts the PAY-AUTOPAY-SAVE lines in the payment error log.
func (r *sourceRig) saveErrors(t *testing.T) int {
	t.Helper()
	var n int
	if err := r.pool.QueryRow(`SELECT count(*) FROM billing_records WHERE kind = 'payment_error_log' AND body LIKE '%PAY-AUTOPAY-SAVE%'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// TestAutopayFromProcessorTwoCoresOnce: during an update two core processes run on one
// database, and each takes a module's completed callback for the same autopay payment.
// The second core reads that the payment has no autopay yet; before it saves one, the first
// core's callback saves the payment's autopay. The second core then finds the payment's
// autopay in Postgres, inside its own transaction, and changes nothing: one autopay, the
// first core's, stays on for the payment, and nothing is logged as a failure.
func TestAutopayFromProcessorTwoCoresOnce(t *testing.T) {
	r := newSourceRig(t)
	ran := false
	r.race.race = func() {
		ran = true
		r.firstCoreSaves(t)
	}
	r.other.autopayFromProcessor(context.Background(), r.grant, r.pay)
	if !ran {
		t.Fatal("the first core's callback never ran inside the second core's")
	}
	all, active := r.autopays(t)
	if all != 1 || active != 1 {
		t.Fatalf("autopays for one payment: %d, %d active; want one", all, active)
	}
	rows, err := r.f.svc.queryAutopay(r.f.ctx, `WHERE source_payment_id = $1`, r.pay.ID)
	if err != nil || len(rows) != 1 || rows[0].ID != r.first || rows[0].SourceChargeID != "synthetic-two-cores-charge" || rows[0].Processor != "synthetic-plans" || rows[0].StoppedAt != nil {
		t.Fatalf("the payment's autopay: %+v %v", rows, err)
	}
	if n := r.saveErrors(t); n != 0 {
		t.Fatalf("the second callback was logged as a failure: %d", n)
	}
}

// TestAutopayFromProcessorTwoCoresAfterStop: the second core's callback for the payment
// reads that it has no autopay; before it saves one, the first core's callback saves the
// payment's autopay and staff stop it. The second core must not turn it on again: the payment keeps its one
// autopay, stopped. A callback replayed later changes nothing either.
func TestAutopayFromProcessorTwoCoresAfterStop(t *testing.T) {
	r := newSourceRig(t)
	ran := false
	r.race.race = func() {
		ran = true
		r.firstCoreSaves(t)
		if _, err := r.f.svc.StopAutopay(r.f.ctx, r.f.attorney, r.first); err != nil {
			t.Errorf("stop: %v", err)
		}
	}
	r.other.autopayFromProcessor(context.Background(), r.grant, r.pay)
	if !ran {
		t.Fatal("the first core's callback never ran inside the second core's")
	}
	if rows, err := r.f.svc.queryAutopay(r.f.ctx, `WHERE source_payment_id = $1`, r.pay.ID); err != nil || len(rows) != 1 || rows[0].ID != r.first || rows[0].Status != AutopayStopped {
		t.Fatalf("autopays for one payment after the stop: %+v %v; want the first core's, stopped", rows, err)
	}
	if all, active := r.autopays(t); all != 1 || active != 0 {
		t.Fatalf("autopays for one payment after the stop: %d, %d active; want one, stopped", all, active)
	}

	// A callback for the payment replayed later, on either core, changes nothing.
	r.other.autopayFromProcessor(context.Background(), r.grant, r.pay)
	r.f.svc.autopayFromProcessor(context.Background(), r.grant, r.pay)
	if all, active := r.autopays(t); all != 1 || active != 0 {
		t.Fatalf("autopays for one payment after a replay: %d, %d active; want one, stopped", all, active)
	}
	if n := r.saveErrors(t); n != 0 {
		t.Fatalf("a later callback was logged as a failure: %d", n)
	}
}
