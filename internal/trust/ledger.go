package trust

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"math/big"
	"regexp"
	"sort"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/db"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/practice"
)

// Entry returns one ledger row.
// Firm ledger reads stay staff-facing; a client uses /api/v1/me/trust-ledger (CORE-12).
func (s *Service) Entry(ctx context.Context, who domain.Principal, id domain.ID) (Entry, error) {
	if clientOnly(who) {
		return Entry{}, domain.NotFound("trust")
	}
	e, err := s.entry(ctx, id)
	if err != nil {
		return Entry{}, err
	}
	if err := s.allow(ctx, who, domain.ResTrust, domain.ActionRead, ""); err != nil {
		return Entry{}, err
	}
	return e, nil
}

// Entries lists ledger rows the caller may see, in posting order.
// Firm ledger reads stay staff-facing; a client uses /api/v1/me/trust-ledger (CORE-12).
func (s *Service) Entries(ctx context.Context, who domain.Principal, f EntryFilter) (Page[Entry], error) {
	if clientOnly(who) {
		return Page[Entry]{}, domain.NotFound("trust")
	}
	rows, err := s.visibleEntries(ctx, who, f)
	if err != nil {
		return Page[Entry]{}, err
	}
	limit, err := s.pageLimit(ctx, f.Limit)
	if err != nil {
		return Page[Entry]{}, err
	}
	return paginate(rows, func(e Entry) domain.ID { return e.ID }, f.Cursor, limit), nil
}

// visibleEntries reads the filtered ledger and drops rows on matters the caller cannot
// read. Pages are cut after the filter.
// ponytail: ceiling: every matching row is read and checked in Go (one check per
// matter, cached per call). Upgrade path: push the caller's visible matter ids into the
// query and page in SQL. Trigger: a ledger list reads more than 50k rows.
func (s *Service) visibleEntries(ctx context.Context, who domain.Principal, f EntryFilter) ([]Entry, error) {
	if err := validateDateRange(f.FromDate, f.ToDate); err != nil {
		return nil, err
	}
	rd, err := s.ledgerReader(ctx, who, f.MatterID)
	if err != nil {
		return nil, err
	}
	all, err := s.entries(ctx, f)
	if err != nil {
		return nil, err
	}
	var out []Entry
	for _, e := range all {
		ok, err := rd.ok(ctx, e.MatterID)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, e)
		}
	}
	return out, nil
}

// NewestEntries is the newest n ledger entries the caller may read for the filter,
// newest first. It reads newest-first batches, never the whole ledger, so a screen that
// shows the latest rows (the matter page) stays cheap on a long ledger.
func (s *Service) NewestEntries(ctx context.Context, who domain.Principal, f EntryFilter, n int) ([]Entry, error) {
	if clientOnly(who) {
		return nil, domain.NotFound("trust")
	}
	var from int
	rows, _, err := s.ledgerPage(ctx, who, EntryFilter{MatterID: f.MatterID, ClientID: f.ClientID, TrustAccountID: f.TrustAccountID}, from, n)
	return rows, err
}

// ledgerPage is the ledger screen's page: the entries p may read, newest first, after
// skipping from of them, at most n, and whether more follow. It reads newest-first
// batches until it has them rather than the whole ledger.
func (s *Service) ledgerPage(ctx context.Context, who domain.Principal, f EntryFilter, from, n int) ([]Entry, bool, error) {
	rd, err := s.ledgerReader(ctx, who, f.MatterID)
	if err != nil {
		return nil, false, err
	}
	f.newest = from + n + 1
	skip := from
	var out []Entry
	for {
		batch, err := s.entries(ctx, f)
		if err != nil {
			return nil, false, err
		}
		for _, e := range batch {
			ok, err := rd.ok(ctx, e.MatterID)
			if err != nil {
				return nil, false, err
			}
			if !ok {
				continue
			}
			if positive(int64(skip)) {
				skip--
				continue
			}
			out = append(out, e)
			if len(out) > n {
				return out[:n], true, nil
			}
		}
		if len(batch) < f.newest {
			if len(out) == 0 && positive(int64(from)) {
				// Past the end: the first page, as an out-of-range offset always gave.
				var first int
				f.before = ""
				return s.ledgerPage(ctx, who, f, first, n)
			}
			return out, false, nil
		}
		f.before = string(batch[len(batch)-1].ID)
	}
}

