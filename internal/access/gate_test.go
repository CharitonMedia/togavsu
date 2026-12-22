package access

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/repository"
)

const (
	openMatter  = domain.ID("matter-open")
	otherMatter = domain.ID("matter-other")
	staffID     = domain.ID("user-staff")
	adminID     = domain.ID("user-admin")
	clientID    = domain.ID("user-client")
	contactID   = domain.ID("contact-client")
)

func staff() domain.Principal {
	return domain.Principal{UserID: staffID, Roles: []domain.Role{domain.RoleStaff}, Source: domain.SourceUI}
}

func admin() domain.Principal {
	return domain.Principal{UserID: adminID, Roles: []domain.Role{domain.RoleAdmin}, Source: domain.SourceUI}
}

func accountant() domain.Principal {
	return domain.Principal{UserID: "user-accountant", Roles: []domain.Role{domain.RoleAccountant}, Source: domain.SourceUI}
}

func client() domain.Principal {
	return domain.Principal{UserID: clientID, Roles: []domain.Role{domain.RoleClient}, Source: domain.SourceUI}
}

type fake struct {
	parties []domain.MatterParty
	users   map[domain.ID]domain.User
}

func (f *fake) seed() {
	f.users = map[domain.ID]domain.User{
		staffID:  {Meta: domain.Meta{ID: staffID}, Active: true},
		adminID:  {Meta: domain.Meta{ID: adminID}, Active: true},
		clientID: {Meta: domain.Meta{ID: clientID}, ContactID: contactID, Active: true},
	}
	f.parties = []domain.MatterParty{{
		Meta: domain.Meta{ID: "party-1"}, MatterID: openMatter, ContactID: contactID, Role: "client",
	}}
}

func (f *fake) InsertParty(_ context.Context, row domain.MatterParty) error {
	f.parties = append(f.parties, row)
	return nil
}
func (f *fake) Update(context.Context, domain.MatterParty) error { return errors.New("not used") }
func (f *fake) GetParty(_ context.Context, id domain.ID) (domain.MatterParty, error) {
	for _, row := range f.parties {
		if row.ID == id {
			return row, nil
		}
	}
	return domain.MatterParty{}, repository.ErrNotFound
}
func (f *fake) ListParties(_ context.Context, filter repository.Filter) (repository.Page[domain.MatterParty], error) {
	var items []domain.MatterParty
	for _, row := range f.parties {
		if filter.MatterID != "" && row.MatterID != filter.MatterID {
			continue
		}
		items = append(items, row)
	}
	return repository.Page[domain.MatterParty]{Items: items}, nil
}

func (f *fake) InsertUser(context.Context, domain.User) error { return errors.New("not used") }
func (f *fake) UpdateUser(context.Context, domain.User) error { return errors.New("not used") }
func (f *fake) Get(_ context.Context, id domain.ID) (domain.User, error) {
	row, ok := f.users[id]
	if !ok {
		return domain.User{}, repository.ErrNotFound
	}
	return row, nil
}
func (f *fake) ListUsers(context.Context, repository.Filter) (repository.Page[domain.User], error) {
	return repository.Page[domain.User]{}, errors.New("not used")
}

type partyFake struct{ *fake }
type userFake struct{ *fake }

func (p partyFake) Insert(ctx context.Context, row domain.MatterParty) error {
	return p.fake.InsertParty(ctx, row)
}
func (p partyFake) Update(ctx context.Context, row domain.MatterParty) error {
	return p.fake.Update(ctx, row)
}
func (p partyFake) Get(ctx context.Context, id domain.ID) (domain.MatterParty, error) {
	return p.fake.GetParty(ctx, id)
}
func (p partyFake) List(ctx context.Context, filter repository.Filter) (repository.Page[domain.MatterParty], error) {
	return p.fake.ListParties(ctx, filter)
}
func (u userFake) Insert(ctx context.Context, row domain.User) error {
	return u.fake.InsertUser(ctx, row)
}
func (u userFake) Update(ctx context.Context, row domain.User) error {
	return u.fake.UpdateUser(ctx, row)
}
func (u userFake) Get(ctx context.Context, id domain.ID) (domain.User, error) {
	return u.fake.Get(ctx, id)
}
func (u userFake) List(ctx context.Context, filter repository.Filter) (repository.Page[domain.User], error) {
	return u.fake.ListUsers(ctx, filter)
}

