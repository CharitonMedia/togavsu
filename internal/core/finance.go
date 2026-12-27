package core

import (
	"context"
	"database/sql"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/billing"
	"github.com/CharitonMedia/togavsu/internal/calendar"
	"github.com/CharitonMedia/togavsu/internal/calsync"
	"github.com/CharitonMedia/togavsu/internal/courtcal"
	"github.com/CharitonMedia/togavsu/internal/dashboard"
	"github.com/CharitonMedia/togavsu/internal/db"
	"github.com/CharitonMedia/togavsu/internal/doctender"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/editor"
	"github.com/CharitonMedia/togavsu/internal/files"
	"github.com/CharitonMedia/togavsu/internal/help"
	"github.com/CharitonMedia/togavsu/internal/identity"
	"github.com/CharitonMedia/togavsu/internal/marketplace"
	"github.com/CharitonMedia/togavsu/internal/modules"
	"github.com/CharitonMedia/togavsu/internal/practice"
	"github.com/CharitonMedia/togavsu/internal/repository"
	"github.com/CharitonMedia/togavsu/internal/settings"
	"github.com/CharitonMedia/togavsu/internal/trust"
	"github.com/CharitonMedia/togavsu/web"
)

// migrations is every migration the core applies: internal/db's core files, billing
// (300-399), trust (400-499), calendar (500-599), files (600-699), editor (700-799) and
// Doc Tender (800-899), in version order.
func migrations() ([]db.Migration, error) {
	ms, err := db.Embedded()
	if err != nil {
		return nil, err
	}
	for _, more := range []func() ([]db.Migration, error){billing.Migrations, trust.Migrations,
		calendar.Migrations, files.Migrations, editor.Migrations, doctender.Migrations,
		dashboard.Migrations, help.Migrations, modules.Migrations, marketplace.Migrations, calsync.Migrations, courtcal.Migrations, coreMigrations} {
		add, err := more()
		if err != nil {
			return nil, err
		}
		ms = append(ms, add...)
	}
	if err := db.ValidateMigrationVersions(ms); err != nil {
		return nil, err
	}
	return ms, nil
}

// finance is the billing and trust half of the running core.
type finance struct {
	Trust   *trust.Service
	Billing *billing.Service
	trustH  http.Handler
	billH   http.Handler
	// bill is the billing screens' handler, for the core to give it the layout store.
	bill *billing.Handler
	// trustPages is the trust handler, so the core can give its screens page layouts.
	trustPages *trust.Handler
}