// Balances returns identified balance rows computed from the ledger: one per client per
// matter per account, one per client, one per account.
func (s *Service) Balances(ctx context.Context, who domain.Principal, f EntryFilter) ([]BalanceRow, error) {
	if clientOnly(who) {
		return nil, domain.NotFound("trust")
	}
	if f.ToDate != "" && !validDate(f.ToDate) {
		return nil, domain.Invalid("to_date", "use YYYY-MM-DD")
	}
	rd, err := s.ledgerReader(ctx, who, f.MatterID)
	if err != nil {
		return nil, err
	}
	if err := s.RefreshBalances(ctx); err != nil {
		return nil, err
	}
	// One ledger sum per (account, client, matter) group, then the same per-matter read
	// check every entry of that group would get: the sums are those of the visible entries.
	sums, err := s.balanceSums(ctx, EntryFilter{MatterID: f.MatterID, ClientID: f.ClientID, TrustAccountID: f.TrustAccountID, ToDate: f.ToDate})
	if err != nil {
		return nil, err
	}
	client := map[domain.ID]*big.Int{}
	account := map[domain.ID]*big.Int{}
	var rows []BalanceRow
	for _, g := range sums {
		ok, err := rd.ok(ctx, g.matter)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		rows = append(rows, BalanceRow{Scope: ScopeMatter, TrustAccountID: g.account, ClientID: g.client, MatterID: g.matter, BalanceCents: g.cents})
		if client[g.client] == nil {
			client[g.client] = new(big.Int)
		}
		client[g.client].Add(client[g.client], big.NewInt(g.cents))
		if account[g.account] == nil {
			account[g.account] = new(big.Int)
		}
		account[g.account].Add(account[g.account], big.NewInt(g.cents))
	}
	for k, v := range client {
		cents, err := ledgerBigInt64(v)
		if err != nil {
			return nil, err
		}
		rows = append(rows, BalanceRow{Scope: ScopeClient, ClientID: k, BalanceCents: cents})
	}
	for k, v := range account {
		cents, err := ledgerBigInt64(v)
		if err != nil {
			return nil, err
		}
		rows = append(rows, BalanceRow{Scope: ScopeAccount, TrustAccountID: k, BalanceCents: cents})
	}
	sort.Slice(rows, func(i, j int) bool {
		a, b := &rows[i], &rows[j]
		if a.Scope != b.Scope {
			return scopeRank(a.Scope) < scopeRank(b.Scope)
		}
		return concatLess([3]domain.ID{a.TrustAccountID, a.ClientID, a.MatterID}, [3]domain.ID{b.TrustAccountID, b.ClientID, b.MatterID})
	})
	return rows, nil
}

// concatLess reports whether a's parts joined end to end sort before b's joined, without
// building either string: the balance order compares account, client and matter ids as one
// string, and a sort over thousands of rows must not allocate two strings per comparison.
func concatLess(a, b [3]domain.ID) bool {
	var k int // byte offset into the joined strings
	for ; ; k++ {
		ca, aok := concatAt(&a, k)
		cb, bok := concatAt(&b, k)
		switch {
		case !aok:
			return bok // a ended: less only if b goes on
		case !bok:
			return false
		case ca != cb:
			return ca < cb
		}
	}
}

// concatAt is the byte at offset k of p's parts joined, and whether the join is that long.
func concatAt(p *[3]domain.ID, k int) (byte, bool) {
	for i := range p {
		if k < len(p[i]) {
			return p[i][k], true
		}
		k -= len(p[i])
	}
	var none byte
	return none, false
}

// scopeRank orders balance rows matter, client, account.
func scopeRank(scope string) int {
	for i, s := range []string{ScopeMatter, ScopeClient, ScopeAccount} {
		if s == scope {
			return i
		}
	}
	return len(scope)
}

// MatterBalance is the client's trust balance on a matter across every account, for the
// matter screen and the flat-fee worklist.
func (s *Service) MatterBalance(ctx context.Context, who domain.Principal, matter, client domain.ID) (int64, error) {
	if err := s.allow(ctx, who, domain.ResTrust, domain.ActionRead, matter); err != nil {
		return 0, err
	}
	if err := s.RefreshBalances(ctx); err != nil {
		return 0, err
	}
	return s.clientMatterCents(ctx, client, matter)
}

