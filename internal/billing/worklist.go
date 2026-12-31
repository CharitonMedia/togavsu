package billing

import (
	"context"
	"sort"
	"strings"
	"sync"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// FlatRow is one flat-fee matter on the Billing / Generate worklist.
type FlatRow struct {
	MatterID     domain.ID
	MatterNumber string
	MatterName   string
	ClientID     domain.ID
	ClientName   string
	AccountID    domain.ID
	FlatFeeCents domain.Cents
	TrustCents   domain.Cents
	// AppliedCents is what the trust service's flat-fee applications still cover on a flat
	// matter, from either page.
	AppliedCents domain.Cents
	Status       string
	InvoiceID    domain.ID
}

// HourlyRow is one hourly or mixed matter with unbilled work.
type HourlyRow struct {
	MatterID      domain.ID
	MatterNumber  string
	MatterName    string
	ClientName    string
	UnbilledCents domain.Cents
}

// Worklist is the Billing / Generate page (PRD 8.15).
type Worklist struct {
	Flat   []FlatRow
	Hourly []HourlyRow
}

// StatusLabel is the words the worklist shows for a flat-fee status.
func StatusLabel(status string) string {
	switch status {
	case FlatNeedsFee:
		return "Needs fee amount"
	case FlatAwaiting:
		return "Awaiting trust funds"
	case FlatReady:
		return "Ready to apply"
	case FlatCollected:
		return "Collected"
	}
	return status
}

func (s *Service) clientName(ctx context.Context, id domain.ID) string {
	if id.IsZero() {
		return ""
	}
	if c, err := s.d.Practice.Contact(ctx, id); err == nil {
		return c.FullName
	}
	return ""
}

// held is what client holds for the matter in one trust account.
func (s *Service) held(ctx context.Context, matter, client, account domain.ID) (domain.Cents, error) {
	bals, _, err := s.balances(ctx, matter)
	if err != nil {
		return 0, err
	}
	for _, b := range bals {
		if b.ClientID == client && b.AccountID == account {
			return b.BalanceCents, nil
		}
	}
	return 0, nil
}

// balances returns the matter's trust balances, or none when no trust service is wired.
func (s *Service) balances(ctx context.Context, matter domain.ID) ([]TrustBalance, domain.Cents, error) {
	if s.d.Trust == nil {
		return nil, 0, nil
	}
	rows, err := s.d.Trust.Balances(ctx, matter)
	if err != nil {
		return nil, 0, err
	}
	var total domain.Cents
	for _, r := range rows {
		if total, err = total.Add(r.BalanceCents); err != nil {
			return nil, 0, err
		}
	}
	return rows, total, nil
}

func flatBilled(m domain.Matter) bool {
	return m.BillingType == billingFlat || m.BillingType == billingMixed && positive(int64(m.FlatFeeCents))
}

func (s *Service) flatRow(ctx context.Context, m domain.Matter) (FlatRow, error) {
	row := FlatRow{MatterID: m.ID, MatterNumber: m.Number, MatterName: m.Name, FlatFeeCents: m.FlatFeeCents}
	bals, total, err := s.balances(ctx, m.ID)
	if err != nil {
		return FlatRow{}, err
	}
	row.TrustCents = total
	clients := s.clientParties(m.ID)
	if len(clients) > 0 {
		row.ClientID = clients[0]
	}
	var best domain.Cents
	for _, b := range bals {
		if b.BalanceCents > best && s.isClient(m.ID, b.ClientID) {
			best, row.ClientID, row.AccountID = b.BalanceCents, b.ClientID, b.AccountID
		}
	}
	row.ClientName = s.clientName(ctx, row.ClientID)
	inv, billed, err := s.flatFeeInvoice(ctx, m.ID)
	if err != nil {
		return FlatRow{}, err
	}
	if m.BillingType == billingFlat && s.d.Trust != nil {
		if row.AppliedCents, err = s.d.Trust.FlatFeeCollected(ctx, m.ID); err != nil {
			return FlatRow{}, err
		}
	}
	collected := m.BillingType == billingFlat && positive(int64(m.FlatFeeCents)) && row.AppliedCents >= m.FlatFeeCents
	if billed {
		row.InvoiceID = inv.ID
		if !collected {
			if collected, err = s.feeCollected(ctx, m, inv); err != nil {
				return FlatRow{}, err
			}
		}
	}
	remaining := m.FlatFeeCents - row.AppliedCents
	switch {
	case collected:
		row.Status = FlatCollected
	case !positive(int64(m.FlatFeeCents)):
		row.Status = FlatNeedsFee
	case best < remaining:
		// Apply posts from one client trust account, so the fee is ready only when one
		// account covers it; funds split across accounts stay Awaiting.
		row.Status = FlatAwaiting
	default:
		row.Status = FlatReady
	}
	return row, nil
}

// feeCollected reports whether the matter fee billed on inv is collected: the invoice is paid,
// or, on a mixed matter, completed Apply flat fee transfers on it cover the fee line. A flat
// matter's fee is collected from the trust service's flat-fee applications instead (flatRow),
// the record trust's own Apply flat fee keeps, so neither page can apply it twice. The fee
// may share an invoice with expenses or time, so a balance left by those lines does not keep
// the fee uncollected.
func (s *Service) feeCollected(ctx context.Context, m domain.Matter, inv Invoice) (bool, error) {
	if m.BillingType == billingFlat {
		// A paid flat-matter invoice is not proof: the fee may have been written off. Only
		// trust's record collects it.
		return false, nil
	}
	if inv.Status == StatusPaid {
		return true, nil
	}
	pays, err := listOf[Payment](ctx, s.d.Store, kindPayment)
	if err != nil {
		return false, err
	}
	var applied domain.Cents
	for _, p := range pays {
		if p.InvoiceID == inv.ID && p.MatterFee && p.Status == PayCompleted {
			if applied, err = applied.Add(p.AmountCents); err != nil {
				return false, err
			}
		}
	}
	return positive(int64(applied)) && applied >= inv.matterFeeCents(), nil
}

// Worklist lists flat-fee matters with their status and hourly or mixed matters with unbilled work.
func (s *Service) Worklist(ctx context.Context, p domain.Principal) (Worklist, error) {
	if err := s.readBilling(ctx, p, ""); err != nil {
		return Worklist{}, err
	}
	out := Worklist{Flat: []FlatRow{}, Hourly: []HourlyRow{}}
	for _, m := range s.mattersByNumber() {
		if m.Status == matterClosed {
			continue
		}
		ok, err := s.visible(ctx, p, m.ID)
		if err != nil {
			return Worklist{}, err
		}
		if !ok {
			continue
		}
		if flatBilled(m) {
			row, err := s.flatRow(ctx, m)
			if err != nil {
				return Worklist{}, err
			}
			out.Flat = append(out.Flat, row)
		}
		if m.BillingType != billingFlat {
			lines, _, _, err := s.pending(ctx, m, "", "")
			if err != nil {
				return Worklist{}, err
			}
			var total domain.Cents
			for _, l := range lines {
				if l.MatterFee {
					continue
				}
				if total, err = total.Add(l.AmountCents); err != nil {
					return Worklist{}, err
				}
			}
			if positive(int64(total)) && (m.BillingType == billingHourly || m.BillingType == billingMixed) {
				var client string
				if c := s.clientParties(m.ID); len(c) > 0 {
					client = s.clientName(ctx, c[0])
				}
				out.Hourly = append(out.Hourly, HourlyRow{MatterID: m.ID, MatterNumber: m.Number, MatterName: m.Name, ClientName: client, UnbilledCents: total})
			}
		}
	}
	return out, nil
}

// mattersByNumber returns practice matters in matter-number order.
func (s *Service) mattersByNumber() []domain.Matter {
	rows := s.d.Practice.Matters()
	// Sort indexes, then copy each matter once: sorting the matters themselves moved
	// 20,000 large structs around per request (AC-017). The id breaks number ties.
	idx := make([]int, len(rows))
	for i := range idx {
		idx[i] = i
	}
	sort.Slice(idx, func(i, j int) bool {
		a, b := &rows[idx[i]], &rows[idx[j]]
		if a.Number != b.Number {
			return a.Number < b.Number
		}
		return a.ID < b.ID
	})
	out := make([]domain.Matter, len(rows))
	for i, k := range idx {
		out[i] = rows[k]
	}
	return out
}

// ApplyFlatFee moves the confirmed flat fee from the client's trust funds to operating at the
// earning milestone. An admin, attorney or staff member can post it, as with any trust
// withdrawal. The fee is billed on a flat-fee invoice, or on the invoice that already bills it
// with expenses or time, and the transfer is marked as the fee's, so the row shows Collected
// and a second apply is refused even while the invoice's other lines are unpaid.
func (s *Service) ApplyFlatFee(ctx context.Context, p domain.Principal, matter, client, account domain.ID, amount domain.Cents) (TrustPosted, Invoice, error) {
	if err := amountField("amount_cents", amount); err != nil {
		return TrustPosted{}, Invoice{}, err
	}
	if account.IsZero() {
		return TrustPosted{}, Invoice{}, domain.Invalid("trust_account_id", "Pick a trust account.")
	}
	if err := s.allow(ctx, p, domain.ResTrust, domain.ActionTrustWithdraw, matter); err != nil {
		return TrustPosted{}, Invoice{}, err
	}
	if s.d.Trust == nil {
		return TrustPosted{}, Invoice{}, ErrTrustUnavailable
	}
	var posted TrustPosted
	var out Invoice
	err := s.write(ctx, p, func(t *txn) error {
		m, err := s.matter(t.ctx, matter)
		if err != nil {
			return err
		}
		if !flatBilled(m) {
			return domain.Conflict("This matter doesn't bill a flat fee.")
		}
		if err := s.syncFlatFee(t, m); err != nil {
			return err
		}
		row, err := s.flatRow(t.ctx, m)
		if err != nil {
			return err
		}
		if row.Status != FlatReady {
			return domain.Conflict("The flat fee isn't ready to apply. Its status is " + StatusLabel(row.Status) + ".")
		}
		if positive(int64(row.AppliedCents)) {
			return domain.Conflict("Part of this flat fee was applied from the matter's trust page. Apply the rest there.")
		}
		if amount != m.FlatFeeCents {
			return domain.Invalid("amount_cents", "The amount must match the matter's flat fee, "+money(m.FlatFeeCents)+".")
		}
		if !s.isClient(m.ID, client) {
			return domain.Invalid("client_id", "Pick a client on this matter.")
		}
		have, err := s.held(t.ctx, m.ID, client, account)
		if err != nil {
			return err
		}
		if have < amount {
			return domain.Conflict("This client has only " + money(have) + " in that trust account, less than the " + money(amount) + " fee.")
		}
		inv, billed, err := s.flatFeeInvoice(t.ctx, m.ID)
		if err != nil {
			return err
		}
		if billed {
			if inv, err = s.lockedInvoice(t, inv.ID); err != nil {
				return err
			}
		}
		if billed && !inv.Open() {
			return domain.Conflict("The flat fee is on draft invoice " + inv.Number + ". Approve and send that invoice, then apply the fee.")
		}
		if billed && inv.BalanceDueCents < amount {
			return domain.Conflict("Invoice " + inv.Number + " owes less than the flat fee. Apply trust from the invoice instead.")
		}
		if !billed {
			if inv, err = s.flatInvoice(t, m); err != nil {
				return err
			}
		}
		desc := "Flat fee earned: " + m.Name
		if m.BillingType != billingFlat {
			// The trust service's flat-fee record covers flat matters only; a mixed matter's
			// fee is applied here alone, as a transfer marked as the fee's.
			_, posted, err = s.transfer(t, inv, client, account, amount, desc, true, "")
		} else {
			_, posted, err = s.applyFlatFee(t, inv, client, account, amount, desc, "")
		}
		if err != nil {
			return err
		}
		out, err = s.invoice(t.ctx, inv.ID)
		return err
	})
	return posted, out, err
}

// applyFlatFee posts a flat matter's fee through the trust service's ApplyFlatFee, which
// records the application trust's own page and worklist read and refuses a second apply,
// and records the matching operating payment on inv.
//
// Billing's checks read trust's flat-fee record before trust's lock is held, and billing's
// mutex does not serialize trust-page applies, so a partial apply on the trust page can
// commit between those checks and this post (trust caps the amount at what is left of the
// fee, so only a race that stays within the fee gets this far). Once trust's ApplyFlatFee
// returns inside billing's transaction, that transaction holds trust's account lock, so the
// record read again here is final: if it is not exactly what billing read plus this amount,
// or it exceeds the matter's flat fee, the write fails and rolls back with the trust entry,
// and nothing leaves trust twice.
func (s *Service) applyFlatFee(t *txn, inv Invoice, client, account domain.ID, amount domain.Cents, desc, effectiveOn string) (Payment, TrustPosted, error) {
	// The invoice is locked before trust is, as in every billing write that posts to trust.
	if err := s.lockInvoice(t, inv.ID); err != nil {
		return Payment{}, TrustPosted{}, err
	}
	meta, err := t.stampedMeta()
	if err != nil {
		return Payment{}, TrustPosted{}, err
	}
	m, err := s.matter(t.ctx, inv.MatterID)
	if err != nil {
		return Payment{}, TrustPosted{}, err
	}
	prior, err := s.d.Trust.FlatFeeCollected(t.ctx, m.ID)
	if err != nil {
		return Payment{}, TrustPosted{}, err
	}
	want, err := prior.Add(amount)
	if err != nil {
		return Payment{}, TrustPosted{}, err
	}
	if want > m.FlatFeeCents {
		return Payment{}, TrustPosted{}, domain.Conflict("Someone applied this flat fee on the trust page while you were working. Check the invoice before you try again.")
	}
	posted, err := s.d.Trust.ApplyFlatFee(t.ctx, t.p, FlatFeeApplication{MatterID: m.ID, ClientID: client, AccountID: account, AmountCents: amount, InvoiceID: inv.ID, EffectiveOn: effectiveOn})
	if err != nil {
		return Payment{}, TrustPosted{}, err
	}
	after, err := s.d.Trust.FlatFeeCollected(t.ctx, m.ID)
	if err != nil {
		return Payment{}, TrustPosted{}, err
	}
	if after != want || after > m.FlatFeeCents {
		// ponytail: ceiling: rollback undoes the trust entry only when trust joined billing's
		// transaction (TrustLink on the shared pool, as wired); an unjoined trust has already
		// committed it, and the next sync credits it. Upgrade trigger: trust runs on
		// a separate pool or service.
		return Payment{}, TrustPosted{}, domain.Conflict("Someone applied this flat fee on the trust page while you were working. Check the invoice before you try again.")
	}
	return s.transferred(t, meta, inv, client, account, amount, desc, true, effectiveOn, posted)
}

// flatInvoice writes an approved, sent invoice for the matter's flat fee.
func (s *Service) flatInvoice(t *txn, m domain.Matter) (Invoice, error) {
	meta, err := s.meta(t.p)
	if err != nil {
		return Invoice{}, err
	}
	issued := s.today(t.ctx)
	number, err := s.nextNumber(t.ctx, issued)
	if err != nil {
		return Invoice{}, err
	}
	now := s.now()
	inv := Invoice{
		Lines: []Line{matterFeeLine(m)},
		DueOn: issued, ApprovedBy: actor(t.p), ApprovedAt: &now, MatterName: m.Name, MatterNum: m.Number,
	}
	inv.Invoice = domain.Invoice{
		Meta: meta, MatterID: m.ID, Number: number, IssuedOn: issued, Status: StatusSent, SentAt: now.UnixMicro(),
		ClientMessage: s.setting(t.ctx, "billing.default_client_message"),
	}
	if err := recompute(&inv); err != nil {
		return Invoice{}, err
	}
	if err := t.putInvoice(inv); err != nil {
		return Invoice{}, err
	}
	if err := t.created("invoice", inv.ID, inv, "flat fee applied from trust"); err != nil {
		return Invoice{}, err
	}
	return inv, t.event("invoice.drafted", "invoice", inv.ID, m.ID, "Flat-fee invoice "+number+" issued", false)
}

// Overdue lists open invoices past their due date, oldest first. Zero-fee matters are omitted.
func (s *Service) Overdue(ctx context.Context, p domain.Principal) ([]Invoice, error) {
	var every int
	return s.overdue(ctx, p, every)
}

// overdue lists open invoices past due, oldest due date first, stopping after max
// (zero lists every one). Only sent or viewed invoices due before today are read.
func (s *Service) overdue(ctx context.Context, p domain.Principal, max int) ([]Invoice, error) {
	return s.Invoices(ctx, p, InvoiceFilter{Heads: true, Statuses: []string{StatusSent, StatusViewed}, DueBefore: s.today(ctx), ByDue: true, Max: max,
		Keep: func(r Invoice) bool { return r.Open() && !s.zeroFee(r.MatterID) }})
}

// FundedSource is one eligible trust account for Apply trust: the client, the account
// label, the matter, and the funds available in that account now.
type FundedSource struct {
	TrustBalance
	ClientName   string
	AccountLabel string
	MatterLabel  string
}

// Collections is the panel on a sent invoice with a balance: funded accounts for Apply trust,
// with the default client and account only when exactly one account holds funds.
type Collections struct {
	Show          bool
	Funded        []FundedSource
	DefaultClient domain.ID
	DefaultAcct   domain.ID
	Balance       domain.Cents
	// Suggested prefills Apply trust: the balance due, or the default account's funds if less.
	Suggested domain.Cents
	// MatterLabel is the invoice matter, shown with each funding choice.
	MatterLabel string
}

// NeedChoice reports whether Apply trust must wait for an explicit funding-account pick.
func (c Collections) NeedChoice() bool {
	n := len(c.Funded)
	return !isZero(int64(n)) && !onlyOne(n)
}

// CollectionsFor builds the panel. Zero-fee matters drop out of collections.
func (s *Service) CollectionsFor(ctx context.Context, p domain.Principal, inv Invoice) (Collections, error) {
	out := Collections{Balance: inv.BalanceDueCents, Suggested: inv.BalanceDueCents}
	if !inv.Open() || s.zeroFee(inv.MatterID) {
		return out, nil
	}
	if err := s.readInvoice(ctx, p, inv); err != nil {
		return Collections{}, err
	}
	out.Show = true
	out.MatterLabel = matterLabel(inv)
	bals, _, err := s.balances(ctx, inv.MatterID)
	if err != nil {
		return Collections{}, err
	}
	active, listed, err := s.activeTrustAccounts(ctx)
	if err != nil {
		return Collections{}, err
	}
	var eligible []TrustBalance
	for _, b := range bals {
		if positive(int64(b.BalanceCents)) && s.isClient(inv.MatterID, b.ClientID) {
			if listed && !active[b.AccountID] {
				continue
			}
			eligible = append(eligible, b)
		}
	}
	if len(eligible) == 0 {
		return out, nil
	}
	labels, err := s.trustAccountLabels(ctx)
	if err != nil {
		return Collections{}, err
	}
	for _, b := range eligible {
		label := labels[b.AccountID]
		if label == "" {
			label = string(b.AccountID)
		}
		out.Funded = append(out.Funded, FundedSource{
			TrustBalance: b,
			ClientName:   s.clientName(ctx, b.ClientID),
			AccountLabel: label,
			MatterLabel:  out.MatterLabel,
		})
	}
	if onlyOne(len(out.Funded)) {
		out.DefaultClient, out.DefaultAcct = out.Funded[0].ClientID, out.Funded[0].AccountID
		out.Suggested = min(out.Balance, out.Funded[0].BalanceCents)
	}
	return out, nil
}

func matterLabel(inv Invoice) string {
	switch {
	case inv.MatterNum != "" && inv.MatterName != "":
		return inv.MatterNum + " " + inv.MatterName
	case inv.MatterName != "":
		return inv.MatterName
	default:
		return inv.MatterNum
	}
}

func trustAccountLabel(a TrustAccount) string {
	var parts []string
	if a.Bank != "" {
		parts = append(parts, a.Bank)
	}
	switch {
	case a.Name != "" && a.LastFour != "":
		parts = append(parts, a.Name+" ****"+a.LastFour)
	case a.Name != "":
		parts = append(parts, a.Name)
	case a.LastFour != "":
		parts = append(parts, "****"+a.LastFour)
	}
	if len(parts) == 0 {
		return string(a.ID)
	}
	return strings.Join(parts, " · ")
}

func shortAccountID(id domain.ID) string {
	s := string(id)
	suffix := "12345678"
	if len(s) > len(suffix) {
		return s[len(s)-len(suffix):]
	}
	return s
}

// trustAccountRows lists every named account the seam can read, including deactivated ones.
func (s *Service) trustAccountRows(ctx context.Context) ([]TrustAccount, error) {
	if all, ok := s.d.Trust.(AllTrustAccounts); ok {
		return all.AllAccounts(ctx, domain.SystemPrincipal())
	}
	if ta, ok := s.d.Trust.(TrustAccounts); ok {
		return ta.Accounts(ctx, domain.SystemPrincipal())
	}
	return nil, nil
}

// activeTrustAccounts is the set of accounts that may fund an invoice. listed is false
// when the trust seam cannot name accounts, in which case eligibility stays on balances.
func (s *Service) activeTrustAccounts(ctx context.Context) (map[domain.ID]bool, bool, error) {
	ta, ok := s.d.Trust.(TrustAccounts)
	if !ok {
		return nil, false, nil
	}
	rows, err := ta.Accounts(ctx, domain.SystemPrincipal())
	if err != nil {
		return nil, true, err
	}
	out := map[domain.ID]bool{}
	for _, a := range rows {
		out[a.ID] = true
	}
	return out, true, nil
}

// trustLabelCacheKey holds a request-scoped label map so a payment list loads
// AllAccounts at most once.
type trustLabelCacheKey struct{}

type trustLabelCache struct {
	once   sync.Once
	labels map[domain.ID]string
	err    error
}

func withTrustAccountLabelCache(ctx context.Context) context.Context {
	if _, ok := ctx.Value(trustLabelCacheKey{}).(*trustLabelCache); ok {
		return ctx
	}
	return context.WithValue(ctx, trustLabelCacheKey{}, &trustLabelCache{})
}

// trustAccountLabels names each trust account, including deactivated ones. The read runs as
// the system, as Balances does, so a staff member who may see billing gets the same labels
// as an attorney. Two accounts that would otherwise share a label get a short id suffix.
// When ctx carries a request cache, AllAccounts runs at most once for that request.
func (s *Service) trustAccountLabels(ctx context.Context) (map[domain.ID]string, error) {
	if c, _ := ctx.Value(trustLabelCacheKey{}).(*trustLabelCache); c != nil {
		c.once.Do(func() {
			c.labels, c.err = s.loadTrustAccountLabels(ctx)
		})
		return c.labels, c.err
	}
	return s.loadTrustAccountLabels(ctx)
}

func (s *Service) loadTrustAccountLabels(ctx context.Context) (map[domain.ID]string, error) {
	out := map[domain.ID]string{}
	rows, err := s.trustAccountRows(ctx)
	if err != nil {
		return nil, err
	}
	counts := map[string]int{}
	for _, a := range rows {
		label := trustAccountLabel(a)
		out[a.ID] = label
		counts[label]++
	}
	for _, a := range rows {
		if !onlyOne(counts[out[a.ID]]) {
			out[a.ID] = out[a.ID] + " · " + shortAccountID(a.ID)
		}
	}
	return out, nil
}

func trustPaymentLabel(labels map[domain.ID]string, err error, id domain.ID) string {
	if id.IsZero() {
		return ""
	}
	if err != nil {
		return string(id)
	}
	if label := labels[id]; label != "" {
		return label
	}
	return string(id)
}

// TrustAccountLabel is the display name of one trust account, or the id when the seam
// cannot list accounts.
func (s *Service) TrustAccountLabel(ctx context.Context, id domain.ID) string {
	if id.IsZero() {
		return ""
	}
	labels, err := s.trustAccountLabels(ctx)
	return trustPaymentLabel(labels, err, id)
}

// Summary is a matter's billing numbers for At a Glance and the close screen.
type Summary struct {
	TimeMinutes   int64
	TimeEntries   int
	UnbilledCents domain.Cents
	Invoices      int
	UnpaidCents   domain.Cents
}

// MatterTime is the matter's logged minutes and entry count. Each entry counts at the
// increment length saved on it, so a later change to the firm's increment leaves it alone.
func (s *Service) MatterTime(ctx context.Context, p domain.Principal, matter domain.ID) (minutes int64, entries int, err error) {
	if err := s.readBilling(ctx, p, matter); err != nil {
		return minutes, entries, err
	}
	rows, _, err := findOf[TimeEntry](ctx, s.d.Store, kindTime, Where{MatterID: matter})
	if err != nil {
		return minutes, entries, err
	}
	for _, e := range rows {
		if e.MatterID == matter {
			entries++
			minutes += e.Minutes()
		}
	}
	return minutes, entries, nil
}

// MatterSummary returns the matter's billing summary.
func (s *Service) MatterSummary(ctx context.Context, p domain.Principal, matter domain.ID) (Summary, error) {
	if err := s.readBilling(ctx, p, matter); err != nil {
		return Summary{}, err
	}
	m, err := s.matter(ctx, matter)
	if err != nil {
		return Summary{}, err
	}
	var out Summary
	if out.TimeMinutes, out.TimeEntries, err = s.MatterTime(ctx, p, matter); err != nil {
		return Summary{}, err
	}
	lines, _, _, err := s.pending(ctx, m, "", "")
	if err != nil {
		return Summary{}, err
	}
	for _, l := range lines {
		if out.UnbilledCents, err = out.UnbilledCents.Add(l.AmountCents); err != nil {
			return Summary{}, err
		}
	}
	invs, err := invoiceHeads(ctx, s.d.Store, Where{MatterID: matter})
	if err != nil {
		return Summary{}, err
	}
	for _, inv := range invs {
		if inv.MatterID != matter || inv.Status == StatusVoid {
			continue
		}
		out.Invoices++
		if inv.Open() {
			if out.UnpaidCents, err = out.UnpaidCents.Add(inv.BalanceDueCents); err != nil {
				return Summary{}, err
			}
		}
	}
	return out, nil
}
