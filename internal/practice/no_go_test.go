package practice

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

func TestNoGoPersistsRefundOutcomeAfterRequestCancellation(t *testing.T) {
	ctx := context.Background()
	mem := NewMemory()
	svc, err := NewWithSettings(mem)
	if err != nil {
		t.Fatal(err)
	}
	admin := person(tid(1), domain.RoleAdmin)
	attorney := person(tid(2), domain.RoleAttorney)
	putUser(t, mem, admin, "Synthetic admin")
	putUser(t, mem, attorney, "Synthetic attorney")
	area := makeArea(t, svc, admin, "Synthetic area")
	matter := makeMatter(t, svc, admin, area, "Synthetic intake", "")
	contact, err := svc.CreateContact(ctx, admin, ContactInput{Kind: KindPerson, FullName: "Synthetic client"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AddEmail(ctx, admin, contact.ID, "home", "synthetic@example.test", "", true); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AddParty(ctx, admin, matter.ID, PartyInput{ContactID: contact.ID, Role: "client", Primary: true}); err != nil {
		t.Fatal(err)
	}
	hitID := tid(51)
	if err := mem.AppendRun(ctx, ConflictRun{ID: tid(50), MatterID: matter.ID, Hits: []Hit{{ID: hitID}}}); err != nil {
		t.Fatal(err)
	}
	request, cancel := context.WithCancel(ctx)
	defer cancel()
	refundedAt := svc.clock()
	svc.SetNoGo(NoGoDeps{
		Payment: func(context.Context, domain.ID) (*NoGoPayment, error) {
			return &NoGoPayment{RefundConfirmationID: "confirmed-refund", RefundedAt: &refundedAt}, nil
		},
		SendEmail: func(context.Context, string, string, string) error {
			cancel()
			return context.Canceled
		},
	})
	if _, err := svc.DecideConflict(request, attorney, hitID, DecisionNoGo, "Synthetic reason"); err != nil {
		t.Fatal(err)
	}
	_, stored, found := mem.FindHit(hitID)
	if !found || stored.NoGo == nil || !strings.Contains(strings.Join(stored.NoGo.Errors, " "), "confirmed-refund") {
		t.Fatalf("cancelled request lost the refund outcome: %+v", stored.NoGo)
	}
}

func TestNoGoUsesEarliestReviewOrMatterCreation(t *testing.T) {
	ctx := context.Background()
	mem := NewMemory()
	svc, err := NewWithSettings(mem)
	if err != nil {
		t.Fatal(err)
	}
	admin := person(tid(1), domain.RoleAdmin)
	putUser(t, mem, admin, "Synthetic Admin")
	area := makeArea(t, svc, admin, "Synthetic area")
	m := makeMatter(t, svc, admin, area, "Synthetic intake", "")
	c, err := svc.CreateContact(ctx, admin, ContactInput{Kind: KindPerson, GivenName: "Synthetic", FamilyName: "Client"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AddEmail(ctx, admin, c.ID, "home", "synthetic@example.test", "", true); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AddParty(ctx, admin, m.ID, PartyInput{ContactID: c.ID, Role: "client", Primary: true}); err != nil {
		t.Fatal(err)
	}
	var record NoGoAudit
	svc.SetNoGo(NoGoDeps{
		Payment:    func(context.Context, domain.ID) (*NoGoPayment, error) { return nil, nil },
		SendEmail:  func(context.Context, string, string, string) error { return nil },
		LockPortal: func(context.Context, domain.ID) (bool, error) { return false, nil },
		SealAudit:  func(_ context.Context, _ domain.Meta, r NoGoAudit) error { record = r; return nil },
	})
	check := func(want time.Time) {
		t.Helper()
		recipient, err := svc.prepareNoGo(ctx, m.ID)
		if err != nil {
			t.Fatal(err)
		}
		result := svc.executeNoGo(ctx, admin, m.ID, "matter_level", "Synthetic", recipient, nil)
		if !result.Success || !record.SubmittedAt.Equal(m.CreatedAt) || !record.CheckRunAt.Equal(want) || !record.FlagSurfacedAt.Equal(want) {
			t.Fatalf("timestamp source: result=%+v record=%+v want=%v", result, record, want)
		}
	}
	// A check run alone does not replace the matter-creation fallback.
	if err := mem.AppendRun(ctx, ConflictRun{ID: tid(50), MatterID: m.ID, CreatedAt: m.CreatedAt.Add(time.Minute)}); err != nil {
		t.Fatal(err)
	}
	check(m.CreatedAt)
	for i, at := range []time.Time{m.CreatedAt.Add(3 * time.Minute), m.CreatedAt.Add(2 * time.Minute)} {
		if err := mem.InsertReview(ctx, domain.ConflictReview{Meta: domain.Meta{ID: tid(uint64(60 + i)), CreatedAt: at}, MatterID: m.ID}); err != nil {
			t.Fatal(err)
		}
	}
	if err := mem.InsertReview(ctx, domain.ConflictReview{Meta: domain.Meta{ID: tid(70), CreatedAt: m.CreatedAt.Add(-time.Minute)}, MatterID: tid(71)}); err != nil {
		t.Fatal(err)
	}
	check(m.CreatedAt.Add(2 * time.Minute))
}

func TestCheckpoint7NoGoEmailMatchesRefundOutcome(t *testing.T) {
	for _, scenario := range []string{"refunded", "prior_refund", "no_payment", "refund_failed", "outcome_unknown", "non_card", "pro_bono", "reversal_write_failed"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := context.Background()
			mem := NewMemory()
			svc, err := NewWithSettings(mem)
			if err != nil {
				t.Fatal(err)
			}
			atty := person(tid(1), domain.RoleAdmin, domain.RoleAttorney)
			putUser(t, mem, atty, "Synthetic Attorney")
			area := makeArea(t, svc, atty, "Consultations")
			m := makeMatter(t, svc, atty, area, "Synthetic intake", "")
			c, err := svc.CreateContact(ctx, atty, ContactInput{Kind: KindPerson, GivenName: "Synthetic", FamilyName: "Client"})
			if err != nil {
				t.Fatal(err)
			}
			if _, err = svc.AddEmail(ctx, atty, c.ID, "home", "synthetic@example.test", "", true); err != nil {
				t.Fatal(err)
			}
			if _, err = svc.AddParty(ctx, atty, m.ID, PartyInput{ContactID: c.ID, Role: "client", Primary: true}); err != nil {
				t.Fatal(err)
			}
			payment := &NoGoPayment{ID: tid(50), AmountCents: 17500, Method: "card", TransactionID: "charge"}
			switch scenario {
			case "no_payment":
				payment = nil
			case "prior_refund":
				at := time.Now()
				payment.RefundConfirmationID = "prior-refund"
				payment.RefundedAt = &at
				payment.TransactionID = ""
			case "outcome_unknown":
				payment.SkipReason = "refund outcome unknown: internal transaction details"
			case "non_card":
				payment.Method = "cash"
			case "pro_bono":
				payment.IsProBono = true
			}
			var text string
			var record NoGoAudit
			refunds := 0
			svc.SetNoGo(NoGoDeps{
				Payment: func(context.Context, domain.ID) (*NoGoPayment, error) { return payment, nil },
				Refund: func(context.Context, NoGoPayment) (string, error) {
					refunds++
					if scenario == "refund_failed" {
						return "", errors.New("internal gateway failure")
					}
					if scenario == "reversal_write_failed" {
						return "confirmed-refund", errors.New("internal reversal failure")
					}
					return "confirmed-refund", nil
				},
				SendEmail:  func(_ context.Context, _, _, body string) error { text = body; return nil },
				LockPortal: func(context.Context, domain.ID) (bool, error) { return false, nil },
				SealAudit:  func(_ context.Context, _ domain.Meta, r NoGoAudit) error { record = r; return nil },
			})
			recipient, err := svc.prepareNoGo(ctx, m.ID)
			if err != nil {
				t.Fatal(err)
			}
			result := svc.executeNoGo(ctx, atty, m.ID, "matter_level", "private reason", recipient, nil)
			if !result.Success {
				t.Fatalf("%+v", result)
			}
			confirmed := scenario == "refunded" || scenario == "prior_refund" || scenario == "reversal_write_failed"
			if strings.Contains(text, "refunded in full") != confirmed || strings.Contains(text, "internal") || strings.Contains(text, "private reason") {
				t.Fatalf("misstated or leaked outcome: %s record=%+v", text, record)
			}
			if !confirmed && scenario != "pro_bono" && !strings.Contains(text, "firm will contact you about your consultation fee") {
				t.Fatal(text)
			}
			if scenario == "pro_bono" && !strings.Contains(text, "no refund is applicable") {
				t.Fatal(text)
			}
			if confirmed && (record.RefundIssuedAt == nil || record.RefundConfirmationID == "") {
				t.Fatalf("unconfirmed record %+v", record)
			}
			if !confirmed && record.RefundError == "" {
				t.Fatalf("missing recorded outcome %+v", record)
			}
			want := 0
			if scenario == "refunded" || scenario == "refund_failed" || scenario == "reversal_write_failed" {
				want = 1
			}
			if refunds != want {
				t.Fatalf("refunds=%d want=%d", refunds, want)
			}
		})
	}
}