// VerifyBalances checks the cache invariant: every cached per-matter balance equals the
// spendable ledger sum for that client, matter and account, and every ledger owner has a
// cache row. A leftover future receipt stays on the ledger and out of that sum.
func (s *Service) VerifyBalances(ctx context.Context) error {
	day, err := s.refreshMaturedCacheRows(ctx, "", false)
	if err != nil {
		return err
	}
	today := day.date
	rows, err := s.db.QueryContext(ctx, `SELECT l.trust_account_id, l.client_id, l.matter_id, CAST(SUM(CASE WHEN `+liveSpendableSQL("l", "$1")+` THEN l.amount_cents ELSE 0 END) AS TEXT), MAX(c.balance_cents), COUNT(c.id)
		FROM trust_ledger l LEFT JOIN trust_balance_cache c
		  ON c.trust_account_id = l.trust_account_id AND c.client_id = l.client_id AND c.matter_id = l.matter_id
		GROUP BY l.trust_account_id, l.client_id, l.matter_id`, today)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var a, c, m string
		var raw sql.NullString
		var cached *int64
		var n int
		if err := rows.Scan(&a, &c, &m, &raw, &cached, &n); err != nil {
			return err
		}
		sum, err := ledgerSumInt64(raw)
		if err != nil {
			return err
		}
		if cached == nil || *cached != sum {
			return fmt.Errorf("trust: cached balance for account %s client %s matter %s does not match the ledger (%d)", a, c, m, sum)
		}
	}
	return rows.Err()
}

// RefreshBalances checks once per firm day. New posts are already current.
// Reads inside billing transactions use the ledger directly and must not start
// a write or publish an uncommitted balance to practice.
func (s *Service) RefreshBalances(ctx context.Context) error {
	if audit.Tx(ctx, s.db) != nil {
		return nil
	}
	s.rolloverMu.Lock()
	defer s.rolloverMu.Unlock()
	now := s.now()
	if !now.Before(s.checkedFrom) && now.Before(s.checkedUntil) {
		return nil
	}
	return s.refreshBalanceDay(ctx)
}

// RefreshBalanceZone runs after the setting commits. Invalidate and replace
// the fast path under one mutex, even when no cache row needs a write.
func (s *Service) RefreshBalanceZone(ctx context.Context) error {
	s.rolloverMu.Lock()
	defer s.rolloverMu.Unlock()
	s.checkedZone = ""
	s.checkedFrom, s.checkedUntil = time.Time{}, time.Time{}
	return s.refreshBalanceDay(ctx)
}

func (s *Service) refreshBalanceDay(ctx context.Context) error {
	day, err := s.refreshMaturedCacheRows(ctx, "", true)
	if err != nil {
		return err
	}
	s.checkedZone = day.loc.String()
	s.checkedFrom, s.checkedUntil = fromMicro(dayStart(day.date, day.loc)), fromMicro(dayEnd(day.date, day.loc))
	return nil
}

// RefreshMatterBalances runs inside a practice close unit, before its commit
// transaction. Never wait on rolloverMu here: a reader holding it may be
// waiting to deliver a balance to this very practice writer.
func (s *Service) RefreshMatterBalances(ctx context.Context, matter domain.ID) error {
	_, err := s.refreshMaturedCacheRows(ctx, matter, false)
	return err
}

type balanceDay struct {
	date string
	loc  *time.Location
	now  time.Time
}

// Read only after locking trust_accounts. Hold the registry's shared key
// lock through commit so a setting change cannot overtake a balance write.
func (s *Service) lockedBalanceDay(ctx context.Context) (balanceDay, error) {
	tx := audit.Tx(ctx, s.db)
	if err := db.LockSettingRead(ctx, tx, "firm.time_zone"); err != nil {
		return balanceDay{}, err
	}
	name, err := s.settings.Get(db.SettingsReadInTx(ctx, s.db, tx), "firm.time_zone")
	if err != nil {
		return balanceDay{}, err
	}
	loc, err := domain.LoadZone(name)
	if err != nil {
		return balanceDay{}, err
	}
	now := s.now()
	return balanceDay{dateIn(now, loc), loc, now}, nil
}

type balanceOwner struct{ a, c, m domain.ID }

// A new day or zone between owner commits can change the set of stale
// rows in either direction. Rescan instead of finishing the old list.
func (s *Service) refreshMaturedCacheRows(ctx context.Context, matter domain.ID, incremental bool) (balanceDay, error) {
	type scan struct {
		day    balanceDay
		owners []balanceOwner
		next   int
	}
	var pending scan
	for {
		// One commit per owner: a failed sink cannot undo earlier successful
		// deliveries, or leave its own cache row stamped as current.
		err := s.balanceTx(ctx, func(ctx context.Context) error {
			current, err := s.lockedBalanceDay(ctx)
			if err != nil {
				return err
			}
			day := pending.day
			if day.loc == nil || day.date != current.date || day.loc.String() != current.loc.String() {
				var after string
				if day.loc == nil && incremental && s.checkedZone == current.loc.String() && !current.now.Before(s.checkedUntil) {
					after = dateIn(s.checkedFrom, current.loc)
				}
				stale, err := s.staleOwners(ctx, current.date, after, matter)
				if err != nil {
					return err
				}
				pending = scan{day: current, owners: stale}
			}
			if len(pending.owners) == 0 {
				return nil
			}
			return s.refreshOwner(ctx, pending.owners[pending.next], current)
		})
		if err != nil {
			return balanceDay{}, err
		}
		pending.next++
		if pending.next >= len(pending.owners) {
			return pending.day, nil
		}
	}
}