func newGate(t *testing.T) (Gate, *fake) {
	t.Helper()
	f := &fake{}
	f.seed()
	matters := matterFake{rows: map[domain.ID]domain.Matter{
		openMatter:  {Meta: domain.Meta{ID: openMatter}, Status: "open"},
		otherMatter: {Meta: domain.Meta{ID: otherMatter}, Status: "open"},
	}}
	g := New(Reader{Parties: partyFake{f}, Users: userFake{f}, Matters: matters})
	return g, f
}

func TestEveryFirmUserSeesEveryMatter(t *testing.T) {
	ctx := context.Background()
	g, _ := newGate(t)
	matters := []domain.Matter{
		{Meta: domain.Meta{ID: openMatter}, Name: "Open"},
		{Meta: domain.Meta{ID: otherMatter}, Name: "Other"},
	}
	attorney := domain.Principal{UserID: "user-attorney", Roles: []domain.Role{domain.RoleAttorney}, Source: domain.SourceUI}
	for _, who := range []domain.Principal{staff(), admin(), attorney} {
		visible, err := g.FilterMatters(ctx, who, matters)
		if err != nil {
			t.Fatal(err)
		}
		if len(visible) != 2 {
			t.Fatalf("%v list: %+v", who.Roles, visible)
		}
		for _, id := range []domain.ID{openMatter, otherMatter} {
			if err := g.VisibleMatter(ctx, who, id); err != nil {
				t.Fatalf("%v %s: %v", who.Roles, id, err)
			}
		}
	}
	visible, err := g.FilterMatters(ctx, client(), matters)
	if err != nil {
		t.Fatal(err)
	}
	if len(visible) != 0 {
		t.Fatalf("client list without share: %+v", visible)
	}
}