// openFinance wires trust and billing on the core pool, so a billing write and the trust
// ledger rows it asks for commit in one transaction with their audit rows. Trust balances
// flow to the practice store through the balance sink, invoices through the mirror, and
// committed trust entries sync flat-fee invoices through billing.TrustEvents.
func openFinance(ctx context.Context, pool *sql.DB, aud *audit.Service, reg *settings.Registry, store *practice.Durable,
	users trust.Users, matters domain.MatterReader, fsvc *files.Service, custom billing.CustomFields, p func(*http.Request) (domain.Principal, error), scopes func(*http.Request, ...string) error, now func() time.Time, mail *systemMailer) (*finance, error) {
	if err := trust.InstallPrivileges(ctx, pool); err != nil {
		return nil, fmt.Errorf("core: trust privileges: %w", err)
	}
	events := &billing.TrustEvents{Next: trustCoreEvents{pool: pool, now: now}}
	tr, err := trust.New(trust.Deps{
		DB: pool, Audit: aud, Settings: reg, Practice: store, Users: users, Matters: matters,
		Events: events, BalanceSink: store.PutTrust, Now: now,
	})
	if err != nil {
		return nil, err
	}
	link, err := billing.NewTrustLink(tr, pool)
	if err != nil {
		return nil, err
	}
	// Receipts and sent invoices' PDFs are file records in the one file store (PRD 5).
	fileLink, err := billing.NewFileLink(fsvc)
	if err != nil {
		return nil, err
	}
	bstore := billing.NewPostgres(pool).PublishEvents()
	if err := bstore.IndexRows(ctx); err != nil {
		return nil, fmt.Errorf("core: billing index: %w", err)
	}
	// CORE-36: project billing_records into section-5 tables for module FKs.
	if err := bstore.RebuildCoreRows(ctx); err != nil {
		return nil, fmt.Errorf("core: billing core rows: %w", err)
	}
	if err := bstore.RebuildTimeRows(ctx); err != nil {
		return nil, fmt.Errorf("core: billing time rows: %w", err)
	}
	bs, err := billing.New(billing.Deps{
		Store: bstore, Practice: store, Matters: matters, Audit: aud, Settings: reg,
		Trust: link, Mail: mail, Mirror: store, Receipts: fileLink, InvoiceFiles: fileLink, Custom: custom, Now: now,
		Logo: fileLink.Logo,
		Users: func(ctx context.Context) ([]domain.User, error) {
			page, err := users.List(ctx, repository.Filter{})
			return page.Items, err
		},
	})
	if err != nil {
		return nil, err
	}
	bs.SetAutopayStore(pool)
	events.Bind(bs)
	// A trust entry that belongs to a payment or refund is reversed in billing, not trust.
	tr.EntryOwners = bs.PaymentForTrustEntry
	tr.Reversible = bs.ReversibleEntry
	// A client keeps the exact document an invoice was sent with.
	fsvc.SetSentToClient(bs.SentDocument)
	// Signed reconciliation reports print with the invoice PDF writer and are kept on the
	// files as trust records (PRD batch 3 section 7.8).
	reports, err := trust.NewFileReports(fsvc)
	if err != nil {
		return nil, err
	}
	tr.Reports = reports
	tr.RenderPDF = func(ctx context.Context, d trust.ReportDoc) ([]byte, error) {
		return bs.RenderReportPDF(ctx, plainReport(d))
	}
	// Repair the practice copies a crash between a commit and its after-commit push left
	// stale: trust balances first, then invoices and flat-fee credits.
	if err := tr.SyncBalancesOnStartup(ctx); err != nil {
		return nil, fmt.Errorf("core: trust balances: %w", err)
	}
	if err := bs.Resync(ctx); err != nil {
		return nil, fmt.Errorf("core: billing resync: %w", err)
	}
	bs.WarnSplitPayments(ctx)
	// A new install gets the starter activity and expense types once.
	if err := bs.SeedStarterTypes(ctx); err != nil {
		return nil, fmt.Errorf("core: starter billing types: %w", err)
	}
	f := &finance{Trust: tr, Billing: bs}
	sub, err := fs.Sub(web.Trust, "templates/trust")
	if err != nil {
		return nil, err
	}
	th, err := trust.NewHandler(tr, sub, p)
	if err != nil {
		return nil, err
	}
	th.Scopes = scopes
	f.trustH, f.trustPages = th.Routes(), th
	sub, err = fs.Sub(web.Billing, "templates/billing")
	if err != nil {
		return nil, err
	}
	bh, err := billing.NewHandler(bs, sub, p)
	if err != nil {
		return nil, err
	}
	bh.Scopes = scopes
	bh.ClientIP = modules.ClientIP
	f.billH, f.bill = bh.Routes(), bh
	return f, nil
}

// trustCoreEvents writes committed trust events into core.events so modules and the
// timeline see trust.replenishment_satisfied and the other trust.Event names (CORE-23).
// Actor kind/id and Summary come from trust.Event (the posting principal and a
// human-readable line) so the Activities feed does not show "System — trust.entry_posted".
type trustCoreEvents struct {
	pool *sql.DB
	now  func() time.Time
}

