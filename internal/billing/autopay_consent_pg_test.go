package billing

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// consentRig is one database with autopay and a payment.plans.v1 module, and a processor
// initialization whose client ticked the autopay box: the module records its payment
// under the grant.
type consentRig struct {
	f       *fx
	pool    *sql.DB
	grant   ProcessorInit
	cred    string
	module  domain.Principal
	ask     ProcessorAutopay
	capture *grantCapture
}

func newConsentRig(t *testing.T) *consentRig {
	t.Helper()
	f, pool := pgFx(t)
	f.svc.SetAutopayStore(pool)
	f.svc.SetPlans(PlanDeps{Module: func(context.Context, string) PlanModule {
		return PlanModule{Name: "Synthetic Plans", Ready: true, Checkout: true, Destinations: []string{"trust", "operating"}}
	}})
	capture := &grantCapture{}
	f.svc.SetProcessors(capture)
	m, contact := f.matter("Autopay consent", billingHourly, 0, 250_00)
	client := person(f.id(), domain.RoleClient)
	enc, _ := domain.MarshalRoles(client.Roles)
	f.pm.PutUser(f.ctx, domain.User{Meta: domain.Meta{ID: client.UserID}, Name: "Cora", Roles: enc, Active: true, ContactID: contact})
	grant, err := f.svc.InitiateProcessorPayment(f.ctx, f.attorney, ProcessorInput{ProcessorModuleID: "synthetic-plans", ContactID: contact, MatterID: m.ID,
		AmountCents: 50_00, Destination: DestOperating})
	if err != nil || len(capture.creds) != 1 {
		t.Fatalf("initiate: %v", err)
	}
	// The client's autopay box, as the initialization keeps it when the client pays from
	// the portal.
	ask := ProcessorAutopay{ClientUserID: client.UserID, CapCents: 1000_00, AuthorizationText: "I authorize autopay", AuthorizedIP: "192.0.2.10"}
	grant.Autopay = &ask
	if err := f.svc.d.Store.Put(f.ctx, kindProcessorInit, string(grant.ID), grant); err != nil {
		t.Fatal(err)
	}
	return &consentRig{f: f, pool: pool, grant: grant, cred: capture.creds[0], ask: ask, capture: capture,
		module: domain.Principal{Source: domain.SourceModule, ModuleID: "synthetic-plans"}}
}

func (r *consentRig) record(t *testing.T, status string) Payment {
	t.Helper()
	pay, err := r.f.svc.CreateProcessorPayment(r.f.ctx, r.module, r.cred, PaymentInput{ContactID: r.grant.ContactID, MatterID: r.grant.MatterID,
		AmountCents: 50_00, Destination: DestOperating, Method: "card", Status: status, ReferenceNumber: "synthetic-consent-charge"})
	if err != nil || pay.Status != status {
		t.Fatalf("module records the payment %s: %+v %v", status, pay, err)
	}
	return pay
}

// consented checks the payment's one autopay holds the client's consent as the
// initialization kept it, and is on.
func (r *consentRig) consented(t *testing.T, pay Payment) {
	t.Helper()
	rows, err := r.f.svc.queryAutopay(r.f.ctx, `WHERE matter_id = $1`, r.grant.MatterID)
	if err != nil || len(rows) != 1 {
		t.Fatalf("the payment committed without the client's autopay consent: %+v %v", rows, err)
	}
	a := rows[0]
	if a.SourcePaymentID != pay.ID || a.SourceChargeID != "synthetic-consent-charge" || a.Processor != "synthetic-plans" || a.Status != AutopayActive ||
		a.ClientUserID != r.ask.ClientUserID || a.CapCents != r.ask.CapCents || a.AuthorizationText != r.ask.AuthorizationText || a.AuthorizedIP != r.ask.AuthorizedIP {
		t.Fatalf("the autopay doesn't hold the consent the client gave: %+v", a)
	}
	var audits, failures int
	if err := r.pool.QueryRow(`SELECT count(*) FROM audit_log WHERE entity = 'invoice_autopay' AND entity_id = $1 AND field = 'create'`, string(a.ID)).Scan(&audits); err != nil || audits != 1 {
		t.Fatalf("the autopay's audit row: %d %v", audits, err)
	}
	if err := r.pool.QueryRow(`SELECT count(*) FROM billing_records WHERE kind = 'payment_error_log' AND body LIKE '%PAY-AUTOPAY-SAVE%'`).Scan(&failures); err != nil || failures != 0 {
		t.Fatalf("autopay logged as not saved: %d %v", failures, err)
	}
}

