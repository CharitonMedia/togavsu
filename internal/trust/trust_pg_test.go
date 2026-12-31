package trust

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// TestPGPostKeepsBalancesAndCache: deposits and withdrawals move the matter, client and
// account balances, the cache matches the ledger, and the practice sink sees the row.
func TestPGPostKeepsBalancesAndCache(t *testing.T) {
	e := newEnv(t)
	e.post(e.staff, e.in(TypeDeposit, 100000))
	r := e.post(e.attorney, e.in(TypeWithdrawal, 30000))
	if r.Balances != (Balances{MatterCents: 70000, ClientCents: 70000, AccountCents: 70000}) {
		t.Fatalf("balances %+v", r.Balances)
	}
	if len(r.Flags) != 0 {
		t.Fatalf("a non-negative result raised flags: %+v", r.Flags)
	}
	if r.Entry.AmountCents != 30000 || r.Entry.Signed != -30000 || r.Entry.EntryType != TypeWithdrawal {
		t.Fatalf("entry %+v", r.Entry)
	}
	adj := e.in(TypeAdjustment, -500)
	adj.AdjustmentDirection = Debit
	r = e.post(e.attorney, adj)
	if r.Balances.MatterCents != 69500 || r.Entry.AdjustmentDirection != Debit || r.Entry.AmountCents != -500 {
		t.Fatalf("adjustment %+v %+v", r.Entry, r.Balances)
	}
	if err := e.svc.VerifyBalances(e.ctx); err != nil {
		t.Fatal(err)
	}
	if len(e.sunk) != 3 || e.sunk[2].BalanceCents != 69500 {
		t.Fatalf("sink %+v", e.sunk)
	}
	// The cache can be corrupted by hand; VerifyBalances notices and a rebuild repairs it.
	if _, err := e.db.ExecContext(e.ctx, `UPDATE trust_balance_cache SET balance_cents = 1`); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.VerifyBalances(e.ctx); err == nil {
		t.Fatal("a wrong cache passed verification")
	}
	if err := e.svc.RebuildBalances(e.ctx); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.VerifyBalances(e.ctx); err != nil {
		t.Fatal(err)
	}
	rows, err := e.svc.Balances(e.ctx, e.accountant, EntryFilter{})
	if err != nil || len(rows) != 3 {
		t.Fatalf("balances rows %+v %v", rows, err)
	}
}

