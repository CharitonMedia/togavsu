package trust

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/trust/bankstatement"
)

// The Bank statements screens (PRD batch 3 sections 7.4 to 7.6): import on each trust
// account, match bank lines to ledger entries, and the reconciliation worksheet.

// bankView holds what the bank screens show.
type bankView struct {
	Rows         []bankAccountRow
	Account      Account
	AccountLabel string
	CanMatch     bool
	// Key is a fresh idempotency key for each form on the screen.
	Key         string
	Lines       []bankLineRow
	Entries     []ReconEntry
	Matched     []matchRow
	Suggestions []suggestionRow
	Imports     []BankImport
	Days        int
	// SignedThrough is the latest signed statement date; its matches can't change.
	SignedThrough string
	// Import pages.
	Result   *ImportResult
	Preview  *ImportPreview
	FileName string
	Content  string
	Mapping  bankstatement.Mapping
	// Worksheet page.
	Worksheet   *Worksheet
	End         string
	BalanceText string
	Sign        *worksheetSign
}

type bankAccountRow struct {
	Account
	Label     string
	Hidden    bool
	Imports   int
	Unmatched int
	LastEnd   string
}

type bankLineRow struct {
	BankLine
	Cands    []ReconEntry
	NewEntry string
}

type matchRow struct {
	Match
	Lines   []BankLine
	Entries []ReconEntry
	// Locked is set when the group is in a signed period.
	Locked bool
}

type suggestionRow struct {
	Suggestion
	Line    BankLine
	Entries []ReconEntry
}

// entryPrefill fills the ledger's new-entry form from a bank line (Create ledger entry).
type entryPrefill struct {
	On                                     bool
	TrustAccountID                         domain.ID
	EntryType, Amount, Method, Description string
	CheckNumber, EffectiveOn, BankLineID   string
}

func (h *Handler) bankPageRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /trust/bank", h.bankPage)
	mux.HandleFunc("GET /trust/bank/{trust_account_id}", h.bankLinesPage)
	mux.HandleFunc("POST /trust/bank/{trust_account_id}/import", h.importPost)
	mux.HandleFunc("POST /trust/bank/{trust_account_id}/match", h.matchPost)
	mux.HandleFunc("POST /trust/bank/{trust_account_id}/matches/{match_id}/unmatch", h.unmatchPost)
	mux.HandleFunc("GET /trust/bank/{trust_account_id}/worksheet", h.worksheetPage)
	h.signoffPageRoutes(mux)
}

func accountLabel(a Account) string {
	if a.LastFour == "" {
		return a.Name
	}
	return a.Name + " ****" + a.LastFour
}

// bankBase fills the shared fields of a bank screen.
func (h *Handler) bankBase(w http.ResponseWriter, r *http.Request, title string) (domain.Principal, *view, bool) {
	p, v, ok := h.base(w, r, title)
	if !ok {
		return p, nil, false
	}
	key, err := h.Svc.newID()
	if err != nil {
		h.fail(w, r, err)
		return p, nil, false
	}
	v.Bank = &bankView{CanMatch: h.Svc.allowReconWrite(r.Context(), p) == nil, Key: string(key)}
	return p, v, true
}

// bankPage lists every trust account with its Import form.
func (h *Handler) bankPage(w http.ResponseWriter, r *http.Request) {
	p, v, ok := h.bankBase(w, r, "Bank Statements")
	if !ok {
		return
	}
	ctx := r.Context()
	accounts, err := h.Svc.accounts(ctx)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	for _, a := range accounts {
		row := bankAccountRow{Account: a, Label: accountLabel(a)}
		b, _, err := h.Svc.readBook(ctx, p, a.ID)
		if apiCode(err) == "not_found" {
			row.Hidden = true
			v.Bank.Rows = append(v.Bank.Rows, row)
			continue
		}
		if err != nil {
			h.fail(w, r, err)
			return
		}
		for _, l := range b.lines {
			if l.Status == MatchStateUnmatched {
				row.Unmatched++
			}
		}
		imps, err := h.Svc.imports(ctx, a.ID)
		if err != nil {
			h.fail(w, r, err)
			return
		}
		row.Imports, row.LastEnd = len(imps), h.Svc.latestStatementEnd(ctx, a.ID)
		v.Bank.Rows = append(v.Bank.Rows, row)
	}
	h.render(w, r, "bank.html", v)
}

