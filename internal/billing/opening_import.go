package billing

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

// parseImportTime parses a historical invoice sent/paid date as YYYY-MM-DD (UTC midnight)
// or an RFC3339 timestamp, returning microseconds since the Unix epoch.
func parseImportTime(field, raw string) (int64, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return int64(0), domain.Invalid(field, "must be YYYY-MM-DD or an RFC3339 timestamp")
	}
	if len(raw) == len(time.DateOnly) {
		t, err := time.Parse(time.DateOnly, raw)
		if err != nil {
			return int64(0), domain.Invalid(field, "must be YYYY-MM-DD or an RFC3339 timestamp")
		}
		return t.UTC().UnixMicro(), nil
	}
	t, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return int64(0), domain.Invalid(field, "must be YYYY-MM-DD or an RFC3339 timestamp")
	}
	return t.UTC().UnixMicro(), nil
}

// importDateBefore reports whether paid is strictly earlier than sent at the precision
// supplied: when either value is date-only (YYYY-MM-DD), compare UTC calendar dates so a
// same-day date-only paid_at is accepted alongside a timestamped sent_at.
func importDateBefore(paidRaw string, paidMicro int64, sentRaw string, sentMicro int64) bool {
	if len(strings.TrimSpace(paidRaw)) == len(time.DateOnly) || len(strings.TrimSpace(sentRaw)) == len(time.DateOnly) {
		return time.UnixMicro(paidMicro).UTC().Format(time.DateOnly) < time.UnixMicro(sentMicro).UTC().Format(time.DateOnly)
	}
	return paidMicro < sentMicro
}

// importTimeBeforeMicro compares a supplied paid_at string against an already stored
// sent_at microsecond timestamp at paidRaw's precision.
func importTimeBeforeMicro(paidRaw string, paidMicro, sentMicro int64) bool {
	if len(strings.TrimSpace(paidRaw)) == len(time.DateOnly) {
		return time.UnixMicro(paidMicro).UTC().Format(time.DateOnly) < time.UnixMicro(sentMicro).UTC().Format(time.DateOnly)
	}
	return paidMicro < sentMicro
}

// BulkInvoiceResult describes an accepted, skipped or refused row in preview and commit.
type BulkInvoiceResult struct {
	Skipped      bool
	ExternalRef  string
	SkipReason   string
	Index        int
	Row          int
	PreviewOK    bool
	PreviewError string
}

// BulkInvoicesPreview runs the real commit path and rolls its transaction back.
func (s *Service) BulkInvoicesPreview(ctx context.Context, p domain.Principal, items []InvoiceImport) ([]BulkInvoiceResult, error) {
	_, results, err := s.bulkInvoices(ctx, p, items, true)
	return results, err
}

func previewErr(err error) string {
	var api *domain.APIError
	if asOpeningAPI(err, &api) && api.Message != "" {
		if api.Field != "" {
			return api.Field + ": " + api.Message
		}
		return api.Message
	}
	return err.Error()
}

func asOpeningAPI(err error, dest **domain.APIError) bool {
	if err == nil {
		return false
	}
	e, ok := err.(*domain.APIError)
	if !ok {
		return false
	}
	*dest = e
	return true
}