func (p trustCoreEvents) Publish(ctx context.Context, events []trust.Event) error {
	if p.pool == nil || len(events) == 0 {
		return nil
	}
	now := time.Now().UTC()
	if p.now != nil {
		now = p.now().UTC()
	}
	for _, e := range events {
		id, err := domain.NewID()
		if err != nil {
			return err
		}
		recType := "trust"
		switch e.Name {
		case "trust.replenishment_satisfied", "trust.replenishment_requested", "trust.replenishment_cancelled":
			recType = "trust_replenishment"
		case "trust.entry_posted", "trust.entry_reversed":
			recType = "trust_entry"
		}
		kind := strings.TrimSpace(e.ActorKind)
		actor := e.ActorID
		summary := strings.TrimSpace(e.Summary)
		if kind == "" {
			kind = "system"
			actor = domain.SystemUserID
		}
		if actor.IsZero() {
			actor = domain.SystemUserID
		}
		if summary == "" {
			summary = e.Name
		}
		if err := db.PublishEvent(ctx, audit.Conn(ctx, p.pool), domain.Event{
			Meta:      domain.Meta{ID: id, CreatedAt: now, UpdatedAt: now, CreatedBy: actor},
			ActorKind: kind, ActorID: actor, Action: e.Name,
			RecordType: recType, RecordID: e.RecordID, MatterID: e.MatterID, Summary: summary,
		}); err != nil {
			return err
		}
	}
	return nil
}

// deliverTrustMail sends the trust outbox (below-zero flag mail and replenishment
// requests) through the admin's SMTP settings until ctx ends. A failed row stays queued
// with its error and is retried on the next tick.
// ponytail: ceiling: one in-process ticker every 30 seconds, no backoff. Upgrade path: the
// Postgres job queue (PRD section 6) owns retries with backoff. Trigger: the job queue ships.
func (a *App) deliverTrustMail(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		// Each send is bounded by mail.smtp_timeout_seconds and closed when ctx is cancelled.
		if _, err := a.DeliverMail(ctx); err != nil && ctx.Err() == nil {
			log.Printf("core: trust mail: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// DeliverMail sends every queued trust mail now, then drains the supervisor's
// mail-outbox.jsonl through systemMailer (CORE-05), and returns how many went out.
func (a *App) DeliverMail(ctx context.Context) (int, error) {
	a.mailMu.Lock()
	defer a.mailMu.Unlock()
	n, err := a.Trust.DeliverMail(ctx, a.sysMail.AsSender())
	n2, err2 := a.drainSupervisorMail(ctx)
	if err == nil {
		err = err2
	}
	return n + n2, err
}

// entryTypeScoped are the contract operations whose scopes depend on the body's
// entry_type (entry_type_scopes), or on each item's record_type for
// bulkCustomFieldValue (record_type_scopes): their handlers check them per item through
// App.scopes, so the route check only authenticates the token.
var entryTypeScoped = map[string]bool{"postTrustEntry": true, "bulkTrustEntry": true, "bulkCustomFieldValue": true}

// scopes is the trust handler's per-entry scope check: a session passes, a token must
// hold every scope named.
func (a *App) scopes(r *http.Request, need ...string) error {
	c, err := a.caller(r)
	if err != nil {
		return err
	}
	return c.RequireScopes(need...)
}

var _ trust.Users = (&identity.PG{}).Users()

// plainReport turns the trust report into the billing PDF writer's report.
func plainReport(d trust.ReportDoc) billing.PlainReport {
	out := billing.PlainReport{Title: d.Title, Footer: d.Footer}
	for _, f := range d.Facts {
		out.Facts = append(out.Facts, billing.ReportFact{Label: f.Label, Value: f.Value})
	}
	for _, sec := range d.Sections {
		bs := billing.ReportSection{Heading: sec.Heading, Text: sec.Text, Rows: sec.Rows, Total: sec.Total, Empty: sec.Empty}
		for _, c := range sec.Columns {
			bs.Columns = append(bs.Columns, billing.ReportColumn{Name: c.Name, Share: c.Share, Right: c.Right})
		}
		out.Sections = append(out.Sections, bs)
	}
	return out
}
