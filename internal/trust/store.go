package trust

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/big"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// Queries are portable SQL with $n placeholders: no jsonb, arrays or procedures.

const entryCols = `id, created_at, created_by, trust_account_id, client_id, matter_id, entry_type, amount_cents, method, description, reverses_id, d.check_number, d.effective_on, d.invoice_id`

// ledgerFrom joins each ledger row to its trust_ledger_details row. Entries made before
// that table existed have none and read as blank. The subquery exposes only the details
// columns, so the ledger's own column names stay unambiguous in WHERE and ORDER BY.
const ledgerFrom = `trust_ledger LEFT JOIN (SELECT ledger_id, check_number, effective_on, invoice_id FROM trust_ledger_details) d ON d.ledger_id = trust_ledger.id`

type scanner interface{ Scan(...any) error }

func scanEntry(sc scanner) (Entry, error) {
	var e Entry
	var created, amount int64
	var rev, check, effective, invoice sql.NullString
	if err := sc.Scan(&e.ID, &created, &e.CreatedBy, &e.TrustAccountID, &e.ClientID, &e.MatterID, &e.StoredType, &amount, &e.Method, &e.Description, &rev, &check, &effective, &invoice); err != nil {
		return Entry{}, err
	}
	e.CheckNumber, e.EffectiveOn = check.String, effective.String
	if invoice.Valid && invoice.String != "" {
		id := domain.ID(invoice.String)
		e.InvoiceID = &id
	}
	e.CreatedAt = fromMicro(created)
	e.Signed = domain.Cents(amount)
	e.EntryType = e.StoredType
	e.AmountCents = amount
	switch {
	case rev.Valid && rev.String != "":
		id := domain.ID(rev.String)
		e.ReversesEntryID = &id
		e.EntryType = TypeReversal
		e.Direction = direction(amount)
	case e.StoredType == TypeReversal:
		e.EntryType = TypeReversal
		e.Direction = direction(amount)
	case e.StoredType == TypeAdjustment:
		e.AdjustmentDirection = direction(amount)
	case negative(amount):
		e.AmountCents = -amount
	}
	return e, nil
}

func direction(amount int64) string {
	if negative(amount) {
		return Debit
	}
	return Credit
}

func (s *Service) entry(ctx context.Context, id domain.ID) (Entry, error) {
	row := s.q(ctx).QueryRowContext(ctx, `SELECT `+entryCols+` FROM `+ledgerFrom+` WHERE id = $1`, string(id))
	e, err := scanEntry(row)
	return e, notFound(err, "trust_entry")
}

// entryWhere is the WHERE conditions and arguments for f's matter, client, account and
// date filters. Dates are days in loc, the firm's time zone.
func entryWhere(f EntryFilter, loc *time.Location) ([]string, []any) {
	var where []string
	var args []any
	add := func(cond string, v any) {
		args = append(args, v)
		where = append(where, cond+" $"+strconv.Itoa(len(args)))
	}
	if !f.MatterID.IsZero() {
		add("matter_id =", string(f.MatterID))
	}
	if !f.ClientID.IsZero() {
		add("client_id =", string(f.ClientID))
	}
	if !f.TrustAccountID.IsZero() {
		add("trust_account_id =", string(f.TrustAccountID))
	}
	if f.FromDate != "" {
		add("created_at >=", dayStart(f.FromDate, loc))
	}
	if f.bookThrough != "" {
		// The HTML ledger uses book dates, like the client and account reports.
		args = append(args, f.bookThrough, dayEnd(f.bookThrough, loc))
		where = append(where, bookOnOrBeforeSQL("trust_ledger", "$"+strconv.Itoa(len(args)-1), "$"+strconv.Itoa(len(args))))
	} else if f.ToDate != "" {
		add("created_at <", dayEnd(f.ToDate, loc))
		args = append(args, f.ToDate)
		where = append(where, asOfSQL("", "$"+strconv.Itoa(len(args))))
	}
	return where, args
}

// balanceSum is one (account, client, matter) group's ledger sum.
type balanceSum struct {
	account, client, matter domain.ID
	cents                   int64
}