// validateImportCommitSide checks dates, reconciliation and payment requirements.
func (s *Service) validateImportCommitSide(ctx context.Context, in InvoiceImport, i int) error {
	field := func(name string) string { return fmt.Sprintf("items/%d/%s", i, name) }
	if _, err := parseDate(field("issued_on"), in.IssuedOn); err != nil {
		return err
	}
	if due := strings.TrimSpace(in.DueOn); due != "" {
		if _, err := parseDate(field("due_on"), due); err != nil {
			return err
		}
	}
	switch in.Status {
	case StatusDraft, StatusSent, StatusViewed, StatusPaid, StatusVoid:
	default:
		return domain.Invalid(field("status"), "must be draft, sent, viewed, paid, or void")
	}
	if in.SourceStatusSet && strings.TrimSpace(in.SourceStatus) == "" {
		return domain.Invalid(field("source_status"), "source_status must not be blank")
	}
	var sentMicro, paidMicro int64
	if in.SentAtSet || strings.TrimSpace(in.SentAt) != "" {
		if in.Status == StatusDraft {
			return domain.Invalid(field("sent_at"), "a draft invoice cannot have sent_at")
		}
		var err error
		if sentMicro, err = parseImportTime(field("sent_at"), in.SentAt); err != nil {
			return err
		}
	}
	if in.PaidAtSet || strings.TrimSpace(in.PaidAt) != "" {
		if in.Status != StatusPaid {
			return domain.Invalid(field("paid_at"), "paid_at is only allowed on a paid invoice")
		}
		var err error
		if paidMicro, err = parseImportTime(field("paid_at"), in.PaidAt); err != nil {
			return err
		}
	}
	if !isZero(sentMicro) && !isZero(paidMicro) && importDateBefore(in.PaidAt, paidMicro, in.SentAt, sentMicro) {
		return domain.Invalid(field("paid_at"), "paid_at cannot be before sent_at")
	}
	for name, v := range map[string]domain.Cents{"interest_cents": in.InterestCents, "amount_paid_cents": in.AmountPaidCents, "write_off_cents": in.WriteOffCents} {
		if negative(int64(v)) {
			return domain.Invalid(field(name), "cannot be negative")
		}
	}
	if len(in.Lines) == 0 {
		return domain.Invalid(field("lines"), "an invoice needs at least one line")
	}
	inv := Invoice{}
	for j, li := range in.Lines {
		lineField := fmt.Sprintf("items/%d/lines/%d", i, j)
		if li.AmountCents == nil {
			return domain.Invalid(lineField+"/amount_cents", "is required")
		}
		line := Line{Kind: li.Kind, SourceID: li.SourceID, Description: strings.TrimSpace(li.Description), FeeItemID: li.FeeItemID, AmountCents: *li.AmountCents}
		if line.Description == "" {
			return domain.Invalid(lineField+"/description", "is required")
		}
		if line.Kind != LineAdjustment && negative(int64(line.AmountCents)) {
			return domain.Invalid(lineField+"/amount_cents", "only an adjustment line may be negative")
		}
		inv.Lines = append(inv.Lines, line)
	}
	inv.AdjustmentCents, inv.InterestCents = in.AdjustmentCents, in.InterestCents
	inv.AmountPaidCents, inv.WriteOffCents = in.AmountPaidCents, in.WriteOffCents
	if err := recompute(&inv); err != nil {
		return err
	}
	if in.Status == StatusVoid {
		if positive(int64(in.AmountPaidCents)) {
			return domain.Invalid(field("amount_paid_cents"), "a void invoice carries no payment")
		}
		inv.BalanceDueCents = noCents
		if strings.TrimSpace(in.VoidReason) == "" {
			return domain.Invalid(field("void_reason"), "is required on a void invoice")
		}
	}
	for _, c := range []struct {
		name        string
		given, want domain.Cents
	}{
		{"subtotal_cents", in.SubtotalCents, inv.SubtotalCents}, {"total_cents", in.TotalCents, inv.TotalCents},
		{"balance_due_cents", in.BalanceDueCents, inv.BalanceDueCents},
	} {
		if c.given != c.want {
			return domain.Invalid(field(c.name), "does not reconcile: the lines and amounts give "+money(c.want))
		}
	}
	balance := int64(inv.BalanceDueCents)
	switch in.Status {
	case StatusDraft:
		if positive(int64(in.AmountPaidCents)) || positive(int64(in.WriteOffCents)) {
			return domain.Invalid(field("status"), "a draft has no payment or write-off")
		}
	case StatusSent, StatusViewed:
		if !positive(balance) {
			return domain.Invalid(field("status"), "a sent or viewed invoice has a balance due; with none it is paid")
		}
	case StatusPaid:
		if !isZero(balance) {
			return domain.Invalid(field("status"), "a paid invoice has no balance due")
		}
	}
	if in.Status != StatusDraft && negative(int64(inv.TotalCents)) {
		return domain.Invalid(field("total_cents"), "an invoice total cannot be negative")
	}
	if positive(int64(in.WriteOffCents)) && strings.TrimSpace(in.WriteOffReason) == "" {
		return domain.Invalid(field("write_off_reason"), "is required with a write-off")
	}
	if len(in.Payments) > 0 {
		if in.Status == StatusDraft || in.Status == StatusVoid {
			return domain.Invalid(field("payments"), "a draft or void invoice cannot carry payments")
		}
		clients := s.clientParties(in.MatterID)
		var paySum domain.Cents
		for k, pay := range in.Payments {
			pfield := fmt.Sprintf("items/%d/payments/%d", i, k)
			if !positive(int64(pay.AmountCents)) {
				return domain.Invalid(pfield+"/amount_cents", "must be greater than zero")
			}
			if !methods[pay.Method] || pay.Method == MethodInternal {
				return domain.Invalid(pfield+"/method", "must be cash, check, card, ach, or other")
			}
			if strings.EqualFold(strings.TrimSpace(pay.Source), BuiltinLawPay) {
				return domain.Invalid(pfield+"/source", "lawpay is reserved for the built-in payment flow")
			}
			if _, err := parseDate(pfield+"/received_on", pay.ReceivedOn); err != nil {
				return err
			}
			if !pay.ContactID.IsZero() {
				if !s.isParty(in.MatterID, pay.ContactID) {
					return domain.Invalid(pfield+"/contact_id", "The payer must be a party on the matter.")
				}
			} else if len(clients) == 0 {
				return domain.Invalid(field("matter_id"), "matter has no client party for the imported payment")
			}
			var err error
			if paySum, err = sum(paySum, pay.AmountCents); err != nil {
				return domain.Invalid(field("payments"), "payments total is too large")
			}
		}
		if paySum != in.AmountPaidCents {
			return domain.Invalid(field("payments"), "payments total ("+money(paySum)+") does not reconcile with amount_paid_cents ("+money(in.AmountPaidCents)+")")
		}
	} else if in.OpeningImport() && positive(int64(in.AmountPaidCents)) {
		if len(s.clientParties(in.MatterID)) == 0 {
			return domain.Invalid(field("matter_id"), "matter has no client party for the imported payment")
		}
	}
	_ = ctx
	return nil
}

