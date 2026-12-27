package trust

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/trust/bankstatement"
)

// Bank import, matching and the reconciliation worksheet (PRD batch 3 sections 7.4 to
// 7.6). The trust ledger is never changed here: bank lines and matches live in their own
// tables, and an unmatch is a new trust_matches row.
//
// Access: reading needs trust read; importing and matching need trust deposit, which
// admins, attorneys and staff hold, or the accountant role (PRD 7.10: the accountant can
// import, match and read). Every call is about one bank account, whose totals count every
// matter with money in it.

// Match states for a bank line or a ledger entry.
const (
	MatchStateMatched   = "matched"
	MatchStateUnmatched = "unmatched"
)

// Match row actions in trust_matches.
const (
	matchAction   = "match"
	unmatchAction = "unmatch"
)

// BankImport is one imported statement file. The file isn't kept.
type BankImport struct {
	ID                    domain.ID `json:"id"`
	CreatedAt             time.Time `json:"created_at"`
	CreatedBy             domain.ID `json:"created_by"`
	TrustAccountID        domain.ID `json:"trust_account_id"`
	FileName              string    `json:"file_name"`
	SHA256                string    `json:"sha256"`
	Format                string    `json:"format"`
	LineCount             int       `json:"line_count"`
	ImportedCount         int       `json:"imported_count"`
	SkippedCount          int       `json:"skipped_count"`
	StatementEndOn        string    `json:"statement_end_on,omitempty"`
	StatementBalanceCents *int64    `json:"statement_balance_cents"`
}

// BankLine is one bank transaction. Money in is positive, money out negative.
type BankLine struct {
	ID             domain.ID `json:"id"`
	TrustAccountID domain.ID `json:"trust_account_id"`
	ImportID       domain.ID `json:"import_id"`
	PostedOn       string    `json:"posted_on"`
	AmountCents    int64     `json:"amount_cents"`
	Description    string    `json:"description"`
	CheckNumber    string    `json:"check_number,omitempty"`
	Reference      string    `json:"reference,omitempty"`
	Status         string    `json:"status"`
	MatchID        domain.ID `json:"match_id,omitempty"`
	// CandidateEntryIDs are the unmatched ledger entries that fit an unmatched line one to
	// one. More than one means a person picks.
	CandidateEntryIDs []domain.ID `json:"candidate_entry_ids"`
}

// ReconEntry is a ledger entry as matching sees it: its book date (the check or slip
// date, or the day it was entered when it has none) and its match state.
type ReconEntry struct {
	Entry
	BookOn      string    `json:"book_on"`
	Status      string    `json:"status"`
	MatchID     domain.ID `json:"match_id,omitempty"`
	MatterLabel string    `json:"matter_label"`
	ClientName  string    `json:"client_name"`
	// matchCheck is the check number matching compares: the entry's own, or for an entry
	// made before trust_ledger_details existed, one its description plainly names.
	matchCheck string
}

// MarshalJSON is UnmatchedTrustEntry: the entry as the ledger API shows it, with the
// signed amount and the book date matching uses.
func (e ReconEntry) MarshalJSON() ([]byte, error) {
	out := struct {
		Entry       Entry     `json:"entry"`
		SignedCents int64     `json:"signed_cents"`
		BookOn      string    `json:"book_on"`
		Status      string    `json:"status"`
		MatchID     domain.ID `json:"match_id,omitempty"`
		MatterLabel string    `json:"matter_label"`
		ClientName  string    `json:"client_name"`
	}{e.Entry, int64(e.Signed), e.BookOn, e.Status, e.MatchID, e.MatterLabel, e.ClientName}
	return json.Marshal(out)
}

// Match is one match group.
type Match struct {
	ID             domain.ID   `json:"id"`
	CreatedAt      time.Time   `json:"created_at"`
	CreatedBy      domain.ID   `json:"created_by"`
	TrustAccountID domain.ID   `json:"trust_account_id"`
	Automatic      bool        `json:"automatic"`
	BankLineIDs    []domain.ID `json:"bank_line_ids"`
	LedgerIDs      []domain.ID `json:"ledger_ids"`
	AmountCents    int64       `json:"amount_cents"`
	Unmatched      bool        `json:"unmatched"`
	UnmatchedAt    *time.Time  `json:"unmatched_at"`
	UnmatchedBy    *domain.ID  `json:"unmatched_by"`
}

// MatchInput is TrustMatchWrite: bank lines and ledger entries whose totals are equal.
type MatchInput struct {
	TrustAccountID domain.ID   `json:"trust_account_id"`
	BankLineIDs    []domain.ID `json:"bank_line_ids"`
	LedgerIDs      []domain.ID `json:"ledger_ids"`
}

// Suggestion is a suggested many-to-one match: one bank deposit and the card or ACH
// deposits that add up to it. Accepting it is a MatchInput with the same ids.
type Suggestion struct {
	ID             string      `json:"id"`
	TrustAccountID domain.ID   `json:"trust_account_id"`
	BankLineIDs    []domain.ID `json:"bank_line_ids"`
	LedgerIDs      []domain.ID `json:"ledger_ids"`
	AmountCents    int64       `json:"amount_cents"`
	PostedOn       string      `json:"posted_on"`
	FirstBookOn    string      `json:"first_book_on"`
	LastBookOn     string      `json:"last_book_on"`
}

// ImportInput is BankStatementImport. The file goes in base64 so the API and MCP can
// carry any bank's bytes. Mapping is needed for a CSV file the first time an account
// imports one; it's saved for that account and reused after. Statement picks the
// account's statement, from 0, in a file that holds several.
type ImportInput struct {
	FileName      string                 `json:"file_name"`
	ContentBase64 string                 `json:"content_base64"`
	Mapping       *bankstatement.Mapping `json:"mapping,omitempty"`
	Statement     *int                   `json:"statement,omitempty"`
}

// ImportResult is what an import did.
type ImportResult struct {
	Import BankImport `json:"import"`
	// Imported and AlreadyImported count bank lines. LeftOut counts CSV rows with no
	// amount, such as a bank's opening balance line.
	Imported        int `json:"imported"`
	AlreadyImported int `json:"already_imported"`
	LeftOut         int `json:"left_out"`
	AutoMatched     int `json:"auto_matched"`
	// NeedsPick counts new lines more than one ledger entry fits; Suggestions counts the
	// suggested many-to-one matches now open on the account.
	NeedsPick    int  `json:"needs_pick"`
	Suggestions  int  `json:"suggestions"`
	MappingSaved bool `json:"mapping_saved"`
}

// StatementChoice is one account statement inside a file, for the person to pick.
type StatementChoice struct {
	Index          int    `json:"index"`
	Label          string `json:"label"`
	Lines          int    `json:"lines"`
	EndOn          string `json:"end_on,omitempty"`
	BalanceCents   *int64 `json:"balance_cents"`
	MatchesAccount bool   `json:"matches_account"`
}

// ImportPreview reads a file without storing anything: its format, the statements in
// it, and for a CSV file the saved mapping or a proposed one from its header row.
type ImportPreview struct {
	FileName     string                  `json:"file_name"`
	Format       string                  `json:"format"`
	Statements   []StatementChoice       `json:"statements"`
	NeedsMapping bool                    `json:"needs_mapping"`
	SavedMapping *bankstatement.Mapping  `json:"saved_mapping"`
	Proposal     *bankstatement.Proposal `json:"proposal"`
	DateFormats  []string                `json:"date_formats"`
}

// BankLineFilter selects bank lines. Dates are inclusive YYYY-MM-DD.
type BankLineFilter struct {
	Status         string
	FromDate       string
	ToDate         string
	Cursor         string
	Limit          int
	includeMatched bool
}