// TestAutopayFromProcessorCommitsWithThePayment: a module records a completed payment under
// a grant whose client ticked the autopay box, and core stops right after the payment's
// transaction commits. That commit holds the autopay with the client's consent. The
// module's retry of the same callback and the minute tick then change nothing: the
// payment keeps one autopay.
func TestAutopayFromProcessorCommitsWithThePayment(t *testing.T) {
	r := newConsentRig(t)
	StopAfterPaymentForTest(true)
	t.Cleanup(func() { StopAfterPaymentForTest(false) })
	pay := r.record(t, PayCompleted)
	StopAfterPaymentForTest(false)
	r.consented(t, pay)

	r.record(t, PayCompleted)
	if err := r.f.svc.PollAutopayIfDue(r.f.ctx); err != nil {
		t.Fatal(err)
	}
	r.consented(t, pay)
}

// TestAutopayFromProcessorStatusCommitsWithThePayment: the module records the payment
// pending, then completes it, and core stops right after the completing transaction
// commits. That commit holds the autopay with the client's consent; a retried completion
// changes nothing.
func TestAutopayFromProcessorStatusCommitsWithThePayment(t *testing.T) {
	r := newConsentRig(t)
	pay := r.record(t, PayPending)
	if rows, err := r.f.svc.queryAutopay(r.f.ctx, `WHERE matter_id = $1`, r.grant.MatterID); err != nil || len(rows) != 0 {
		t.Fatalf("a pending payment turned autopay on: %+v %v", rows, err)
	}
	StopAfterPaymentForTest(true)
	t.Cleanup(func() { StopAfterPaymentForTest(false) })
	done, err := r.f.svc.UpdateProcessorPaymentStatus(r.f.ctx, r.module, r.cred, pay.ID, PayCompleted)
	if err != nil || done.Status != PayCompleted {
		t.Fatalf("complete: %+v %v", done, err)
	}
	StopAfterPaymentForTest(false)
	r.consented(t, done)

	if _, err := r.f.svc.UpdateProcessorPaymentStatus(r.f.ctx, r.module, r.cred, pay.ID, PayCompleted); err != nil {
		t.Fatal(err)
	}
	if err := r.f.svc.PollAutopayIfDue(r.f.ctx); err != nil {
		t.Fatal(err)
	}
	r.consented(t, done)
}

// A payment authorized first but completed last must never replace the later consent.
func TestAutopayPendingConsentCannotReplaceNewerAuthorization(t *testing.T) {
	r := newConsentRig(t)
	old := r.record(t, PayPending)
	r.f.now = r.f.now.Add(time.Minute)
	newGrant, err := r.f.svc.InitiateProcessorPayment(r.f.ctx, r.f.attorney, ProcessorInput{
		ProcessorModuleID: "synthetic-plans", ContactID: r.grant.ContactID, MatterID: r.grant.MatterID,
		AmountCents: 75_00, Destination: DestOperating})
	if err != nil || len(r.capture.creds) != 2 {
		t.Fatalf("new checkout: %+v %v", newGrant, err)
	}
	newAsk := r.ask
	newAsk.CapCents = 2000_00
	newGrant.Autopay = &newAsk
	if err := r.f.svc.d.Store.Put(r.f.ctx, kindProcessorInit, string(newGrant.ID), newGrant); err != nil {
		t.Fatal(err)
	}
	newPay, err := r.f.svc.CreateProcessorPayment(r.f.ctx, r.module, r.capture.creds[1], PaymentInput{
		ContactID: newGrant.ContactID, MatterID: newGrant.MatterID, AmountCents: 75_00,
		Destination: DestOperating, Method: "card", Status: PayCompleted, ReferenceNumber: "synthetic-newer-consent"})
	if err != nil || newPay.Status != PayCompleted {
		t.Fatalf("new payment: %+v %v", newPay, err)
	}
	r.f.now = r.f.now.Add(time.Minute)
	paid, err := r.f.svc.UpdateProcessorPaymentStatus(r.f.ctx, r.module, r.cred, old.ID, PayCompleted)
	if err != nil || paid.Status != PayCompleted {
		t.Fatalf("older payment: %+v %v", paid, err)
	}
	rows, err := r.f.svc.queryAutopay(r.f.ctx, `WHERE matter_id = $1 ORDER BY authorized_at`, r.grant.MatterID)
	if err != nil || len(rows) != 2 {
		t.Fatalf("consents: %+v %v", rows, err)
	}
	if rows[0].SourcePaymentID != old.ID || rows[0].Status != AutopayStopped || !rows[0].AuthorizedAt.Equal(r.grant.CreatedAt) ||
		rows[1].SourcePaymentID != newPay.ID || rows[1].Status != AutopayActive || rows[1].CapCents != newAsk.CapCents || !rows[1].AuthorizedAt.Equal(newGrant.CreatedAt) {
		t.Fatalf("late completion replaced newer consent: %+v", rows)
	}
}