func (s *Service) existingExternalRefs(ctx context.Context) (map[string]bool, error) {
	if refs, ok, err := s.externalRefsFromCore(ctx); ok {
		return refs, err
	}
	out := map[string]bool{}
	rows, _, err := findOf[Invoice](ctx, s.d.Store, kindInvoice, Where{})
	if err != nil {
		return nil, err
	}
	for _, inv := range rows {
		if ref := strings.TrimSpace(inv.ExternalRef); ref != "" {
			out[ref] = true
		}
	}
	return out, nil
}

// externalRefsFromCore reads the indexed invoices.external_ref column when dual-write is on.
func (s *Service) externalRefsFromCore(ctx context.Context) (map[string]bool, bool, error) {
	p, ok := s.d.Store.(*Postgres)
	if !ok || !p.publish {
		return nil, false, nil
	}
	rows, err := audit.Conn(ctx, p.pool).QueryContext(ctx, `SELECT external_ref FROM invoices WHERE external_ref <> ''`)
	if err != nil {
		// Table may be absent in older test DBs; fall back to document scan.
		if errorsIsUndefinedTable(err) {
			return nil, false, nil
		}
		return nil, true, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var ref string
		if err := rows.Scan(&ref); err != nil {
			return nil, true, err
		}
		if ref = strings.TrimSpace(ref); ref != "" {
			out[ref] = true
		}
	}
	return out, true, rows.Err()
}

func errorsIsUndefinedTable(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "does not exist") || strings.Contains(msg, "undefined_table")
}

// checkOpeningImport applies CORE-37 refusals for a sourced import item.
func (s *Service) checkOpeningImport(ctx context.Context, in InvoiceImport, i int, numbers map[string]bool) error {
	field := func(name string) string { return fmt.Sprintf("items/%d/%s", i, name) }
	if in.MatterID.IsZero() {
		return domain.Invalid(field("matter_id"), "a matter is required")
	}
	if _, err := s.matter(ctx, in.MatterID); err != nil {
		return domain.Invalid(field("matter_id"), "matter is missing or unknown")
	}
	number := strings.TrimSpace(in.Number)
	if number == "" {
		return domain.Invalid(field("number"), "is required")
	}
	// Floor before duplicate so IMP-02 names the floor even when a normal invoice already
	// occupies that number. billing.invoice_number_start=0 does not disable the floor:
	// it falls back to the lowest non-imported invoice number, or refuses until the admin
	// sets Starting invoice number.
	floor, floorLabel, err := s.openingImportFloor(ctx)
	if err != nil {
		return domain.Invalid(field("number"), err.Error())
	}
	if n, ok := parseImportNumber(number); ok && n >= floor {
		return domain.Invalid(field("number"), fmt.Sprintf("invoice number %s is at or above %s (%d)", number, floorLabel, floor))
	}
	if numbers[number] {
		return domain.Invalid(field("number"), "invoice number "+number+" is already used")
	}
	if !positive(int64(in.TotalCents)) || !positive(int64(in.SubtotalCents)) {
		return domain.Invalid(field("total_cents"), "amount due must be greater than zero")
	}
	if in.Status != StatusSent && in.Status != StatusPaid && in.Status != StatusViewed {
		return domain.Invalid(field("status"), "an opening import is sent (or paid/viewed)")
	}
	if !onlyOne(len(in.Lines)) || in.Lines[0].Kind != LineAdjustment {
		return domain.Invalid(field("lines"), `an opening import needs one "Balance forward as of" adjustment line`)
	}
	desc := strings.TrimSpace(in.Lines[0].Description)
	if !strings.HasPrefix(desc, "Balance forward as of") {
		return domain.Invalid(field("lines/0/description"), `must be "Balance forward as of [date]"`)
	}
	if err := s.checkContactEmail(ctx, in, field("contact_email")); err != nil {
		return err
	}
	// Validate dates, amounts and the imported-payment client-party requirement.
	if err := s.validateImportCommitSide(ctx, in, i); err != nil {
		return err
	}
	return nil
}