// WorksheetEntry is a ledger entry on the worksheet's bank side.
type WorksheetEntry struct {
	EntryID         domain.ID  `json:"entry_id"`
	BookOn          string     `json:"book_on"`
	MatterID        domain.ID  `json:"matter_id"`
	MatterLabel     string     `json:"matter_label"`
	ClientName      string     `json:"client_name"`
	Description     string     `json:"description"`
	CheckNumber     string     `json:"check_number,omitempty"`
	AmountCents     int64      `json:"amount_cents"`
	EntryType       string     `json:"entry_type,omitempty"`
	ReversesEntryID *domain.ID `json:"reverses_entry_id,omitempty"`
}

// ClientBalance is one client and matter's balance in the account on the end date.
type ClientBalance struct {
	ClientID     domain.ID `json:"client_id"`
	ClientName   string    `json:"client_name"`
	MatterID     domain.ID `json:"matter_id"`
	MatterLabel  string    `json:"matter_label"`
	BalanceCents int64     `json:"balance_cents"`
}

// Difference is one pair of the three sides that doesn't agree.
type Difference struct {
	Between     string `json:"between"`
	Label       string `json:"label"`
	AmountCents int64  `json:"amount_cents"`
}

// Worksheet is the three-way reconciliation of one account on a statement end date
// (PRD 7.6). Outstanding money out is shown as a positive amount and subtracted.
type Worksheet struct {
	TrustAccountID         domain.ID        `json:"trust_account_id"`
	AccountName            string           `json:"account_name"`
	EndOn                  string           `json:"end_on"`
	StatementBalanceCents  *int64           `json:"statement_balance_cents"`
	StatementBalanceSource string           `json:"statement_balance_source"`
	DepositsInTransit      []WorksheetEntry `json:"deposits_in_transit"`
	DepositsInTransitCents int64            `json:"deposits_in_transit_cents"`
	OutstandingOut         []WorksheetEntry `json:"outstanding_checks"`
	OutstandingOutCents    int64            `json:"outstanding_checks_cents"`
	AdjustedBankCents      *int64           `json:"adjusted_bank_cents"`
	BookCents              int64            `json:"book_cents"`
	Clients                []ClientBalance  `json:"client_balances"`
	ClientsCents           int64            `json:"client_balances_cents"`
	Differences            []Difference     `json:"differences"`
	UnmatchedBankLines     []BankLine       `json:"unmatched_bank_lines"`
	Balanced               bool             `json:"balanced"`
}

// Statement balance sources on the worksheet.
const (
	BalanceFromStatement = "statement"
	BalanceTyped         = "typed"
	BalanceMissing       = "missing"
)

// allowReconWrite checks import and matching: trust deposit (admin, attorney, staff),
// or the accountant role with trust read.
func (s *Service) allowReconWrite(ctx context.Context, who domain.Principal) error {
	err := s.allow(ctx, who, domain.ResTrust, domain.ActionTrustDeposit, "")
	if err == nil {
		return nil
	}
	if who.HasRole(domain.RoleAccountant) && !clientOnly(who) {
		if s.allow(ctx, who, domain.ResTrust, domain.ActionRead, "") == nil {
			return nil
		}
	}
	return err
}

// matchDays is trust.recon_match_days.
func (s *Service) matchDays(ctx context.Context) (int, error) {
	return s.intSetting(ctx, "trust.recon_match_days")
}

// Import.

// decodeFile reads the import's file bytes and name.
// longNumber is a run of eight or more digits, such as an account or routing number
// in a bank line's description or in the file's name. Its last four digits are kept.
var longNumber = regexp.MustCompile(`[0-9]{4,}([0-9]{4})`)

// maskNumbers hides long digit runs before a bank line or file name is stored or shown, so a
// full account or routing number written into a description never reaches a table,
// page, event or response (B3-ALL-04).
func maskNumbers(s string) string { return longNumber.ReplaceAllString(s, "****$1") }

// maskProposal masks the sample rows a CSV mapping proposal shows. Headers stay as the
// file has them, since the mapping names columns by header.
func maskProposal(p *bankstatement.Proposal) {
	for _, row := range p.Sample {
		for i := range row {
			row[i] = maskNumbers(row[i])
		}
	}
}

func decodeFile(in ImportInput) ([]byte, string, error) {
	name := strings.TrimSpace(in.FileName)
	if name == "" {
		return nil, "", domain.Invalid("file_name", "Give the statement file's name, such as november.ofx.")
	}
	data, err := base64.StdEncoding.DecodeString(strings.TrimSpace(in.ContentBase64))
	if err != nil {
		return nil, "", domain.Invalid("content_base64", "The file content isn't valid base64. Send the file's bytes encoded as base64.")
	}
	if len(data) == 0 {
		return nil, "", domain.Invalid("content_base64", "The file is empty. Download the statement again and import that file.")
	}
	return data, name, nil
}

// parseError turns a statement parser error into a plain validation error.
func parseError(err error) error {
	var pe *bankstatement.ParseError
	if errors.As(err, &pe) {
		return domain.Invalid("file", "Togavsu couldn't read the file: "+pe.Error())
	}
	return err
}

// savedMapping reads the account's saved CSV mapping, nil when there is none.
func (s *Service) savedMapping(ctx context.Context, account domain.ID) (*bankstatement.Mapping, error) {
	var raw string
	err := s.q(ctx).QueryRowContext(ctx, `SELECT mapping FROM bank_csv_mappings WHERE trust_account_id = $1`, string(account)).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var m bankstatement.Mapping
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		return nil, err
	}
	return &m, nil
}

func (s *Service) saveMapping(ctx context.Context, who domain.Principal, account domain.ID, m bankstatement.Mapping) error {
	raw, err := json.Marshal(m)
	if err != nil {
		return err
	}
	now := s.now()
	if _, err := s.q(ctx).ExecContext(ctx, `INSERT INTO bank_csv_mappings (trust_account_id, created_at, updated_at, created_by, updated_by, mapping)
		VALUES ($1,$2,$2,$3,$3,$4)
		ON CONFLICT (trust_account_id) DO UPDATE SET updated_at = EXCLUDED.updated_at, updated_by = EXCLUDED.updated_by, mapping = EXCLUDED.mapping`,
		string(account), now, string(actorID(who)), string(raw)); err != nil {
		return err
	}
	return s.record(ctx, who, "bank_csv_mapping", account, "mapping", "", string(raw), "CSV column mapping saved for the trust account")
}

// readFile parses the statement file for the account and returns the statement to
// import. mapping is the CSV mapping to use, nil for an OFX-family file.
func (s *Service) readFile(a Account, name string, data []byte, mapping *bankstatement.Mapping, pick *int) (*bankstatement.File, *bankstatement.Statement, error) {
	format := bankstatement.DetectFormat(name, data)
	var f *bankstatement.File
	var err error
	if format == bankstatement.FormatCSV {
		if mapping == nil {
			return nil, nil, domain.Invalid("mapping", "This account has no saved CSV mapping yet. Pick the columns for the date, amount and description, then import again.")
		}
		f, err = bankstatement.ParseCSV(name, data, string(a.ID), *mapping)
	} else {
		f, err = bankstatement.ParseOFX(name, data)
	}
	if err != nil {
		return nil, nil, parseError(err)
	}
	st, err := pickStatement(a, f, pick)
	if err != nil {
		return nil, nil, err
	}
	for _, l := range st.Lines {
		if l.Corrects != "" {
			return nil, nil, domain.Invalid("file", fmt.Sprintf("File line %d corrects a bank line from an earlier statement. Togavsu doesn't apply bank corrections. Ask the bank for the statement without the correction, or match the lines by hand.", l.SourceLine))
		}
	}
	return f, st, nil
}