// bankLinesPage shows one account's bank lines, suggestions and matches.
func (h *Handler) bankLinesPage(w http.ResponseWriter, r *http.Request) {
	p, v, ok := h.bankBase(w, r, "Bank Lines")
	if !ok {
		return
	}
	ctx := r.Context()
	b, days, err := h.Svc.readBook(ctx, p, pathID(r, "trust_account_id"))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	bv := v.Bank
	bv.Account, bv.AccountLabel, bv.Days, bv.SignedThrough = b.account, accountLabel(b.account), days, b.signedThrough
	named := func(e ReconEntry) ReconEntry {
		e.MatterLabel, e.ClientName = h.Svc.matterLabel(ctx, e.MatterID), h.Svc.clientName(ctx, e.ClientID)
		return e
	}
	for _, l := range b.lines {
		if l.Status != MatchStateUnmatched {
			continue
		}
		row := bankLineRow{BankLine: l, NewEntry: newEntryLink(b.account.ID, l)}
		for _, id := range l.CandidateEntryIDs {
			if e, ok := b.entry(id); ok {
				row.Cands = append(row.Cands, named(e))
			}
		}
		bv.Lines = append(bv.Lines, row)
	}
	for _, e := range b.entries {
		if e.Status == MatchStateUnmatched {
			bv.Entries = append(bv.Entries, named(e))
		}
	}
	sort.SliceStable(bv.Lines, func(i, j int) bool { return bv.Lines[i].PostedOn < bv.Lines[j].PostedOn })
	sort.SliceStable(bv.Entries, func(i, j int) bool { return bv.Entries[i].BookOn < bv.Entries[j].BookOn })
	for _, sg := range b.suggestions(days) {
		row := suggestionRow{Suggestion: sg}
		row.Line, _ = b.line(sg.BankLineIDs[0])
		for _, id := range sg.LedgerIDs {
			if e, ok := b.entry(id); ok {
				row.Entries = append(row.Entries, named(e))
			}
		}
		bv.Suggestions = append(bv.Suggestions, row)
	}
	var groups []*Match
	for _, m := range b.groups {
		groups = append(groups, m)
	}
	sort.Slice(groups, func(i, j int) bool { return groups[i].ID > groups[j].ID })
	for _, m := range groups {
		row := matchRow{Match: *m, Locked: b.matchLocked(m.BankLineIDs, m.LedgerIDs) != nil}
		for _, id := range m.BankLineIDs {
			if l, ok := b.line(id); ok {
				row.Lines = append(row.Lines, l)
			}
		}
		for _, id := range m.LedgerIDs {
			if e, ok := b.entry(id); ok {
				row.Entries = append(row.Entries, named(e))
			}
		}
		bv.Matched = append(bv.Matched, row)
	}
	if bv.Imports, err = h.Svc.imports(ctx, b.account.ID); err != nil {
		h.fail(w, r, err)
		return
	}
	h.render(w, r, "banklines.html", v)
}

// newEntryLink opens the ledger's new-entry form filled from a bank line.
func newEntryLink(account domain.ID, l BankLine) string {
	q := url.Values{"prefill": {"1"}, "trust_account_id": {string(account)}, "bank_line_id": {string(l.ID)},
		"description": {l.Description}, "effective_on": {l.PostedOn}}
	amount := l.AmountCents
	q.Set("entry_type", TypeDeposit)
	if negative(amount) {
		q.Set("entry_type", TypeWithdrawal)
		amount = -amount
	}
	q.Set("amount", domain.Cents(amount).String())
	q.Set("method", "other")
	if l.CheckNumber != "" {
		q.Set("check_number", l.CheckNumber)
		q.Set("method", "check")
	}
	return "/trust/ledger?" + q.Encode()
}

// prefillFrom reads the new-entry prefill from the ledger page's query.
func prefillFrom(q url.Values) entryPrefill {
	if q.Get("prefill") == "" {
		return entryPrefill{}
	}
	return entryPrefill{On: true, TrustAccountID: domain.ID(q.Get("trust_account_id")), EntryType: q.Get("entry_type"), Amount: q.Get("amount"),
		Method: q.Get("method"), Description: q.Get("description"), CheckNumber: q.Get("check_number"), EffectiveOn: q.Get("effective_on"),
		BankLineID: q.Get("bank_line_id")}
}

