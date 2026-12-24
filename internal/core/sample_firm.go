//go:build demo

package core

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/billing"
	"github.com/CharitonMedia/togavsu/internal/calendar"
	"github.com/CharitonMedia/togavsu/internal/demo"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/files"
	"github.com/CharitonMedia/togavsu/internal/identity"
	"github.com/CharitonMedia/togavsu/internal/practice"
	"github.com/CharitonMedia/togavsu/internal/repository"
	"github.com/CharitonMedia/togavsu/internal/trust"
)

// SampleSummary describes only completed service writes, never credentials.
type SampleSummary struct {
	Users, Clients, Matters, TimeEntries, Expenses, Invoices, Documents, Events, Deadlines int
	TrustDeposits, TrustPayments, ConflictDecisions                                        int
	AttorneyEmails, StaffEmails                                                            []string
}

func (s SampleSummary) String() string {
	return fmt.Sprintf("Loaded fictional sample firm: %d users, %d clients, %d matters, %d time entries, %d expenses, %d invoices, %d trust deposits and %d trust payments, %d documents, %d events and %d deadlines.\nAttorneys: %s\nStaff: %s", s.Users, s.Clients, s.Matters, s.TimeEntries, s.Expenses, s.Invoices, s.TrustDeposits, s.TrustPayments, s.Documents, s.Events, s.Deadlines, strings.Join(s.AttorneyEmails, ", "), strings.Join(s.StaffEmails, ", "))
}

// sampleMarker is the append-only audit row that records a sample load. The demo
// is rebuilt from an empty database every hour, so one load per install is enough.
var sampleMarker = audit.SettingEntityID("demo.sample_firm")