// pickStatement chooses the account's statement in a file: the one asked for, the only
// one, or the one whose last four digits match the account's.
func pickStatement(a Account, f *bankstatement.File, pick *int) (*bankstatement.Statement, error) {
	if pick != nil {
		if negative(int64(*pick)) || *pick >= len(f.Statements) {
			return nil, domain.Invalid("statement", fmt.Sprintf("The file holds %d statements. Pick one of them.", len(f.Statements)))
		}
		return &f.Statements[*pick], nil
	}
	if onlyOne(len(f.Statements)) {
		st := &f.Statements[0]
		if st.Account.Last4 != "" && a.LastFour != "" && st.Account.Last4 != a.LastFour {
			return nil, domain.Invalid("file", fmt.Sprintf("This file is for an account shown as %s, but this trust account ends in %s. Import it on the right account.", st.Account.Label(), a.LastFour))
		}
		return st, nil
	}
	var found *bankstatement.Statement
	var labels []string
	for i := range f.Statements {
		labels = append(labels, f.Statements[i].Account.Label())
		if a.LastFour != "" && f.Statements[i].Account.Last4 == a.LastFour {
			if found != nil {
				found = nil
				break
			}
			found = &f.Statements[i]
		}
	}
	if found != nil {
		return found, nil
	}
	return nil, domain.Invalid("statement", "The file holds statements for more than one account ("+strings.Join(labels, ", ")+"). Pick the one for this trust account.")
}

// statementBalance is the statement's ledger balance and its date, when the file has one.
func statementBalance(st *bankstatement.Statement) (string, *int64) {
	if st.LedgerBalance != nil {
		v := st.LedgerBalance.AmountCents
		return st.LedgerBalance.AsOf.Format("2006-01-02"), &v
	}
	if !st.End.IsZero() {
		return st.End.Format("2006-01-02"), nil
	}
	return "", nil
}

// PreviewStatement reads a statement file for an account and stores nothing.
func (s *Service) PreviewStatement(ctx context.Context, who domain.Principal, account domain.ID, in ImportInput) (ImportPreview, error) {
	if err := s.allowReconWrite(ctx, who); err != nil {
		return ImportPreview{}, err
	}
	a, err := s.account(ctx, account)
	if err != nil {
		return ImportPreview{}, err
	}
	data, name, err := decodeFile(in)
	if err != nil {
		return ImportPreview{}, err
	}
	p := ImportPreview{FileName: maskNumbers(name), Format: string(bankstatement.DetectFormat(name, data)), Statements: []StatementChoice{}, DateFormats: bankstatement.DateFormats}
	if p.Format == string(bankstatement.FormatCSV) {
		if p.SavedMapping, err = s.savedMapping(ctx, account); err != nil {
			return ImportPreview{}, err
		}
		mapping := in.Mapping
		if mapping == nil {
			mapping = p.SavedMapping
		}
		if mapping == nil {
			p.NeedsMapping = true
			prop, err := bankstatement.ProposeMapping(data)
			if err != nil {
				return ImportPreview{}, parseError(err)
			}
			maskProposal(&prop)
			p.Proposal = &prop
			return p, nil
		}
		f, err := bankstatement.ParseCSV(name, data, string(a.ID), *mapping)
		if err != nil {
			return ImportPreview{}, parseError(err)
		}
		p.Statements = append(p.Statements, StatementChoice{Label: "CSV file", Lines: len(f.Statements[0].Lines), MatchesAccount: true})
		return p, nil
	}
	f, err := bankstatement.ParseOFX(name, data)
	if err != nil {
		return ImportPreview{}, parseError(err)
	}
	for i, st := range f.Statements {
		end, bal := statementBalance(&f.Statements[i])
		p.Statements = append(p.Statements, StatementChoice{Index: i, Label: st.Account.Label(), Lines: len(st.Lines), EndOn: end, BalanceCents: bal,
			MatchesAccount: a.LastFour != "" && st.Account.Last4 == a.LastFour})
	}
	return p, nil
}

// ImportStatement stores a statement file's new lines for the account, skipping lines
// already imported, saves a CSV mapping that came with it, and matches automatically.
func (s *Service) ImportStatement(ctx context.Context, who domain.Principal, account domain.ID, in ImportInput, key string) (ImportResult, error) {
	if err := s.allowReconWrite(ctx, who); err != nil {
		return ImportResult{}, err
	}
	data, name, err := decodeFile(in)
	if err != nil {
		return ImportResult{}, err
	}
	if in.Mapping != nil {
		if err := in.Mapping.Validate(); err != nil {
			return ImportResult{}, domain.Invalid("mapping", err.Error())
		}
	}
	var out ImportResult
	var events []Event
	joined, err := s.tx(ctx, func(ctx context.Context) error {
		if err := s.lock(ctx); err != nil {
			return err
		}
		a, err := s.account(ctx, account)
		if err != nil {
			return err
		}
		out, _, err = idem(ctx, s, who, "trust.bank_import/"+string(account), key, in, func() (ImportResult, error) {
			res, evs, err := s.importOne(ctx, who, a, name, data, in)
			events = evs
			return res, err
		})
		return err
	})
	if err != nil {
		return ImportResult{}, err
	}
	s.publish(ctx, joined, stampActors(who, events))
	return out, nil
}

// matchedEvent is trust.matched for a new match group.
func matchedEvent(m Match) Event {
	return Event{Name: "trust.matched", RecordID: m.ID, Data: map[string]string{"trust_account_id": string(m.TrustAccountID),
		"automatic": strconv.FormatBool(m.Automatic), "bank_lines": strconv.Itoa(len(m.BankLineIDs)), "ledger_entries": strconv.Itoa(len(m.LedgerIDs))}}
}

func (s *Service) importOne(ctx context.Context, who domain.Principal, a Account, name string, data []byte, in ImportInput) (ImportResult, []Event, error) {
	mapping := in.Mapping
	if mapping == nil && bankstatement.DetectFormat(name, data) == bankstatement.FormatCSV {
		saved, err := s.savedMapping(ctx, a.ID)
		if err != nil {
			return ImportResult{}, nil, err
		}
		mapping = saved
	}
	f, st, err := s.readFile(a, name, data, mapping, in.Statement)
	if err != nil {
		return ImportResult{}, nil, err
	}
	var res ImportResult
	if f.Format == bankstatement.FormatCSV && in.Mapping != nil {
		if err := s.saveMapping(ctx, who, a.ID, *in.Mapping); err != nil {
			return ImportResult{}, nil, err
		}
		res.MappingSaved = true
	}
	existing, err := s.lineIDs(ctx, a.ID)
	if err != nil {
		return ImportResult{}, nil, err
	}
	var fresh []bankstatement.Line
	for _, l := range st.Lines {
		if existing[l.ID] {
			res.AlreadyImported++
			continue
		}
		existing[l.ID] = true
		fresh = append(fresh, l)
	}
	id, err := s.newID()
	if err != nil {
		return ImportResult{}, nil, err
	}
	now := s.now()
	endOn, balance := statementBalance(st)
	imp := BankImport{ID: id, CreatedAt: now, CreatedBy: actorID(who), TrustAccountID: a.ID, FileName: maskNumbers(name), SHA256: f.SHA256, Format: string(f.Format),
		LineCount: len(st.Lines), ImportedCount: len(fresh), SkippedCount: res.AlreadyImported, StatementEndOn: endOn, StatementBalanceCents: balance}
	var end any
	if endOn != "" {
		end = endOn
	}
	if _, err := s.q(ctx).ExecContext(ctx, `INSERT INTO bank_statement_imports (id, created_at, created_by, trust_account_id, file_name, sha256, format, line_count, imported_count, skipped_count, statement_end_on, statement_balance_cents)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)`,
		string(imp.ID), now, string(imp.CreatedBy), string(a.ID), imp.FileName, imp.SHA256, imp.Format, imp.LineCount, imp.ImportedCount, imp.SkippedCount, end, balance); err != nil {
		return ImportResult{}, nil, err
	}
	var newLines []domain.ID
	for _, l := range fresh {
		lid, err := s.newID()
		if err != nil {
			return ImportResult{}, nil, err
		}
		if _, err := s.q(ctx).ExecContext(ctx, `INSERT INTO bank_statement_lines (id, created_at, created_by, trust_account_id, line_id, posted_on, amount_cents, description, check_number, reference, import_id)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`,
			string(lid), now, string(imp.CreatedBy), string(a.ID), l.ID, l.PostedOn.Format("2006-01-02"), l.AmountCents, maskNumbers(l.Description), l.CheckNumber, maskNumbers(l.Reference), string(imp.ID)); err != nil {
			return ImportResult{}, nil, err
		}
		newLines = append(newLines, lid)
	}
	res.Import, res.Imported, res.LeftOut = imp, len(fresh), len(st.SkippedLines)
	if err := s.record(ctx, who, "bank_statement_import", imp.ID, "lines", "", strconv.Itoa(len(fresh)),
		fmt.Sprintf("%s (%s, %d lines, %d already imported) for trust account %s", imp.FileName, imp.Format, imp.LineCount, imp.SkippedCount, a.Name)); err != nil {
		return ImportResult{}, nil, err
	}
	book, err := s.loadBook(ctx, a.ID)
	if err != nil {
		return ImportResult{}, nil, err
	}
	days, err := s.matchDays(ctx)
	if err != nil {
		return ImportResult{}, nil, err
	}
	matched, needsPick, err := s.autoMatch(ctx, who, book, newLines, days)
	if err != nil {
		return ImportResult{}, nil, err
	}
	res.AutoMatched, res.NeedsPick = len(matched), needsPick
	events := []Event{{Name: "trust.statement_imported", RecordID: imp.ID, Data: map[string]string{"trust_account_id": string(a.ID),
		"format": imp.Format, "imported": strconv.Itoa(res.Imported), "already_imported": strconv.Itoa(res.AlreadyImported)}}}
	for _, m := range matched {
		events = append(events, matchedEvent(m))
	}
	book, err = s.loadBook(ctx, a.ID)
	if err != nil {
		return ImportResult{}, nil, err
	}
	res.Suggestions = len(book.suggestions(days))
	return res, events, nil
}