// readUpload reads the import form: a chosen file, or the file carried on from the
// mapping or statement page.
func (h *Handler) readUpload(r *http.Request) (string, string, error) {
	max := h.Svc.uploadLimit(r.Context())
	if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			return "", "", domain.Invalid("file", "The file didn't upload. Pick it again and import.")
		}
		f, hdr, err := r.FormFile("file")
		if errors.Is(err, http.ErrMissingFile) {
			return "", "", domain.Invalid("file", "Pick the statement file to import.")
		}
		if err != nil {
			return "", "", domain.Invalid("file", "The file didn't upload. Pick it again and import.")
		}
		defer f.Close()
		data, err := io.ReadAll(io.LimitReader(f, max+1))
		if err != nil {
			return "", "", err
		}
		if int64(len(data)) > max {
			return "", "", domain.Invalid("file", "The file is larger than the largest upload allowed.")
		}
		return hdr.Filename, base64.StdEncoding.EncodeToString(data), nil
	}
	return r.FormValue("file_name"), r.FormValue("content_base64"), nil
}

// mappingFrom reads the CSV mapping fields of the mapping page, nil when absent.
func mappingFrom(r *http.Request) *bankstatement.Mapping {
	if r.FormValue("mapping") != "1" {
		return nil
	}
	m := bankstatement.Mapping{NoHeader: r.FormValue("no_header") == "on", Delimiter: r.FormValue("delimiter"), DateFormat: r.FormValue("date_format"),
		Date: r.FormValue("date"), Amount: r.FormValue("amount"), Direction: r.FormValue("direction"), DecimalComma: r.FormValue("decimal_comma") == "on",
		Debit: r.FormValue("debit"), Credit: r.FormValue("credit"), Description: r.FormValue("description"), CheckNumber: r.FormValue("check_number"),
		Reference: r.FormValue("reference")}
	return &m
}

// importPost imports a statement from the Bank statements screen. A CSV file with no
// saved mapping, or a file that holds statements for several accounts, comes back as a
// form that asks for the mapping or the statement and carries the file on.
func (h *Handler) importPost(w http.ResponseWriter, r *http.Request) {
	p, err := h.Principal(r)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	account := pathID(r, "trust_account_id")
	ret := "/trust/bank"
	name, content, err := h.readUpload(r)
	if err != nil {
		back(w, r, ret, err, "")
		return
	}
	in := ImportInput{FileName: name, ContentBase64: content, Mapping: mappingFrom(r)}
	if s := r.FormValue("statement"); s != "" {
		if n, err := strconv.Atoi(s); err == nil {
			in.Statement = &n
		}
	}
	ctx := r.Context()
	res, err := h.Svc.ImportStatement(ctx, p, account, in, r.FormValue("idempotency_key"))
	var api *domain.APIError
	if errors.As(err, &api) && api.Code == "validation" && (api.Field == "mapping" || api.Field == "statement") {
		h.importAsk(w, r, p, account, in, api)
		return
	}
	if err != nil {
		if in.Mapping != nil && errors.As(err, &api) && api.Code == "validation" {
			h.importAsk(w, r, p, account, in, api)
			return
		}
		back(w, r, ret, err, "")
		return
	}
	_, v, ok := h.bankBase(w, r, "Statement Imported")
	if !ok {
		return
	}
	a, err := h.Svc.account(ctx, account)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	v.Bank.Account, v.Bank.AccountLabel, v.Bank.Result = a, accountLabel(a), &res
	h.render(w, r, "bankimport.html", v)
}

// importAsk draws the CSV mapping form or the statement picker, carrying the file on.
func (h *Handler) importAsk(w http.ResponseWriter, r *http.Request, p domain.Principal, account domain.ID, in ImportInput, cause *domain.APIError) {
	ctx := r.Context()
	_, v, ok := h.bankBase(w, r, "Import Bank Statement")
	if !ok {
		return
	}
	asked := in
	asked.Mapping = nil
	prev, err := h.Svc.PreviewStatement(ctx, p, account, asked)
	if err != nil {
		back(w, r, "/trust/bank", err, "")
		return
	}
	a, err := h.Svc.account(ctx, account)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	bv := v.Bank
	bv.Account, bv.AccountLabel, bv.Preview, bv.FileName, bv.Content = a, accountLabel(a), &prev, maskNumbers(in.FileName), in.ContentBase64
	switch {
	case in.Mapping != nil:
		bv.Mapping = *in.Mapping
	case prev.Proposal != nil:
		bv.Mapping = prev.Proposal.Mapping
	case prev.SavedMapping != nil:
		bv.Mapping = *prev.SavedMapping
	}
	// The first ask for a mapping or a statement is the form itself; anything after is
	// an error with the person's choice.
	if first := (cause.Field == "mapping" && in.Mapping == nil) || (cause.Field == "statement" && in.Statement == nil); !first {
		v.Error = cause.Message
	}
	if prev.Proposal == nil && prev.Format == string(bankstatement.FormatCSV) && in.Mapping != nil {
		if prop, err := bankstatement.ProposeMapping(mustDecode(in.ContentBase64)); err == nil {
			bv.Preview.Proposal = &prop
		}
	}
	status := http.StatusOK
	if v.Error != "" {
		status = http.StatusBadRequest
	}
	h.write(w, r, status, "bankimport.html", v)
}