// TestPGBelowZeroPostsFlagsNotifiesAndEmails is AC-005 and AC-021.
func TestPGBelowZeroPostsFlagsNotifiesAndEmails(t *testing.T) {
	e := newEnv(t)
	if _, err := e.reg.Set(e.ctx, "trust.flag_email_extra", "bookkeeper@example.test, AVERY.ATTORNEY@example.test", e.admin); err != nil {
		t.Fatal(err)
	}
	e.post(e.staff, e.in(TypeDeposit, 10000))
	e.events.reset()
	if n, _ := e.svc.UnreadCount(e.ctx, e.attorney); n != 0 {
		t.Fatalf("unread before %d", n)
	}
	if _, err := e.svc.Post(e.ctx, e.attorney, e.in(TypeWithdrawal, 25000), ""); code(err) != domain.CodeConflict {
		t.Fatalf("a below-zero withdrawal must be refused: %v", err)
	}
	if e.count("trust_ledger") != 1 {
		t.Fatal("the refused withdrawal posted")
	}
	flags := e.restoreBelowZero(e.matter.ID, -25000)
	if len(flags) != 3 || flags[0].Scope != ScopeMatter || flags[1].Scope != ScopeClient || flags[2].Scope != ScopeAccount {
		t.Fatalf("flags %+v", flags)
	}
	if flags[0].BalanceCents != -15000 {
		t.Fatalf("flag balance %d", flags[0].BalanceCents)
	}
	names := strings.Join(e.events.names(), ",")
	if names != "trust.flag_raised,trust.flag_raised,trust.flag_raised" {
		t.Fatalf("events %s", names)
	}
	// Email: the admin, the responsible attorney and the extra recipient, once each.
	mail, err := e.svc.Outbox(e.ctx, flags[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	var to []string
	for _, m := range mail {
		to = append(to, strings.ToLower(m.To))
		if !strings.Contains(m.Body, "2026-0001") || !strings.Contains(m.Body, "blocked") {
			t.Fatalf("body %q", m.Body)
		}
	}
	sort.Strings(to)
	if strings.Join(to, ",") != "ada.admin@example.test,avery.attorney@example.test,bookkeeper@example.test" {
		t.Fatalf("recipients %v", to)
	}
	// Notifications: the responsible attorney and the admin, not staff or another attorney.
	for who, want := range map[*domain.Principal]int{&e.attorney: 1, &e.admin: 1, &e.staff: 0, &e.other: 0} {
		if n, err := e.svc.UnreadCount(e.ctx, *who); err != nil || n != want {
			t.Fatalf("unread for %v: %d %v", who.Roles, n, err)
		}
	}
	page, err := e.svc.Notifications(e.ctx, e.attorney, nil, "", 0)
	if err != nil || len(page.Items) != 1 || page.Items[0].Kind != NotifyTrustFlag || page.Items[0].Link != "/trust/flags/"+string(flags[0].ID) {
		t.Fatalf("notifications %+v %v", page.Items, err)
	}
	// Another user cannot mark it read.
	if _, err := e.svc.MarkRead(e.ctx, e.other, page.Items[0].ID); code(err) != domain.CodeNotFound {
		t.Fatalf("mark another user's notification: %v", err)
	}
	if n, err := e.svc.MarkAllRead(e.ctx, e.attorney); err != nil || n != 1 {
		t.Fatalf("mark all read %d %v", n, err)
	}
	if n, _ := e.svc.UnreadCount(e.ctx, e.attorney); n != 0 {
		t.Fatalf("unread after mark all read %d", n)
	}
	if n, _ := e.svc.UnreadCount(e.ctx, e.admin); n != 1 {
		t.Fatalf("mark all read touched another user: %d", n)
	}
	// The flag shows until someone at the firm resolves it with a note. A module's own
	// token can't resolve it.
	w, err := e.svc.TrustAlertsWidget(e.ctx, e.accountant, "")
	if err != nil || len(w.Rows) != 3 || w.Target.Path != "/trust/flags" {
		t.Fatalf("widget %+v %v", w, err)
	}
	if _, err := e.svc.ResolveFlag(e.ctx, e.module, flags[0].ID, "fixed"); code(err) != domain.CodeForbidden {
		t.Fatalf("module resolve: %v", err)
	}
	if _, err := e.svc.ResolveFlag(e.ctx, e.attorney, flags[0].ID, "  "); code(err) != domain.CodeValidation {
		t.Fatalf("empty note: %v", err)
	}
	f, err := e.svc.ResolveFlag(e.ctx, e.attorney, flags[0].ID, "Client check deposited on paper first")
	if err != nil || f.Status != "resolved" || f.ResolvedBy == nil || *f.ResolvedBy != e.attorney.UserID {
		t.Fatalf("resolve %+v %v", f, err)
	}
	if _, err := e.svc.ResolveFlag(e.ctx, e.admin, flags[0].ID, "again"); code(err) != domain.CodeConflict {
		t.Fatalf("resolve twice: %v", err)
	}
	if w, _ = e.svc.TrustAlertsWidget(e.ctx, e.attorney, ""); len(w.Rows) != 2 {
		t.Fatalf("resolved flag still on widget: %+v", w.Rows)
	}
	// Staff resolve a flag the same as an attorney.
	if f, err := e.svc.ResolveFlag(e.ctx, e.staff, flags[1].ID, "Checked with the bank"); err != nil || f.Status != "resolved" || f.ResolvedBy == nil || *f.ResolvedBy != e.staff.UserID {
		t.Fatalf("staff resolve %+v %v", f, err)
	}
	if w, _ = e.svc.TrustAlertsWidget(e.ctx, e.attorney, ""); len(w.Rows) != 1 {
		t.Fatalf("staff-resolved flag still on widget: %+v", w.Rows)
	}
	// Delivery: a failing server keeps mail queued with its error; a working one sends it.
	if n, err := e.svc.DeliverMail(e.ctx, failSender{}); err != nil || n != 0 {
		t.Fatalf("fail delivery %d %v", n, err)
	}
	mail, _ = e.svc.Outbox(e.ctx, flags[0].ID)
	if mail[0].SentAt != nil || mail[0].Attempts != 1 || mail[0].Error == "" {
		t.Fatalf("failed mail %+v", mail[0])
	}
	got := &okSender{}
	if n, err := e.svc.DeliverMail(e.ctx, got); err != nil || n != 3 || len(got.to) != 3 {
		t.Fatalf("delivery %d %v %v", n, err, got.to)
	}
	if n, _ := e.svc.DeliverMail(e.ctx, got); n != 0 {
		t.Fatal("mail sent twice")
	}
}

type failSender struct{}

func (failSender) Send(context.Context, string, string, string) error {
	return errors.New("synthetic smtp outage")
}

type okSender struct{ to []string }

func (o *okSender) Send(_ context.Context, to, _, _ string) error {
	o.to = append(o.to, to)
	return nil
}

// TestPGNoFlagWithoutDebit: a deposit into a negative balance does not raise a new flag;
// a debit that stays at or above zero does not either.
func TestPGNoFlagWithoutDebit(t *testing.T) {
	e := newEnv(t)
	e.post(e.staff, e.in(TypeDeposit, 1000))
	if r := e.post(e.attorney, e.in(TypeRefund, 1000)); len(r.Flags) != 0 || r.Balances.MatterCents != 0 {
		t.Fatalf("zero result flagged: %+v", r)
	}
	e.restoreBelowZero(e.matter.ID, -500)
	if r := e.post(e.staff, e.in(TypeDeposit, 100)); len(r.Flags) != 0 {
		t.Fatalf("a deposit raised flags: %+v", r.Flags)
	}
	if n := e.count("trust_flags"); n != 3 {
		t.Fatalf("%d flags", n)
	}
}

// TestPGLedgerAppendOnlyAndReversals is AC-006.
func TestPGLedgerAppendOnlyAndReversals(t *testing.T) {
	e := newEnv(t)
	dep := e.post(e.staff, e.in(TypeDeposit, 50000)).Entry
	wd := e.post(e.attorney, e.in(TypeWithdrawal, 20000)).Entry
	for _, stmt := range []string{
		"UPDATE trust_ledger SET amount_cents = 1 WHERE id = '" + string(dep.ID) + "'",
		"UPDATE trust_ledger SET description = 'x'",
		"UPDATE trust_ledger SET description = description WHERE false",
		"DELETE FROM trust_ledger WHERE id = '" + string(wd.ID) + "'",
		"DELETE FROM trust_ledger",
		"TRUNCATE trust_ledger CASCADE",
	} {
		_, err := e.db.ExecContext(e.ctx, stmt)
		if err == nil || !strings.Contains(err.Error(), "permission denied") {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	if _, err := e.db.ExecContext(e.ctx, `UPDATE trust_ledger SET row_guard = 1`); err == nil || !strings.Contains(err.Error(), "check constraint") {
		t.Fatalf("row_guard changed: %v", err)
	}
	got, err := e.svc.Entry(e.ctx, e.accountant, dep.ID)
	if err != nil || got.AmountCents != 50000 || got.Description != dep.Description {
		t.Fatalf("row changed: %+v %v", got, err)
	}
	// A reversal is a new row; the original stays. A module's own token can't reverse.
	if _, err := e.svc.Reverse(e.ctx, e.module, wd.ID, ReverseInput{Reason: "keyed twice"}, ""); code(err) != domain.CodeForbidden {
		t.Fatalf("module reversal: %v", err)
	}
	if _, err := e.svc.Reverse(e.ctx, e.attorney, wd.ID, ReverseInput{}, ""); code(err) != domain.CodeValidation {
		t.Fatalf("reversal without a reason: %v", err)
	}
	rv, err := e.svc.Reverse(e.ctx, e.attorney, wd.ID, ReverseInput{Reason: "keyed twice"}, "")
	if err != nil {
		t.Fatal(err)
	}
	if rv.Entry.EntryType != TypeReversal || rv.Entry.Direction != Credit || rv.Entry.AmountCents != 20000 || *rv.Entry.ReversesEntryID != wd.ID || rv.Balances.MatterCents != 50000 {
		t.Fatalf("reversal %+v %+v", rv.Entry, rv.Balances)
	}
	if _, err := e.svc.Reverse(e.ctx, e.attorney, wd.ID, ReverseInput{Reason: "again"}, ""); code(err) != domain.CodeConflict {
		t.Fatalf("second reversal: %v", err)
	}
	if _, err := e.svc.Reverse(e.ctx, e.attorney, rv.Entry.ID, ReverseInput{Reason: "undo undo"}, ""); code(err) != domain.CodeConflict {
		t.Fatalf("reversal of a reversal: %v", err)
	}
	orig, _ := e.svc.Entry(e.ctx, e.admin, wd.ID)
	if orig.AmountCents != 20000 || orig.EntryType != TypeWithdrawal || orig.ReversesEntryID != nil {
		t.Fatalf("original changed: %+v", orig)
	}
	// Reversing the deposit after money went out would take the balance below zero: refuse it.
	e.post(e.attorney, e.in(TypeWithdrawal, 30000))
	if _, err := e.svc.Reverse(e.ctx, e.admin, dep.ID, ReverseInput{Reason: "bounced check"}, ""); code(err) != domain.CodeConflict {
		t.Fatalf("deposit reversal without funds: %v", err)
	}
	if n := e.count("trust_ledger"); n != 4 {
		t.Fatalf("%d ledger rows", n)
	}
	// The audit row for each post is in the append-only audit log.
	var n int
	if err := e.db.QueryRowContext(e.ctx, `SELECT COUNT(*) FROM audit_log WHERE entity = 'trust_entry'`).Scan(&n); err != nil || n != 4 {
		t.Fatalf("audit rows %d %v", n, err)
	}
	// Ceiling recorded in PONYTAIL-DEBT.md: a superuser is not stopped by privileges.
	if _, err := e.super.ExecContext(e.ctx, `UPDATE trust_ledger SET description = description WHERE false`); err != nil {
		t.Fatalf("superuser ceiling changed: %v", err)
	}
}

// TestPGRolesAndMatterReach is AC-004 for trust: role rules in the service layer, and
// every firm user reaches every matter's trust rows.
func TestPGRolesAndMatterReach(t *testing.T) {
	e := newEnv(t)
	dep := e.post(e.staff, e.in(TypeDeposit, 1000))
	before := map[string]int{}
	tables := []string{"trust_ledger", "trust_flags", "trust_replenishment_requests", "trust_reconciliations", "trust_accounts", "audit_log", "trust_evergreen"}
	for _, tb := range tables {
		before[tb] = e.count(tb)
	}
	acc := e.accountant
	stmt := int64(1000)
	amount := int64(100)
	adj := e.in(TypeAdjustment, 10)
	adj.AdjustmentDirection = Credit
	writes := map[string]func() error{
		"deposit":    func() error { _, err := e.svc.Post(e.ctx, acc, e.in(TypeDeposit, 10), ""); return err },
		"withdrawal": func() error { _, err := e.svc.Post(e.ctx, acc, e.in(TypeWithdrawal, 10), ""); return err },
		"adjustment": func() error { _, err := e.svc.Post(e.ctx, acc, adj, ""); return err },
		"bulk":       func() error { _, err := e.svc.PostBulk(e.ctx, acc, []PostInput{e.in(TypeDeposit, 10)}, ""); return err },
		"reverse": func() error {
			_, err := e.svc.Reverse(e.ctx, acc, dep.Entry.ID, ReverseInput{Reason: "x"}, "")
			return err
		},
		"reconcile": func() error {
			_, err := e.svc.Reconcile(e.ctx, acc, ReconcileInput{TrustAccountID: e.account, StatementOn: "2026-10-31", StatementBalanceCents: &stmt}, "")
			return err
		},
		"replenish": func() error {
			_, err := e.svc.CreateReplenishment(e.ctx, acc, ReplenishmentInput{MatterID: e.matter.ID, ClientID: e.clientID, AmountCents: &amount}, "")
			return err
		},
		"account": func() error {
			_, err := e.svc.CreateAccount(e.ctx, acc, AccountInput{Bank: "B", Name: "N", LastFour: "1111"}, "")
			return err
		},
		"evergreen": func() error { return e.svc.SetEvergreenMinimum(e.ctx, acc, e.matter.ID, 100) },
		"flat_fee": func() error {
			_, err := e.svc.ApplyFlatFee(e.ctx, acc, ApplyFlatFeeInput{MatterID: e.matter.ID, AmountCents: &amount}, "")
			return err
		},
	}
	for name, fn := range writes {
		if err := fn(); code(err) != domain.CodeForbidden {
			t.Fatalf("accountant %s: %v", name, err)
		}
	}
	for _, tb := range tables {
		if e.count(tb) != before[tb] {
			t.Fatalf("a denied write changed %s", tb)
		}
	}
	// The accountant reads everything trust.
	if p, err := e.svc.Entries(e.ctx, acc, EntryFilter{}); err != nil || len(p.Items) != 1 {
		t.Fatalf("accountant entries %v %v", p, err)
	}
	if _, err := e.svc.BalancesReport(e.ctx, acc, "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Reconciliations(e.ctx, acc, "", "", 0); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Accounts(e.ctx, acc, nil, "", 0); err != nil {
		t.Fatal(err)
	}
	// A module's own token with the staff role: deposits yes, withdrawals and adjustments
	// no. Staff people post every entry type, the same as attorneys.
	for _, typ := range []string{TypeWithdrawal, TypeTransfer, TypeRefund} {
		if _, err := e.svc.Post(e.ctx, e.module, e.in(typ, 10), ""); code(err) != domain.CodeForbidden {
			t.Fatalf("module %s: %v", typ, err)
		}
	}
	if _, err := e.svc.Post(e.ctx, e.module, adj, ""); code(err) != domain.CodeForbidden {
		t.Fatalf("module adjustment: %v", err)
	}
	if _, err := e.svc.CreateAccount(e.ctx, e.attorney, AccountInput{Bank: "B", Name: "N", LastFour: "1111"}, ""); code(err) != domain.CodeForbidden {
		t.Fatalf("attorney account: %v", err)
	}
	// A client has no trust access through this service.
	if _, err := e.svc.Entries(e.ctx, e.client, EntryFilter{}); err == nil {
		t.Fatal("client read the ledger")
	}
	if _, err := e.svc.Entries(e.ctx, domain.Principal{}, EntryFilter{}); code(err) != domain.CodeUnauthenticated {
		t.Fatalf("anonymous: %v", err)
	}
	// Staff, the attorney, the accountant and the admin all reach the matter's rows.
	for _, who := range []domain.Principal{e.staff, e.attorney, e.accountant, e.admin} {
		if p, err := e.svc.Entries(e.ctx, who, EntryFilter{}); err != nil || len(p.Items) != 1 {
			t.Fatalf("%v entries: %v %v", who.Roles, p, err)
		}
		if _, err := e.svc.Entry(e.ctx, who, dep.Entry.ID); err != nil {
			t.Fatalf("%v get: %v", who.Roles, err)
		}
	}
	if rows, _ := e.svc.Balances(e.ctx, e.accountant, EntryFilter{}); len(rows) != 3 {
		t.Fatalf("accountant balances: %+v", rows)
	}
}

// TestPGReconciliation is AC-007.
func TestPGReconciliation(t *testing.T) {
	e := newEnv(t)
	second := e.contact("Morgan Second")
	m2 := e.newMatter("2026-0002", "Second matter", "hourly", 0, second)
	e.post(e.staff, e.in(TypeDeposit, 250000))
	e.post(e.attorney, e.in(TypeWithdrawal, 40000))
	in2 := PostInput{TrustAccountID: e.account, ClientID: second, MatterID: m2.ID, EntryType: TypeDeposit, AmountCents: 12345, Method: "ach", Description: "retainer"}
	e.post(e.staff, in2)
	today := e.svc.now().Format("2006-01-02")
	right := int64(250000 - 40000 + 12345)
	r, err := e.svc.Reconcile(e.ctx, e.staff, ReconcileInput{TrustAccountID: e.account, StatementOn: today, StatementBalanceCents: &right}, "")
	if err != nil {
		t.Fatal(err)
	}
	if r.LedgerTotalCents != right || r.ClientBalancesSumCents != right || r.StatementDifferenceCents != 0 || r.ClientSumDifferenceCents != 0 {
		t.Fatalf("zero case %+v", r)
	}
	off := right - 1234
	r2, err := e.svc.Reconcile(e.ctx, e.attorney, ReconcileInput{TrustAccountID: e.account, StatementOn: today, StatementBalanceCents: &off}, "")
	if err != nil || r2.StatementDifferenceCents != -1234 {
		t.Fatalf("off case %+v %v", r2, err)
	}
	stored, err := e.svc.Reconciliation(e.ctx, e.accountant, r2.ID)
	if err != nil || stored.StatementDifferenceCents != -1234 || stored.LedgerTotalCents != right {
		t.Fatalf("stored %+v %v", stored, err)
	}
	// A statement dated before the entries counts none of them.
	zero := int64(0)
	past, err := e.svc.Reconcile(e.ctx, e.admin, ReconcileInput{TrustAccountID: e.account, StatementOn: "2020-01-31", StatementBalanceCents: &zero}, "")
	if err != nil || past.LedgerTotalCents != 0 || past.StatementDifferenceCents != 0 {
		t.Fatalf("past %+v %v", past, err)
	}
	r3, err := e.svc.Reconcile(e.ctx, e.attorney, ReconcileInput{TrustAccountID: e.account, StatementOn: today, StatementBalanceCents: &right}, "")
	if err != nil || r3.StatementDifferenceCents != 0 {
		t.Fatalf("attorney %+v %v", r3, err)
	}
	if _, err := e.svc.Reconcile(e.ctx, e.staff, ReconcileInput{TrustAccountID: e.account, StatementOn: "10/31/2026", StatementBalanceCents: &right}, ""); code(err) != domain.CodeValidation {
		t.Fatalf("bad date: %v", err)
	}
	if _, err := e.svc.Reconcile(e.ctx, e.staff, ReconcileInput{TrustAccountID: e.account, StatementOn: today}, ""); code(err) != domain.CodeValidation {
		t.Fatalf("missing balance: %v", err)
	}
	if _, err := e.svc.Reconcile(e.ctx, e.staff, ReconcileInput{TrustAccountID: mustID(t), StatementOn: today, StatementBalanceCents: &right}, ""); code(err) != domain.CodeNotFound {
		t.Fatalf("unknown account: %v", err)
	}
	rep, err := e.svc.ReconciliationReport(e.ctx, e.attorney, e.account)
	if err != nil || len(rep.Rows) != 4 || rep.Rows[1]["statement_difference"] != "-12.34" {
		t.Fatalf("history %+v %v", rep, err)
	}
	// The accountant reads the same history.
	rep, err = e.svc.ReconciliationReport(e.ctx, e.accountant, e.account)
	if err != nil || len(rep.Rows) != 4 {
		t.Fatalf("accountant history %+v %v", rep, err)
	}
}

// TestPGEvergreenReplenishment: a debit under the evergreen minimum opens one request
// and notifies the responsible attorney; a deposit back over it satisfies the request.
func TestPGEvergreenReplenishment(t *testing.T) {
	e := newEnv(t)
	if err := e.svc.SetEvergreenMinimum(e.ctx, e.staff, e.matter.ID, 50000); err != nil {
		t.Fatal(err)
	}
	e.post(e.staff, e.in(TypeDeposit, 60000))
	if n := e.count("trust_replenishment_requests"); n != 0 {
		t.Fatalf("%d requests above the minimum", n)
	}
	e.events.reset()
	e.post(e.attorney, e.in(TypeWithdrawal, 20000))
	e.post(e.attorney, e.in(TypeWithdrawal, 5000))
	page, err := e.svc.Replenishments(e.ctx, e.accountant, e.matter.ID, ReplenishActive, "", 0)
	if err != nil || len(page.Items) != 1 {
		t.Fatalf("requests %+v %v", page.Items, err)
	}
	req := page.Items[0]
	if req.AmountCents != 10000 || req.ThresholdCents == nil || *req.ThresholdCents != 50000 {
		t.Fatalf("request %+v", req)
	}
	if !strings.Contains(strings.Join(e.events.names(), ","), "trust.replenishment_requested") {
		t.Fatalf("events %v", e.events.names())
	}
	n, err := e.svc.Notifications(e.ctx, e.attorney, nil, "", 0)
	if err != nil || len(n.Items) != 1 || n.Items[0].Kind != NotifyReplenish {
		t.Fatalf("attorney notifications %+v %v", n.Items, err)
	}
	w, err := e.svc.ReplenishmentWidget(e.ctx, e.staff, "")
	if err != nil || len(w.Rows) != 1 {
		t.Fatalf("widget %+v %v", w, err)
	}
	e.post(e.staff, e.in(TypeDeposit, 30000))
	if got, _ := e.svc.Replenishment(e.ctx, e.staff, req.ID); got.Status != ReplenishSatisfied {
		t.Fatalf("not satisfied: %+v", got)
	}
	// Manual request from collections, then cancel; a closed request stays closed.
	amount := int64(7500)
	inv := mustID(t)
	m, err := e.svc.CreateReplenishment(e.ctx, e.staff, ReplenishmentInput{MatterID: e.matter.ID, ClientID: e.clientID, AmountCents: &amount, InvoiceID: inv}, "")
	if err != nil || m.ThresholdCents != nil || m.InvoiceID == nil || *m.InvoiceID != inv {
		t.Fatalf("manual %+v %v", m, err)
	}
	if _, err := e.svc.CreateReplenishment(e.ctx, e.staff, ReplenishmentInput{MatterID: e.matter.ID, ClientID: e.clientID}, ""); code(err) != domain.CodeValidation {
		t.Fatalf("no amount: %v", err)
	}
	if _, err := e.svc.CancelReplenishment(e.ctx, e.staff, m.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.SatisfyReplenishment(e.ctx, e.staff, m.ID); code(err) != domain.CodeConflict {
		t.Fatalf("satisfy cancelled: %v", err)
	}
	// The firm default applies to a matter without its own minimum.
	if _, err := e.reg.Set(e.ctx, "trust.evergreen_minimum_cents", "100.00", e.admin); err != nil {
		t.Fatal(err)
	}
	other := e.newMatter("2026-0003", "Default minimum", "hourly", 0, e.clientID)
	if v, ok, err := e.svc.EvergreenMinimum(e.ctx, e.staff, other.ID); err != nil || !ok || v != 10000 {
		t.Fatalf("default minimum %d %v %v", v, ok, err)
	}
}

// TestPGFlatFeeReadyToApplyCollected is the trust half of AC-026.
func TestPGFlatFeeReadyToApplyCollected(t *testing.T) {
	e := newEnv(t)
	fee := e.newMatter("2026-0010", "Flat fee estate plan", "flat", 150000, e.clientID)
	none := e.newMatter("2026-0011", "Flat fee, no amount", "flat", 0, e.clientID)
	st, err := e.svc.FlatFeeStatus(e.ctx, e.accountant, none.ID)
	if err != nil || st.Status != FeeNeedsAmount {
		t.Fatalf("needs amount %+v %v", st, err)
	}
	dep := e.in(TypeDeposit, 100000)
	dep.MatterID = fee.ID
	e.post(e.staff, dep)
	if st, _ = e.svc.FlatFeeStatus(e.ctx, e.staff, fee.ID); st.Status != FeeAwaitingFunds || st.TrustCents != 100000 {
		t.Fatalf("awaiting %+v", st)
	}
	dep.AmountCents = 50000
	e.post(e.staff, dep)
	if st, _ = e.svc.FlatFeeStatus(e.ctx, e.staff, fee.ID); st.Status != FeeReadyToApply {
		t.Fatalf("ready %+v", st)
	}
	amount := int64(150000)
	in := ApplyFlatFeeInput{MatterID: fee.ID, AmountCents: &amount}
	if _, err := e.svc.ApplyFlatFee(e.ctx, e.module, in, ""); code(err) != domain.CodeForbidden {
		t.Fatalf("module apply: %v", err)
	}
	if _, err := e.svc.ApplyFlatFee(e.ctx, e.attorney, ApplyFlatFeeInput{MatterID: fee.ID}, ""); code(err) != domain.CodeValidation {
		t.Fatalf("apply without amount: %v", err)
	}
	r, err := e.svc.ApplyFlatFee(e.ctx, e.attorney, in, "apply-1")
	if err != nil {
		t.Fatal(err)
	}
	if r.Entry.EntryType != TypeTransfer || r.Entry.AmountCents != 150000 || r.Entry.Method != "internal_transfer" || r.Balances.MatterCents != 0 || len(r.Flags) != 0 {
		t.Fatalf("transfer %+v %+v", r.Entry, r.Balances)
	}
	if st, _ = e.svc.FlatFeeStatus(e.ctx, e.accountant, fee.ID); st.Status != FeeCollected || st.CollectedCents != 150000 {
		t.Fatalf("collected %+v", st)
	}
	// The same key replays the first result; a new key on a collected fee is a conflict.
	again, err := e.svc.ApplyFlatFee(e.ctx, e.attorney, in, "apply-1")
	if err != nil || again.Entry.ID != r.Entry.ID {
		t.Fatalf("replay %+v %v", again.Entry, err)
	}
	if _, err := e.svc.ApplyFlatFee(e.ctx, e.attorney, in, "apply-2"); code(err) != domain.CodeConflict {
		t.Fatalf("second apply: %v", err)
	}
	if _, err := e.svc.ApplyFlatFee(e.ctx, e.attorney, ApplyFlatFeeInput{MatterID: e.matter.ID, AmountCents: &amount}, ""); code(err) != domain.CodeValidation {
		t.Fatalf("hourly matter: %v", err)
	}
	// Reversing the transfer puts the money back and the row is Ready again.
	if _, err := e.svc.Reverse(e.ctx, e.attorney, r.Entry.ID, ReverseInput{Reason: "applied early"}, ""); err != nil {
		t.Fatal(err)
	}
	if st, _ = e.svc.FlatFeeStatus(e.ctx, e.staff, fee.ID); st.Status != FeeReadyToApply || st.CollectedCents != 0 {
		t.Fatalf("after reversal %+v", st)
	}
}

// TestPGFlatFeeNeverPassesTheFee: with more in trust than the fee, neither one apply nor a
// part followed by the rest can move more than the fee, and a refused apply posts nothing.
func TestPGFlatFeeNeverPassesTheFee(t *testing.T) {
	e := newEnv(t)
	fee := e.newMatter("2026-0012", "Flat fee over-funded", "flat", 150000, e.clientID)
	dep := e.in(TypeDeposit, 400000)
	dep.MatterID = fee.ID
	e.post(e.staff, dep)
	apply := func(cents int64) error {
		_, err := e.svc.ApplyFlatFee(e.ctx, e.attorney, ApplyFlatFeeInput{MatterID: fee.ID, AmountCents: &cents}, "")
		return err
	}
	refused := func(cents, left int64) {
		t.Helper()
		rows := e.count("trust_ledger")
		if err := apply(cents); code(err) != domain.CodeConflict {
			t.Fatalf("apply %d with %d left: %v", cents, left, err)
		}
		st, err := e.svc.FlatFeeStatus(e.ctx, e.staff, fee.ID)
		if err != nil || st.LeftCents() != left || e.count("trust_ledger") != rows {
			t.Fatalf("a refused apply changed the record: %+v rows %d want %d (%v)", st, e.count("trust_ledger"), rows, err)
		}
	}
	refused(150001, 150000)
	if err := apply(100000); err != nil {
		t.Fatal(err)
	}
	refused(150000, 50000)
	refused(50001, 50000)
	if err := apply(50000); err != nil {
		t.Fatal(err)
	}
	refused(1, 0)
	if st, _ := e.svc.FlatFeeStatus(e.ctx, e.staff, fee.ID); st.Status != FeeCollected || st.CollectedCents != 150000 || st.TrustCents != 250000 {
		t.Fatalf("collected %+v", st)
	}
}

// TestPGIdempotencyAndBulk: replays write nothing new; a bad bulk item posts nothing; a
// good bulk applies in order; an overdrawing bulk posts nothing.
func TestPGIdempotencyAndBulk(t *testing.T) {
	e := newEnv(t)
	in := e.in(TypeDeposit, 2500)
	a, err := e.svc.Post(e.ctx, e.staff, in, "key-1")
	if err != nil {
		t.Fatal(err)
	}
	e.events.reset()
	b, err := e.svc.Post(e.ctx, e.staff, in, "key-1")
	if err != nil || b.Entry.ID != a.Entry.ID || e.count("trust_ledger") != 1 {
		t.Fatalf("replay %v %v", b.Entry.ID, err)
	}
	if len(e.events.names()) != 0 {
		t.Fatalf("a replay emitted %v", e.events.names())
	}
	in.AmountCents = 2600
	if _, err := e.svc.Post(e.ctx, e.staff, in, "key-1"); code(err) != domain.CodeConflict {
		t.Fatalf("different body: %v", err)
	}
	bad := e.in(TypeWithdrawal, 100)
	bad.Method = "bitcoin"
	if _, err := e.svc.PostBulk(e.ctx, e.attorney, []PostInput{e.in(TypeDeposit, 100), bad}, ""); code(err) != domain.CodeBatchRejected {
		t.Fatalf("bad bulk: %v", err)
	} else if api := err.(*domain.APIError); api.Field != "items[1].method" {
		t.Fatalf("field %q", api.Field)
	}
	if _, err := e.svc.PostBulk(e.ctx, e.module, []PostInput{e.in(TypeDeposit, 100), e.in(TypeWithdrawal, 100)}, ""); code(err) != domain.CodeForbidden {
		t.Fatalf("module bulk withdrawal: %v", err)
	}
	if e.count("trust_ledger") != 1 {
		t.Fatal("a rejected batch posted")
	}
	if _, err := e.svc.PostBulk(e.ctx, e.attorney, []PostInput{e.in(TypeWithdrawal, 2000), e.in(TypeWithdrawal, 1000), e.in(TypeDeposit, 500)}, ""); code(err) != domain.CodeBatchRejected {
		t.Fatalf("overdrawing bulk: %v", err)
	}
	if e.count("trust_ledger") != 1 {
		t.Fatal("an overdrawing batch posted")
	}
	out, err := e.svc.PostBulk(e.ctx, e.attorney, []PostInput{e.in(TypeWithdrawal, 2000), e.in(TypeWithdrawal, 500), e.in(TypeDeposit, 500)}, "")
	if err != nil || len(out) != 3 {
		t.Fatal(err)
	}
	if len(out[0].Flags) != 0 || len(out[1].Flags) != 0 || out[1].Balances.MatterCents != 0 || out[2].Balances.MatterCents != 500 {
		t.Fatalf("bulk %+v", out)
	}
	e.post(e.attorney, e.in(TypeWithdrawal, 500))
	// Validation rejects malformed bodies before anything is written.
	cases := map[string]PostInput{
		"amount_cents":         e.in(TypeDeposit, 0),
		"entry_type":           e.in("transfer", 10),
		"adjustment_direction": func() PostInput { p := e.in(TypeAdjustment, 10); p.AdjustmentDirection = Debit; return p }(),
		"description":          func() PostInput { p := e.in(TypeDeposit, 10); p.Description = " "; return p }(),
		"client_id":            func() PostInput { p := e.in(TypeDeposit, 10); p.ClientID = e.contact("Not a party"); return p }(),
	}
	for field, p := range cases {
		_, err := e.svc.Post(e.ctx, e.attorney, p, "")
		if api, ok := err.(*domain.APIError); !ok || api.Field != field {
			t.Fatalf("%s: %v", field, err)
		}
	}
	neg := e.in(TypeWithdrawal, -10)
	if _, err := e.svc.Post(e.ctx, e.attorney, neg, ""); code(err) != domain.CodeValidation {
		t.Fatalf("negative withdrawal: %v", err)
	}
	// An inactive account rolls the whole post back: no row, no event.
	off := false
	if _, err := e.svc.UpdateAccount(e.ctx, e.admin, e.account, AccountPatch{Active: &off}); err != nil {
		t.Fatal(err)
	}
	n := e.count("trust_ledger")
	e.events.reset()
	if _, err := e.svc.Post(e.ctx, e.staff, e.in(TypeDeposit, 10), ""); code(err) != domain.CodeValidation {
		t.Fatalf("inactive account: %v", err)
	}
	if e.count("trust_ledger") != n || len(e.events.names()) != 0 {
		t.Fatal("a rolled-back post left a row or an event")
	}
}

// TestPGConcurrentWithdrawalsSerialize: two withdrawals racing on one balance cannot
// both read it before the other posts, so exactly one of them posts.
func TestPGConcurrentWithdrawalsSerialize(t *testing.T) {
	e := newEnv(t)
	for round := 0; round < 5; round++ {
		e.post(e.staff, e.in(TypeDeposit, 1000))
		var wg sync.WaitGroup
		results := make([]PostResult, 2)
		errs := make([]error, 2)
		for i := 0; i < 2; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				in := e.in(TypeWithdrawal, 600)
				in.Description = "concurrent withdrawal"
				in.CheckNumber = "1001"
				results[i], errs[i] = e.svc.Post(e.ctx, e.attorney, in, "")
			}(i)
		}
		wg.Wait()
		posted, refused := 0, 0
		for i := range results {
			if errs[i] == nil {
				posted++
				continue
			}
			if code(errs[i]) != domain.CodeConflict {
				t.Fatal(errs[i])
			}
			refused++
		}
		if posted != 1 || refused != 1 {
			t.Fatalf("round %d: posted %d refused %d: %+v %v", round, posted, refused, results, errs)
		}
		bal, err := e.svc.balances(e.ctx, e.account, e.clientID, e.matter.ID)
		if err != nil || bal.MatterCents != 400 {
			t.Fatalf("round %d balance %+v %v", round, bal, err)
		}
		// Bring the balance back to zero for the next round.
		e.post(e.attorney, e.in(TypeWithdrawal, 400))
	}
	if err := e.svc.VerifyBalances(e.ctx); err != nil {
		t.Fatal(err)
	}
}

// TestPGReports: client and account ledgers carry running balances and CSV renders the
// same rows with formula text neutralised.
func TestPGReports(t *testing.T) {
	e := newEnv(t)
	e.post(e.staff, e.in(TypeDeposit, 10000))
	w := e.in(TypeWithdrawal, 2500)
	w.Description = "=HYPERLINK(\"http://example.test\")"
	e.post(e.attorney, w)
	if _, err := e.svc.ClientLedger(e.ctx, e.client, e.clientID, e.matter.ID, ""); code(err) != domain.CodeNotFound {
		t.Fatalf("portal client reached the firm client ledger: %v", err)
	}
	if _, err := e.svc.AccountLedger(e.ctx, e.client, e.account, "", ""); code(err) != domain.CodeNotFound {
		t.Fatalf("portal client reached the firm account ledger: %v", err)
	}
	rep, err := e.svc.ClientLedger(e.ctx, e.accountant, e.clientID, "", "")
	if err != nil || len(rep.Rows) != 2 || rep.Rows[1]["balance"] != "75.00" || rep.Rows[1]["amount"] != "-25.00" {
		t.Fatalf("client ledger %+v %v", rep, err)
	}
	csv, err := rep.CSV()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(csv), "'=HYPERLINK") || !strings.Contains(string(csv), ",-25.00,") {
		t.Fatalf("csv %s", csv)
	}
	today := e.svc.now().Format("2006-01-02")
	acct, err := e.svc.AccountLedger(e.ctx, e.accountant, e.account, today, today)
	if err != nil || len(acct.Rows) != 3 || acct.Rows[0]["entry_type"] != "opening_balance" || acct.Rows[2]["balance"] != "75.00" {
		t.Fatalf("account ledger %+v %v", acct, err)
	}
	bal, err := e.svc.BalancesReport(e.ctx, e.accountant, e.account, "")
	if err != nil || len(bal.Rows) != 1 || bal.Rows[0]["client"] != "Casey Client" || bal.Rows[0]["balance"] != "75.00" {
		t.Fatalf("balances %+v %v", bal, err)
	}
	if _, err := e.svc.ClientLedger(e.ctx, e.accountant, "", "", ""); code(err) != domain.CodeValidation {
		t.Fatalf("missing client: %v", err)
	}
}

// TestPGReconciliationReminder notifies admins once a month after the reminder day.
func TestPGReconciliationReminder(t *testing.T) {
	e := newEnv(t)
	now := e.svc.now()
	day := now.AddDate(0, 0, -now.Day()+10) // the 10th of this month
	n, err := e.svc.RemindReconciliations(e.ctx, day)
	if err != nil || n != 1 {
		t.Fatalf("reminders %d %v", n, err)
	}
	if n, _ := e.svc.RemindReconciliations(e.ctx, day); n != 0 {
		t.Fatalf("reminded twice: %d", n)
	}
	early := day.AddDate(0, 1, -8) // the 2nd of next month
	if n, _ := e.svc.RemindReconciliations(e.ctx, early); n != 0 {
		t.Fatalf("reminded before the day: %d", n)
	}
	if c, _ := e.svc.UnreadCount(e.ctx, e.admin); c != 1 {
		t.Fatalf("admin unread %d", c)
	}
}

// cancelSender cancels the delivery's context on its first send, as App.Close does
// mid-run, and fails that send.
type cancelSender struct {
	cancel context.CancelFunc
	tried  []string
}

func (c *cancelSender) Send(_ context.Context, to, _, _ string) error {
	c.tried = append(c.tried, to)
	c.cancel()
	return context.Canceled
}

// acceptThenCancelSender has the server take the message, then cancels the delivery's
// context, as App.Close does when it lands between DATA and the outbox update.
type acceptThenCancelSender struct {
	cancel context.CancelFunc
	tried  []string
}

func (c *acceptThenCancelSender) Send(_ context.Context, to, _, _ string) error {
	c.tried = append(c.tried, to)
	c.cancel()
	return nil
}

// Opus checkpoint P2: a message the server took is marked sent even when shutdown
// cancels the delivery right after, so the next start does not send it again.
func TestPGDeliverMailMarksAcceptedMailSentWhenCancelled(t *testing.T) {
	e := newEnv(t)
	for k, to := range []string{"one@example.test", "two@example.test"} {
		if _, err := e.db.ExecContext(e.ctx, `INSERT INTO mail_outbox (id, created_at, updated_at, created_by, kind, record_id, to_address, subject, body)
VALUES ($1,$2,$2,'system','trust_flag','synthetic',$3,'Synthetic','Synthetic')`, fmt.Sprintf("mail-%d", k), k, to); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(e.ctx)
	defer cancel()
	s := &acceptThenCancelSender{cancel: cancel}
	sent, err := e.svc.DeliverMail(ctx, s)
	if !errors.Is(err, context.Canceled) || sent != 1 || len(s.tried) != 1 {
		t.Fatalf("DeliverMail: sent %d err %v tried %v, want one sent, then context.Canceled", sent, err, s.tried)
	}
	mail, err := e.svc.Outbox(e.ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range mail {
		if m.To == s.tried[0] && (m.SentAt == nil || m.Attempts != 1 || m.Error != "") {
			t.Fatalf("the accepted row is not marked sent: %+v", m)
		}
		if m.To != s.tried[0] && (m.SentAt != nil || m.Attempts != 0) {
			t.Fatalf("an untried row changed: %+v", m)
		}
	}
}

// Opus checkpoint P2: a delivery cancelled mid-run stops before the next send. Rows it
// never tried keep no attempt and no error.
func TestPGDeliverMailStopsWhenCancelled(t *testing.T) {
	e := newEnv(t)
	for k, to := range []string{"one@example.test", "two@example.test", "three@example.test"} {
		if _, err := e.db.ExecContext(e.ctx, `INSERT INTO mail_outbox (id, created_at, updated_at, created_by, kind, record_id, to_address, subject, body)
VALUES ($1,$2,$2,'system','trust_flag','synthetic',$3,'Synthetic','Synthetic')`, fmt.Sprintf("mail-%d", k), k, to); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(e.ctx)
	defer cancel()
	s := &cancelSender{cancel: cancel}
	if _, err := e.svc.DeliverMail(ctx, s); !errors.Is(err, context.Canceled) {
		t.Fatalf("DeliverMail after cancel: %v, want context.Canceled", err)
	}
	if len(s.tried) != 1 {
		t.Fatalf("sends after cancel: %v", s.tried)
	}
	mail, err := e.svc.Outbox(e.ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range mail {
		tried := m.To == s.tried[0]
		if tried && (m.Attempts != 1 || m.Error == "") {
			t.Fatalf("the tried row %+v lacks its attempt", m)
		}
		if !tried && (m.Attempts != 0 || m.Error != "" || m.SentAt != nil) {
			t.Fatalf("an untried row changed: %+v", m)
		}
	}
}

// notDueSender puts off every queued mail, as the system mailer does before a module
// retry is due (CORE-05).
type notDueSender struct{ seen []Mail }

func (s *notDueSender) Send(context.Context, string, string, string) error { return ErrNotDue }
func (s *notDueSender) SendOutbox(_ context.Context, m Mail) error {
	s.seen = append(s.seen, m)
	return ErrNotDue
}

// A send put off as not yet due leaves the row as it was: no attempt, no error and the
// same updated_at, so the wait isn't reset. The sender sees the row's last try time.
func TestPGDeliverMailLeavesNotDueRowAlone(t *testing.T) {
	e := newEnv(t)
	if _, err := e.db.ExecContext(e.ctx, `INSERT INTO mail_outbox (id, created_at, updated_at, created_by, kind, record_id, to_address, subject, body, attempts, last_error)
VALUES ('mail-notdue',1,1700000000000000,'system','trust_flag','synthetic','one@example.test','Synthetic','Synthetic',2,'synthetic module failure')`); err != nil {
		t.Fatal(err)
	}
	s := &notDueSender{}
	if n, err := e.svc.DeliverMail(e.ctx, s); err != nil || n != 0 {
		t.Fatalf("DeliverMail: sent %d err %v", n, err)
	}
	if len(s.seen) != 1 || !s.seen[0].UpdatedAt.Equal(time.UnixMicro(1700000000000000)) {
		t.Fatalf("sender saw %+v, want the row's updated_at", s.seen)
	}
	mail, err := e.svc.Outbox(e.ctx, "")
	if err != nil || len(mail) != 1 {
		t.Fatalf("outbox %+v %v", mail, err)
	}
	if m := mail[0]; m.SentAt != nil || m.Attempts != 2 || m.Error != "synthetic module failure" || !m.UpdatedAt.Equal(time.UnixMicro(1700000000000000)) {
		t.Fatalf("not-due row changed: %+v", m)
	}
}

// slowSender stands in for the system mailer on a slow SMTP send. While the first
// drain is inside its send, it runs a second drain, which reads the row after the
// first drain has it.
type slowSender struct {
	svc    *Service
	second *countSender
	during int
	sends  int
}

func (s *slowSender) Send(context.Context, string, string, string) error { return nil }
func (s *slowSender) SendOutbox(ctx context.Context, m Mail) error {
	s.sends++
	n, err := s.svc.DeliverMail(ctx, s.second)
	if err != nil {
		return err
	}
	s.during = n
	return nil
}

// countSender counts the sends it is asked for and takes every one.
type countSender struct{ sends int }

func (s *countSender) Send(context.Context, string, string, string) error { return nil }
func (s *countSender) SendOutbox(context.Context, Mail) error {
	s.sends++
	return nil
}

// Two drains at once never both send a row: the second reads the row while the first
// is sending it and must not send. Once the first has written its result, a later
// drain sees the row sent and sends nothing either.
func TestPGDeliverMailSecondDrainDoesNotSendLockedRow(t *testing.T) {
	e := newEnv(t)
	if _, err := e.db.ExecContext(e.ctx, `INSERT INTO mail_outbox (id, created_at, updated_at, created_by, kind, record_id, to_address, subject, body, attempts, last_error)
VALUES ('mail-locked',1,1700000000000000,'system','trust_flag','synthetic','one@example.test','Synthetic','Synthetic',7,'synthetic module failure')`); err != nil {
		t.Fatal(err)
	}
	second := &countSender{}
	first := &slowSender{svc: e.svc, second: second}
	if n, err := e.svc.DeliverMail(e.ctx, first); err != nil || n != 1 {
		t.Fatalf("first drain: sent %d err %v", n, err)
	}
	if first.sends != 1 || second.sends != 0 || first.during != 0 {
		t.Fatalf("first drain sends %d, second drain sends %d (reported %d), want 1 and 0", first.sends, second.sends, first.during)
	}
	if n, err := e.svc.DeliverMail(e.ctx, second); err != nil || n != 0 || second.sends != 0 {
		t.Fatalf("later drain: sent %d err %v sends %d, want nothing", n, err, second.sends)
	}
	mail, err := e.svc.Outbox(e.ctx, "")
	if err != nil || len(mail) != 1 {
		t.Fatalf("outbox %+v %v", mail, err)
	}
	if m := mail[0]; m.SentAt == nil || m.Attempts != 8 || m.Error != "" {
		t.Fatalf("row after the first drain: %+v, want sent once with 8 attempts", m)
	}
}

// A drain reads the row again under its lock, so the sender sees what an earlier drain
// wrote, not the copy from the outbox listing.
func TestPGDeliverMailSenderSeesRowUnderLock(t *testing.T) {
	e := newEnv(t)
	if _, err := e.db.ExecContext(e.ctx, `INSERT INTO mail_outbox (id, created_at, updated_at, created_by, kind, record_id, to_address, subject, body, attempts, last_error)
VALUES ('mail-reread',1,1700000000000000,'system','trust_flag','synthetic','one@example.test','Synthetic','Synthetic',2,'synthetic module failure')`); err != nil {
		t.Fatal(err)
	}
	pending, err := e.svc.Outbox(e.ctx, "")
	if err != nil || len(pending) != 1 {
		t.Fatalf("outbox %+v %v", pending, err)
	}
	// Another drain records a try after this one listed the row.
	if _, err := e.db.ExecContext(e.ctx, `UPDATE mail_outbox SET attempts = 3, last_error = 'held: newer', updated_at = 1700000000000001 WHERE id = 'mail-reread'`); err != nil {
		t.Fatal(err)
	}
	s := &notDueSender{}
	if _, err := e.svc.deliverRow(e.ctx, s, pending[0]); err != nil {
		t.Fatal(err)
	}
	if len(s.seen) != 1 || s.seen[0].Attempts != 3 || s.seen[0].Error != "held: newer" || !s.seen[0].UpdatedAt.Equal(time.UnixMicro(1700000000000001)) {
		t.Fatalf("sender saw %+v, want the row as the other drain left it", s.seen)
	}
}

// TestPGReconciliationReminderUsesTheFirmDay: the reminder day starts at midnight at the
// firm, not at midnight UTC.
func TestPGReconciliationReminderUsesTheFirmDay(t *testing.T) {
	e := newEnv(t)
	for key, value := range map[string]string{"firm.time_zone": "America/Chicago", "trust.reconciliation_reminder_day": "10"} {
		if _, err := e.reg.Set(e.ctx, key, value, e.admin); err != nil {
			t.Fatal(err)
		}
	}
	tenth := time.Date(2026, 12, 10, 3, 0, 0, 0, time.UTC) // 9 PM on the 9th in Chicago
	if n, err := e.svc.RemindReconciliations(e.ctx, tenth); err != nil || n != 0 {
		t.Fatalf("reminded on the firm's 9th: %d %v", n, err)
	}
	if n, err := e.svc.RemindReconciliations(e.ctx, tenth.Add(4*time.Hour)); err != nil || n != 1 {
		t.Fatalf("not reminded on the firm's 10th: %d %v", n, err)
	}
}
