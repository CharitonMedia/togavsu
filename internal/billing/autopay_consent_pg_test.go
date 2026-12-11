package billing

import (
	"context"
	"database/sql"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// consentRig is one database with autopay and a payment.plans.v1 module, and a processor
// initialization whose client ticked the autopay box: the module records its payment
// under the grant.
type consentRig struct {
	f      *fx
	pool   *sql.DB
	grant  ProcessorInit
	cred   string
	module domain.Principal
	ask    ProcessorAutopay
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
	return &consentRig{f: f, pool: pool, grant: grant, cred: capture.creds[0], ask: ask,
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