func (s *Service) lineIDs(ctx context.Context, account domain.ID) (map[string]bool, error) {
	rows, err := s.q(ctx).QueryContext(ctx, `SELECT line_id FROM bank_statement_lines WHERE trust_account_id = $1`, string(account))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}

// The account's book: every ledger entry, bank line and live match group.

type book struct {
	account Account
	zone    *time.Location
	entries []ReconEntry
	lines   []BankLine
	groups  map[domain.ID]*Match
	// reversed holds entries a later reversal undoes; neither joins a suggestion.
	reversed map[domain.ID]bool
	// signedThrough is the latest statement date signed and not reopened on the account
	// (PRD batch 3 section 7.7), or empty. Matches in the period through it can't change.
	signedThrough string
}

func (s *Service) loadBook(ctx context.Context, account domain.ID) (*book, error) {
	through, err := s.signedThrough(ctx, account)
	if err != nil {
		return nil, err
	}
	return s.loadBookWithSignedThrough(ctx, account, through)
}

// loadBookWithSignedThrough loads the account book using a signed-through date
// the caller already holds, so history can reuse its sign-off snapshot.
func (s *Service) loadBookWithSignedThrough(ctx context.Context, account domain.ID, signedThrough string) (*book, error) {
	a, err := s.account(ctx, account)
	if err != nil {
		return nil, err
	}
	b := &book{account: a, zone: s.zone(ctx), groups: map[domain.ID]*Match{}, reversed: map[domain.ID]bool{}, signedThrough: signedThrough}
	entries, err := s.entries(ctx, EntryFilter{TrustAccountID: account})
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		// Every entry with a details row has an effective date. One without is from before
		// the update (PRD 7.3): matching falls back to its created date and description.
		on, check := e.EffectiveOn, e.CheckNumber
		if on == "" {
			on = dateIn(e.CreatedAt, b.zone)
			if check == "" {
				check = describedCheck(e.Description)
			}
		}
		b.entries = append(b.entries, ReconEntry{Entry: e, BookOn: on, Status: MatchStateUnmatched, matchCheck: check})
		if e.ReversesEntryID != nil {
			b.reversed[*e.ReversesEntryID] = true
			b.reversed[e.ID] = true
		}
	}
	rows, err := s.q(ctx).QueryContext(ctx, `SELECT id, import_id, to_char(posted_on, 'YYYY-MM-DD'), amount_cents, description, check_number, reference
		FROM bank_statement_lines WHERE trust_account_id = $1 ORDER BY id`, string(account))
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		l := BankLine{TrustAccountID: account, Status: MatchStateUnmatched, CandidateEntryIDs: []domain.ID{}}
		if err := rows.Scan(&l.ID, &l.ImportID, &l.PostedOn, &l.AmountCents, &l.Description, &l.CheckNumber, &l.Reference); err != nil {
			rows.Close()
			return nil, err
		}
		b.lines = append(b.lines, l)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	all, err := s.matchGroups(ctx, account, "")
	if err != nil {
		return nil, err
	}
	for _, m := range all {
		if !m.Unmatched {
			fillMatchAmountFromBook(b, m)
			b.groups[m.ID] = m
		}
	}
	for i := range b.entries {
		for _, m := range b.groups {
			if containsID(m.LedgerIDs, b.entries[i].ID) {
				b.entries[i].Status, b.entries[i].MatchID = MatchStateMatched, m.ID
			}
		}
	}
	for i := range b.lines {
		for _, m := range b.groups {
			if containsID(m.BankLineIDs, b.lines[i].ID) {
				b.lines[i].Status, b.lines[i].MatchID = MatchStateMatched, m.ID
			}
		}
	}
	return b, nil
}