// A payment authorized before a successful explicit withdrawal cannot turn autopay back on.
func TestAutopayPendingConsentCannotUndoExplicitStop(t *testing.T) {
	r := newConsentRig(t)
	first := r.record(t, PayCompleted)
	r.consented(t, first)
	rows, err := r.f.svc.queryAutopay(r.f.ctx, `WHERE matter_id = $1`, r.grant.MatterID)
	if err != nil || len(rows) != 1 {
		t.Fatalf("first consent: %+v %v", rows, err)
	}
	r.f.now = r.f.now.Add(time.Minute)
	grant, err := r.f.svc.InitiateProcessorPayment(r.f.ctx, r.f.attorney, ProcessorInput{ProcessorModuleID: "synthetic-plans", ContactID: r.grant.ContactID, MatterID: r.grant.MatterID, AmountCents: 75_00, Destination: DestOperating})
	if err != nil || len(r.capture.creds) != 2 {
		t.Fatalf("replacement: %+v %v", grant, err)
	}
	grant.Autopay = &r.ask
	if err := r.f.svc.d.Store.Put(r.f.ctx, kindProcessorInit, string(grant.ID), grant); err != nil {
		t.Fatal(err)
	}
	payment, err := r.f.svc.CreateProcessorPayment(r.f.ctx, r.module, r.capture.creds[1], PaymentInput{ContactID: grant.ContactID, MatterID: grant.MatterID, AmountCents: 75_00, Destination: DestOperating, Method: "card", Status: PayPending, ReferenceNumber: "synthetic-pending-replacement"})
	if err != nil || payment.Status != PayPending {
		t.Fatalf("pending: %+v %v", payment, err)
	}
	r.f.now = r.f.now.Add(time.Minute)
	client := person(r.ask.ClientUserID, domain.RoleClient)
	if stopped, err := r.f.svc.StopAutopay(r.f.ctx, client, rows[0].ID); err != nil || stopped.Status != AutopayStopped {
		t.Fatalf("stop: %+v %v", stopped, err)
	}
	r.f.now = r.f.now.Add(time.Minute)
	if completed, err := r.f.svc.UpdateProcessorPaymentStatus(r.f.ctx, r.module, r.capture.creds[1], payment.ID, PayCompleted); err != nil || completed.Status != PayCompleted {
		t.Fatalf("completion: %+v %v", completed, err)
	}
	rows, err = r.f.svc.queryAutopay(r.f.ctx, `WHERE matter_id = $1 ORDER BY authorized_at`, r.grant.MatterID)
	if err != nil || len(rows) != 2 || rows[0].Status != AutopayStopped || rows[1].Status != AutopayStopped {
		t.Fatalf("pending consent undid stop: %+v %v", rows, err)
	}
	// A genuinely new authorization after the stop may enroll.
	r.f.now = r.f.now.Add(time.Minute)
	cap := r.ask.CapCents
	id, err := r.f.svc.turnOnAutopay(r.f.ctx, r.ask.ClientUserID, autopayAsk{On: true, CapCents: &cap, Text: r.ask.AuthorizationText, AuthorizedAt: r.f.now}, r.grant.ContactID, r.grant.MatterID, autopaySource{ChargeID: "synthetic-fresh-consent", Processor: "synthetic-plans"})
	if err != nil {
		t.Fatal(err)
	}
	fresh, err := r.f.svc.autopayRow(r.f.ctx, id, false)
	if err != nil || fresh.Status != AutopayActive {
		t.Fatalf("fresh authorization: %+v %v", fresh, err)
	}
}

func TestOrdinaryProcessorGrantRejectsDeactivatedClient(t *testing.T) {
	r := newConsentRig(t)
	client, err := r.f.pm.User(r.f.ctx, r.ask.ClientUserID)
	if err != nil {
		t.Fatal(err)
	}
	client.Active = false
	if err := r.f.pm.PutUser(r.f.ctx, client); err != nil {
		t.Fatal(err)
	}
	r.grant.AuthorizedBy = client.ID
	r.grant.Autopay = nil
	if err := r.f.svc.d.Store.Put(r.f.ctx, kindProcessorInit, string(r.grant.ID), r.grant); err != nil {
		t.Fatal(err)
	}
	if _, err := r.f.svc.CreateProcessorPayment(r.f.ctx, r.module, r.cred, PaymentInput{ContactID: r.grant.ContactID, MatterID: r.grant.MatterID, AmountCents: 50_00, Destination: DestOperating, Method: "card", Status: PayCompleted, ReferenceNumber: "synthetic-deactivated"}); err == nil {
		t.Fatal("ordinary grant accepted a payment for a deactivated client")
	}
}

func TestAutopayWallAllowsCurrentAdministrator(t *testing.T) {
	r := newConsentRig(t)
	if err := r.f.ps.SetWall(r.f.ctx, domain.SystemPrincipal(), r.grant.MatterID, []domain.ID{r.f.attorney.UserID}); err != nil {
		t.Fatal(err)
	}
	if !r.f.svc.autopayWallOK(r.f.ctx, r.f.admin.UserID, r.grant.MatterID) {
		t.Fatal("admin omitted from wall could not receive autopay mail")
	}
	if r.f.svc.autopayWallOK(r.f.ctx, r.f.staff.UserID, r.grant.MatterID) {
		t.Fatal("staff outside the wall could receive autopay mail")
	}
}