// balanceSums sums the ledger rows f selects per account, client and matter in Postgres,
// so a balance report reads one row per group instead of every entry. The ledger is still
// the only source; each group's matter is checked by the caller.
func (s *Service) balanceSums(ctx context.Context, f EntryFilter) ([]balanceSum, error) {
	where, args := entryWhere(EntryFilter{MatterID: f.MatterID, ClientID: f.ClientID, TrustAccountID: f.TrustAccountID}, s.zone(ctx))
	if f.ToDate == "" {
		today := s.spendableToday(ctx)
		args = append(args, today)
		where = append(where, liveSpendableSQL("", "$"+strconv.Itoa(len(args))))
	} else {
		args = append(args, f.ToDate)
		on := "$" + strconv.Itoa(len(args))
		args = append(args, dayEnd(f.ToDate, s.zone(ctx)))
		where = append(where, bookOnOrBeforeSQL("", on, "$"+strconv.Itoa(len(args))))
	}
	q := `SELECT trust_account_id, client_id, matter_id, CAST(SUM(amount_cents) AS TEXT) FROM trust_ledger`
	if len(where) > 0 {
		q += ` WHERE ` + strings.Join(where, " AND ")
	}
	rows, err := s.q(ctx).QueryContext(ctx, q+` GROUP BY trust_account_id, client_id, matter_id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []balanceSum
	for rows.Next() {
		var b balanceSum
		var raw sql.NullString
		if err := rows.Scan(&b.account, &b.client, &b.matter, &raw); err != nil {
			return nil, err
		}
		cents, err := ledgerSumInt64(raw)
		if err != nil {
			return nil, err
		}
		b.cents = cents
		out = append(out, b)
	}
	return out, rows.Err()
}

func (s *Service) entries(ctx context.Context, f EntryFilter) ([]Entry, error) {
	where, args := entryWhere(f, s.zone(ctx))
	add := func(cond string, v any) {
		args = append(args, v)
		where = append(where, cond+" $"+strconv.Itoa(len(args)))
	}
	order := ` ORDER BY id`
	if positive(int64(f.newest)) {
		// Newest first, one batch (ledgerPage): the posting order reversed.
		if f.before != "" {
			add("id <", f.before)
		}
		args = append(args, f.newest)
		order = ` ORDER BY id DESC LIMIT $` + strconv.Itoa(len(args))
	}
	q := `SELECT ` + entryCols + ` FROM ` + ledgerFrom
	if len(where) > 0 {
		q += ` WHERE ` + strings.Join(where, " AND ")
	}
	rows, err := s.q(ctx).QueryContext(ctx, q+order, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Entry
	for rows.Next() {
		e, err := scanEntry(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *Service) insertEntry(ctx context.Context, e Entry) error {
	var rev any
	if e.ReversesEntryID != nil {
		rev = string(*e.ReversesEntryID)
	}
	_, err := s.q(ctx).ExecContext(ctx, `INSERT INTO trust_ledger (id, created_at, updated_at, created_by, trust_account_id, client_id, matter_id, entry_type, amount_cents, method, description, reverses_id)
		VALUES ($1,$2,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`,
		string(e.ID), micro(e.CreatedAt), string(e.CreatedBy), string(e.TrustAccountID), string(e.ClientID), string(e.MatterID),
		e.StoredType, int64(e.Signed), e.Method, e.Description, rev)
	if err != nil {
		return err
	}
	invID := ""
	if e.InvoiceID != nil {
		invID = string(*e.InvoiceID)
	}
	// The details row shares the ledger row's id and commits with it (PRD batch 3
	// section 7.3). Like the ledger, the table is sealed: insert and read only.
	_, err = s.q(ctx).ExecContext(ctx, `INSERT INTO trust_ledger_details (id, created_at, created_by, ledger_id, check_number, effective_on, invoice_id)
		VALUES ($1,$2,$3,$1,$4,$5,$6)`, string(e.ID), micro(e.CreatedAt), string(e.CreatedBy), e.CheckNumber, e.EffectiveOn, invID)
	return err
}

// invoiceNumbers is the number of each entry's linked invoice, by entry id. An entry has
// none when it is not linked, when its invoice is missing or on another matter, or when who
// can't read invoices on the matter, so a screen never links it to the wrong invoice.
func (s *Service) invoiceNumbers(ctx context.Context, who domain.Principal, entries []Entry) (map[domain.ID]string, error) {
	type invoice struct {
		matter domain.ID
		number string
	}
	found := map[domain.ID]invoice{}
	var marks []string
	var args []any
	for _, e := range entries {
		if e.InvoiceID == nil {
			continue
		}
		if _, ok := found[*e.InvoiceID]; !ok {
			found[*e.InvoiceID] = invoice{}
			args = append(args, string(*e.InvoiceID))
			marks = append(marks, "$"+strconv.Itoa(len(args)))
		}
	}
	if len(args) == 0 {
		return nil, nil
	}
	rows, err := s.q(ctx).QueryContext(ctx, `SELECT id, matter_id, number FROM invoices WHERE id IN (`+strings.Join(marks, ",")+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id domain.ID
		var inv invoice
		if err := rows.Scan(&id, &inv.matter, &inv.number); err != nil {
			return nil, err
		}
		found[id] = inv
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	readable := map[domain.ID]bool{}
	out := map[domain.ID]string{}
	for _, e := range entries {
		if e.InvoiceID == nil {
			continue
		}
		inv := found[*e.InvoiceID]
		if inv.number == "" || inv.matter != e.MatterID {
			continue
		}
		if _, ok := readable[e.MatterID]; !ok {
			readable[e.MatterID] = s.allow(ctx, who, domain.ResInvoice, domain.ActionRead, e.MatterID) == nil
		}
		if readable[e.MatterID] {
			out[e.ID] = inv.number
		}
	}
	return out, nil
}

func (s *Service) lookupInvoice(ctx context.Context, id domain.ID) (matterID domain.ID, status string, err error) {
	var m string
	err = s.q(ctx).QueryRowContext(ctx, `SELECT matter_id, status FROM invoices WHERE id = $1`, string(id)).Scan(&m, &status)
	if err == nil {
		return domain.ID(m), status, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", "", err
	}
	var hasRecords bool
	if qerr := s.q(ctx).QueryRowContext(ctx, `SELECT to_regclass('billing_records') IS NOT NULL`).Scan(&hasRecords); qerr == nil && hasRecords {
		var raw string
		if berr := s.q(ctx).QueryRowContext(ctx, `SELECT body FROM billing_records WHERE kind = 'invoice' AND id = $1`, string(id)).Scan(&raw); berr == nil {
			var doc struct {
				MatterID domain.ID
				Status   string
			}
			if json.Unmarshal([]byte(raw), &doc) == nil && !doc.MatterID.IsZero() {
				return doc.MatterID, doc.Status, nil
			}
		}
	}
	return "", "", err
}

// requireAvailable refuses a debit that would take this client's spendable balance on
// this matter in this account below zero, and refuses any posting whose matter, client
// or account aggregate would not fit in int64 cents. Spendable funds leave out a
// leftover receipt whose check or slip date is still after today in the firm's time
// zone. The check reads the ledger inside the locked posting transaction, so two
// concurrent payouts cannot both spend the same funds, and one matter or client cannot
// draw on another.
func (s *Service) requireAvailable(ctx context.Context, e Entry) error {
	signed := int64(e.Signed)
	today := s.spendableToday(ctx)
	var matter *big.Int
	var err error
	if e.EffectiveOn > today {
		// A leftover future reversal is checked on its own date, so it can undo a
		// receipt that is not yet spendable. Ordinary posts use today's funds.
		matter, err = s.sumAsOfBig(ctx, e.EffectiveOn, `trust_account_id = $1 AND client_id = $2 AND matter_id = $3`,
			string(e.TrustAccountID), string(e.ClientID), string(e.MatterID))
	} else {
		matter, err = s.sumSpendableBig(ctx, `trust_account_id = $1 AND client_id = $2 AND matter_id = $3`,
			string(e.TrustAccountID), string(e.ClientID), string(e.MatterID))
	}
	if err != nil {
		return err
	}
	if err := refuseMatterPost(matter, signed); err != nil {
		return err
	}
	if err := s.requireBookBalanceThroughToday(ctx, e); err != nil {
		return err
	}
	client, err := s.sumBig(ctx, `client_id = $1`, string(e.ClientID))
	if err != nil {
		return err
	}
	if err := refuseAggregateOverflow("client", client, signed); err != nil {
		return err
	}
	account, err := s.sumBig(ctx, `trust_account_id = $1`, string(e.TrustAccountID))
	if err != nil {
		return err
	}
	return refuseAggregateOverflow("account", account, signed)
}

// requireBookBalanceThroughToday refuses a backdated debit, or a credit reversal,
// that would take the owner's book-date running balance below zero on the entry's
// book date or any later book date through today. Current spendable funds are
// still checked separately so a leftover future debit cannot hide behind today's
// book total.
func (s *Service) requireBookBalanceThroughToday(ctx context.Context, e Entry) error {
	if !isDebit(e.Signed) {
		return nil
	}
	today := s.spendableToday(ctx)
	from := e.EffectiveOn
	if from == "" {
		from = today
	}
	needWalk := from < today
	if e.ReversesEntryID != nil {
		orig, err := s.entry(ctx, *e.ReversesEntryID)
		if err != nil {
			return err
		}
		if positive(int64(orig.Signed)) {
			needWalk = true
		}
	}
	if !needWalk {
		return nil
	}
	if from > today {
		return nil
	}
	loc := s.zone(ctx)
	rows, err := s.entries(ctx, EntryFilter{TrustAccountID: e.TrustAccountID, ClientID: e.ClientID, MatterID: e.MatterID})
	if err != nil {
		return err
	}
	for d := from; d <= today; d = nextDate(d) {
		sum := new(big.Int)
		for _, row := range rows {
			if entryBookOn(row, loc) <= d {
				sum.Add(sum, big.NewInt(int64(row.Signed)))
			}
		}
		if err := refuseMatterPost(sum, int64(e.Signed)); err != nil {
			return err
		}
	}
	return nil
}

func nextDate(d string) string {
	t, err := time.Parse(time.DateOnly, d)
	if err != nil {
		return d
	}
	y, m, day := t.Date()
	return time.Date(y, m, day+1, 0, 0, 0, 0, time.UTC).Format(time.DateOnly)
}

// refuseUnsupportedSchedule refuses a check or slip date after today in the firm's
// time zone. Togavsu does not schedule trust entries. A reversal may keep a leftover
// future original's date so the pair stays out of spendable funds together.
func (s *Service) refuseUnsupportedSchedule(ctx context.Context, e Entry) error {
	today := dateIn(s.now(), s.zone(ctx))
	if e.ReversesEntryID != nil {
		orig, err := s.entry(ctx, *e.ReversesEntryID)
		if err != nil {
			return err
		}
		origOn := orig.EffectiveOn
		if origOn == "" {
			origOn = dateIn(orig.CreatedAt, s.zone(ctx))
		}
		if e.EffectiveOn != "" && e.EffectiveOn < origOn {
			return domain.Invalid("effective_on", "reversal effective_on cannot be before the original entry's effective_on")
		}
		if origOn > today {
			// A leftover future original may be reversed on its own date or earlier,
			// never later than that original date.
			if e.EffectiveOn > origOn {
				return domain.Invalid("effective_on", "reversal effective_on cannot be after the original entry's effective_on")
			}
			return nil
		}
		if e.EffectiveOn > today {
			return domain.Invalid("effective_on", "The check or slip date cannot be after today in the firm's time zone. Togavsu does not schedule trust entries.")
		}
		return nil
	}
	if e.EffectiveOn == "" || e.EffectiveOn <= today {
		return nil
	}
	return domain.Invalid("effective_on", "The check or slip date cannot be after today in the firm's time zone. Togavsu does not schedule trust entries.")
}

func ledgerCol(alias, col string) string {
	if alias != "" {
		return alias + "." + col
	}
	return "trust_ledger." + col
}

// asOfSQL is true for a ledger row whose check or slip date is asOf or earlier, or
// that has no details row. today is the SQL placeholder, such as $1.
func asOfSQL(alias, today string) string {
	id := ledgerCol(alias, "id")
	return `NOT EXISTS (SELECT 1 FROM trust_ledger_details d WHERE d.ledger_id = ` + id + ` AND d.effective_on > ` + today + `)`
}

// bookOnOrBeforeSQL is true when the row's book date is on or before the cutoff:
// the stored check or slip date when a details row exists, otherwise the firm day
// of created_at. on and createdBefore are SQL placeholders, such as $1 and $2.
func bookOnOrBeforeSQL(alias, on, createdBefore string) string {
	id := ledgerCol(alias, "id")
	created := ledgerCol(alias, "created_at")
	return `(EXISTS (SELECT 1 FROM trust_ledger_details d WHERE d.ledger_id = ` + id + ` AND d.effective_on <> '' AND d.effective_on <= ` + on + `) OR ((NOT EXISTS (SELECT 1 FROM trust_ledger_details d WHERE d.ledger_id = ` + id + `) OR EXISTS (SELECT 1 FROM trust_ledger_details d WHERE d.ledger_id = ` + id + ` AND d.effective_on = '')) AND ` + created + ` < ` + createdBefore + `))`
}

// liveSpendableSQL is true for a row that counts toward current spendable funds:
// every row effective today or earlier, plus a future-dated debit, except a
// reversal of a future credit that was already left out of spendable funds. That
// exclusion applies even when a leftover origin/main reversal is dated today or
// earlier. A compensating reversal of a debit that is already counted is included
// immediately so the reversed pair nets to zero.
func liveSpendableSQL(alias, today string) string {
	id := ledgerCol(alias, "id")
	amount := ledgerCol(alias, "amount_cents")
	reverses := ledgerCol(alias, "reverses_id")
	future := `EXISTS (SELECT 1 FROM trust_ledger_details fd WHERE fd.ledger_id = ` + id + ` AND fd.effective_on > ` + today + `)`
	reversesFutureCredit := `(` + reverses + ` IS NOT NULL AND EXISTS (SELECT 1 FROM trust_ledger orig JOIN trust_ledger_details od ON od.ledger_id = orig.id WHERE orig.id = ` + reverses + ` AND orig.amount_cents > 0 AND od.effective_on > ` + today + `))`
	countedDebitOriginal := `(` + reverses + ` IS NOT NULL AND EXISTS (SELECT 1 FROM trust_ledger orig WHERE orig.id = ` + reverses + ` AND orig.amount_cents < 0 AND (` + asOfSQL("orig", today) + ` OR (EXISTS (SELECT 1 FROM trust_ledger_details od WHERE od.ledger_id = orig.id AND od.effective_on > ` + today + `) AND NOT (orig.reverses_id IS NOT NULL AND EXISTS (SELECT 1 FROM trust_ledger o2 JOIN trust_ledger_details o2d ON o2d.ledger_id = o2.id WHERE o2.id = orig.reverses_id AND o2.amount_cents > 0 AND o2d.effective_on > ` + today + `))))))`
	return `((` + asOfSQL(alias, today) + ` OR (` + amount + ` < 0 AND ` + future + ` AND NOT ` + reversesFutureCredit + `) OR ` + countedDebitOriginal + `) AND NOT ` + reversesFutureCredit + `)`
}

func (s *Service) spendableToday(ctx context.Context) string {
	return dateIn(s.now(), s.zone(ctx))
}

// refuseMatterPost refuses a posting whose new matter balance would overflow int64 or
// take a debit below zero. Restored sums above MaxInt64 stay in big.Int so a later
// posting cannot wrap them to a negative int64.
func refuseMatterPost(available *big.Int, signed int64) error {
	next := new(big.Int).Add(available, big.NewInt(signed))
	if !next.IsInt64() {
		return domain.Conflict("This posting would overflow the matter's trust balance.")
	}
	if !negative(signed) {
		return nil
	}
	if negative(int64(available.Sign())) || negative(int64(next.Sign())) {
		shown := available
		if !available.IsInt64() {
			return domain.Conflict("This posting would overflow the matter's trust balance.")
		}
		return domain.Conflict(fmt.Sprintf("This matter has %s available in trust. Posting %s would draw more than that.",
			domain.Cents(shown.Int64()), drawnAmount(signed)))
	}
	return nil
}

// refuseAggregateOverflow refuses a posting whose new client or account total would not
// fit in int64 cents. A matter can still hold funds while the client or account already
// sits at MaxInt64.
func refuseAggregateOverflow(scope string, available *big.Int, signed int64) error {
	next := new(big.Int).Add(available, big.NewInt(signed))
	if !next.IsInt64() {
		return domain.Conflict("This posting would overflow the " + scope + " trust balance.")
	}
	return nil
}

// debitExceedsAvailable reports whether a signed ledger delta would take available
// below zero. It never negates math.MinInt64: that overflow wraps back to MinInt64
// and would otherwise let a huge debit post.
func debitExceedsAvailable(available, signed int64) bool {
	if !negative(signed) {
		return false
	}
	if negative(available) {
		return true
	}
	if addOverflows(available, signed) {
		return true
	}
	return negative(available + signed)
}

// addOverflows reports whether available+delta does not fit in int64 cents.
func addOverflows(available, delta int64) bool {
	sum := available + delta
	return (positive(delta) && sum < available) || (negative(delta) && sum > available)
}

// drawnAmount is the debit size shown in a refusal. MinInt64 has no positive int64
// magnitude, so it is formatted from the signed cents string.
func drawnAmount(signed int64) string {
	if signed == math.MinInt64 {
		return strings.TrimPrefix(domain.Cents(signed).String(), "-")
	}
	if negative(signed) {
		return domain.Cents(-signed).String()
	}
	return domain.Cents(signed).String()
}

// sum runs one SUM over the ledger. The ledger is the source of truth for every balance.
// PostgreSQL SUM(amount_cents) returns NUMERIC, so the value is read as text and refused
// when it does not fit in int64 rather than wrapping to a negative balance.
func (s *Service) sum(ctx context.Context, where string, args ...any) (int64, error) {
	n, err := s.sumBig(ctx, where, args...)
	if err != nil {
		return 0, err
	}
	return ledgerBigInt64(n)
}

// sumBig is sum without narrowing to int64. Posting uses it so a restored aggregate
// already above MaxInt64 can still be compared with the new delta.
func (s *Service) sumBig(ctx context.Context, where string, args ...any) (*big.Int, error) {
	var v sql.NullString
	err := s.q(ctx).QueryRowContext(ctx, `SELECT CAST(SUM(amount_cents) AS TEXT) FROM trust_ledger WHERE `+where, args...).Scan(&v)
	if err != nil {
		return nil, err
	}
	return parseLedgerSum(v)
}

func (s *Service) sumSpendable(ctx context.Context, where string, args ...any) (int64, error) {
	n, err := s.sumSpendableBig(ctx, where, args...)
	if err != nil {
		return 0, err
	}
	return ledgerBigInt64(n)
}

// sumSpendableBig sums current spendable cents: rows effective today or earlier,
// plus booked future-dated debits, plus compensating reversals of debits already
// counted toward spendable funds. A reversal of an excluded future credit stays
// out even when that reversal is dated today or earlier.
func (s *Service) sumSpendableBig(ctx context.Context, where string, args ...any) (*big.Int, error) {
	return s.sumSpendableAsOfBig(ctx, s.spendableToday(ctx), where, args...)
}

// sumSpendableAsOfBig sums spendable cents as of asOf, using the same live-spendable
// rule as the cache: rows effective that day or earlier, plus booked future-dated
// debits, plus compensating reversals of debits already counted toward spendable
// funds. A reversal of an excluded future credit stays out even when that reversal
// is dated asOf or earlier.
func (s *Service) sumSpendableAsOfBig(ctx context.Context, asOf, where string, args ...any) (*big.Int, error) {
	args = append(append([]any{}, args...), asOf)
	var v sql.NullString
	q := `SELECT CAST(SUM(amount_cents) AS TEXT) FROM trust_ledger WHERE ` + where + ` AND ` + liveSpendableSQL("", "$"+strconv.Itoa(len(args)))
	err := s.q(ctx).QueryRowContext(ctx, q, args...).Scan(&v)
	if err != nil {
		return nil, err
	}
	return parseLedgerSum(v)
}

// sumAsOfBig sums ledger rows whose check or slip date is on or before asOf.
func (s *Service) sumAsOfBig(ctx context.Context, asOf, where string, args ...any) (*big.Int, error) {
	args = append(append([]any{}, args...), asOf)
	var v sql.NullString
	q := `SELECT CAST(SUM(amount_cents) AS TEXT) FROM trust_ledger WHERE ` + where + ` AND ` + asOfSQL("", "$"+strconv.Itoa(len(args)))
	err := s.q(ctx).QueryRowContext(ctx, q, args...).Scan(&v)
	if err != nil {
		return nil, err
	}
	return parseLedgerSum(v)
}

// parseLedgerSum reads a CAST(SUM(...) AS TEXT) value. A missing sum is zero.
func parseLedgerSum(raw sql.NullString) (*big.Int, error) {
	if !raw.Valid || raw.String == "" {
		return big.NewInt(int64(0)), nil
	}
	// Base 0 reads a decimal CAST(... AS TEXT) sum, including values outside int64.
	n, ok := new(big.Int).SetString(raw.String, int(0))
	if !ok {
		return nil, fmt.Errorf("trust: ledger sum %q is not an integer", raw.String)
	}
	return n, nil
}

func ledgerSumInt64(raw sql.NullString) (int64, error) {
	n, err := parseLedgerSum(raw)
	if err != nil {
		return 0, err
	}
	return ledgerBigInt64(n)
}

// errBalanceRange is a ledger aggregate that does not fit in int64 cents. It is a
// conflict so a live post is refused. A rebuild still flags any scope whose exact
// sum is below zero.
var errBalanceRange = domain.Conflict("This trust balance does not fit in signed 64-bit cents.")

func ledgerBigInt64(n *big.Int) (int64, error) {
	if n == nil {
		return 0, nil
	}
	if !n.IsInt64() {
		return 0, errBalanceRange
	}
	return n.Int64(), nil
}

func balanceOutOfRange(err error) bool {
	return err == errBalanceRange
}

// scopeParts is the ledger sum per matter for one scope: every row for the client, or
// every row in the account. The client or account balance is the sum of the parts; a
// client or account flag stores its parts beside it (trust_flag_parts).
type scopeParts map[domain.ID]int64

func (s *Service) parts(ctx context.Context, where string, args ...any) (scopeParts, error) {
	today := s.spendableToday(ctx)
	args = append(append([]any{}, args...), today)
	q := `SELECT matter_id, CAST(SUM(amount_cents) AS TEXT) FROM trust_ledger WHERE ` + where + ` AND ` + liveSpendableSQL("", "$"+strconv.Itoa(len(args))) + ` GROUP BY matter_id`
	return s.partsQuery(ctx, q, args...)
}

func (p scopeParts) total() (int64, error) {
	t := new(big.Int)
	for _, v := range p {
		t.Add(t, big.NewInt(v))
	}
	return ledgerBigInt64(t)
}

// flagCents is the int64 a rebuild flag check uses for one exact sum. A total
// that fits stays itself. A positive overflow is MaxInt64, which is not below
// zero. A negative overflow is MinInt64, which is below zero.
func flagCents(n *big.Int) int64 {
	if n == nil {
		return int64(0)
	}
	if n.IsInt64() {
		return n.Int64()
	}
	if negative(int64(n.Sign())) {
		return math.MinInt64
	}
	return math.MaxInt64
}

// flagSnapshot reads each rebuild scope as an exact big.Int sum. A client or
// account total above MaxInt64 is not below zero and does not hide a matter
// that is below zero.
func (s *Service) flagSnapshot(ctx context.Context, account, client, matter domain.ID) (snapshot, error) {
	var b snapshot
	matterSum, err := s.sumSpendableBig(ctx, `trust_account_id = $1 AND client_id = $2 AND matter_id = $3`, string(account), string(client), string(matter))
	if err != nil {
		return b, err
	}
	clientSum, err := s.sumSpendableBig(ctx, `client_id = $1`, string(client))
	if err != nil {
		return b, err
	}
	accountSum, err := s.sumSpendableBig(ctx, `trust_account_id = $1`, string(account))
	if err != nil {
		return b, err
	}
	b.MatterCents, b.ClientCents, b.AccountCents = flagCents(matterSum), flagCents(clientSum), flagCents(accountSum)
	if negative(int64(clientSum.Sign())) {
		if b.client, err = s.parts(ctx, `client_id = $1`, string(client)); err != nil {
			if !balanceOutOfRange(err) {
				return b, err
			}
			b.client = scopeParts{}
		}
	}
	if negative(int64(accountSum.Sign())) {
		if b.account, err = s.parts(ctx, `trust_account_id = $1`, string(account)); err != nil {
			if !balanceOutOfRange(err) {
				return b, err
			}
			b.account = scopeParts{}
		}
	}
	return b, nil
}

// snapshot is the overall balances after a posting, with the per-matter parts behind the
// client and account totals.
type snapshot struct {
	Balances
	day             string
	client, account scopeParts
}

func (s *Service) balances(ctx context.Context, account, client, matter domain.ID) (snapshot, error) {
	var b snapshot
	var err error
	b.day = s.spendableToday(ctx)
	if b.MatterCents, err = s.ownerSpendableAsOf(ctx, account, client, matter, b.day); err != nil {
		return b, err
	}
	if b.client, err = s.parts(ctx, `client_id = $1`, string(client)); err != nil {
		return b, err
	}
	if b.account, err = s.parts(ctx, `trust_account_id = $1`, string(account)); err != nil {
		return b, err
	}
	if b.ClientCents, err = b.client.total(); err != nil {
		return b, err
	}
	if b.AccountCents, err = b.account.total(); err != nil {
		return b, err
	}
	return b, nil
}

// clientMatterCents is the client's balance on a matter across every account.
func (s *Service) clientMatterCents(ctx context.Context, client, matter domain.ID) (int64, error) {
	return s.sumSpendable(ctx, `client_id = $1 AND matter_id = $2`, string(client), string(matter))
}

// PartyHolds names each trust account where client holds money on matter. It checks no
// access: the caller already checked the matter.
func (s *Service) PartyHolds(ctx context.Context, matter, client domain.ID) ([]string, error) {
	held, err := s.partsQuery(ctx, `SELECT trust_account_id, CAST(SUM(amount_cents) AS TEXT) FROM trust_ledger
		WHERE client_id = $1 AND matter_id = $2 GROUP BY trust_account_id HAVING SUM(amount_cents) <> 0 ORDER BY trust_account_id`,
		string(client), string(matter))
	if err != nil {
		return nil, err
	}
	var out []string
	for _, cents := range held {
		out = append(out, "a trust balance of $"+money(cents))
	}
	sort.Strings(out)
	return out, nil
}

// cache writes the per-matter balance row. Readers display it; the ledger stays the truth.
func (s *Service) cache(ctx context.Context, who domain.Principal, account, client, matter domain.ID, cents int64, day string) (domain.TrustBalance, error) {
	now := s.now()
	row := domain.TrustBalance{TrustAccountID: account, ClientID: client, MatterID: matter, BalanceCents: domain.Cents(cents)}
	var id string
	var created int64
	var createdBy string
	err := s.q(ctx).QueryRowContext(ctx, `SELECT id, created_at, created_by FROM trust_balance_cache WHERE trust_account_id = $1 AND client_id = $2 AND matter_id = $3`,
		string(account), string(client), string(matter)).Scan(&id, &created, &createdBy)
	switch {
	case err == sql.ErrNoRows:
		nid, err := s.newID()
		if err != nil {
			return row, err
		}
		row.Meta = domain.Meta{ID: nid, CreatedAt: now, UpdatedAt: now, CreatedBy: actorID(who)}
		_, err = s.q(ctx).ExecContext(ctx, `INSERT INTO trust_balance_cache (id, created_at, updated_at, created_by, trust_account_id, client_id, matter_id, balance_cents, balance_day) VALUES ($1,$2,$2,$3,$4,$5,$6,$7,$8)`,
			string(nid), micro(now), string(actorID(who)), string(account), string(client), string(matter), cents, day)
		return row, err
	case err != nil:
		return row, err
	}
	row.Meta = domain.Meta{ID: domain.ID(id), CreatedAt: fromMicro(created), UpdatedAt: now, CreatedBy: domain.ID(createdBy)}
	_, err = s.q(ctx).ExecContext(ctx, `UPDATE trust_balance_cache SET balance_cents = $1, updated_at = $2, balance_day = $3 WHERE id = $4`, cents, micro(now), day, id)
	return row, err
}

// cacheRow reads the current per-matter cache row. ok is false when there is none.
func (s *Service) cacheRow(ctx context.Context, account, client, matter domain.ID) (domain.TrustBalance, string, bool, error) {
	row := domain.TrustBalance{TrustAccountID: account, ClientID: client, MatterID: matter}
	var id, createdBy, day string
	var created, updated, cents int64
	err := s.q(ctx).QueryRowContext(ctx, `SELECT id, created_at, created_by, updated_at, balance_cents, balance_day FROM trust_balance_cache WHERE trust_account_id = $1 AND client_id = $2 AND matter_id = $3`,
		string(account), string(client), string(matter)).Scan(&id, &created, &createdBy, &updated, &cents, &day)
	if err == sql.ErrNoRows {
		return row, "", false, nil
	}
	if err != nil {
		return row, "", false, err
	}
	row.Meta = domain.Meta{ID: domain.ID(id), CreatedAt: fromMicro(created), UpdatedAt: fromMicro(updated), CreatedBy: domain.ID(createdBy)}
	row.BalanceCents = domain.Cents(cents)
	return row, day, true, nil
}

// Account reads.

// Flags are INTEGER 0/1 columns (portable SQL); the comparison reads them as booleans.
const accountCols = `id, created_at, created_by, updated_at, bank, name, iolta = 1, last_four, active = 1`

func scanAccount(sc scanner) (Account, error) {
	var a Account
	var created, updated int64
	if err := sc.Scan(&a.ID, &created, &a.CreatedBy, &updated, &a.Bank, &a.Name, &a.IOLTA, &a.LastFour, &a.Active); err != nil {
		return Account{}, err
	}
	a.CreatedAt, a.UpdatedAt = fromMicro(created), fromMicro(updated)
	return a, nil
}

func (s *Service) account(ctx context.Context, id domain.ID) (Account, error) {
	a, err := scanAccount(s.q(ctx).QueryRowContext(ctx, `SELECT `+accountCols+` FROM trust_accounts WHERE id = $1`, string(id)))
	return a, notFound(err, "trust_account")
}

func (s *Service) accounts(ctx context.Context) ([]Account, error) {
	rows, err := s.q(ctx).QueryContext(ctx, `SELECT `+accountCols+` FROM trust_accounts ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Account
	for rows.Next() {
		a, err := scanAccount(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// Flags.

const flagCols = `id, created_at, created_by, updated_at, trust_entry_id, matter_id, client_id, reason, resolved_at, resolved_by, resolution_note, scope, trust_account_id, balance_cents`

func scanFlag(sc scanner) (Flag, error) {
	var f Flag
	var created, updated, resolved int64
	var resolvedBy, account sql.NullString
	if err := sc.Scan(&f.ID, &created, &f.CreatedBy, &updated, &f.TrustEntryID, &f.entryMatter, &f.entryClient, &f.reason, &resolved, &resolvedBy, &f.ResolutionNote, &f.Scope, &account, &f.BalanceCents); err != nil {
		return Flag{}, err
	}
	f.CreatedAt, f.UpdatedAt = fromMicro(created), fromMicro(updated)
	f.Status = "open"
	if resolved != int64(0) {
		t := fromMicro(resolved)
		by := domain.ID(resolvedBy.String)
		f.Status, f.ResolvedAt, f.ResolvedBy = "resolved", &t, &by
	}
	f.entryAccount = domain.ID(account.String)
	f.expose()
	return f, nil
}

// expose sets the public ids for the flag's scope from the stored posting ids, matching
// the contract's per-scope TrustFlag shapes (additionalProperties false): a matter flag
// has matter_id and client_id, a client flag client_id, an account flag trust_account_id.
func (f *Flag) expose() {
	f.MatterID, f.ClientID, f.TrustAccountID = "", "", ""
	switch f.Scope {
	case ScopeMatter:
		f.MatterID, f.ClientID = f.entryMatter, f.entryClient
	case ScopeClient:
		f.ClientID = f.entryClient
	case ScopeAccount:
		f.TrustAccountID = f.entryAccount
	}
}

func (s *Service) flag(ctx context.Context, id domain.ID) (Flag, error) {
	f, err := scanFlag(s.q(ctx).QueryRowContext(ctx, `SELECT `+flagCols+` FROM trust_flags WHERE id = $1`, string(id)))
	return f, notFound(err, "trust_flag")
}

func (s *Service) flags(ctx context.Context) ([]Flag, error) {
	rows, err := s.q(ctx).QueryContext(ctx, `SELECT `+flagCols+` FROM trust_flags ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Flag
	for rows.Next() {
		f, err := scanFlag(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

func (s *Service) insertFlag(ctx context.Context, f Flag) error {
	var account any
	if !f.entryAccount.IsZero() {
		account = string(f.entryAccount)
	}
	_, err := s.q(ctx).ExecContext(ctx, `INSERT INTO trust_flags (id, created_at, updated_at, created_by, trust_entry_id, matter_id, client_id, reason, resolved_at, resolved_by, resolution_note, scope, trust_account_id, balance_cents)
		VALUES ($1,$2,$2,$3,$4,$5,$6,$7,0,NULL,'',$8,$9,$10)`,
		string(f.ID), micro(f.CreatedAt), string(f.CreatedBy), string(f.TrustEntryID), string(f.entryMatter), string(f.entryClient), f.reason, f.Scope, account, f.BalanceCents)
	return err
}

func (s *Service) insertFlagParts(ctx context.Context, flag domain.ID, parts scopeParts) error {
	for m, v := range parts {
		if _, err := s.q(ctx).ExecContext(ctx, `INSERT INTO trust_flag_parts (flag_id, matter_id, balance_cents) VALUES ($1,$2,$3)`, string(flag), string(m), v); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) partsQuery(ctx context.Context, q string, args ...any) (scopeParts, error) {
	rows, err := s.q(ctx).QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := scopeParts{}
	for rows.Next() {
		var m string
		var raw sql.NullString
		if err := rows.Scan(&m, &raw); err != nil {
			return nil, err
		}
		v, err := ledgerSumInt64(raw)
		if err != nil {
			return nil, err
		}
		out[domain.ID(m)] = v
	}
	return out, rows.Err()
}

// Replenishment requests.

const replCols = `id, created_at, created_by, updated_at, matter_id, client_id, amount_cents, threshold_cents, message, status, invoice_id`

func scanRepl(sc scanner) (Replenishment, error) {
	var r Replenishment
	var created, updated, threshold int64
	var invoice sql.NullString
	if err := sc.Scan(&r.ID, &created, &r.CreatedBy, &updated, &r.MatterID, &r.ClientID, &r.AmountCents, &threshold, &r.Message, &r.Status, &invoice); err != nil {
		return Replenishment{}, err
	}
	r.CreatedAt, r.UpdatedAt = fromMicro(created), fromMicro(updated)
	// threshold_cents is NOT NULL in version 1; -1 stores "no threshold" (a collections request).
	if !negative(threshold) {
		r.ThresholdCents = &threshold
	}
	if invoice.Valid && invoice.String != "" {
		id := domain.ID(invoice.String)
		r.InvoiceID = &id
	}
	return r, nil
}

func (s *Service) replenishment(ctx context.Context, id domain.ID) (Replenishment, error) {
	r, err := scanRepl(s.q(ctx).QueryRowContext(ctx, `SELECT `+replCols+` FROM trust_replenishment_requests WHERE id = $1`, string(id)))
	return r, notFound(err, "trust_replenishment")
}

func (s *Service) replenishments(ctx context.Context, matter domain.ID, status string) ([]Replenishment, error) {
	rows, err := s.q(ctx).QueryContext(ctx, `SELECT `+replCols+` FROM trust_replenishment_requests
		WHERE ($1 = '' OR matter_id = $1) AND ($2 = '' OR status = $2) ORDER BY id`, string(matter), status)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Replenishment
	for rows.Next() {
		r, err := scanRepl(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Service) insertRepl(ctx context.Context, r Replenishment) error {
	threshold := int64(-1)
	if r.ThresholdCents != nil {
		threshold = *r.ThresholdCents
	}
	var invoice any
	if r.InvoiceID != nil {
		invoice = string(*r.InvoiceID)
	}
	_, err := s.q(ctx).ExecContext(ctx, `INSERT INTO trust_replenishment_requests (id, created_at, updated_at, created_by, matter_id, client_id, amount_cents, threshold_cents, message, status, invoice_id)
		VALUES ($1,$2,$2,$3,$4,$5,$6,$7,$8,$9,$10)`,
		string(r.ID), micro(r.CreatedAt), string(r.CreatedBy), string(r.MatterID), string(r.ClientID), r.AmountCents, threshold, r.Message, r.Status, invoice)
	return err
}

// Reconciliations.

const reconCols = `id, created_at, created_by, updated_at, trust_account_id, statement_on, statement_balance_cents, ledger_total_cents, client_balance_cents, difference_cents`

func scanRecon(sc scanner) (Reconciliation, error) {
	var r Reconciliation
	var created, updated int64
	if err := sc.Scan(&r.ID, &created, &r.CreatedBy, &updated, &r.TrustAccountID, &r.StatementOn, &r.StatementBalanceCents, &r.LedgerTotalCents, &r.ClientBalancesSumCents, &r.StatementDifferenceCents); err != nil {
		return Reconciliation{}, err
	}
	r.CreatedAt, r.UpdatedAt = fromMicro(created), fromMicro(updated)
	r.ClientSumDifferenceCents = r.LedgerTotalCents - r.ClientBalancesSumCents
	return r, nil
}

func (s *Service) reconciliation(ctx context.Context, id domain.ID) (Reconciliation, error) {
	r, err := scanRecon(s.q(ctx).QueryRowContext(ctx, `SELECT `+reconCols+` FROM trust_reconciliations WHERE id = $1`, string(id)))
	return r, notFound(err, "trust_reconciliation")
}

func (s *Service) reconciliations(ctx context.Context, account domain.ID) ([]Reconciliation, error) {
	rows, err := s.q(ctx).QueryContext(ctx, `SELECT `+reconCols+` FROM trust_reconciliations WHERE ($1 = '' OR trust_account_id = $1) ORDER BY id`, string(account))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Reconciliation
	for rows.Next() {
		r, err := scanRecon(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
