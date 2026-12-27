package trust

import (
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// carriedOver writes a ledger row straight into Postgres, as the supervisor's carry-over
// does with the core stopped: no posting path, no cache row, no flag. The short sleep
// keeps its time-ordered id after every id made before it.
func (e *env) carriedOver(matter domain.ID, typ string, signed int64) domain.ID {
	e.t.Helper()
	time.Sleep(3 * time.Millisecond)
	id := mustID(e.t)
	if _, err := e.db.ExecContext(e.ctx, `INSERT INTO trust_ledger (id, created_at, updated_at, created_by, trust_account_id, client_id, matter_id, entry_type, amount_cents, method, description)
		VALUES ($1,$2,$2,$3,$4,$5,$6,$7,$8,'check','Brought back from a backup')`,
		string(id), time.Now().UTC().UnixMicro(), string(e.staff.UserID), string(e.account), string(e.clientID), string(matter), typ, signed); err != nil {
		e.t.Fatal(err)
	}
	return id
}

func (e *env) rebuild() {
	e.t.Helper()
	if err := e.svc.RebuildBalances(e.ctx); err != nil {
		e.t.Fatal(err)
	}
	if err := e.svc.VerifyBalances(e.ctx); err != nil {
		e.t.Fatal(err)
	}
}

// openFlags is every unresolved flag in scope order: matter, client, account. Flags
// raised in the same millisecond have no fixed id order, so the scope orders them.
func (e *env) openFlags() []Flag {
	e.t.Helper()
	all, err := e.svc.flags(e.ctx)
	if err != nil {
		e.t.Fatal(err)
	}
	var out []Flag
	for _, f := range all {
		if f.Status == "open" {
			out = append(out, f)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return scopeRank(out[i].Scope) < scopeRank(out[j].Scope) })
	return out
}

func (e *env) resolveAll() {
	e.t.Helper()
	for _, f := range e.openFlags() {
		if _, err := e.svc.ResolveFlag(e.ctx, e.admin, f.ID, "synthetic resolution"); err != nil {
			e.t.Fatal(err)
		}
	}
}

// restoreBelowZero writes a carried-over withdrawal and rebuilds, which is how a
// restored ledger can still leave a balance below zero and raise flags.
func (e *env) restoreBelowZero(matter domain.ID, signed int64) []Flag {
	e.t.Helper()
	e.carriedOver(matter, TypeWithdrawal, signed)
	e.rebuild()
	return e.openFlags()
}

// TestPGRebuildFlagsCarriedOverBelowZero: a withdrawal brought back from a backup that,
// with a withdrawal posted after the restore, takes the balance below zero gets the same
// flags, notifications and email a post would. A second rebuild raises nothing new, and a
// cache that drifts again while the flags are open does not get second flags.
func TestPGRebuildFlagsCarriedOverBelowZero(t *testing.T) {
	e := newEnv(t)
	e.post(e.staff, e.in(TypeDeposit, 10000))
	e.post(e.attorney, e.in(TypeWithdrawal, 6000))
	carried := e.carriedOver(e.matter.ID, TypeWithdrawal, -9000)
	e.events.reset()
	e.rebuild()

	if n := e.count("trust_balance_checks"); n != 0 {
		t.Fatalf("%d checks left after the flags were raised", n)
	}
	flags := e.openFlags()
	if len(flags) != 3 || flags[0].Scope != ScopeMatter || flags[1].Scope != ScopeClient || flags[2].Scope != ScopeAccount {
		t.Fatalf("flags %+v", flags)
	}
	m := flags[0]
	if m.TrustEntryID != carried || m.MatterID != e.matter.ID || m.ClientID != e.clientID || m.BalanceCents != -5000 || m.CreatedBy != domain.SystemUserID {
		t.Fatalf("matter flag %+v", m)
	}
	if !strings.Contains(m.reason, "matter balance") || !strings.Contains(m.reason, "after records were brought back from a backup") {
		t.Fatalf("matter flag reason %q", m.reason)
	}
	if flags[1].reason != "client balance -50.00 after records were brought back from a backup" {
		t.Fatalf("client flag reason %q", flags[1].reason)
	}
	if names := strings.Join(e.events.names(), ","); names != "trust.flag_raised,trust.flag_raised,trust.flag_raised" {
		t.Fatalf("events %s", names)
	}
	// The responsible attorney and the admin get the in-app notification.
	for who, want := range map[*domain.Principal]int{&e.attorney: 1, &e.admin: 1, &e.staff: 0, &e.other: 0} {
		if n, err := e.svc.UnreadCount(e.ctx, *who); err != nil || n != want {
			t.Fatalf("unread for %v: %d %v", who.Roles, n, err)
		}
	}
	page, err := e.svc.Notifications(e.ctx, e.attorney, nil, "", 0)
	if err != nil || len(page.Items) != 1 || page.Items[0].Kind != NotifyTrustFlag || page.Items[0].Link != "/trust/flags/"+string(m.ID) {
		t.Fatalf("notifications %+v %v", page.Items, err)
	}
	// The email is queued for the admin and the responsible attorney.
	mail, err := e.svc.Outbox(e.ctx, m.ID)
	if err != nil {
		t.Fatal(err)
	}
	var to []string
	for _, x := range mail {
		to = append(to, strings.ToLower(x.To))
		if x.Kind != MailKindTrustFlag || !strings.Contains(x.Body, "brought back from a backup") || !strings.Contains(x.Body, "2026-0001") || !strings.Contains(x.Subject, "Trust below zero") {
			t.Fatalf("mail %+v", x)
		}
	}
	sort.Strings(to)
	if strings.Join(to, ",") != "ada.admin@example.test,avery.attorney@example.test" {
		t.Fatalf("recipients %v", to)
	}

	// (2) Running the rebuild again raises nothing new.
	before := [3]int{e.count("trust_flags"), e.count("notifications"), e.count("mail_outbox")}
	e.events.reset()
	e.rebuild()
	if after := [3]int{e.count("trust_flags"), e.count("notifications"), e.count("mail_outbox")}; after != before {
		t.Fatalf("a second rebuild raised more: %v then %v", before, after)
	}
	// A cache that drifts again changes on the next rebuild, but the open flags stand.
	if _, err := e.db.ExecContext(e.ctx, `UPDATE trust_balance_cache SET balance_cents = 1`); err != nil {
		t.Fatal(err)
	}
	e.rebuild()
	if after := [3]int{e.count("trust_flags"), e.count("notifications"), e.count("mail_outbox")}; after != before || len(e.events.names()) != 0 {
		t.Fatalf("a rebuild with open flags raised more: %v then %v, events %v", before, after, e.events.names())
	}

	// Once the matter flag is resolved, a further carried-over withdrawal flags the matter
	// again; the client and account flags are still open and get no second one.
	if _, err := e.svc.ResolveFlag(e.ctx, e.admin, m.ID, "synthetic resolution"); err != nil {
		t.Fatal(err)
	}
	again := e.carriedOver(e.matter.ID, TypeWithdrawal, -1000)
	e.rebuild()
	open := e.openFlags()
	if len(open) != 3 || open[0].Scope != ScopeMatter || open[0].TrustEntryID != again || open[0].BalanceCents != -6000 || open[1].ID != flags[1].ID || open[2].ID != flags[2].ID {
		t.Fatalf("flags after a resolved matter flag %+v", open)
	}
	if e.count("trust_flags") != 4 || e.count("trust_balance_checks") != 0 {
		t.Fatalf("%d flags, %d checks", e.count("trust_flags"), e.count("trust_balance_checks"))
	}
}

// TestPGRebuildUnchangedRaisesNothing: posting keeps the cache in step, so a rebuild that
// changes no cached balance raises nothing, even with a balance below zero and no open
// flag left.
func TestPGRebuildUnchangedRaisesNothing(t *testing.T) {
	e := newEnv(t)
	e.post(e.staff, e.in(TypeDeposit, 10000))
	if flags := e.restoreBelowZero(e.matter.ID, -25000); len(flags) != 3 {
		t.Fatalf("rebuild flags %+v", flags)
	}
	e.resolveAll()
	before := [3]int{e.count("trust_flags"), e.count("notifications"), e.count("mail_outbox")}
	e.events.reset()
	e.rebuild()
	if after := [3]int{e.count("trust_flags"), e.count("notifications"), e.count("mail_outbox")}; after != before || len(e.events.names()) != 0 {
		t.Fatalf("an unchanged rebuild raised: %v then %v, events %v", before, after, e.events.names())
	}
}

// TestPGRebuildAtOrAboveZeroRaisesNothing: a carried-over withdrawal that leaves the
// balance at zero, and a new owner whose carried-over rows stay above zero, change the
// cache and raise nothing.
func TestPGRebuildAtOrAboveZeroRaisesNothing(t *testing.T) {
	e := newEnv(t)
	m2 := e.newMatter("2026-0002", "Second Synthetic", "hourly", 0, e.clientID)
	e.post(e.staff, e.in(TypeDeposit, 10000))
	e.carriedOver(e.matter.ID, TypeWithdrawal, -10000)
	e.carriedOver(m2.ID, TypeDeposit, 5000)
	e.carriedOver(m2.ID, TypeWithdrawal, -2000)
	e.events.reset()
	e.rebuild()
	if n := [3]int{e.count("trust_flags"), e.count("notifications"), e.count("mail_outbox")}; n != [3]int{} || len(e.events.names()) != 0 {
		t.Fatalf("flags, notifications, mail %v, events %v", n, e.events.names())
	}
	if n := e.count("trust_balance_checks"); n != 0 {
		t.Fatalf("%d checks left", n)
	}
	bal, err := e.svc.balances(e.ctx, e.account, e.clientID, e.matter.ID)
	if err != nil || bal.MatterCents != 0 || bal.ClientCents != 3000 {
		t.Fatalf("balances %+v %v", bal, err)
	}
}

// TestPGRebuildRaiseFailureStillRebuilds: when raising fails (here the matter is not in
// the practice store), the failure is logged and the rebuild still succeeds, so the core
// still starts, and the cache matches the ledger. The owner's check stays waiting.
func TestPGRebuildRaiseFailureStillRebuilds(t *testing.T) {
	e := newEnv(t)
	e.carriedOver(mustID(t), TypeWithdrawal, -700)
	e.rebuild()
	if n := e.count("trust_flags"); n != 0 {
		t.Fatalf("%d flags", n)
	}
	if n := e.count("trust_balance_checks"); n != 1 {
		t.Fatalf("%d checks", n)
	}
}

// TestPGRebuildRetriesAFailedCheck: a lowered owner whose flag could not be raised keeps
// its check, and a rebuild that finds the cache already equal to the ledger still runs
// it. Once the matter is in the practice store, the next start raises the flags and
// clears the check; a further start raises nothing more.
func TestPGRebuildRetriesAFailedCheck(t *testing.T) {
	e := newEnv(t)
	missing := mustID(t)
	carried := e.carriedOver(missing, TypeWithdrawal, -700)
	e.rebuild()
	if n := [2]int{e.count("trust_flags"), e.count("trust_balance_checks")}; n != [2]int{0, 1} {
		t.Fatalf("flags, checks after the failed raise %v", n)
	}
	var account, client, matter string
	if err := e.db.QueryRowContext(e.ctx, `SELECT trust_account_id, client_id, matter_id FROM trust_balance_checks`).Scan(&account, &client, &matter); err != nil {
		t.Fatal(err)
	}
	if domain.ID(account) != e.account || domain.ID(client) != e.clientID || domain.ID(matter) != missing {
		t.Fatalf("check for %s %s %s", account, client, matter)
	}

	// Still missing: the check stays.
	e.rebuild()
	if n := [2]int{e.count("trust_flags"), e.count("trust_balance_checks")}; n != [2]int{0, 1} {
		t.Fatalf("flags, checks after a second failed raise %v", n)
	}

	// Firm ledger and account totals still include the entry while its practice
	// record is missing.
	for _, who := range []domain.Principal{e.admin, e.accountant} {
		filter := EntryFilter{TrustAccountID: e.account}
		if got, err := e.svc.Entry(e.ctx, who, carried); err != nil || got.ID != carried {
			t.Fatalf("open carried-over row: %+v %v", got, err)
		}
		ledger, err := e.svc.Entries(e.ctx, who, filter)
		if err != nil || len(ledger.Items) != 1 || ledger.Items[0].ID != carried {
			t.Fatalf("carried-over ledger row missing: %+v %v", ledger, err)
		}
		balances, err := e.svc.Balances(e.ctx, who, filter)
		if err != nil {
			t.Fatal(err)
		}
		for _, b := range balances {
			if b.Scope == ScopeAccount && b.BalanceCents != -700 {
				t.Fatalf("carried-over account total: %+v", b)
			}
		}
		if len(balances) != 3 {
			t.Fatalf("carried-over balance rows: %+v", balances)
		}
	}

	// The cause is fixed; the ledger and the cache are unchanged.
	now := time.Now().UTC()
	if _, err := e.practice.InsertMatter(e.ctx, domain.Matter{Meta: domain.Meta{ID: missing, CreatedAt: now, UpdatedAt: now, CreatedBy: domain.SystemUserID},
		Number: "2026-0009", Name: "Brought Back", Status: "open", BillingType: "hourly", ResponsibleAttorneyID: e.attorney.UserID},
		func([]string) (string, error) { return "2026-0009", nil }); err != nil {
		t.Fatal(err)
	}
	e.events.reset()
	e.rebuild()
	if n := e.count("trust_balance_checks"); n != 0 {
		t.Fatalf("%d checks after the retry", n)
	}
	flags := e.openFlags()
	if len(flags) != 3 || flags[0].Scope != ScopeMatter || flags[0].MatterID != missing || flags[0].TrustEntryID != carried || flags[0].BalanceCents != -700 {
		t.Fatalf("flags after the retry %+v", flags)
	}
	if names := strings.Join(e.events.names(), ","); names != "trust.flag_raised,trust.flag_raised,trust.flag_raised" {
		t.Fatalf("events %s", names)
	}
	if mail, err := e.svc.Outbox(e.ctx, flags[0].ID); err != nil || len(mail) == 0 {
		t.Fatalf("mail %+v %v", mail, err)
	}

	before := [3]int{e.count("trust_flags"), e.count("notifications"), e.count("mail_outbox")}
	e.rebuild()
	if after := [3]int{e.count("trust_flags"), e.count("notifications"), e.count("mail_outbox")}; after != before || e.count("trust_balance_checks") != 0 {
		t.Fatalf("a later rebuild raised more: %v then %v", before, after)
	}
}
