package trust

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/settings"
)

// Sign-off, reopen and the report (PRD batch 3 sections 7.7 and 7.8).
//
// Signing a reconciliation writes one append-only trust_reconciliation_signoffs row that
// freezes every worksheet figure and every match group in the period, and saves the
// report PDF on the core's files. From then on the matches in the period can't change.
// An admin reopens a signed version with a reason: that writes a reopen row and a new,
// unsigned trust_reconciliations row through the Reconcile service, and the signed
// version and its report stay. Signing the new row makes the next version.
//
// Access: signing needs a role listed in trust.recon_signoff_roles (default attorney
// and admin); reopening needs the admin role; reading needs trust read.

// Sign-off row actions.
const (
	signoffAction = "signoff"
	reopenAction  = "reopen"
)

// Report sections, each one CSV export.
const (
	SectionSummary     = "summary"
	SectionInTransit   = "deposits_in_transit"
	SectionOutstanding = "outstanding_checks"
	SectionClients     = "client_balances"
	SectionDifferences = "differences"
	SectionMatches     = "match_groups"
)

// ReportSections lists the CSV sections in report order.
var ReportSections = []string{SectionSummary, SectionInTransit, SectionOutstanding, SectionClients, SectionDifferences, SectionMatches}

// Signoff is one signed version of a reconciliation with its frozen figures.
type Signoff struct {
	ID               domain.ID  `json:"id"`
	ReconciliationID domain.ID  `json:"reconciliation_id"`
	TrustAccountID   domain.ID  `json:"trust_account_id"`
	StatementOn      string     `json:"statement_on"`
	Version          int        `json:"version"`
	SignedAt         time.Time  `json:"signed_at"`
	SignedBy         domain.ID  `json:"signed_by"`
	SignerName       string     `json:"signer_name"`
	Balanced         bool       `json:"balanced"`
	Explanation      string     `json:"explanation"`
	ReportFileID     domain.ID  `json:"report_file_id"`
	ReportVersionID  domain.ID  `json:"report_version_id"`
	Reopened         bool       `json:"reopened"`
	ReopenedAt       *time.Time `json:"reopened_at"`
	ReopenedBy       *domain.ID `json:"reopened_by"`
	ReopenedByName   string     `json:"reopened_by_name,omitempty"`
	ReopenReason     string     `json:"reopen_reason,omitempty"`
	// NextReconciliationID is the unsigned row the reopen wrote for the next version.
	NextReconciliationID *domain.ID    `json:"next_reconciliation_id"`
	Worksheet            Worksheet     `json:"worksheet"`
	MatchGroups          []SignedMatch `json:"match_groups"`
}

// SignedMatch is one match group as it stood at signing, with the bank lines and ledger
// entries written out so the report reads without looking anything up.
type SignedMatch struct {
	ID            domain.ID   `json:"id"`
	Automatic     bool        `json:"automatic"`
	AmountCents   int64       `json:"amount_cents"`
	BankLineIDs   []domain.ID `json:"bank_line_ids"`
	LedgerIDs     []domain.ID `json:"ledger_ids"`
	BankLines     []string    `json:"bank_lines"`
	LedgerEntries []string    `json:"ledger_entries"`
}

// SignoffInput is ReconciliationSignoffWrite.
type SignoffInput struct {
	Explanation string `json:"explanation"`
}

// ReopenInput is ReconciliationReopenWrite.
type ReopenInput struct {
	Reason string `json:"reason"`
}

// ReopenResult is what a reopen did: the signed version, now reopened, and the new
// unsigned reconciliation for the next version.
type ReopenResult struct {
	Reopened       Signoff        `json:"reopened"`
	Reconciliation Reconciliation `json:"reconciliation"`
}

// signoffSnapshot is the frozen part of a sign-off row.
type signoffSnapshot struct {
	Worksheet   Worksheet     `json:"worksheet"`
	MatchGroups []SignedMatch `json:"match_groups"`
}

// signoffRow is one trust_reconciliation_signoffs row.
type signoffRow struct {
	ID, CreatedBy, Account, Reconciliation domain.ID
	CreatedAt                              time.Time
	StatementOn, Action, Person            string
	Version                                int
	Balanced                               bool
	Explanation, Snapshot                  string
	FileID, VersionID, SignoffID, Next     domain.ID
}