func TestAccountantReadsBillingAndCannotWrite(t *testing.T) {
	ctx := context.Background()
	g, _ := newGate(t)
	log, err := audit.New(audit.NewMemory(), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	reads := []domain.ResourceRef{
		{Resource: domain.ResInvoice, Action: domain.ActionRead},
		{Resource: domain.ResPayment, Action: domain.ActionRead},
		{Resource: domain.ResTrust, Action: domain.ActionRead},
		{Resource: domain.ResBillingReport, Action: domain.ActionRead},
		{Resource: domain.ResFile, Action: domain.ActionRead, FileClass: domain.FileReceipt},
		{Resource: domain.ResFile, Action: domain.ActionRead, FileClass: domain.FileInvoicePDF},
	}
	for _, ref := range reads {
		if err := g.Allow(ctx, accountant(), ref); err != nil {
			t.Fatalf("read %+v: %v", ref, err)
		}
	}
	denied := []domain.ResourceRef{
		{Resource: domain.ResInvoice, Action: domain.ActionWrite},
		{Resource: domain.ResPayment, Action: domain.ActionWrite},
		{Resource: domain.ResTrust, Action: domain.ActionWrite},
		{Resource: domain.ResTrust, Action: domain.ActionTrustWithdraw},
		{Resource: domain.ResNote, Action: domain.ActionRead},
		{Resource: domain.ResMatter, Action: domain.ActionRead},
		{Resource: domain.ResFile, Action: domain.ActionRead, FileClass: domain.FileGeneral},
		{Resource: domain.ResFile, Action: domain.ActionWrite, FileClass: domain.FileReceipt},
	}
	for _, ref := range denied {
		called := false
		err := g.Apply(ctx, accountant(), ref, audit.Change{
			Entity: "invoice", EntityID: openMatter, Field: "status", New: "sent",
		}, log, func(context.Context) error {
			called = true
			return nil
		})
		if err == nil || called {
			t.Fatalf("write ran %+v err=%v", ref, err)
		}
	}
	if log == nil {
		t.Fatal("log")
	}
	rows, err := log.ForEntity(ctx, "invoice", openMatter)
	if err != nil || len(rows) != 0 {
		t.Fatal(rows, err)
	}
}

func TestAttorneyOnlyRedactionAndHistory(t *testing.T) {
	ctx := context.Background()
	g, _ := newGate(t)
	// Staff see the SSN, attorney-only files and conflict reasons the same as attorneys.
	for _, who := range []domain.Principal{staff(), admin()} {
		d, err := g.Decide(ctx, who, domain.ResourceRef{Resource: domain.ResSensitiveContact, Action: domain.ActionRead})
		if err != nil {
			t.Fatal(err)
		}
		shown, err := Project(d, "123-45-6789")
		if err != nil || shown.Redacted || shown.Value != "123-45-6789" {
			t.Fatal(who.Roles, shown, err)
		}
	}
	if err := g.Allow(ctx, staff(), domain.ResourceRef{
		Resource: domain.ResFile, Action: domain.ActionRead, MatterID: openMatter, AttorneyOnly: true,
	}); err != nil {
		t.Fatal(err)
	}
	accountant := domain.Principal{UserID: "user-accountant", Roles: []domain.Role{domain.RoleAccountant}, Source: domain.SourceUI}
	if d, err := g.Decide(ctx, accountant, domain.ResourceRef{Resource: domain.ResSensitiveContact, Action: domain.ActionRead}); err == nil && d.Allow && !d.Redact {
		t.Fatal("accountant read the SSN", d)
	}
	rows := []domain.AuditEntry{{
		Meta: domain.Meta{ID: "audit-1"}, Entity: "matter", EntityID: openMatter,
		Field: "conflict_reason", OldValue: "prior client", NewValue: "opposing party",
	}, {
		Meta: domain.Meta{ID: "audit-2"}, Entity: "matter", EntityID: openMatter,
		Field: "name", OldValue: "A", NewValue: "B",
	}}
	staffView, err := g.History(ctx, staff(), openMatter, rows)
	if err != nil || len(staffView) != 2 {
		t.Fatal(staffView, err)
	}
	if staffView[0].Old.Redacted || staffView[0].New.Value != "opposing party" || staffView[1].New.Value != "B" {
		t.Fatalf("staff history %+v %+v", staffView[0], staffView[1])
	}
	attorney := domain.Principal{UserID: "user-attorney", Roles: []domain.Role{domain.RoleAttorney}, Source: domain.SourceUI}
	full, err := g.History(ctx, attorney, openMatter, rows)
	if err != nil || full[0].New.Value != "opposing party" || full[0].New.Redacted {
		t.Fatal(full, err)
	}
	if _, err := g.History(ctx, staff(), otherMatter, rows); err != nil {
		t.Fatal(err)
	}
}

func TestClientSeesOnlySharedMatter(t *testing.T) {
	ctx := context.Background()
	g, _ := newGate(t)
	shared := domain.ResourceRef{
		Resource: domain.ResFile, Action: domain.ActionRead, MatterID: openMatter, SharedWithClient: true,
	}
	if err := g.Allow(ctx, client(), shared); err != nil {
		t.Fatal(err)
	}
	hidden := shared
	hidden.SharedWithClient = false
	if err := g.Allow(ctx, client(), hidden); !IsNotFound(err) {
		t.Fatal(err)
	}
	other := shared
	other.MatterID = otherMatter
	if err := g.Allow(ctx, client(), other); !IsNotFound(err) {
		t.Fatal(err)
	}
}

func TestDeniedWriteDoesNotMutate(t *testing.T) {
	ctx := context.Background()
	g, _ := newGate(t)
	log, err := audit.New(audit.NewMemory(), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	status := "draft"
	err = g.Apply(ctx, domain.Principal{UserID: "user-accountant", Roles: []domain.Role{domain.RoleAccountant}, Source: domain.SourceUI}, domain.ResourceRef{
		Resource: domain.ResInvoice, Action: domain.ActionApproveInvoice, MatterID: openMatter,
	}, audit.Change{Entity: "invoice", EntityID: openMatter, Field: "status", Old: "draft", New: "approved"}, log, func(context.Context) error {
		status = "approved"
		return nil
	})
	if !IsForbidden(err) || status != "draft" {
		t.Fatal(err, status)
	}
	err = g.Apply(ctx, domain.Principal{UserID: "atty", Roles: []domain.Role{domain.RoleAttorney}, Source: domain.SourceUI}, domain.ResourceRef{
		Resource: domain.ResInvoice, Action: domain.ActionApproveInvoice, MatterID: openMatter,
	}, audit.Change{Entity: "invoice", EntityID: openMatter, Field: "status", Old: "draft", New: "approved"}, log, func(context.Context) error {
		status = "approved"
		return nil
	})
	if err != nil || status != "approved" {
		t.Fatal(err, status)
	}
	rows, err := log.ForEntity(ctx, "invoice", openMatter)
	if err != nil || len(rows) != 1 || rows[0].Role != "attorney" || rows[0].Source != "ui" {
		t.Fatal(rows, err)
	}
}