// claimSample refuses a second or interrupted load and names the admin who owns it.
func (a *App) claimSample(ctx context.Context) (domain.Principal, error) {
	var who domain.Principal
	err := a.Audit.Atomic(ctx, func(ctx context.Context) error {
		// Control lock only. All sample records below are written by domain services.
		if _, err := audit.Conn(ctx, a.Pool).ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('togavsu.load-sample-firm', 0))`); err != nil {
			return err
		}
		rows, err := a.Audit.ForEntity(ctx, "demo", sampleMarker)
		if err != nil {
			return err
		}
		if len(rows) > 0 {
			return domain.Conflict("sample firm already loaded or a previous load was interrupted; reset this demo install")
		}
		if who, err = a.firstAdmin(ctx); err != nil {
			return err
		}
		_, err = a.Audit.Record(ctx, who, audit.Change{Entity: "demo", EntityID: sampleMarker, Field: "sample_firm", New: "loading", Reason: "demo sample firm load"})
		return err
	})
	return who, err
}

// firstAdmin is the first active admin account; the host's demo setup commands act as it.
func (a *App) firstAdmin(ctx context.Context) (domain.Principal, error) {
	users, err := identity.NewPG(a.Pool).Users().List(ctx, repository.Filter{})
	if err != nil {
		return domain.Principal{}, err
	}
	for _, u := range users.Items {
		if !u.Active || u.ID == domain.SystemUserID {
			continue
		}
		roles, err := domain.ParseRoles(u.Roles)
		if err != nil {
			return domain.Principal{}, err
		}
		p := domain.Principal{UserID: u.ID, Roles: roles, Source: domain.SourceService}
		if p.HasRole(domain.RoleAdmin) {
			return p, nil
		}
	}
	return domain.Principal{}, domain.Conflict("an active admin is required")
}

// LoadSampleFirm is deliberately bounded, fictional data through the product's real
// services. Dates follow the firm's zone and the run date. No external mail is sent.
func (a *App) LoadSampleFirm(ctx context.Context) (summary SampleSummary, err error) {
	ctx = demo.WithSetup(ctx)
	admin, err := a.claimSample(ctx)
	if err != nil {
		return summary, err
	}
	defer func() {
		if err != nil {
			err = fmt.Errorf("sample load stopped; reset or restore this test install before loading again: %w", err)
		}
	}()
	if demo.Enabled {
		for k, v := range map[string]string{"lawpay.consult_fee_enabled": "true", "lawpay.consult_fee_cents": "15000", "lawpay.emergency_fee_cents": "40000"} {
			if _, err = a.Settings.Set(ctx, k, v, admin); err != nil {
				return summary, err
			}
		}
	}
	caller := identity.Caller{Principal: admin, Scopes: []string{"users:write"}}
	var attorneys, staff []domain.User
	for _, spec := range []struct {
		name, email string
		role        domain.Role
	}{
		{"Fictional Avery Quill", "avery.quill@example.test", domain.RoleAttorney},
		{"Fictional Morgan Fable", "morgan.fable@example.test", domain.RoleAttorney},
		{"Fictional Casey Paper", "casey.paper@example.test", domain.RoleStaff},
		{"Fictional Rowan Ledger", "rowan.ledger@example.test", domain.RoleStaff},
		{"Fictional Taylor Sum", "taylor.sum@example.test", domain.RoleAccountant},
	} {
		u, e := a.Identity.CreateTestUser(ctx, caller, identity.NewUser{Name: spec.name, Email: spec.email, Roles: []domain.Role{spec.role}})
		if e != nil {
			return summary, e
		}
		summary.Users++
		if spec.role == domain.RoleAttorney {
			attorneys = append(attorneys, u)
			summary.AttorneyEmails = append(summary.AttorneyEmails, u.Email)
		}
		if spec.role == domain.RoleStaff {
			staff = append(staff, u)
			summary.StaffEmails = append(summary.StaffEmails, u.Email)
		}
	}
	today := a.Calendar.Today(ctx)
	date := func(days int) string { return today.AddDate(0, 0, days).Format("2006-01-02") }
	var clients []domain.Contact
	for i, family := range []string{"Story", "Meadow", "Lantern", "Pebble", "Cloud", "Brook", "Willow", "Paper Lantern Bakery"} {
		in := practice.ContactInput{
			Kind: practice.KindPerson, GivenName: "Fictional", FamilyName: family,
			DateOfBirth: fmt.Sprintf("19%02d-%02d-%02d", 58+i*4, i+2, 10+i),
		}
		if i == 7 {
			in = practice.ContactInput{
				Kind: practice.KindOrganization, FullName: "Fictional Paper Lantern Bakery LLC", EntityType: "LLC",
				AlsoKnownAs: "Fictional Paper Lantern", FormationState: "MO", FormationDate: "2016-05-02",
			}
		}
		c, e := a.Practice.CreateContact(ctx, admin, in)
		if e != nil {
			return summary, e
		}
		email := fmt.Sprintf("client%d@example.test", i+1)
		if _, e = a.Practice.AddEmail(ctx, admin, c.ID, "demo", email, date(-28), true); e != nil {
			return summary, e
		}
		if _, e = a.Practice.AddPhone(ctx, admin, c.ID, "demo", fmt.Sprintf("+131255501%02d", i+10), date(-28), true); e != nil {
			return summary, e
		}
		if _, e = a.Practice.AddAddress(ctx, admin, domain.ContactAddress{
			ContactID: c.ID, Label: "home", Primary: true, Line1: fmt.Sprintf("%d Fictional Demo Lane", 100+i*7),
			City: "Springfield", Region: "MO", PostalCode: "65801", Country: "US", EffectiveFrom: date(-28),
		}); e != nil {
			return summary, e
		}
		clients = append(clients, c)
		summary.Clients++
		if i < 3 {
			if _, e = a.Identity.CreateTestUser(ctx, caller, identity.NewUser{Name: c.FullName, Email: email, Roles: []domain.Role{domain.RoleClient}, ContactID: c.ID}); e != nil {
				return summary, e
			}
			summary.Users++
		}
	}
	var opponents []domain.Contact
	for _, name := range []string{"Fictional Rival Widget Company", "Fictional Opposing Orchard LLC"} {
		c, e := a.Practice.CreateContact(ctx, admin, practice.ContactInput{Kind: practice.KindOrganization, FullName: name})
		if e != nil {
			return summary, e
		}
		opponents = append(opponents, c)
	}
	areas, e := a.Practice.ListAreas(ctx, admin)
	if e != nil {
		return summary, e
	}
	if len(areas) == 0 {
		for _, name := range []string{"Estate Planning", "Family", "Civil Litigation", "Business"} {
			area, e := a.Practice.CreateArea(ctx, admin, name, "", []string{"Intake", "Active"})
			if e != nil {
				return summary, e
			}
			areas = append(areas, area)
		}
	}
	activityName, expenseName := "Fictional case preparation", "Fictional filing and copying"
	activity, e := a.Billing.CreateType(ctx, admin, false, billing.TypeInput{Name: &activityName})
	if e != nil {
		return summary, e
	}
	expenseType, e := a.Billing.CreateType(ctx, admin, true, billing.TypeInput{Name: &expenseName})
	if e != nil {
		return summary, e
	}
	account, e := a.Trust.CreateAccount(ctx, admin, trust.AccountInput{Bank: "Fictional Demo Bank", Name: "Fictional Client Trust", IOLTA: true, LastFour: "0100"}, "")
	if e != nil {
		return summary, e
	}
	if demo.Enabled {
		if _, e = a.Settings.Set(ctx, "lawpay.core_trust_account", string(account.ID), admin); e != nil {
			return summary, e
		}
	}
	var matters []domain.Matter
	for i, name := range []string{"Story estate plan", "Meadow parenting plan", "Lantern lease review", "Pebble civil claim", "Cloud probate", "Brook contract", "Willow property dispute", "Bakery business formation", "Story closed consultation", "Meadow conflict inquiry"} {
		m, e := a.Practice.CreateMatter(ctx, admin, practice.MatterInput{Name: "Fictional " + name, PracticeAreaID: areas[i%len(areas)].ID, Status: practice.StatusOpen, BillingType: practice.BillingHourly, MatterRateCents: 25000, ResponsibleAttorneyID: attorneys[i%2].ID, AssignedStaffIDs: []domain.ID{staff[i%2].ID}, OpenedOn: date(-28)})
		if e != nil {
			return summary, e
		}
		if _, e = a.Practice.AddParty(ctx, admin, m.ID, practice.PartyInput{ContactID: clients[i%8].ID, Role: "client", Primary: true}); e != nil {
			return summary, e
		}
		if i%3 == 0 {
			if _, e = a.Practice.AddParty(ctx, admin, m.ID, practice.PartyInput{ContactID: opponents[i%2].ID, Role: "opposing party"}); e != nil {
				return summary, e
			}
		}
		matters = append(matters, m)
		summary.Matters++
		if i == 9 {
			continue
		}
		for week := 0; week < 3; week++ {
			uid := attorneys[i%2].ID
			if week == 1 {
				uid = staff[i%2].ID
			}
			// Each week reads as different work on the Time entries table.
			desc := [...]string{"Fictional research and case preparation", "Fictional call with the client about next steps", "Fictional draft of the next filing"}[week]
			worked, increments, rate := date(-21+week*7+i%5), 5+i%3, domain.Cents(25000)
			if _, e = a.Billing.CreateTime(ctx, admin, billing.TimeInput{MatterID: &m.ID, UserID: &uid, WorkedOn: &worked, Description: &desc, Increments: &increments, ActivityTypeID: &activity.ID, RateCents: &rate}); e != nil {
				return summary, e
			}
			summary.TimeEntries++
		}
		incurred, desc, amount := date(-14+i), "Fictional filing and copying expense", domain.Cents(2500)
		if _, e = a.Billing.CreateExpense(ctx, admin, billing.ExpenseInput{MatterID: &m.ID, IncurredOn: &incurred, Description: &desc, AmountCents: &amount, ExpenseTypeID: &expenseType.ID}); e != nil {
			return summary, e
		}
		summary.Expenses++
		if i < 6 {
			invoices, e := a.Billing.DraftInvoices(ctx, admin, billing.DraftRequest{MatterID: m.ID})
			if e != nil {
				return summary, e
			}
			if len(invoices) != 1 {
				return summary, fmt.Errorf("expected one sample draft, got %d", len(invoices))
			}
			inv := invoices[0]
			summary.Invoices++
			if i == 3 {
				issued := date(-65)
				inv, e = a.Billing.UpdateInvoice(ctx, admin, inv.ID, billing.InvoicePatch{IssuedOn: &issued})
				if e != nil {
					return summary, e
				}
			}
			if i < 4 {
				if _, e = a.Billing.ApproveInvoice(ctx, admin, inv.ID); e != nil {
					return summary, e
				}
				inv, e = a.Billing.SendInvoice(ctx, admin, inv.ID, "file")
				if e != nil {
					return summary, e
				}
				if i < 3 {
					if _, e = a.Trust.Post(ctx, admin, trust.PostInput{TrustAccountID: account.ID, ClientID: clients[i%8].ID, MatterID: m.ID, EntryType: trust.TypeDeposit, AmountCents: 200000, Method: "check", Description: "Fictional retainer deposit"}, ""); e != nil {
						return summary, e
					}
					summary.TrustDeposits++
					payment := domain.Cents(10000)
					if i == 0 {
						payment = inv.BalanceDueCents
					}
					if _, _, e = a.Billing.ApplyTrust(ctx, admin, inv.ID, clients[i%8].ID, account.ID, payment); e != nil {
						return summary, e
					}
					summary.TrustPayments++
				}
			}
		}
		if i < 4 {
			body := fmt.Sprintf("FICTIONAL SAMPLE ONLY\n%s\nPrepared %s. Discuss the made-up client's next steps. No real client data.\n", m.Name, date(0))
			f, e := a.Files.Create(ctx, admin, files.NewFile{Name: fmt.Sprintf("fictional-case-note-%d.txt", i+1), MatterID: m.ID, ContactID: clients[i%8].ID, Source: "editor", How: "editor", MediaType: "text/plain"}, strings.NewReader(body), int64(len(body)))
			if e != nil {
				return summary, e
			}
			if f.CurrentVersionID != nil {
				if _, e = a.DocTender.Enqueue(ctx, f.ID, *f.CurrentVersionID, m.ID, "sample firm document"); e != nil {
					return summary, e
				}
			}
			summary.Documents++
		}
		if i < 6 {
			at := time.Date(today.Year(), today.Month(), today.Day()+3+i*3, 10, 0, 0, 0, a.Calendar.Zone(ctx))
			kind := calendar.KindClientMeeting
			if i%2 == 0 {
				kind = calendar.KindCourtDate
			}
			if _, e = a.Calendar.CreateEvent(ctx, admin, calendar.EventInput{Title: "Fictional " + name, Kind: kind, StartsAt: at, EndsAt: at.Add(time.Hour), MatterID: m.ID, Attendees: []domain.ID{attorneys[i%2].ID, staff[i%2].ID}, Location: "Fictional Demo Courthouse"}); e != nil {
				return summary, e
			}
			summary.Events++
			if _, e = a.Calendar.CreateDeadline(ctx, admin, calendar.DeadlineInput{Title: "Fictional filing deadline", MatterID: m.ID, DueOn: date(5 + i*3), ResponsibleUserID: attorneys[i%2].ID}); e != nil {
				return summary, e
			}
			summary.Deadlines++
		}
	}
	// Three items on the run day, so a home screen view of today has something to show
	// after every hourly reset. The admin, Attorney, and Staff sign-ins attend each one.
	for _, item := range []struct {
		title, kind, place   string
		hour, minute, matter int
	}{
		{"Fictional check-in call with the Story family", calendar.KindClientMeeting, "Fictional Demo Office, Room A", 9, 0, 0},
		{"Fictional status hearing on the Meadow parenting plan", calendar.KindCourtDate, "Fictional Demo Courthouse, Courtroom 2", 11, 30, 1},
		{"Fictional lease signing with the Lantern client", calendar.KindClientMeeting, "Fictional Demo Office, Room B", 14, 0, 2},
	} {
		at := time.Date(today.Year(), today.Month(), today.Day(), item.hour, item.minute, 0, 0, a.Calendar.Zone(ctx))
		if _, e = a.Calendar.CreateEvent(ctx, admin, calendar.EventInput{Title: item.title, Kind: item.kind, StartsAt: at, EndsAt: at.Add(time.Hour), MatterID: matters[item.matter].ID, Attendees: []domain.ID{admin.UserID, attorneys[0].ID, staff[0].ID}, Location: item.place}); e != nil {
			return summary, e
		}
		summary.Events++
	}
	for _, index := range []int{3, 8} {
		if _, _, e = a.Practice.CloseMatter(ctx, admin, matters[index].ID, practice.CloseInput{Reason: "Fictional example completed", Acknowledge: true}); e != nil {
			return summary, e
		}
	}
	// A historical sample decision uses the practice decision service on the same
	// durable store. It has no live intake/payment/email to destroy or refund.
	history := practice.New(a.Store, a.Settings)
	attorney := domain.Principal{UserID: attorneys[0].ID, Roles: []domain.Role{domain.RoleAttorney}, Source: domain.SourceService}
	conflict, e := history.CreateConflict(ctx, attorney, practice.ConflictInput{Name: opponents[0].FullName, Relationship: "opposing party", Reason: "Fictional prior representation"})
	if e != nil {
		return summary, e
	}
	run, e := history.RunConflictCheck(ctx, attorney, matters[9].ID, conflict.Name)
	if e != nil {
		return summary, e
	}
	found := false
	for _, hit := range run.Hits {
		if hit.MatchedID == conflict.ID {
			if _, e = history.DecideConflictOnCheck(ctx, attorney, run.ID, hit.ID, practice.DecisionNoGo, "Fictional conflict: prior representation"); e != nil {
				return summary, e
			}
			summary.ConflictDecisions++
			found = true
			break
		}
	}
	if !found {
		return summary, fmt.Errorf("sample conflict did not match")
	}
	_, err = a.Audit.Record(ctx, admin, audit.Change{Entity: "install", EntityID: admin.UserID, Field: "sample_firm", New: "loaded", Reason: "load-sample-firm; test_install: true"})
	return summary, err
}