func mustDecode(s string) []byte {
	b, _ := base64.StdEncoding.DecodeString(s)
	return b
}

// formIDs reads repeated id fields.
func formIDs(r *http.Request, key string) []domain.ID {
	var out []domain.ID
	for _, v := range r.Form[key] {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, domain.ID(v))
		}
	}
	return out
}

func (h *Handler) matchPost(w http.ResponseWriter, r *http.Request) {
	p, err := h.Principal(r)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	account := pathID(r, "trust_account_id")
	ret := "/trust/bank/" + string(account)
	if err := r.ParseForm(); err != nil {
		back(w, r, ret, domain.Invalid("body", "The form didn't arrive whole. Try again."), "")
		return
	}
	m, err := h.Svc.Match(r.Context(), p, MatchInput{TrustAccountID: account, BankLineIDs: formIDs(r, "bank_line_id"), LedgerIDs: formIDs(r, "ledger_id")},
		r.FormValue("idempotency_key"))
	notice := ""
	if err == nil {
		notice = "Matched " + strconv.Itoa(len(m.BankLineIDs)) + " bank lines and " + strconv.Itoa(len(m.LedgerIDs)) + " ledger entries for " + domain.Cents(m.AmountCents).String() + "."
	}
	back(w, r, ret, err, notice)
}

func (h *Handler) unmatchPost(w http.ResponseWriter, r *http.Request) {
	p, err := h.Principal(r)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	ret := "/trust/bank/" + r.PathValue("trust_account_id")
	_, err = h.Svc.Unmatch(r.Context(), p, pathID(r, "match_id"), r.FormValue("idempotency_key"))
	back(w, r, ret, err, "Match undone. The bank lines and ledger entries are unmatched again.")
}

func (h *Handler) worksheetPage(w http.ResponseWriter, r *http.Request) {
	p, v, ok := h.bankBase(w, r, "Reconciliation Worksheet")
	if !ok {
		return
	}
	ctx := r.Context()
	account := pathID(r, "trust_account_id")
	b, _, err := h.Svc.readBook(ctx, p, account)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	bv := v.Bank
	bv.Account, bv.AccountLabel = b.account, accountLabel(b.account)
	bv.End, bv.BalanceText = r.URL.Query().Get("end"), strings.TrimSpace(r.URL.Query().Get("statement_balance"))
	if bv.End == "" {
		bv.End = h.Svc.latestStatementEnd(ctx, account)
	}
	if bv.End == "" {
		bv.End = v.Today
	}
	var typed *int64
	if bv.BalanceText != "" {
		c, err := domain.ParseCents(bv.BalanceText)
		if err != nil {
			v.Error = "Enter the statement balance as an amount such as 1250.00."
			h.render(w, r, "worksheet.html", v)
			return
		}
		n := int64(c)
		typed = &n
	}
	ws, err := h.Svc.Worksheet(ctx, p, account, bv.End, typed)
	if err != nil {
		var api *domain.APIError
		if errors.As(err, &api) && api.Code == "validation" {
			v.Error = api.Message
			h.render(w, r, "worksheet.html", v)
			return
		}
		h.fail(w, r, err)
		return
	}
	bv.Worksheet = &ws
	bv.Sign = h.worksheetSignCard(r, p, account, ws)
	h.render(w, r, "worksheet.html", v)
}

// matchBankLine matches a ledger entry just posted from Create ledger entry to its bank
// line. It reports what happened in words for the notice.
func (h *Handler) matchBankLine(ctx context.Context, p domain.Principal, account, line, entry domain.ID) string {
	if _, err := h.Svc.Match(ctx, p, MatchInput{TrustAccountID: account, BankLineIDs: []domain.ID{line}, LedgerIDs: []domain.ID{entry}}, ""); err != nil {
		var api *domain.APIError
		if errors.As(err, &api) {
			return " It wasn't matched to the bank line: " + api.Message
		}
		return " It wasn't matched to the bank line. Match it on the Bank statements tab."
	}
	return " It's matched to the bank line."
}