// The firm day can move backwards when the time zone changes.
// Verification independently checks every stale row, even on a previously
// checked day. Close the cursor before updating the first owner.
func (s *Service) staleOwners(ctx context.Context, today, after string, matter domain.ID) ([]balanceOwner, error) {
	q := `SELECT c.trust_account_id, c.client_id, c.matter_id FROM trust_balance_cache c
		WHERE c.balance_day <> $1`
	args := []any{today}
	if after != "" {
		q += ` AND EXISTS (SELECT 1 FROM trust_ledger l JOIN trust_ledger_details d ON d.ledger_id=l.id
			WHERE l.trust_account_id=c.trust_account_id AND l.client_id=c.client_id AND l.matter_id=c.matter_id
			AND d.effective_on > $2 AND d.effective_on <= $1)`
		args = append(args, after)
	} else if !matter.IsZero() {
		q += " AND c.matter_id = $2"
		args = append(args, matter)
	}
	return audit.QueryRows(ctx, s.q(ctx), func(r audit.RowScanner) (balanceOwner, error) {
		var o balanceOwner
		err := r.Scan(&o.a, &o.c, &o.m)
		return o, err
	}, q+" ORDER BY c.trust_account_id, c.client_id, c.matter_id", args...)
}

func (s *Service) refreshOwner(ctx context.Context, o balanceOwner, day balanceDay) error {
	today, now := day.date, day.now
	cur, rowDay, had, err := s.cacheRow(ctx, o.a, o.c, o.m)
	if err != nil || !had {
		return err
	}
	if rowDay == today {
		return nil
	}
	prior, err := s.ownerSpendableAsOf(ctx, o.a, o.c, o.m, rowDay)
	if err != nil {
		return err
	}
	if int64(cur.BalanceCents) != prior {
		return fmt.Errorf("trust: cached balance for account %s client %s matter %s does not match the ledger (%d)", o.a, o.c, o.m, prior)
	}
	sum, err := s.ownerSpendableAsOf(ctx, o.a, o.c, o.m, today)
	if err != nil || sum == prior {
		return err
	}
	// Stamp the same instant used to compute the cutoff even if the
	// transaction itself straddles another midnight.
	cur.UpdatedAt, cur.BalanceCents = now, domain.Cents(sum)
	_, err = s.q(ctx).ExecContext(ctx, `UPDATE trust_balance_cache SET balance_cents=$1, updated_at=$2, balance_day=$3 WHERE id=$4`, sum, micro(now), today, cur.ID)
	if err != nil || s.sink == nil {
		return err
	}
	return s.sink(ctx, cur)
}

// If another practice writer needs the pool, release the connection and
// re-read under a fresh trust lock.
func (s *Service) balanceTx(ctx context.Context, fn func(context.Context) error) error {
	for {
		joined, err := s.tx(ctx, func(ctx context.Context) error {
			if err := s.lock(ctx); err != nil {
				return err
			}
			return fn(ctx)
		})
		if joined || !errors.Is(err, practice.ErrTrustSinkBusy) {
			return err
		}
	}
}

func (s *Service) ownerSpendableAsOf(ctx context.Context, account, client, matter domain.ID, asOf string) (int64, error) {
	n, err := s.sumSpendableAsOfBig(ctx, asOf, `trust_account_id = $1 AND client_id = $2 AND matter_id = $3`, string(account), string(client), string(matter))
	if err != nil {
		return 0, err
	}
	return ledgerBigInt64(n)
}

// RebuildBalances recomputes every cache row from the ledger, then pushes every row to
// the balance sink, which repairs a practice copy left wrong by a failed sink call.
//
// Rows written straight into the ledger (records brought back from a backup) skip the
// posting path, so the rebuild raises the below-zero flags, notifications and email a
// post would have, for each owner whose cached balance it lowered. A rebuild that lowers
// nothing raises nothing. Each lowered owner gets a trust_balance_checks row in the
// transaction that writes its lowered cache row, and flagRebuilt works through every
// such row, so a check lost to a crash or a failure after that commit runs on the next
// start.
func (s *Service) RebuildBalances(ctx context.Context) error {
	return s.rebuildBalances(ctx, true)
}