// openingImportFloor is the lowest historical number an opening import may use (exclusive
// upper bound: imports must be strictly below it). When billing.invoice_number_start is
// set above zero, that value is the floor. When it is 0 or unset, the floor is the lowest
// non-imported invoice number already in the practice; with no normal invoices yet the
// import is refused so the admin sets the setting first (CORE-37 / IMP-02).
func (s *Service) openingImportFloor(ctx context.Context) (floor int, label string, err error) {
	if start := s.settingInt(ctx, "billing.invoice_number_start"); positive(int64(start)) {
		return start, "invoice_number_start", nil
	}
	rows, err := invoiceHeads(ctx, s.d.Store, Where{})
	if err != nil {
		return int(0), "", err
	}
	found := false
	lowest := int(0)
	for _, r := range rows {
		if r.Imported {
			continue
		}
		n, ok := parseImportNumber(r.Number)
		if !ok {
			continue
		}
		if !found || n < lowest {
			lowest, found = n, true
		}
	}
	if !found {
		return int(0), "", fmt.Errorf(`Set Starting invoice number under Administrative > Time and billing first. Invoice numbering starts at that number, and imported invoices must use lower numbers.`)
	}
	return lowest, "the lowest normal invoice number", nil
}

func (s *Service) checkContactEmail(_ context.Context, in InvoiceImport, field string) error {
	email := strings.TrimSpace(in.ContactEmail)
	if email == "" {
		return nil
	}
	clients := s.clientParties(in.MatterID)
	for _, c := range clients {
		for _, row := range s.d.Practice.Emails(c) {
			if strings.EqualFold(strings.TrimSpace(row.Email), email) {
				return nil
			}
		}
	}
	return domain.Invalid(field, "contact_email does not match a client on the matter")
}

func (s *Service) dorFiles() DocumentOfRecordFiles {
	if d, ok := s.d.InvoiceFiles.(DocumentOfRecordFiles); ok {
		return d
	}
	return nil
}

// resolveOpeningFiles turns a CSV document_file_name into a file id and checks a typed id.
func (s *Service) resolveOpeningFiles(ctx context.Context, p domain.Principal, in InvoiceImport, i int) (InvoiceImport, error) {
	field := func(name string) string { return fmt.Sprintf("items/%d/%s", i, name) }
	name := strings.TrimSpace(in.DocumentFileName)
	if name != "" && in.DocumentOfRecordFileID.IsZero() {
		dor := s.dorFiles()
		if dor == nil {
			return in, domain.Invalid(field("document_file_name"), "document of record needs the file store")
		}
		id, err := dor.ResolveMatterFileName(ctx, p, in.MatterID, name)
		if err != nil {
			return in, rewriteField(err, field("document_file_name"))
		}
		in.DocumentOfRecordFileID = id
	}
	if !in.DocumentOfRecordFileID.IsZero() {
		if _, err := s.attachDocumentOfRecord(ctx, p, in.MatterID, in.DocumentOfRecordFileID, field("document_of_record_file_id"), false); err != nil {
			return in, err
		}
	}
	if err := s.checkContactEmail(ctx, in, field("contact_email")); err != nil {
		return in, err
	}
	return in, nil
}

func rewriteField(err error, field string) error {
	var api *domain.APIError
	if asOpeningAPI(err, &api) {
		return domain.Invalid(field, api.Message)
	}
	return err
}

// attachDocumentOfRecord validates the file; when share is set it also marks it client-shared.
func (s *Service) attachDocumentOfRecord(ctx context.Context, p domain.Principal, matter, fileID domain.ID, field string, share bool) (domain.ID, error) {
	dor := s.dorFiles()
	if dor == nil {
		return "", domain.Invalid(field, "document of record needs the file store")
	}
	version, err := dor.CheckDocumentOfRecord(ctx, p, matter, fileID)
	if err != nil {
		return "", rewriteField(err, field)
	}
	if share {
		if err := dor.ShareDocumentOfRecord(ctx, p, fileID); err != nil {
			return "", rewriteField(err, field)
		}
	}
	return version, nil
}