const signoffCols = `id, created_at, created_by, trust_account_id, reconciliation_id, to_char(statement_on, 'YYYY-MM-DD'), action, version, person_name, balanced,
	explanation, snapshot, COALESCE(report_file_id, ''), COALESCE(report_version_id, ''), COALESCE(signoff_id, ''), COALESCE(next_reconciliation_id, '')`

func scanSignoff(sc scanner) (signoffRow, error) {
	var r signoffRow
	err := sc.Scan(&r.ID, &r.CreatedAt, &r.CreatedBy, &r.Account, &r.Reconciliation, &r.StatementOn, &r.Action, &r.Version, &r.Person, &r.Balanced,
		&r.Explanation, &r.Snapshot, &r.FileID, &r.VersionID, &r.SignoffID, &r.Next)
	r.CreatedAt = r.CreatedAt.UTC()
	return r, err
}

// signoffReads counts completed trust_reconciliation_signoffs queries. History
// tests use it to keep one request on a single snapshot read.
var signoffReads atomic.Uint64

func noteSignoffRead() { signoffReads.Add(uint64(len("x"))) }

// signoffRows reads an account's sign-off and reopen rows, oldest first.
func (s *Service) signoffRows(ctx context.Context, account domain.ID) ([]signoffRow, error) {
	noteSignoffRead()
	rows, err := s.q(ctx).QueryContext(ctx, `SELECT `+signoffCols+` FROM trust_reconciliation_signoffs WHERE trust_account_id = $1 ORDER BY created_at, id`, string(account))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []signoffRow
	for rows.Next() {
		r, err := scanSignoff(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// liveSignoffs are the sign-off rows no reopen has ended.
func liveSignoffs(rows []signoffRow) []signoffRow {
	reopened := map[domain.ID]bool{}
	for _, r := range rows {
		if r.Action == reopenAction {
			reopened[r.SignoffID] = true
		}
	}
	var out []signoffRow
	for _, r := range rows {
		if r.Action == signoffAction && !reopened[r.ID] {
			out = append(out, r)
		}
	}
	return out
}

// liveSignoff is the sign-off row for end that no reopen has ended.
func (s *Service) liveSignoff(ctx context.Context, account domain.ID, end string) (*signoffRow, error) {
	rows, err := s.signoffRows(ctx, account)
	if err != nil {
		return nil, err
	}
	for _, row := range liveSignoffs(rows) {
		if row.StatementOn == end {
			found := row
			return &found, nil
		}
	}
	return nil, nil
}

// currentSignedWorksheetTyped is the typed balance the current worksheet uses when
// the person did not type one. A live sign-off keeps its signed statement balance
// until a statement for that date is imported after the sign-off. Nil means the
// worksheet should use the latest imported statement balance, if there is one.
func (s *Service) currentSignedWorksheetTyped(ctx context.Context, account domain.ID, end string) (*int64, error) {
	live, err := s.liveSignoff(ctx, account, end)
	if err != nil || live == nil {
		return nil, err
	}
	latest, err := s.latestImportedStatement(ctx, account, end)
	if err != nil {
		return nil, err
	}
	if latest != nil && latest.CreatedAt.After(live.CreatedAt) {
		return nil, nil
	}
	rec, err := s.reconciliation(ctx, live.Reconciliation)
	if err != nil {
		return nil, err
	}
	v := rec.StatementBalanceCents
	return &v, nil
}

// signedThrough is the latest statement date signed and not reopened on the account.
func (s *Service) signedThrough(ctx context.Context, account domain.ID) (string, error) {
	rows, err := s.signoffRows(ctx, account)
	if err != nil {
		return "", err
	}
	var end string
	for _, r := range liveSignoffs(rows) {
		if r.StatementOn > end {
			end = r.StatementOn
		}
	}
	return end, nil
}

// inSignedPeriod reports whether a bank line falls in a signed period.
func (b *book) inSignedPeriod(l BankLine) bool {
	return b.signedThrough != "" && l.PostedOn <= b.signedThrough
}

// matchLocked refuses a change to a match that belongs to a signed period: one with a
// bank line posted on or before the signed date, or, with no bank line, a ledger entry
// booked on or before it. A ledger entry from the period may still clear against a
// later bank line, as an outstanding check does.
func (b *book) matchLocked(lines, ledger []domain.ID) error {
	if b.signedThrough == "" {
		return nil
	}
	for _, id := range lines {
		if l, ok := b.line(id); ok && b.inSignedPeriod(l) {
			return domain.Conflict("The bank line from " + l.PostedOn + " is in the reconciliation signed for " + b.signedThrough +
				", so its matches can't change. An admin can reopen that reconciliation first.")
		}
	}
	if len(lines) > 0 {
		return nil
	}
	for _, id := range ledger {
		if e, ok := b.entry(id); ok && e.BookOn <= b.signedThrough {
			return domain.Conflict("The ledger entry from " + e.BookOn + " is in the reconciliation signed for " + b.signedThrough +
				", so its matches can't change. An admin can reopen that reconciliation first.")
		}
	}
	return nil
}

// periodGroups are the live match groups in the period through end: groups with a bank
// line posted on or before end, and groups of entries alone booked on or before it.
func (b *book) periodGroups(end string) []Match {
	out := []Match{}
	for _, m := range b.groups {
		in := false
		if len(m.BankLineIDs) == 0 {
			in = true
			for _, id := range m.LedgerIDs {
				if e, ok := b.entry(id); ok && e.BookOn > end {
					in = false
				}
			}
		}
		for _, id := range m.BankLineIDs {
			if l, ok := b.line(id); ok && l.PostedOn <= end {
				in = true
			}
		}
		if in {
			out = append(out, *m)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// signRoles reads trust.recon_signoff_roles.
func (s *Service) signRoles(ctx context.Context) ([]domain.Role, error) {
	raw, err := s.settings.Get(ctx, "trust.recon_signoff_roles")
	if err != nil {
		return nil, err
	}
	return settings.RoleList(raw)
}

// allowRead is the first check on every sign-off call: trust read, not a client.
func (s *Service) allowRead(ctx context.Context, who domain.Principal) error {
	if clientOnly(who) {
		return domain.Forbidden("role does not allow this trust operation")
	}
	return s.allow(ctx, who, domain.ResTrust, domain.ActionRead, "")
}

// allowSign checks that who holds a role the firm lists in trust.recon_signoff_roles.
func (s *Service) allowSign(ctx context.Context, who domain.Principal) error {
	if err := s.allowRead(ctx, who); err != nil {
		return err
	}
	// A person signs. A module's own service token has no person behind it.
	if who.UserID.IsZero() {
		return domain.Forbidden("A person at the firm signs trust reconciliations.")
	}
	roles, err := s.signRoles(ctx)
	if err != nil {
		return err
	}
	for _, r := range roles {
		if who.HasRole(r) {
			return nil
		}
	}
	return domain.Forbidden("Your role can't sign trust reconciliations. An admin can add it to Who can sign reconciliations on the Trust tab of the Administrative page.")
}

// CanSign reports whether who may sign reconciliations, for the screens.
func (s *Service) CanSign(ctx context.Context, who domain.Principal) bool {
	return s.allowSign(ctx, who) == nil
}

// allowReopen checks that who is an admin with trust read.
func (s *Service) allowReopen(ctx context.Context, who domain.Principal) error {
	if err := s.allowRead(ctx, who); err != nil {
		return err
	}
	if !who.HasRole(domain.RoleAdmin) {
		return domain.Forbidden("Only an admin can reopen a signed reconciliation.")
	}
	return nil
}

// unbalancedAllowed reads trust.recon_allow_unbalanced_signoff.
func (s *Service) unbalancedAllowed(ctx context.Context) (bool, error) {
	raw, err := s.settings.Get(ctx, "trust.recon_allow_unbalanced_signoff")
	if err != nil {
		return false, err
	}
	return raw == "true", nil
}

// personName is the name of who, for the report and the history.
func (s *Service) personName(ctx context.Context, who domain.Principal) string {
	if who.UserID.IsZero() || s.users == nil {
		return "System"
	}
	u, err := s.users.Get(ctx, who.UserID)
	if err != nil || strings.TrimSpace(u.Name) == "" {
		return "Unknown user"
	}
	return u.Name
}

// SignReconciliation signs one stored reconciliation (PRD 7.7): the worksheet on its
// statement date with its statement balance is frozen with the period's match groups,
// and the report PDF is saved. Every imported bank line in the period must be matched.
// A reconciliation that doesn't balance needs an explanation, and is refused when
// trust.recon_allow_unbalanced_signoff is off.
func (s *Service) SignReconciliation(ctx context.Context, who domain.Principal, id domain.ID, in SignoffInput, key string) (Signoff, error) {
	if err := s.allowRead(ctx, who); err != nil {
		return Signoff{}, err
	}
	var out Signoff
	var events []Event
	joined, err := s.tx(ctx, func(ctx context.Context) error {
		if err := s.lock(ctx); err != nil {
			return err
		}
		r, err := s.reconciliation(ctx, id)
		if err != nil {
			return err
		}
		if err := s.allowSign(ctx, who); err != nil {
			return err
		}
		out, _, err = idem(ctx, s, who, "trust.signoff/"+string(id), key, in, func() (Signoff, error) {
			so, err := s.signOne(ctx, who, r, in.Explanation)
			events = []Event{signedEvent(so)}
			return so, err
		})
		return err
	})
	if err != nil {
		return Signoff{}, err
	}
	s.publish(ctx, joined, stampActors(who, events))
	return out, nil
}

// SignWorksheetInput is the worksheet's Sign off form: the account, the statement end
// date, the balance typed in (nil uses the imported statement's) and the explanation.
type SignWorksheetInput struct {
	TrustAccountID        domain.ID
	EndOn                 string
	StatementBalanceCents *int64
	Explanation           string
}

// SignWorksheet saves a reconciliation for the worksheet through the Reconcile service
// and signs it, in one transaction, so a refused sign-off stores nothing.
func (s *Service) SignWorksheet(ctx context.Context, who domain.Principal, in SignWorksheetInput, key string) (Signoff, error) {
	if err := s.allowRead(ctx, who); err != nil {
		return Signoff{}, err
	}
	if !validDate(in.EndOn) {
		return Signoff{}, domain.Invalid("end", "Enter the statement end date as YYYY-MM-DD.")
	}
	var out Signoff
	var events []Event
	joined, err := s.tx(ctx, func(ctx context.Context) error {
		if err := s.lock(ctx); err != nil {
			return err
		}
		b, _, err := s.readBook(ctx, who, in.TrustAccountID)
		if err != nil {
			return err
		}
		if err := s.allowSign(ctx, who); err != nil {
			return err
		}
		out, _, err = idem(ctx, s, who, "trust.signoff_worksheet", key, in, func() (Signoff, error) {
			bal := in.StatementBalanceCents
			if bal == nil {
				ws, err := s.buildWorksheet(ctx, b, in.EndOn, nil)
				if err != nil {
					return Signoff{}, err
				}
				bal = ws.StatementBalanceCents
			}
			if bal == nil {
				return Signoff{}, domain.Invalid("statement_balance", "Type the statement balance, or import the statement that ends on this date.")
			}
			r, err := s.reconcileOne(ctx, who, ReconcileInput{TrustAccountID: in.TrustAccountID, StatementOn: in.EndOn, StatementBalanceCents: bal})
			if err != nil {
				return Signoff{}, err
			}
			so, err := s.signOne(ctx, who, r, in.Explanation)
			events = []Event{{Name: "trust.reconciled", RecordID: r.ID, Data: map[string]string{
				"trust_account_id": string(r.TrustAccountID), "statement_difference_cents": domain.Cents(r.StatementDifferenceCents).String(),
			}}, signedEvent(so)}
			return so, err
		})
		return err
	})
	if err != nil {
		return Signoff{}, err
	}
	s.publish(ctx, joined, stampActors(who, events))
	return out, nil
}

func signedEvent(so Signoff) Event {
	return Event{Name: "trust.reconciliation_signed", RecordID: so.ReconciliationID, Data: map[string]string{
		"trust_account_id": string(so.TrustAccountID), "statement_on": so.StatementOn, "version": fmt.Sprint(so.Version), "balanced": fmt.Sprint(so.Balanced),
	}}
}

// signOne signs r inside the caller's transaction.
func (s *Service) signOne(ctx context.Context, who domain.Principal, r Reconciliation, explanation string) (Signoff, error) {
	explanation = strings.TrimSpace(explanation)
	rows, err := s.signoffRows(ctx, r.TrustAccountID)
	if err != nil {
		return Signoff{}, err
	}
	var version int
	for _, row := range rows {
		if row.Action == signoffAction && row.Reconciliation == r.ID {
			return Signoff{}, domain.Conflict("This reconciliation is already signed. Open it to see the report.")
		}
		if row.Action == signoffAction && row.StatementOn == r.StatementOn {
			version++
		}
	}
	version++
	for _, row := range liveSignoffs(rows) {
		if row.StatementOn == r.StatementOn {
			return Signoff{}, domain.Conflict("The reconciliation for " + r.StatementOn + " is already signed. An admin can reopen it to sign a new version.")
		}
	}
	b, err := s.loadBook(ctx, r.TrustAccountID)
	if err != nil {
		return Signoff{}, err
	}
	bal := r.StatementBalanceCents
	ws, err := s.buildWorksheet(ctx, b, r.StatementOn, &bal)
	if err != nil {
		return Signoff{}, err
	}
	if err := unresolvedImportedLines(ws); err != nil {
		return Signoff{}, err
	}
	if !ws.Balanced {
		allowed, err := s.unbalancedAllowed(ctx)
		if err != nil {
			return Signoff{}, err
		}
		if !allowed {
			return Signoff{}, domain.Conflict("This reconciliation doesn't balance, and the firm's settings don't allow signing it until it does. Find and fix the difference, then sign.")
		}
		if explanation == "" {
			return Signoff{}, domain.Invalid("explanation", "This reconciliation doesn't balance. Write why before you sign. The explanation prints on the report.")
		}
	}
	groups := []SignedMatch{}
	for _, m := range b.periodGroups(r.StatementOn) {
		if err := s.fillMatchAmounts(ctx, &m); err != nil {
			return Signoff{}, err
		}
		groups = append(groups, s.signedMatch(ctx, b, m))
	}
	snap, err := json.Marshal(signoffSnapshot{Worksheet: ws, MatchGroups: groups})
	if err != nil {
		return Signoff{}, err
	}
	id, err := s.newID()
	if err != nil {
		return Signoff{}, err
	}
	now := s.now()
	so := Signoff{ID: id, ReconciliationID: r.ID, TrustAccountID: r.TrustAccountID, StatementOn: r.StatementOn, Version: version,
		SignedAt: now, SignedBy: actorID(who), SignerName: s.personName(ctx, who), Balanced: ws.Balanced, Explanation: explanation,
		Worksheet: ws, MatchGroups: groups}
	if s.RenderPDF == nil || s.Reports == nil {
		return Signoff{}, errors.New("trust: sign-off needs the report renderer and the files store")
	}
	pdf, err := s.RenderPDF(ctx, s.reportDoc(ctx, b.account, so))
	if err != nil {
		return Signoff{}, err
	}
	name := fmt.Sprintf("trust-reconciliation-%s-%s-v%d.pdf", b.account.LastFour, r.StatementOn, version)
	if so.ReportFileID, so.ReportVersionID, err = s.Reports.SaveReport(ctx, so.SignedBy, name, pdf); err != nil {
		return Signoff{}, err
	}
	if _, err := s.q(ctx).ExecContext(ctx, `INSERT INTO trust_reconciliation_signoffs (id, created_at, created_by, trust_account_id, reconciliation_id, statement_on,
		action, version, person_name, balanced, explanation, snapshot, report_file_id, report_version_id) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14)`,
		string(so.ID), now, string(so.SignedBy), string(so.TrustAccountID), string(so.ReconciliationID), so.StatementOn, signoffAction, version,
		so.SignerName, so.Balanced, explanation, string(snap), string(so.ReportFileID), string(so.ReportVersionID)); err != nil {
		return Signoff{}, err
	}
	state := "balanced"
	if !so.Balanced {
		state = "not balanced: " + explanation
	}
	if err := s.record(ctx, who, "trust_reconciliation", r.ID, "signoff", "", fmt.Sprintf("version %d", version),
		fmt.Sprintf("signed for %s, %s", r.StatementOn, state)); err != nil {
		return Signoff{}, err
	}
	return so, nil
}

// ReopenReconciliation reopens a signed version with the admin's reason (PRD 7.7). It
// writes a reopen row and a new, unsigned reconciliation through the Reconcile service;
// the signed version and its report stay. Matches in the period can change again.
func (s *Service) ReopenReconciliation(ctx context.Context, who domain.Principal, id domain.ID, in ReopenInput, key string) (ReopenResult, error) {
	if err := s.allowRead(ctx, who); err != nil {
		return ReopenResult{}, err
	}
	reason := strings.TrimSpace(in.Reason)
	var out ReopenResult
	var events []Event
	joined, err := s.tx(ctx, func(ctx context.Context) error {
		if err := s.lock(ctx); err != nil {
			return err
		}
		r, err := s.reconciliation(ctx, id)
		if err != nil {
			return err
		}
		if err := s.allowReopen(ctx, who); err != nil {
			return err
		}
		if reason == "" {
			return domain.Invalid("reason", "Write why you're reopening it. The reason is kept with the signed version.")
		}
		out, _, err = idem(ctx, s, who, "trust.reopen/"+string(id), key, in, func() (ReopenResult, error) {
			rows, err := s.signoffRows(ctx, r.TrustAccountID)
			if err != nil {
				return ReopenResult{}, err
			}
			var signed *signoffRow
			for i, row := range rows {
				if row.Action == signoffAction && row.Reconciliation == r.ID {
					signed = &rows[i]
				}
			}
			if signed == nil {
				return ReopenResult{}, domain.Conflict("This reconciliation isn't signed, so there's nothing to reopen.")
			}
			live := false
			for _, row := range liveSignoffs(rows) {
				if row.ID == signed.ID {
					live = true
				}
				if row.StatementOn > r.StatementOn {
					return ReopenResult{}, domain.Conflict("The reconciliation for " + row.StatementOn + " is signed too. Reopen that one first.")
				}
			}
			if !live {
				return ReopenResult{}, domain.Conflict("This version was already reopened. Sign the new version, or reopen that one.")
			}
			next, err := s.reconcileOne(ctx, who, ReconcileInput{TrustAccountID: r.TrustAccountID, StatementOn: r.StatementOn, StatementBalanceCents: &r.StatementBalanceCents})
			if err != nil {
				return ReopenResult{}, err
			}
			rid, err := s.newID()
			if err != nil {
				return ReopenResult{}, err
			}
			now := s.now()
			if _, err := s.q(ctx).ExecContext(ctx, `INSERT INTO trust_reconciliation_signoffs (id, created_at, created_by, trust_account_id, reconciliation_id, statement_on,
				action, version, person_name, balanced, explanation, signoff_id, next_reconciliation_id) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)`,
				string(rid), now, string(actorID(who)), string(r.TrustAccountID), string(r.ID), r.StatementOn, reopenAction, signed.Version,
				s.personName(ctx, who), signed.Balanced, reason, string(signed.ID), string(next.ID)); err != nil {
				return ReopenResult{}, err
			}
			if err := s.record(ctx, who, "trust_reconciliation", r.ID, "signoff", fmt.Sprintf("version %d", signed.Version), "reopened", reason); err != nil {
				return ReopenResult{}, err
			}
			rows = append(rows, signoffRow{ID: rid, CreatedAt: now, CreatedBy: actorID(who), Account: r.TrustAccountID, Reconciliation: r.ID,
				StatementOn: r.StatementOn, Action: reopenAction, Version: signed.Version, Person: s.personName(ctx, who), Explanation: reason,
				SignoffID: signed.ID, Next: next.ID})
			so, err := signoffView(*signed, rows)
			if err != nil {
				return ReopenResult{}, err
			}
			events = []Event{{Name: "trust.reconciliation_reopened", RecordID: r.ID, Data: map[string]string{
				"trust_account_id": string(r.TrustAccountID), "statement_on": r.StatementOn, "next_reconciliation_id": string(next.ID),
			}}}
			return ReopenResult{Reopened: so, Reconciliation: next}, nil
		})
		return err
	})
	if err != nil {
		return ReopenResult{}, err
	}
	s.publish(ctx, joined, stampActors(who, events))
	return out, nil
}

// signoffView builds the API view of a sign-off row, with its reopen when there is one.
func signoffView(row signoffRow, all []signoffRow) (Signoff, error) {
	var snap signoffSnapshot
	if err := json.Unmarshal([]byte(row.Snapshot), &snap); err != nil {
		return Signoff{}, err
	}
	if snap.MatchGroups == nil {
		snap.MatchGroups = []SignedMatch{}
	}
	so := Signoff{ID: row.ID, ReconciliationID: row.Reconciliation, TrustAccountID: row.Account, StatementOn: row.StatementOn, Version: row.Version,
		SignedAt: row.CreatedAt, SignedBy: row.CreatedBy, SignerName: row.Person, Balanced: row.Balanced, Explanation: row.Explanation,
		ReportFileID: row.FileID, ReportVersionID: row.VersionID, Worksheet: snap.Worksheet, MatchGroups: snap.MatchGroups}
	for _, r := range all {
		if r.Action == reopenAction && r.SignoffID == row.ID {
			at, by, next := r.CreatedAt, r.CreatedBy, r.Next
			so.Reopened, so.ReopenedAt, so.ReopenedBy, so.ReopenedByName, so.ReopenReason, so.NextReconciliationID = true, &at, &by, r.Person, r.Explanation, &next
		}
	}
	return so, nil
}

// readSignoffs checks trust read for a reconciliation, then
// answers it with every sign-off row of its account.
func (s *Service) readSignoffs(ctx context.Context, who domain.Principal, id domain.ID) (Reconciliation, []signoffRow, error) {
	if err := s.allowRead(ctx, who); err != nil {
		return Reconciliation{}, nil, err
	}
	r, err := s.reconciliation(ctx, id)
	if err != nil {
		return Reconciliation{}, nil, err
	}
	rows, err := s.signoffRows(ctx, r.TrustAccountID)
	return r, rows, err
}

// ReconciliationSignoff answers the sign-off of one reconciliation. An unsigned one is
// not_found.
func (s *Service) ReconciliationSignoff(ctx context.Context, who domain.Principal, id domain.ID) (Signoff, error) {
	_, rows, err := s.readSignoffs(ctx, who, id)
	if err != nil {
		return Signoff{}, err
	}
	for _, row := range rows {
		if row.Action == signoffAction && row.Reconciliation == id {
			return signoffView(row, rows)
		}
	}
	return Signoff{}, &domain.APIError{Code: domain.CodeNotFound, Message: "This reconciliation isn't signed yet, so it has no sign-off or report."}
}

// SignoffReport answers the saved report PDF of a signed reconciliation. The
// report of a version that was reopened still opens.
func (s *Service) SignoffReport(ctx context.Context, who domain.Principal, id domain.ID) ([]byte, Signoff, error) {
	so, err := s.ReconciliationSignoff(ctx, who, id)
	if err != nil {
		return nil, Signoff{}, err
	}
	if s.Reports == nil {
		return nil, Signoff{}, errors.New("trust: no report files store")
	}
	pdf, err := s.Reports.ReadReport(ctx, so.ReportFileID, so.ReportVersionID)
	return pdf, so, err
}

// AccountSignoffs lists the account's sign-offs, newest first, for the history screens.
func (s *Service) AccountSignoffs(ctx context.Context, who domain.Principal, account domain.ID) ([]Signoff, error) {
	if _, _, err := s.readBook(ctx, who, account); err != nil {
		return nil, err
	}
	rows, err := s.signoffRows(ctx, account)
	if err != nil {
		return nil, err
	}
	var out []Signoff
	for i := len(rows) - 1; !negative(int64(i)); i-- {
		if rows[i].Action != signoffAction {
			continue
		}
		so, err := signoffView(rows[i], rows)
		if err != nil {
			return nil, err
		}
		out = append(out, so)
	}
	return out, nil
}

// signoffByRecon maps each signed reconciliation id to its sign-off row, for history
// lists. It reads no access; the caller has filtered the reconciliations.
func (s *Service) signoffByRecon(ctx context.Context) (map[domain.ID]signoffRow, map[domain.ID]bool, error) {
	noteSignoffRead()
	rows, err := s.q(ctx).QueryContext(ctx, `SELECT `+signoffCols+` FROM trust_reconciliation_signoffs ORDER BY created_at, id`)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	signed, reopened := map[domain.ID]signoffRow{}, map[domain.ID]bool{}
	for rows.Next() {
		r, err := scanSignoff(rows)
		if err != nil {
			return nil, nil, err
		}
		if r.Action == signoffAction {
			signed[r.Reconciliation] = r
		} else {
			reopened[r.Reconciliation] = true
		}
	}
	return signed, reopened, rows.Err()
}

// ReportCSV answers one section of a signed reconciliation's report as CSV.
func (s *Service) ReportCSV(ctx context.Context, who domain.Principal, id domain.ID, section string) ([]byte, Signoff, error) {
	so, err := s.ReconciliationSignoff(ctx, who, id)
	if err != nil {
		return nil, Signoff{}, err
	}
	a, err := s.account(ctx, so.TrustAccountID)
	if err != nil {
		return nil, Signoff{}, err
	}
	doc := s.reportDoc(ctx, a, so)
	var rows [][]string
	switch section {
	case SectionSummary:
		rows = append(rows, []string{"item", "value"})
		for _, f := range doc.Facts {
			rows = append(rows, []string{f.Label, f.Value})
		}
		for _, sec := range doc.Sections {
			if sec.key == SectionSummary {
				rows = append(rows, sec.Rows...)
			}
		}
		if !so.Balanced {
			rows = append(rows, []string{"Explanation", so.Explanation})
		}
	default:
		found := false
		for _, sec := range doc.Sections {
			if sec.key != section || section == SectionSummary || sec.Columns == nil {
				continue
			}
			found = true
			var head []string
			for _, c := range sec.Columns {
				head = append(head, c.Name)
			}
			rows = append(rows, head)
			rows = append(rows, sec.Rows...)
			if len(sec.Total) > 0 {
				rows = append(rows, sec.Total)
			}
		}
		if !found {
			return nil, Signoff{}, domain.Invalid("section", "section is one of "+strings.Join(ReportSections, ", ")+".")
		}
	}
	var buf bytes.Buffer
	cw := csv.NewWriter(&buf)
	for _, row := range rows {
		safe := make([]string, len(row))
		for i, v := range row {
			safe[i] = csvSafe(v)
		}
		if err := cw.Write(safe); err != nil {
			return nil, Signoff{}, err
		}
	}
	cw.Flush()
	return buf.Bytes(), so, cw.Error()
}

// signoffLabels says, for each reconciliation, whether it is signed, which version, and
// whether that version was reopened. The history screen and its CSV show the same words.
func (s *Service) signoffLabels(ctx context.Context, recons []Reconciliation) (map[domain.ID]string, error) {
	signed, reopened, err := s.signoffByRecon(ctx)
	if err != nil {
		return nil, err
	}
	return signoffLabelsFrom(recons, signed, reopened), nil
}

func signoffLabelsFrom(recons []Reconciliation, signed map[domain.ID]signoffRow, reopened map[domain.ID]bool) map[domain.ID]string {
	out := map[domain.ID]string{}
	for _, rec := range recons {
		row, ok := signed[rec.ID]
		switch {
		case ok && reopened[rec.ID]:
			out[rec.ID] = fmt.Sprintf("Version %d, reopened", row.Version)
		case ok:
			out[rec.ID] = fmt.Sprintf("Signed, version %d", row.Version)
		default:
			out[rec.ID] = "Draft"
		}
	}
	return out
}