// SyncBalancesOnStartup fills missing and undated rows (pre-2621 or
// restored) from today's ledger. Dated mismatches survive for verification.
func (s *Service) SyncBalancesOnStartup(ctx context.Context) error {
	return s.rebuildBalances(ctx, false)
}

func (s *Service) rebuildBalances(ctx context.Context, repair bool) error {
	var pushed []domain.TrustBalance
	_, err := s.tx(ctx, func(ctx context.Context) error {
		pushed = nil
		if err := s.lock(ctx); err != nil {
			return err
		}
		day, err := s.lockedBalanceDay(ctx)
		if err != nil {
			return err
		}
		today := day.date
		rows, err := s.q(ctx).QueryContext(ctx, `SELECT trust_account_id, client_id, matter_id, CAST(SUM(CASE WHEN `+liveSpendableSQL("", "$1")+` THEN amount_cents ELSE 0 END) AS TEXT) FROM trust_ledger GROUP BY trust_account_id, client_id, matter_id`, today)
		if err != nil {
			return err
		}
		var all []rebuiltOwner
		for rows.Next() {
			var o rebuiltOwner
			var raw sql.NullString
			if err := rows.Scan(&o.a, &o.c, &o.m, &raw); err != nil {
				rows.Close()
				return err
			}
			v, err := ledgerSumInt64(raw)
			if err != nil {
				rows.Close()
				return err
			}
			o.v = v
			all = append(all, o)
		}
		if err := rows.Close(); err != nil {
			return err
		}
		for _, o := range all {
			old, rowDay, had, err := s.cacheRow(ctx, o.a, o.c, o.m)
			if err != nil {
				return err
			}
			if !repair && had && rowDay != "" {
				expected := o.v
				if rowDay != today {
					expected, err = s.ownerSpendableAsOf(ctx, o.a, o.c, o.m, rowDay)
					if err != nil {
						return err
					}
				}
				if int64(old.BalanceCents) != expected {
					log.Printf("trust: cached balance %s does not match the ledger on %s, leaving it unchanged", old.ID, rowDay)
					continue
				}
			}
			row, err := s.cache(ctx, domain.SystemPrincipal(), o.a, o.c, o.m, o.v, today)
			if err != nil {
				return err
			}
			pushed = append(pushed, row)
			// Only a balance the rebuild lowered can need a flag, as only a debit raises one
			// when posting.
			if !had || o.v < int64(old.BalanceCents) {
				if err := s.owesCheck(ctx, o); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	s.flagRebuilt(ctx)
	return s.syncBalances(ctx, pushed)
}

// rebuiltOwner is one (account, client, matter) ledger sum the rebuild cached.
type rebuiltOwner struct {
	a, c, m domain.ID
	v       int64
}

// owesCheck records that the owner's lowered balance still needs its below-zero check. An
// owner already waiting from an earlier start keeps its one row.
func (s *Service) owesCheck(ctx context.Context, o rebuiltOwner) error {
	id, err := s.newID()
	if err != nil {
		return err
	}
	_, err = s.q(ctx).ExecContext(ctx, `INSERT INTO trust_balance_checks (id, created_at, trust_account_id, client_id, matter_id) VALUES ($1,$2,$3,$4,$5)
		ON CONFLICT (trust_account_id, client_id, matter_id) DO NOTHING`,
		string(id), micro(s.now()), string(o.a), string(o.c), string(o.m))
	return err
}

// flagRebuilt runs every waiting trust_balance_checks row, this rebuild's and any an
// earlier start left. For each owner it raises the flags raise gives a post: the matter,
// client and account totals below zero, with the notifications and email. A scope that
// already has an open flag for that owner gets no second one. The flag points to the
// owner's newest ledger entry. Each owner runs in its own transaction, which also deletes
// its row, so a failure leaves the rebuilt cache, the other owners' flags and this
// owner's row in place for the next start; it is logged, not returned, so the core still
// starts. It runs after the rebuild's transaction has committed, so the two never wait on
// each other for the trust lock.
func (s *Service) flagRebuilt(ctx context.Context) {
	sys := domain.SystemPrincipal()
	waiting, err := s.waitingChecks(ctx)
	if err != nil {
		log.Printf("trust: below-zero checks after a balance rebuild: %v", err)
		return
	}
	for _, o := range waiting {
		var events []Event
		joined, err := s.tx(ctx, func(ctx context.Context) error {
			events = nil
			if err := s.lock(ctx); err != nil {
				return err
			}
			// Deleting under the lock claims the check: a row another run finished first is
			// gone, and a failure below rolls the delete back.
			res, err := s.q(ctx).ExecContext(ctx, `DELETE FROM trust_balance_checks WHERE id = $1`, string(o.id))
			if err != nil {
				return err
			}
			if n, err := res.RowsAffected(); err != nil || n == 0 {
				return err
			}
			bal, err := s.flagSnapshot(ctx, o.a, o.c, o.m)
			if err != nil {
				return err
			}
			open, err := s.openFlagScopes(ctx, o.a, o.c, o.m)
			if err != nil {
				return err
			}
			if (!negative(bal.MatterCents) || open[ScopeMatter]) && (!negative(bal.ClientCents) || open[ScopeClient]) && (!negative(bal.AccountCents) || open[ScopeAccount]) {
				return nil
			}
			newest, err := s.entries(ctx, EntryFilter{TrustAccountID: o.a, ClientID: o.c, MatterID: o.m, newest: 1})
			if err != nil || len(newest) == 0 {
				return err
			}
			matter, err := s.practice.Matter(ctx, o.m)
			if err != nil {
				return notFound(err, "matter")
			}
			_, events, err = s.raise(ctx, sys, newest[0], bal, matter, raiseCause{restored: true, open: open})
			return err
		})
		if err != nil {
			log.Printf("trust: below-zero flags after a balance rebuild (account %s client %s matter %s): %v", o.a, o.c, o.m, err)
			continue
		}
		s.publish(ctx, joined, stampActors(sys, events))
	}
}

// balanceCheck is one waiting trust_balance_checks row.
type balanceCheck struct {
	id, a, c, m domain.ID
}

// waitingChecks is every trust_balance_checks row, oldest first.
func (s *Service) waitingChecks(ctx context.Context) ([]balanceCheck, error) {
	rows, err := s.q(ctx).QueryContext(ctx, `SELECT id, trust_account_id, client_id, matter_id FROM trust_balance_checks ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []balanceCheck
	for rows.Next() {
		var c balanceCheck
		if err := rows.Scan(&c.id, &c.a, &c.c, &c.m); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// openFlagScopes is the scopes with an unresolved flag for the owner: a matter flag on the
// same account, client and matter (an older flag stored no account), a client flag on the
// client, an account flag on the account.
func (s *Service) openFlagScopes(ctx context.Context, account, client, matter domain.ID) (map[string]bool, error) {
	rows, err := s.q(ctx).QueryContext(ctx, `SELECT DISTINCT scope FROM trust_flags WHERE resolved_at = 0 AND (
		(scope = 'matter' AND matter_id = $3 AND client_id = $2 AND (trust_account_id = $1 OR trust_account_id IS NULL))
		OR (scope = 'client' AND client_id = $2)
		OR (scope = 'account' AND trust_account_id = $1))`, string(account), string(client), string(matter))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	open := map[string]bool{}
	for rows.Next() {
		var scope string
		if err := rows.Scan(&scope); err != nil {
			return nil, err
		}
		open[scope] = true
	}
	return open, rows.Err()
}

// Accounts.

var lastFour = regexp.MustCompile(`^\d{4}$`)

// CreateAccount adds a trust bank account. Only an admin may (admin page, Trust tab).
func (s *Service) CreateAccount(ctx context.Context, who domain.Principal, in AccountInput, key string) (Account, error) {
	if err := s.allow(ctx, who, domain.ResSettings, domain.ActionWrite, ""); err != nil {
		return Account{}, err
	}
	if trimmed(in.Bank) == "" {
		return Account{}, domain.Invalid("bank", "the bank is required")
	}
	if trimmed(in.Name) == "" {
		return Account{}, domain.Invalid("name", "the account name is required")
	}
	if !lastFour.MatchString(in.LastFour) {
		return Account{}, domain.Invalid("last_four", "the last four digits are required; the full number is never stored")
	}
	var out Account
	var replay bool
	joined, err := s.tx(ctx, func(ctx context.Context) error {
		var err error
		out, replay, err = idem(ctx, s, who, "trust.account", key, in, func() (Account, error) {
			id, err := s.newID()
			if err != nil {
				return Account{}, err
			}
			now := s.now()
			a := Account{ID: id, CreatedAt: now, UpdatedAt: now, CreatedBy: actorID(who), Bank: trimmed(in.Bank), Name: trimmed(in.Name), IOLTA: in.IOLTA, LastFour: in.LastFour, Active: in.Active == nil || *in.Active}
			if _, err := s.q(ctx).ExecContext(ctx, `INSERT INTO trust_accounts (id, created_at, updated_at, created_by, bank, name, iolta, last_four, active)
				VALUES ($1,$2,$2,$3,$4,$5,CASE WHEN $6 THEN 1 ELSE 0 END,$7,CASE WHEN $8 THEN 1 ELSE 0 END)`,
				string(a.ID), micro(now), string(a.CreatedBy), a.Bank, a.Name, a.IOLTA, a.LastFour, a.Active); err != nil {
				return Account{}, err
			}
			return a, s.record(ctx, who, "trust_account", a.ID, "created", "", a.Bank+" "+a.Name+" ****"+a.LastFour, "")
		})
		return err
	})
	if err != nil {
		return Account{}, err
	}
	s.publish(ctx, joined || replay, stampActors(who, []Event{{Name: "trust_account.created", RecordID: out.ID}}))
	return out, nil
}

// UpdateAccount patches an account. Only an admin may. Ledger rows are not touched. An
// account that still holds money can't be made inactive.
func (s *Service) UpdateAccount(ctx context.Context, who domain.Principal, id domain.ID, p AccountPatch) (Account, error) {
	if err := s.allow(ctx, who, domain.ResSettings, domain.ActionWrite, ""); err != nil {
		return Account{}, err
	}
	var out Account
	joined, err := s.tx(ctx, func(ctx context.Context) error {
		if p.Active != nil && !*p.Active {
			// No entry posts between the balance check below and this change's commit.
			if err := s.lock(ctx); err != nil {
				return err
			}
		}
		a, err := s.account(ctx, id)
		if err != nil {
			return err
		}
		old := a
		if p.Bank != nil {
			if trimmed(*p.Bank) == "" {
				return domain.Invalid("bank", "the bank is required")
			}
			a.Bank = trimmed(*p.Bank)
		}
		if p.Name != nil {
			if trimmed(*p.Name) == "" {
				return domain.Invalid("name", "the account name is required")
			}
			a.Name = trimmed(*p.Name)
		}
		if p.LastFour != nil {
			if !lastFour.MatchString(*p.LastFour) {
				return domain.Invalid("last_four", "four digits are required")
			}
			a.LastFour = *p.LastFour
		}
		if p.IOLTA != nil {
			a.IOLTA = *p.IOLTA
		}
		if p.Active != nil {
			a.Active = *p.Active
		}
		if old.Active && !a.Active {
			held, err := s.sum(ctx, `trust_account_id = $1`, string(id))
			if err != nil {
				return err
			}
			if positive(held) || negative(held) {
				return domain.Conflict("This account still holds " + domain.Cents(held).String() + ".")
			}
		}
		a.UpdatedAt = s.now()
		if _, err := s.q(ctx).ExecContext(ctx, `UPDATE trust_accounts SET bank = $1, name = $2, iolta = CASE WHEN $3 THEN 1 ELSE 0 END, last_four = $4,
			active = CASE WHEN $5 THEN 1 ELSE 0 END, updated_at = $6 WHERE id = $7`,
			a.Bank, a.Name, a.IOLTA, a.LastFour, a.Active, micro(a.UpdatedAt), string(id)); err != nil {
			return err
		}
		for _, c := range []struct{ f, o, n string }{
			{"bank", old.Bank, a.Bank}, {"name", old.Name, a.Name}, {"last_four", old.LastFour, a.LastFour},
			{"iolta", fmt.Sprint(old.IOLTA), fmt.Sprint(a.IOLTA)}, {"active", fmt.Sprint(old.Active), fmt.Sprint(a.Active)},
		} {
			if c.o != c.n {
				if err := s.record(ctx, who, "trust_account", id, c.f, c.o, c.n, ""); err != nil {
					return err
				}
			}
		}
		out = a
		return nil
	})
	if err != nil {
		return Account{}, err
	}
	s.publish(ctx, joined, stampActors(who, []Event{{Name: "trust_account.updated", RecordID: id}}))
	return out, nil
}

// Account returns one account. Every trust reader may see accounts.
func (s *Service) Account(ctx context.Context, who domain.Principal, id domain.ID) (Account, error) {
	if err := s.allow(ctx, who, domain.ResTrust, domain.ActionRead, ""); err != nil {
		return Account{}, err
	}
	return s.account(ctx, id)
}

// Accounts lists accounts, optionally only active or inactive ones.
func (s *Service) Accounts(ctx context.Context, who domain.Principal, active *bool, cursor string, limit int) (Page[Account], error) {
	if err := s.allow(ctx, who, domain.ResTrust, domain.ActionRead, ""); err != nil {
		return Page[Account]{}, err
	}
	limit, err := s.pageLimit(ctx, limit)
	if err != nil {
		return Page[Account]{}, err
	}
	all, err := s.accounts(ctx)
	if err != nil {
		return Page[Account]{}, err
	}
	var rows []Account
	for _, a := range all {
		if active == nil || a.Active == *active {
			rows = append(rows, a)
		}
	}
	return paginate(rows, func(a Account) domain.ID { return a.ID }, cursor, limit), nil
}

// Flags.

// Flag returns one flag the caller may see.
func (s *Service) Flag(ctx context.Context, who domain.Principal, id domain.ID) (Flag, error) {
	if clientOnly(who) {
		return Flag{}, domain.NotFound("trust")
	}
	f, err := s.flag(ctx, id)
	if err != nil {
		return Flag{}, err
	}
	if err := s.allow(ctx, who, domain.ResTrust, domain.ActionRead, f.entryMatter); err != nil {
		return Flag{}, err
	}
	return f, nil
}

// FlagFilter selects flags. Status is open or resolved; empty is both.
type FlagFilter struct {
	Status         string
	MatterID       domain.ID
	TrustAccountID domain.ID
	Scope          string
	Cursor         string
	Limit          int
}

// Flags lists flags the caller may see.
func (s *Service) Flags(ctx context.Context, who domain.Principal, f FlagFilter) (Page[Flag], error) {
	if clientOnly(who) {
		return Page[Flag]{}, domain.NotFound("trust")
	}
	if f.Status != "" && f.Status != "open" && f.Status != "resolved" {
		return Page[Flag]{}, domain.Invalid("status", "status is open or resolved")
	}
	if f.Scope != "" && f.Scope != ScopeMatter && f.Scope != ScopeClient && f.Scope != ScopeAccount {
		return Page[Flag]{}, domain.Invalid("flag_scope", "flag_scope is matter, client, or account")
	}
	rows, err := s.visibleFlags(ctx, who, f)
	if err != nil {
		return Page[Flag]{}, err
	}
	limit, err := s.pageLimit(ctx, f.Limit)
	if err != nil {
		return Page[Flag]{}, err
	}
	return paginate(rows, func(x Flag) domain.ID { return x.ID }, f.Cursor, limit), nil
}

func (s *Service) visibleFlags(ctx context.Context, who domain.Principal, f FlagFilter) ([]Flag, error) {
	if clientOnly(who) {
		return nil, domain.NotFound("trust")
	}
	rd, err := s.reader(ctx, who, f.MatterID)
	if err != nil {
		return nil, err
	}
	all, err := s.flags(ctx)
	if err != nil {
		return nil, err
	}
	var rows []Flag
	for _, fl := range all {
		if (f.Status != "" && fl.Status != f.Status) || (f.Scope != "" && fl.Scope != f.Scope) ||
			(!f.MatterID.IsZero() && fl.entryMatter != f.MatterID) || (!f.TrustAccountID.IsZero() && fl.entryAccount != f.TrustAccountID) {
			continue
		}
		ok, err := rd.ok(ctx, fl.entryMatter)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		rows = append(rows, fl)
	}
	return rows, nil
}

// ResolveFlag closes an open flag with a note. An admin, attorney or staff member may. The ledger
// entry that raised it stays as it is.
func (s *Service) ResolveFlag(ctx context.Context, who domain.Principal, id domain.ID, note string) (Flag, error) {
	note = trimmed(note)
	if note == "" {
		return Flag{}, domain.Invalid("note", "Type a resolution note.")
	}
	f, err := s.flag(ctx, id)
	if err != nil {
		return Flag{}, err
	}
	if err := s.allow(ctx, who, domain.ResTrust, domain.ActionTrustWithdraw, f.entryMatter); err != nil {
		return Flag{}, err
	}
	joined, err := s.tx(ctx, func(ctx context.Context) error {
		if err := s.lock(ctx); err != nil {
			return err
		}
		cur, err := s.flag(ctx, id)
		if err != nil {
			return err
		}
		if cur.Status != "open" {
			return domain.Conflict("This flag is already resolved.")
		}
		now := s.now()
		if _, err := s.q(ctx).ExecContext(ctx, `UPDATE trust_flags SET resolved_at = $1, resolved_by = $2, resolution_note = $3, updated_at = $1 WHERE id = $4`,
			micro(now), string(actorID(who)), note, string(id)); err != nil {
			return err
		}
		if err := s.record(ctx, who, "trust_flag", id, "resolution_note", "", note, "resolved"); err != nil {
			return err
		}
		f, err = s.flag(ctx, id)
		return err
	})
	if err != nil {
		return Flag{}, err
	}
	s.publish(ctx, joined, stampActors(who, []Event{{Name: "trust.flag_resolved", RecordID: id, MatterID: f.entryMatter}}))
	return f, nil
}