// DocumentOfRecordURL is the download path for an imported invoice's original PDF.
func (s *Service) DocumentOfRecordURL(ctx context.Context, p domain.Principal, inv Invoice) (string, error) {
	if !inv.Imported || inv.DocumentOfRecordFileID.IsZero() {
		return "", domain.NotFound("document of record")
	}
	if err := s.readInvoice(ctx, p, inv); err != nil {
		return "", err
	}
	dor := s.dorFiles()
	if dor == nil {
		return "", domain.NotFound("document of record")
	}
	return dor.DocumentDownloadPath(ctx, p, inv.DocumentOfRecordFileID, inv.DocumentOfRecordVersionID)
}

// DocumentOfRecordPDF streams the original invoice PDF for getInvoicePdf (CORE-37).
// Used by explicit application/pdf requests and MCP to deliver the pinned bytes.
// A quarantined version needs confirmQuarantine, the getInvoicePdf confirm_quarantine query.
func (s *Service) DocumentOfRecordPDF(ctx context.Context, p domain.Principal, id domain.ID, confirmQuarantine bool) ([]byte, Invoice, error) {
	inv, err := s.invoice(ctx, id)
	if err != nil {
		return nil, Invoice{}, err
	}
	if !inv.Imported || inv.DocumentOfRecordFileID.IsZero() {
		return nil, Invoice{}, domain.NotFound("document of record")
	}
	if err := s.readInvoice(ctx, p, inv); err != nil {
		return nil, Invoice{}, err
	}
	dor := s.dorFiles()
	if dor == nil {
		return nil, Invoice{}, domain.NotFound("document of record")
	}
	pdf, _, err := dor.ReadDocumentBytes(ctx, p, inv.DocumentOfRecordFileID, inv.DocumentOfRecordVersionID, confirmQuarantine)
	if err != nil {
		return nil, Invoice{}, err
	}
	client := ClientOnly(p)
	err = s.write(ctx, p, func(t *txn) error {
		t.audit("invoice", id, "download", "", "invoice-"+inv.Number+".pdf", "")
		return t.event("file.downloaded", "invoice", id, inv.MatterID, "Invoice "+inv.Number+" document of record downloaded", client)
	})
	if err != nil {
		return nil, Invoice{}, err
	}
	return pdf, forReader(p, inv), nil
}

// parseImportNumber extracts an integer from a historical invoice number: the whole
// string when it is digits, otherwise the last run of digits.
func parseImportNumber(number string) (int, bool) {
	number = strings.TrimSpace(number)
	if number == "" {
		return int(0), false
	}
	if n, err := strconv.Atoi(number); err == nil {
		return n, true
	}
	end := -1
	start := -1
	for i := len(number) - 1; i >= int(0); i-- {
		r := number[i]
		if r < '0' || r > '9' {
			if end >= int(0) {
				break
			}
			continue
		}
		if end < int(0) {
			end = i
		}
		start = i
	}
	if start < int(0) {
		return int(0), false
	}
	n, err := strconv.Atoi(number[start : end+1])
	return n, err == nil
}

// OpeningInvoiceItem builds a reconciled InvoiceImport for the admin form / CSV.
func OpeningInvoiceItem(matter domain.ID, number, issuedOn, dueOn string, amountDue, amountPaid domain.Cents, message, source, externalRef string, dor domain.ID) InvoiceImport {
	balance := amountDue - amountPaid
	status := StatusSent
	if !positive(int64(balance)) && positive(int64(amountPaid)) {
		status = StatusPaid
		balance = noCents
	}
	desc := "Balance forward as of " + issuedOn
	in := InvoiceImport{
		MatterID: matter, Number: number, IssuedOn: issuedOn, DueOn: dueOn, Status: status,
		Lines:         []LineInput{{Kind: LineAdjustment, Description: desc, AmountCents: &amountDue}},
		SubtotalCents: amountDue, AdjustmentCents: noCents, InterestCents: noCents, TotalCents: amountDue,
		AmountPaidCents: amountPaid, BalanceDueCents: balance, WriteOffCents: noCents,
		ClientMessage: message, Source: source, ExternalRef: externalRef, DocumentOfRecordFileID: dor,
	}
	return in
}