// matchGroups reads the account's match groups, oldest first. group limits it to one.
func (s *Service) matchGroups(ctx context.Context, account domain.ID, group domain.ID) ([]*Match, error) {
	q := `SELECT group_id, created_at, created_by, trust_account_id, action, automatic, ledger_id, bank_line_id FROM trust_matches WHERE trust_account_id = $1`
	args := []any{string(account)}
	if !group.IsZero() {
		q += ` AND group_id = $2`
		args = append(args, string(group))
	}
	rows, err := s.q(ctx).QueryContext(ctx, q+` ORDER BY created_at, id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	byID := map[domain.ID]*Match{}
	var order []*Match
	for rows.Next() {
		var gid, by, acct, action string
		var at time.Time
		var auto bool
		var ledger, line sql.NullString
		if err := rows.Scan(&gid, &at, &by, &acct, &action, &auto, &ledger, &line); err != nil {
			return nil, err
		}
		m := byID[domain.ID(gid)]
		if m == nil {
			m = &Match{ID: domain.ID(gid), CreatedAt: at.UTC(), CreatedBy: domain.ID(by), TrustAccountID: domain.ID(acct), Automatic: auto,
				BankLineIDs: []domain.ID{}, LedgerIDs: []domain.ID{}}
			byID[m.ID] = m
			order = append(order, m)
		}
		switch action {
		case matchAction:
			if ledger.Valid {
				m.LedgerIDs = append(m.LedgerIDs, domain.ID(ledger.String))
			}
			if line.Valid {
				m.BankLineIDs = append(m.BankLineIDs, domain.ID(line.String))
			}
		case unmatchAction:
			t, u := at.UTC(), domain.ID(by)
			m.Unmatched, m.UnmatchedAt, m.UnmatchedBy = true, &t, &u
		}
	}
	return order, rows.Err()
}

func (s *Service) fillMatchAmounts(ctx context.Context, ms ...*Match) error {
	for _, m := range ms {
		var total int64
		for _, id := range m.BankLineIDs {
			var v int64
			if err := s.q(ctx).QueryRowContext(ctx, `SELECT amount_cents FROM bank_statement_lines WHERE id = $1`, string(id)).Scan(&v); err != nil {
				return err
			}
			total += v
		}
		if len(m.BankLineIDs) == 0 {
			for _, id := range m.LedgerIDs {
				e, err := s.entry(ctx, id)
				if err != nil {
					return err
				}
				if positive(int64(e.Signed)) {
					total += int64(e.Signed)
				}
			}
		}
		m.AmountCents = total
	}
	return nil
}

// fillMatchAmountFromBook sets a match group's signed amount from the lines and
// entries already loaded for the account. Bank-line totals keep their signs, so a
// withdrawal stays negative and a matched pair is never shown as zero.
func fillMatchAmountFromBook(b *book, m *Match) {
	var total int64
	for _, id := range m.BankLineIDs {
		if l, ok := b.line(id); ok {
			total += l.AmountCents
		}
	}
	if len(m.BankLineIDs) == 0 {
		for _, id := range m.LedgerIDs {
			if e, ok := b.entry(id); ok && positive(int64(e.Signed)) {
				total += int64(e.Signed)
			}
		}
	}
	m.AmountCents = total
}

// adjustedDifference is the adjusted bank balance less the trust ledger, or nil
// when the worksheet has no statement balance to adjust.
func adjustedDifference(ws Worksheet) *int64 {
	if ws.AdjustedBankCents == nil {
		return nil
	}
	v := *ws.AdjustedBankCents - ws.BookCents
	return &v
}

// rawDifference is the statement balance less the trust ledger.
func rawDifference(statement, ledger int64) int64 {
	return statement - ledger
}

// signedDisplayRecon copies a stored reconciliation and, for a signed or reopened
// version, replaces the summary figures with the frozen worksheet. Drafts keep
// the stored row. The stored row itself is never rewritten.
func signedDisplayRecon(rec Reconciliation, ws Worksheet) Reconciliation {
	if ws.StatementBalanceCents != nil {
		rec.StatementBalanceCents = *ws.StatementBalanceCents
	}
	rec.LedgerTotalCents = ws.BookCents
	rec.ClientBalancesSumCents = ws.ClientsCents
	rec.StatementDifferenceCents = rawDifference(rec.StatementBalanceCents, rec.LedgerTotalCents)
	rec.ClientSumDifferenceCents = rec.LedgerTotalCents - rec.ClientBalancesSumCents
	return rec
}

func containsID(ids []domain.ID, id domain.ID) bool {
	for _, x := range ids {
		if x == id {
			return true
		}
	}
	return false
}

// describedCheck is the check number a description plainly names, such as "Check 1001",
// "Ck #1001" or "check no. 1001": the number must follow the word check, chk or ck, with
// at most a #, "no." or "number" between. A number that runs on into a decimal, date or
// range ("check 12/01", "check 250.00") is not taken, and a description naming two
// different checks gives none, so matching never guesses.
func describedCheck(desc string) string {
	var found string
	for _, m := range describedCheckRE.FindAllStringSubmatch(desc, -1) {
		if m[describedTail] != "" {
			continue
		}
		n := checkKey(m[describedNum])
		if n == "" {
			continue
		}
		if found != "" && found != n {
			return ""
		}
		found = n
	}
	return found
}

var describedCheckRE = regexp.MustCompile(`(?i)\b(?:check|chk|ck)\b\.?(?:\s*(?:no\.?|num\.?|number|#))?\s*[#:]?\s*(?P<num>[0-9]+)(?P<tail>[./,-][0-9]+)?\b`)

var describedNum, describedTail = describedCheckRE.SubexpIndex("num"), describedCheckRE.SubexpIndex("tail")

// checkKey compares check numbers without spaces or leading zeros, as banks pad them.
func checkKey(s string) string {
	return strings.TrimLeft(strings.TrimSpace(s), "0")
}

// daysApart is the whole days between two YYYY-MM-DD dates.
func daysApart(a, b string) (int, bool) {
	ta, err := time.Parse("2006-01-02", a)
	if err != nil {
		return 0, false
	}
	tb, err := time.Parse("2006-01-02", b)
	if err != nil {
		return 0, false
	}
	d := int(ta.Sub(tb).Hours() / 24)
	if negative(int64(d)) {
		d = -d
	}
	return d, true
}

// fits reports whether an unmatched ledger entry fits a bank line one to one: same
// amount and direction, book date within days of the bank date, and the same check
// number when both have one. An old entry's check number may come from its description.
func fits(l BankLine, e ReconEntry, days int) bool {
	if int64(e.Signed) != l.AmountCents {
		return false
	}
	if d, ok := daysApart(l.PostedOn, e.BookOn); !ok || d > days {
		return false
	}
	if a, b := checkKey(l.CheckNumber), checkKey(e.matchCheck); a != "" && b != "" && a != b {
		return false
	}
	return true
}

// candidates fills each unmatched line's one-to-one candidates.
func (b *book) candidates(days int) {
	for i := range b.lines {
		l := &b.lines[i]
		l.CandidateEntryIDs = []domain.ID{}
		if l.Status != MatchStateUnmatched {
			continue
		}
		for _, e := range b.entries {
			if e.Status == MatchStateUnmatched && fits(*l, e, days) {
				l.CandidateEntryIDs = append(l.CandidateEntryIDs, e.ID)
			}
		}
	}
}

// autoMatch matches each new line to the one ledger entry that fits it, when that entry
// fits no other unmatched line either. A line more than one entry fits is left for a
// person and counted in needsPick.
func (s *Service) autoMatch(ctx context.Context, who domain.Principal, b *book, newLines []domain.ID, days int) (matched []Match, needsPick int, err error) {
	b.candidates(days)
	fitCount := map[domain.ID]int{}
	for _, l := range b.lines {
		for _, id := range l.CandidateEntryIDs {
			fitCount[id]++
		}
	}
	for _, l := range b.lines {
		if l.Status != MatchStateUnmatched || !containsID(newLines, l.ID) || b.inSignedPeriod(l) {
			continue
		}
		switch {
		case onlyOne(len(l.CandidateEntryIDs)) && onlyOne(fitCount[l.CandidateEntryIDs[0]]):
			m, err := s.writeMatch(ctx, who, b.account.ID, []domain.ID{l.ID}, l.CandidateEntryIDs, true)
			if err != nil {
				return nil, 0, err
			}
			matched = append(matched, m)
		case several(len(l.CandidateEntryIDs)):
			needsPick++
		}
	}
	return matched, needsPick, nil
}

// suggestions finds the suggested many-to-one matches: an unmatched bank deposit equal to
// the sum of two or more unmatched card or ACH deposits booked on one or more days in a
// row, from days before the bank date up to it. Card and ACH deposits are tried apart and
// together; each grouping is one suggestion, since two groupings can add to one total.
func (b *book) suggestions(days int) []Suggestion {
	var out []Suggestion
	seen := map[string]bool{}
	for _, l := range b.lines {
		if l.Status != MatchStateUnmatched || !positive(l.AmountCents) || b.inSignedPeriod(l) {
			continue
		}
		var pool []ReconEntry
		for _, e := range b.entries {
			if e.Status != MatchStateUnmatched || e.StoredType != TypeDeposit || b.reversed[e.ID] || !positive(int64(e.Signed)) {
				continue
			}
			if e.Method != "card" && e.Method != "ach" {
				continue
			}
			if e.BookOn > l.PostedOn {
				continue
			}
			if d, ok := daysApart(l.PostedOn, e.BookOn); !ok || d > days {
				continue
			}
			pool = append(pool, e)
		}
		var dates []string
		byDate := map[string][]ReconEntry{}
		for _, e := range pool {
			if _, ok := byDate[e.BookOn]; !ok {
				dates = append(dates, e.BookOn)
			}
			byDate[e.BookOn] = append(byDate[e.BookOn], e)
		}
		sort.Strings(dates)
		for i := range dates {
			for j := i; j < len(dates); j++ {
				for _, method := range []string{"card", "ach", ""} {
					var ids []domain.ID
					var sum int64
					for _, d := range dates[i : j+1] {
						for _, e := range byDate[d] {
							if method == "" || e.Method == method {
								ids = append(ids, e.ID)
								sum += int64(e.Signed)
							}
						}
					}
					if !several(len(ids)) || sum != l.AmountCents {
						continue
					}
					sg := Suggestion{TrustAccountID: b.account.ID, BankLineIDs: []domain.ID{l.ID}, LedgerIDs: sortedIDs(ids), AmountCents: sum,
						PostedOn: l.PostedOn, FirstBookOn: dates[i], LastBookOn: dates[j]}
					sg.ID = suggestionID(sg)
					if !seen[sg.ID] {
						seen[sg.ID] = true
						out = append(out, sg)
					}
				}
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// onlyOne and several are counts of a list, not limits: exactly one, and more than one.
func onlyOne(n int) bool { return n-1 == int(0) }

func several(n int) bool { return n-1 > int(0) }

func sortedIDs(ids []domain.ID) []domain.ID {
	out := append([]domain.ID(nil), ids...)
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// suggestionID names a suggestion by its bank lines and ledger entries, so the same
// grouping keeps its id from one read to the next.
func suggestionID(sg Suggestion) string {
	h := sha256.New()
	for _, id := range sg.BankLineIDs {
		h.Write([]byte("b:" + string(id) + ";"))
	}
	for _, id := range sg.LedgerIDs {
		h.Write([]byte("l:" + string(id) + ";"))
	}
	return "sg-" + hex.EncodeToString(h.Sum(nil))
}

// writeMatch stores one match group: a 'match' row per member.
func (s *Service) writeMatch(ctx context.Context, who domain.Principal, account domain.ID, lines, ledger []domain.ID, automatic bool) (Match, error) {
	group, err := s.newID()
	if err != nil {
		return Match{}, err
	}
	now := s.now()
	m := Match{ID: group, CreatedAt: now, CreatedBy: actorID(who), TrustAccountID: account, Automatic: automatic,
		BankLineIDs: append([]domain.ID{}, lines...), LedgerIDs: append([]domain.ID{}, ledger...)}
	insert := func(ledgerID, lineID any) error {
		id, err := s.newID()
		if err != nil {
			return err
		}
		_, err = s.q(ctx).ExecContext(ctx, `INSERT INTO trust_matches (id, created_at, created_by, trust_account_id, group_id, action, automatic, ledger_id, bank_line_id)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)`, string(id), now, string(m.CreatedBy), string(account), string(group), matchAction, automatic, ledgerID, lineID)
		return err
	}
	for _, id := range lines {
		if err := insert(nil, string(id)); err != nil {
			return Match{}, err
		}
	}
	for _, id := range ledger {
		if err := insert(string(id), nil); err != nil {
			return Match{}, err
		}
	}
	how := "by hand"
	if automatic {
		how = "automatically"
	}
	if err := s.record(ctx, who, "trust_match", group, "match", "", MatchStateMatched,
		fmt.Sprintf("%d bank lines and %d ledger entries matched %s", len(lines), len(ledger), how)); err != nil {
		return Match{}, err
	}
	return m, s.fillMatchAmounts(ctx, &m)
}

// Match stores a match by hand, or a suggestion accepted with one click: bank lines and
// ledger entries on one account, all unmatched, whose totals are equal.
func (s *Service) Match(ctx context.Context, who domain.Principal, in MatchInput, key string) (Match, error) {
	if err := s.allowReconWrite(ctx, who); err != nil {
		return Match{}, err
	}
	if !several(len(in.BankLineIDs) + len(in.LedgerIDs)) {
		return Match{}, domain.Invalid("ledger_ids", "Pick at least two items to match: bank lines, ledger entries, or both.")
	}
	var out Match
	var events []Event
	joined, err := s.tx(ctx, func(ctx context.Context) error {
		if err := s.lock(ctx); err != nil {
			return err
		}
		if _, err := s.account(ctx, in.TrustAccountID); err != nil {
			return err
		}
		var err error
		out, _, err = idem(ctx, s, who, "trust.match", key, in, func() (Match, error) {
			b, err := s.loadBook(ctx, in.TrustAccountID)
			if err != nil {
				return Match{}, err
			}
			var bank, ledger int64
			seen := map[domain.ID]bool{}
			for _, id := range in.BankLineIDs {
				if seen[id] {
					return Match{}, domain.Invalid("bank_line_ids", "A bank line is picked twice. Pick each one once.")
				}
				seen[id] = true
				l, ok := b.line(id)
				if !ok {
					return Match{}, domain.NotFound("bank_line")
				}
				if l.Status != MatchStateUnmatched {
					return Match{}, domain.Conflict("The bank line from " + l.PostedOn + " for " + domain.Cents(l.AmountCents).String() + " is already matched. Unmatch it first.")
				}
				bank += l.AmountCents
			}
			for _, id := range in.LedgerIDs {
				if seen[id] {
					return Match{}, domain.Invalid("ledger_ids", "A ledger entry is picked twice. Pick each one once.")
				}
				seen[id] = true
				e, ok := b.entry(id)
				if !ok {
					return Match{}, domain.NotFound("trust_entry")
				}
				if e.Status != MatchStateUnmatched {
					return Match{}, domain.Conflict("The ledger entry from " + e.BookOn + " for " + e.Signed.String() + " is already matched. Unmatch it first.")
				}
				ledger += int64(e.Signed)
			}
			if bank != ledger {
				return Match{}, domain.Invalid("ledger_ids", fmt.Sprintf("The bank lines total %s and the ledger entries total %s. Pick lines and entries with equal totals.",
					domain.Cents(bank), domain.Cents(ledger)))
			}
			if err := b.matchLocked(in.BankLineIDs, in.LedgerIDs); err != nil {
				return Match{}, err
			}
			m, err := s.writeMatch(ctx, who, in.TrustAccountID, in.BankLineIDs, in.LedgerIDs, false)
			events = []Event{matchedEvent(m)}
			return m, err
		})
		return err
	})
	if err != nil {
		return Match{}, err
	}
	s.publish(ctx, joined, stampActors(who, events))
	return out, nil
}

func (b *book) line(id domain.ID) (BankLine, bool) {
	for _, l := range b.lines {
		if l.ID == id {
			return l, true
		}
	}
	return BankLine{}, false
}

func (b *book) entry(id domain.ID) (ReconEntry, bool) {
	for _, e := range b.entries {
		if e.ID == id {
			return e, true
		}
	}
	return ReconEntry{}, false
}

// matchAccount finds the account a match group belongs to.
func (s *Service) matchAccount(ctx context.Context, group domain.ID) (domain.ID, error) {
	var account string
	err := s.q(ctx).QueryRowContext(ctx, `SELECT trust_account_id FROM trust_matches WHERE group_id = $1 LIMIT 1`, string(group)).Scan(&account)
	if errors.Is(err, sql.ErrNoRows) {
		return "", domain.NotFound("trust_match")
	}
	return domain.ID(account), err
}

// Unmatch ends a match group with a new row. The ledger and the group's rows stay.
func (s *Service) Unmatch(ctx context.Context, who domain.Principal, group domain.ID, key string) (Match, error) {
	if err := s.allowReconWrite(ctx, who); err != nil {
		return Match{}, err
	}
	var out Match
	var events []Event
	joined, err := s.tx(ctx, func(ctx context.Context) error {
		if err := s.lock(ctx); err != nil {
			return err
		}
		account, err := s.matchAccount(ctx, group)
		if err != nil {
			return err
		}
		if _, err := s.account(ctx, account); err != nil {
			if code := apiCode(err); code == "not_found" {
				return domain.NotFound("trust_match")
			}
			return err
		}
		out, _, err = idem(ctx, s, who, "trust.unmatch/"+string(group), key, map[string]string{"match_id": string(group)}, func() (Match, error) {
			ms, err := s.matchGroups(ctx, account, group)
			if err != nil {
				return Match{}, err
			}
			if len(ms) == 0 {
				return Match{}, domain.NotFound("trust_match")
			}
			m := ms[0]
			if m.Unmatched {
				return Match{}, domain.Conflict("This match was already undone.")
			}
			b, err := s.loadBook(ctx, account)
			if err != nil {
				return Match{}, err
			}
			if err := b.matchLocked(m.BankLineIDs, m.LedgerIDs); err != nil {
				return Match{}, err
			}
			id, err := s.newID()
			if err != nil {
				return Match{}, err
			}
			now := s.now()
			if _, err := s.q(ctx).ExecContext(ctx, `INSERT INTO trust_matches (id, created_at, created_by, trust_account_id, group_id, action, automatic)
				VALUES ($1,$2,$3,$4,$5,$6,FALSE)`, string(id), now, string(actorID(who)), string(account), string(group), unmatchAction); err != nil {
				return Match{}, err
			}
			if err := s.record(ctx, who, "trust_match", group, "match", MatchStateMatched, MatchStateUnmatched, "match undone"); err != nil {
				return Match{}, err
			}
			by := actorID(who)
			m.Unmatched, m.UnmatchedAt, m.UnmatchedBy = true, &now, &by
			events = []Event{{Name: "trust.unmatched", RecordID: group, Data: map[string]string{"trust_account_id": string(account)}}}
			return *m, s.fillMatchAmounts(ctx, m)
		})
		return err
	})
	if err != nil {
		return Match{}, err
	}
	s.publish(ctx, joined, stampActors(who, events))
	return out, nil
}

func apiCode(err error) string {
	var api *domain.APIError
	if errors.As(err, &api) {
		return api.Code
	}
	return ""
}

// Reads.

// readBook checks trust read and the account, then loads its book.
func (s *Service) readBook(ctx context.Context, who domain.Principal, account domain.ID) (*book, int, error) {
	if err := s.allow(ctx, who, domain.ResTrust, domain.ActionRead, ""); err != nil {
		return nil, 0, err
	}
	if clientOnly(who) {
		return nil, 0, domain.Forbidden("role does not allow this trust operation")
	}
	if _, err := s.account(ctx, account); err != nil {
		return nil, 0, err
	}
	b, err := s.loadBook(ctx, account)
	if err != nil {
		return nil, 0, err
	}
	days, err := s.matchDays(ctx)
	if err != nil {
		return nil, 0, err
	}
	b.candidates(days)
	return b, days, nil
}

// Statements lists the account's imports, oldest first.
func (s *Service) Statements(ctx context.Context, who domain.Principal, account domain.ID, cursor string, limit int) (Page[BankImport], error) {
	if _, _, err := s.readBook(ctx, who, account); err != nil {
		return Page[BankImport]{}, err
	}
	limit, err := s.pageLimit(ctx, limit)
	if err != nil {
		return Page[BankImport]{}, err
	}
	all, err := s.imports(ctx, account)
	if err != nil {
		return Page[BankImport]{}, err
	}
	return paginate(all, func(i BankImport) domain.ID { return i.ID }, cursor, limit), nil
}

func (s *Service) imports(ctx context.Context, account domain.ID) ([]BankImport, error) {
	rows, err := s.q(ctx).QueryContext(ctx, `SELECT id, created_at, created_by, trust_account_id, file_name, sha256, format, line_count, imported_count, skipped_count,
		COALESCE(to_char(statement_end_on, 'YYYY-MM-DD'), ''), statement_balance_cents FROM bank_statement_imports WHERE trust_account_id = $1 ORDER BY id`, string(account))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []BankImport
	for rows.Next() {
		var i BankImport
		var bal sql.NullInt64
		if err := rows.Scan(&i.ID, &i.CreatedAt, &i.CreatedBy, &i.TrustAccountID, &i.FileName, &i.SHA256, &i.Format, &i.LineCount, &i.ImportedCount, &i.SkippedCount, &i.StatementEndOn, &bal); err != nil {
			return nil, err
		}
		i.CreatedAt = i.CreatedAt.UTC()
		if bal.Valid {
			v := bal.Int64
			i.StatementBalanceCents = &v
		}
		out = append(out, i)
	}
	return out, rows.Err()
}

// BankLines lists the account's bank lines with their match state and candidates.
func (s *Service) BankLines(ctx context.Context, who domain.Principal, account domain.ID, f BankLineFilter) (Page[BankLine], error) {
	switch f.Status {
	case "", "all", MatchStateMatched, MatchStateUnmatched:
	default:
		return Page[BankLine]{}, domain.Invalid("status", "status is matched, unmatched or all")
	}
	for k, v := range map[string]string{"from_date": f.FromDate, "to_date": f.ToDate} {
		if v != "" && !validDate(v) {
			return Page[BankLine]{}, domain.Invalid(k, "Enter the date as YYYY-MM-DD.")
		}
	}
	b, _, err := s.readBook(ctx, who, account)
	if err != nil {
		return Page[BankLine]{}, err
	}
	limit, err := s.pageLimit(ctx, f.Limit)
	if err != nil {
		return Page[BankLine]{}, err
	}
	return paginate(b.filterLines(f), func(l BankLine) domain.ID { return l.ID }, f.Cursor, limit), nil
}

func (b *book) filterLines(f BankLineFilter) []BankLine {
	var out []BankLine
	for _, l := range b.lines {
		if f.Status != "" && f.Status != "all" && l.Status != f.Status {
			continue
		}
		if (f.FromDate != "" && l.PostedOn < f.FromDate) || (f.ToDate != "" && l.PostedOn > f.ToDate) {
			continue
		}
		out = append(out, l)
	}
	return out
}

// UnmatchedEntries lists the account's ledger entries no match holds, oldest first.
func (s *Service) UnmatchedEntries(ctx context.Context, who domain.Principal, account domain.ID, cursor string, limit int) (Page[ReconEntry], error) {
	b, _, err := s.readBook(ctx, who, account)
	if err != nil {
		return Page[ReconEntry]{}, err
	}
	limit, err = s.pageLimit(ctx, limit)
	if err != nil {
		return Page[ReconEntry]{}, err
	}
	var out []ReconEntry
	for _, e := range b.entries {
		if e.Status == MatchStateUnmatched {
			e.MatterLabel, e.ClientName = s.matterLabel(ctx, e.MatterID), s.clientName(ctx, e.ClientID)
			out = append(out, e)
		}
	}
	return paginate(out, func(e ReconEntry) domain.ID { return e.ID }, cursor, limit), nil
}

// Suggestions lists the suggested many-to-one matches open on the account.
func (s *Service) Suggestions(ctx context.Context, who domain.Principal, account domain.ID, cursor string, limit int) (Page[Suggestion], error) {
	if account.IsZero() {
		return Page[Suggestion]{}, domain.Invalid("trust_account_id", "Pick the trust account.")
	}
	b, days, err := s.readBook(ctx, who, account)
	if err != nil {
		return Page[Suggestion]{}, err
	}
	limit, err = s.pageLimit(ctx, limit)
	if err != nil {
		return Page[Suggestion]{}, err
	}
	return paginate(b.suggestions(days), func(sg Suggestion) domain.ID { return domain.ID(sg.ID) }, cursor, limit), nil
}

// MatchGroup returns one match group.
func (s *Service) MatchGroup(ctx context.Context, who domain.Principal, group domain.ID) (Match, error) {
	if err := s.allow(ctx, who, domain.ResTrust, domain.ActionRead, ""); err != nil {
		return Match{}, err
	}
	account, err := s.matchAccount(ctx, group)
	if err != nil {
		return Match{}, err
	}
	if _, _, err := s.readBook(ctx, who, account); err != nil {
		if apiCode(err) == "not_found" {
			return Match{}, domain.NotFound("trust_match")
		}
		return Match{}, err
	}
	ms, err := s.matchGroups(ctx, account, group)
	if err != nil || len(ms) == 0 {
		return Match{}, notFound(err, "trust_match")
	}
	return *ms[0], s.fillMatchAmounts(ctx, ms[0])
}

// Worksheet builds the three-way reconciliation of the account as of end (PRD 7.6).
// typed is a statement ending balance the person typed; without it the balance of an
// imported statement ending that day is used.
func (s *Service) Worksheet(ctx context.Context, who domain.Principal, account domain.ID, end string, typed *int64) (Worksheet, error) {
	if !validDate(end) {
		return Worksheet{}, domain.Invalid("end", "Enter the statement end date as YYYY-MM-DD.")
	}
	b, _, err := s.readBook(ctx, who, account)
	if err != nil {
		return Worksheet{}, err
	}
	return s.buildWorksheet(ctx, b, end, typed)
}

// buildWorksheet is the worksheet of a loaded book. The caller has checked access.
func (s *Service) buildWorksheet(ctx context.Context, b *book, end string, typed *int64) (Worksheet, error) {
	account := b.account.ID
	w := Worksheet{TrustAccountID: account, AccountName: b.account.Name + " ****" + b.account.LastFour, EndOn: end, StatementBalanceSource: BalanceMissing,
		DepositsInTransit: []WorksheetEntry{}, OutstandingOut: []WorksheetEntry{}, Clients: []ClientBalance{}, Differences: []Difference{}, UnmatchedBankLines: []BankLine{}}
	if typed != nil {
		v := *typed
		w.StatementBalanceCents, w.StatementBalanceSource = &v, BalanceTyped
	} else {
		imps, err := s.imports(ctx, account)
		if err != nil {
			return Worksheet{}, err
		}
		for _, i := range imps {
			if i.StatementEndOn == end && i.StatementBalanceCents != nil {
				v := *i.StatementBalanceCents
				w.StatementBalanceCents, w.StatementBalanceSource = &v, BalanceFromStatement
			}
		}
	}
	// A ledger entry has cleared the bank by end when its match group holds a bank line
	// posted on or before end. A group with no bank line (an entry and its reversal) nets
	// to zero and leaves both off the bank side.
	cleared := map[domain.ID]bool{}
	for _, m := range b.groups {
		if len(m.BankLineIDs) == 0 {
			for _, id := range m.LedgerIDs {
				cleared[id] = true
			}
			continue
		}
		for _, lid := range m.BankLineIDs {
			if l, ok := b.line(lid); ok && l.PostedOn <= end {
				for _, id := range m.LedgerIDs {
					cleared[id] = true
				}
			}
		}
	}
	type key struct{ client, matter domain.ID }
	clients := map[key]int64{}
	var keys []key
	for _, e := range b.entries {
		if e.BookOn > end {
			continue
		}
		w.BookCents += int64(e.Signed)
		k := key{e.ClientID, e.MatterID}
		if _, ok := clients[k]; !ok {
			keys = append(keys, k)
		}
		clients[k] += int64(e.Signed)
		if cleared[e.ID] {
			continue
		}
		we := WorksheetEntry{EntryID: e.ID, BookOn: e.BookOn, MatterID: e.MatterID, MatterLabel: s.matterLabel(ctx, e.MatterID), ClientName: s.clientName(ctx, e.ClientID),
			Description: e.Description, CheckNumber: e.CheckNumber, AmountCents: int64(e.Signed), EntryType: e.EntryType, ReversesEntryID: e.ReversesEntryID}
		if e.ReversesEntryID != nil || e.EntryType == TypeReversal || e.StoredType == TypeReversal {
			we.EntryType = TypeReversal
		}
		if positive(int64(e.Signed)) {
			w.DepositsInTransit = append(w.DepositsInTransit, we)
			w.DepositsInTransitCents += we.AmountCents
		} else if negative(int64(e.Signed)) {
			we.AmountCents = -we.AmountCents
			w.OutstandingOut = append(w.OutstandingOut, we)
			w.OutstandingOutCents += we.AmountCents
		}
	}
	for _, k := range keys {
		w.ClientsCents += clients[k]
		if clients[k] == int64(0) {
			continue
		}
		w.Clients = append(w.Clients, ClientBalance{ClientID: k.client, ClientName: s.clientName(ctx, k.client), MatterID: k.matter, MatterLabel: s.matterLabel(ctx, k.matter), BalanceCents: clients[k]})
	}
	sort.Slice(w.Clients, func(i, j int) bool {
		if w.Clients[i].ClientName != w.Clients[j].ClientName {
			return w.Clients[i].ClientName < w.Clients[j].ClientName
		}
		return w.Clients[i].MatterLabel < w.Clients[j].MatterLabel
	})
	for _, l := range b.lines {
		if l.Status == MatchStateUnmatched && l.PostedOn <= end {
			w.UnmatchedBankLines = append(w.UnmatchedBankLines, l)
		}
	}
	diff := func(between, label string, a, b int64) {
		if a != b {
			w.Differences = append(w.Differences, Difference{Between: between, Label: label, AmountCents: a - b})
		}
	}
	if w.StatementBalanceCents != nil {
		adj := *w.StatementBalanceCents + w.DepositsInTransitCents - w.OutstandingOutCents
		w.AdjustedBankCents = &adj
		diff("bank_book", "Adjusted bank balance less the trust ledger", adj, w.BookCents)
		diff("bank_clients", "Adjusted bank balance less the client balances", adj, w.ClientsCents)
	}
	diff("book_clients", "Trust ledger less the client balances", w.BookCents, w.ClientsCents)
	// Three-way agreement is not enough: an unmatched imported bank line is unresolved
	// even when treating the matching book entry as outstanding makes the figures agree.
	w.Balanced = w.StatementBalanceCents != nil && len(w.Differences) == 0 && len(w.UnmatchedBankLines) == 0
	return w, nil
}

// unresolvedImportedLines is the sign-off refusal when imported bank lines in the
// period are still unmatched. Outstanding book items are a different list.
func unresolvedImportedLines(ws Worksheet) error {
	if len(ws.UnmatchedBankLines) == 0 {
		return nil
	}
	return domain.Conflict("This reconciliation still has an imported bank line that isn't matched. Match each imported bank line or create its ledger entry, then sign. An unmatched imported line is not an outstanding book item.")
}

// importedStatementBalance is the ending balance of the latest imported statement
// for end, or nil when no import for that date recorded a balance.
func (s *Service) importedStatementBalance(ctx context.Context, account domain.ID, end string) (*int64, error) {
	latest, err := s.latestImportedStatement(ctx, account, end)
	if err != nil || latest == nil {
		return nil, err
	}
	return latest.StatementBalanceCents, nil
}

// latestImportedStatement is the newest import for end that recorded a statement
// balance, or nil when no such import exists.
func (s *Service) latestImportedStatement(ctx context.Context, account domain.ID, end string) (*BankImport, error) {
	imps, err := s.imports(ctx, account)
	if err != nil {
		return nil, err
	}
	var latest *BankImport
	for i := range imps {
		if imps[i].StatementEndOn == end && imps[i].StatementBalanceCents != nil {
			found := imps[i]
			latest = &found
		}
	}
	return latest, nil
}

// latestStatementEnd is the end date of the account's newest import that has one.
func (s *Service) latestStatementEnd(ctx context.Context, account domain.ID) string {
	imps, err := s.imports(ctx, account)
	if err != nil {
		return ""
	}
	for i := len(imps) - 1; !negative(int64(i)); i-- {
		if imps[i].StatementEndOn != "" {
			return imps[i].StatementEndOn
		}
	}
	return ""
}
