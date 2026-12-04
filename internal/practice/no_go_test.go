package practice

import (
	"context"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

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
		result := svc.executeNoGo(ctx, admin, m.ID, "matter_level", "Synthetic")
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
