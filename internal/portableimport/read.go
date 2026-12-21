package portableimport

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math/big"
	"mime"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/portabledata"
)

const maxRecordLine = 1 << 20

var supportedOrder = []string{
	"contacts",
	"matters",
	"matter_parties",
	"notes",
	"time_entries",
	"invoices",
	"invoice_lines",
	"payments",
	"payment_allocations",
	"trust_accounts",
	"trust_ledger",
	"folders",
	"files",
	"file_versions",
}

var (
	currencyPattern = regexp.MustCompile(`^[A-Z]{3}$`)
	minorPattern    = regexp.MustCompile(`^-?(0|[1-9][0-9]*)$`)
	entityPattern   = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
	segmentPattern  = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
)

type parsedArchive struct {
	system             string
	dataset            string
	exportID           string
	exportIDBytes      int
	completeness       string
	excludeDocuments   bool
	excludedVersions   map[string]struct{}
	excludedRenditions map[string]struct{}
	snapshotDigest     string
	coverage           []EntityCoverage
	open               map[string]*decoded
	held               map[string]*decoded
	findings           []Finding
	manifestFindings   []Finding
	moduleCount        int
	tableCount         int
	projectionBytes    int
}

type decoded struct {
	entity                     string
	sourceID                   string
	sourceRow                  uint64
	projection                 []byte
	deps                       []depRef
	brokenRef                  bool
	posting                    string
	postingReason              string
	reconciliation             string
	matterID                   string
	fileID                     string
	fileRefWithheld            bool
	currentVersion             string
	currentRefProvided         bool
	versionNumber              *uint64
	duplicateVersionNumber     bool
	canonicalDoc               bool
	quarantined                bool
	documentSavedAt            time.Time
	quarantineMark             *bool
	quarantineMarkedAt         time.Time
	paymentID                  string
	paymentRefWithheld         bool
	allocationReversal         bool
	invoiceID                  string
	invoiceWithheld            bool
	accountID                  string
	matchGroupID               string
	matchGroupWithheld         bool
	matchMemberWithheld        bool
	matchAction                string
	clientID                   string
	reconciliationID           string
	statementOn                string
	nextReconciliationID       string
	reconciliationSigned       bool
	forbiddenSignoffRef        bool
	duplicateSignoffEvent      bool
	invalidPlanInvoice         bool
	paymentMatterWithheld      bool
	trustFromRelatedRecord     bool
	hasReplenishmentRequest    bool
	postedByRelatedRecord      bool
	invalidLineSource          bool
	excessRefundTotal          bool
	trustKind                  string
	trustEntryID               string
	duplicateBillingTrustEntry bool
	trustEffectiveDate         string
	paymentEffectiveDate       string
	missingDocumentBytes       bool
	reversalEntryID            string
	trustReversalOf            string
	trustEntryWithheld         bool
	trustAccountWithheld       bool
	invoiceStatus              string
	planDestination            string
	planProcessor              string
	planDownPayment            string
	paymentStatus              string
	postedOccurrence           bool
	duplicatePlanPayment       bool
	paymentDestination         string
	paymentMethod              string
	syncedFlatFee              bool
	refundStatus               string
	unappliedAmount            string
	invalidUnapplied           bool
	trustReversal              bool
	duplicateReversal          bool
	currency                   string
	amount                     string
	partial                    bool
	member                     string
	rendition                  *renditionMember
	holdCode                   string
	holdMessage                string
}

type renditionMember struct {
	Path      string
	SHA       string
	Size      *uint64
	Kind      string
	Number    *uint64
	Duplicate bool
}

type depRef struct {
	entity string
	id     string
}

type ref struct {
	Entity   string `json:"entity"`
	ID       string `json:"id"`
	Withheld bool   `json:"withheld"`
	Reason   string `json:"reason"`
}

type refProjection struct {
	Entity   string `json:"entity"`
	ID       string `json:"id,omitempty"`
	Withheld bool   `json:"withheld,omitempty"`
	Reason   string `json:"reason,omitempty"`
}

type money struct {
	MinorUnits string `json:"minor_units"`
	Currency   string `json:"currency"`
}

type moneyProjection struct {
	MinorUnits string `json:"minor_units"`
	Currency   string `json:"currency"`
}

func entityRank(name string) int {
	for i, entity := range supportedOrder {
		if entity == name {
			return i
		}
	}
	return len(supportedOrder)
}

func supportedEntity(name string) bool {
	return entityRank(name) < len(supportedOrder)
}

func inspectHeldEntity(entity string) bool {
	switch entity {
	case "file_links", "file_renditions", "expenses", "fee_items", "payment_refunds", "users", "user_profiles", "practice_areas", "counties", "referral_sources", "deadlines", "note_tags", "fee_agreements",
		"calendar_events", "calendar_event_attendees", "trust_replenishment_requests", "trust_flags", "trust_flat_fee_applications", "timers", "conflict_records", "conflict_reviews", "conflict_audit_records", "core.conflict_audit_records",
		"contact_emails", "contact_phones", "contact_addresses", "contact_tags", "trust_reconciliations", "payment_plans", "payment_plan_invoices", "payment_plan_occurrences", "trust_flag_parts", "trust_reconciliation_signoffs",
		"trust_ledger_details", "bank_statement_imports", "bank_statement_lines", "trust_matches", "file_quarantine_marks", "trust_evergreen", "bank_csv_mappings", "court_profiles", "activity_types", "expense_types", "doc_categories", "doc_tender_results", "doc_tender_exceptions", "doc_tender_units", "doc_tender_groups", "doc_tender_group_members":
		return true
	default:
		return false
	}
}

// KnownSourceStream reports whether the core reader recognizes a record stream.
func KnownSourceStream(entity string) bool {
	return supportedEntity(entity) || inspectHeldEntity(entity)
}

func recordKey(entity, id string) string {
	return entity + "\x00" + id
}

func sortedDecoded(rows map[string]*decoded) []*decoded {
	out := make([]*decoded, 0, len(rows))
	for _, row := range rows {
		out = append(out, row)
	}
	sort.Slice(out, func(i, j int) bool { return decodedLess(out[i], out[j]) })
	return out
}

func decodedLess(a, b *decoded) bool {
	if rank, other := entityRank(a.entity), entityRank(b.entity); rank != other {
		return rank < other
	}
	if a.entity != b.entity {
		return a.entity < b.entity
	}
	return a.sourceID < b.sourceID
}

func readArchive(ctx context.Context, archive io.ReaderAt, size int64, lim limits) (parsedArchive, error) {
	if err := ctx.Err(); err != nil {
		return parsedArchive{}, err
	}
	members, err := zipMembers(archive, size, lim)
	if err != nil {
		return parsedArchive{}, err
	}
	header, err := portabledata.VerifyCoreSchemasWithRecordLimit(ctx, archive, size, lim.records)
	if errors.Is(err, portabledata.ErrCoreRecordLimit) {
		return parsedArchive{}, errors.New("portable import record limit exceeded")
	}
	if err != nil {
		return parsedArchive{}, err
	}
	if err := ctx.Err(); err != nil {
		return parsedArchive{}, err
	}
	parsed := parsedArchive{open: map[string]*decoded{}, held: map[string]*decoded{}}
	if err := parsed.readManifest(ctx, members["manifest.json"], header); err != nil {
		return parsedArchive{}, err
	}
	checksums, err := readChecksums(ctx, members["checksums.sha256"])
	if err != nil {
		return parsedArchive{}, err
	}
	documents := map[string]struct{}{}
	for name := range members {
		switch {
		case strings.HasPrefix(name, "modules/"):
			parsed.moduleCount++
		case strings.HasPrefix(name, "data/") && strings.HasSuffix(name, ".csv"):
			parsed.tableCount++
		case strings.HasPrefix(name, "documents/"):
			documents[name] = struct{}{}
		}
	}
	if parsed.moduleCount > int(0) {
		parsed.addFinding(Finding{Code: "module_data_excluded"})
	}
	var declaredTotal uint64
	for _, entity := range parsed.coverage {
		declaredTotal += entity.Declared
		if declaredTotal > uint64(lim.records) {
			return parsedArchive{}, fmt.Errorf("portable import record limit exceeded")
		}
	}
	for i := range parsed.coverage {
		entity := &parsed.coverage[i]
		if !supportedEntity(entity.Entity) {
			entity.Status = "unsupported"
			entity.Held = entity.Declared
			parsed.addFinding(Finding{Code: "unsupported_entity", Entity: entity.Entity})
			// These records stay held, but their relationships
			// are part of archive integrity.
			if !inspectHeldEntity(entity.Entity) {
				continue
			}
		}
		member := members["data/"+entity.Entity+".jsonl"]
		if member == nil {
			return parsedArchive{}, errors.New("missing record stream")
		}
		if err := parsed.readStream(ctx, member, entity.Entity, lim, members, checksums); err != nil {
			return parsedArchive{}, err
		}
	}
	if err := parsed.holdExcludedDocumentVersions(members, lim); err != nil {
		return parsedArchive{}, err
	}
	if err := parsed.checkHeldRenditionMembers(members, checksums, lim); err != nil {
		return parsedArchive{}, err
	}
	parsed.holdInconsistentDocumentVersions()
	markDuplicateReversals(parsed.open, parsed.held)
	parsed.markPostedPayments()
	markDuplicateBillingTrustEntries(parsed.open, parsed.held)
	parsed.requireOperatingPlanInvoices()
	parsed.requireOriginalMatchGroups()
	parsed.markDuplicateSignoffEvents()
	parsed.markDuplicatePlanPayments()
	parsed.markExcessRefundTotals()
	if err := parsed.checkAllocationReversalCycles(ctx, lim); err != nil {
		return parsedArchive{}, err
	}
	// A withheld field or another hold reason can mask a separate reference
	// to a record that was never included in the archive.
	for _, row := range sortedDecoded(parsed.held) {
		if err := ctx.Err(); err != nil {
			return parsedArchive{}, err
		}
		if row.missingDocumentBytes && row.holdCode != "missing_dependency" {
			parsed.addFinding(Finding{Code: "missing_dependency", Entity: row.entity, SourceID: row.sourceID, MissingDocumentBytes: true})
		}
		if (row.holdCode != "missing_dependency" || row.missingDocumentBytes) &&
			((row.brokenRef && !row.missingDocumentBytes) || absentRequiredRecord(row, parsed.open, parsed.held)) {
			parsed.addFinding(Finding{Code: "missing_dependency", Entity: row.entity, SourceID: row.sourceID})
		}
		if row.holdCode != "invalid_dependency" && invalidRequiredRelationship(row, parsed.open, parsed.held) {
			parsed.addFinding(Finding{Code: "invalid_dependency", Entity: row.entity, SourceID: row.sourceID})
		}
	}
	if err := settle(ctx, parsed.open, parsed.held); err != nil {
		return parsedArchive{}, err
	}
	if err := parsed.checkHeldFinancialIntegrity(ctx, lim); err != nil {
		return parsedArchive{}, err
	}
	finishOpen(parsed.open)
	if err := parsed.finishCoverage(); err != nil {
		return parsedArchive{}, err
	}
	if err := parsed.noteUnreferenced(lim, documents); err != nil {
		return parsedArchive{}, err
	}
	sort.Slice(parsed.coverage, func(i, j int) bool { return coverageLess(parsed.coverage[i], parsed.coverage[j]) })
	return parsed, nil
}

func (p *parsedArchive) checkAllocationReversalCycles(ctx context.Context, lim limits) error {
	// Reversals with an explicit target are held because this import slice
	// cannot post them. Each allocation has at most one reversal target.
	next := map[string]string{}
	for _, row := range p.held {
		if row.entity != "payment_allocations" {
			continue
		}
		for _, dep := range row.deps {
			if dep.entity == "payment_allocations" && dep.id != row.sourceID {
				next[row.sourceID] = dep.id
			}
		}
	}
	for _, start := range slices.Sorted(maps.Keys(next)) {
		positions := map[string]int{}
		var path []string
		for id := start; next[id] != ""; id = next[id] {
			if err := ctx.Err(); err != nil {
				return err
			}
			if offset, seen := positions[id]; seen {
				for _, member := range path[offset:] {
					p.addFinding(Finding{Code: "invalid_dependency", Entity: "payment_allocations", SourceID: member})
				}
				break
			}
			positions[id] = len(path)
			path = append(path, id)
		}
		for _, id := range path {
			delete(next, id)
		}
	}
	return nil
}

func (p *parsedArchive) requireOperatingPlanInvoices() {
	complete := p.completeness == "complete"
	type invoiceLinks struct {
		ids      map[string]bool
		withheld bool
	}
	linked := make(map[string]*invoiceLinks)
	paymentPlans := make(map[string]string)
	ambiguousPlans := make(map[string]bool)
	for _, row := range p.held {
		switch row.entity {
		case "payment_plan_invoices":
			var planID, invoiceID string
			for _, dep := range row.deps {
				switch dep.entity {
				case "payment_plans":
					planID = dep.id
				case "invoices":
					invoiceID = dep.id
				}
			}
			if planID == "" || row.brokenRef {
				continue
			}
			links := linked[planID]
			if links == nil {
				links = &invoiceLinks{ids: make(map[string]bool)}
				linked[planID] = links
			}
			if invoiceID != "" {
				links.ids[invoiceID] = true
			} else {
				links.withheld = true
			}
		case "payment_plans", "payment_plan_occurrences":
			planID := row.sourceID
			if row.entity == "payment_plan_occurrences" {
				planID = ""
				for _, dep := range row.deps {
					if dep.entity == "payment_plans" {
						planID = dep.id
					}
				}
			}
			if planID != "" {
				for _, dep := range row.deps {
					if dep.entity == "payments" {
						ambiguousPlans[dep.id] = ambiguousPlans[dep.id] || conflictingKnownIDs(paymentPlans[dep.id], planID)
						paymentPlans[dep.id] = planID
					}
				}
			}
		}
	}
	for _, row := range p.held {
		if complete && row.entity == "payment_plans" && row.planDestination == "operating" && linked[row.sourceID] == nil {
			row.brokenRef = true
		}
	}
	for _, rows := range []map[string]*decoded{p.open, p.held} {
		for _, row := range rows {
			if (row.entity != "payment_allocations" && row.entity != "payments") || row.invoiceID == "" {
				continue
			}
			paymentID, payment := row.sourceID, row
			if row.entity == "payment_allocations" {
				paymentID = row.paymentID
				payment = knownDependency("payments", paymentID, p.open, p.held)
			}
			planID := paymentPlans[paymentID]
			if payment != nil {
				for _, dep := range payment.deps {
					if dep.entity == "payment_plans" {
						planID = dep.id
					}
				}
			}
			if ambiguousPlans[paymentID] {
				row.invalidPlanInvoice = true
				continue
			}
			plan := knownDependency("payment_plans", planID, p.open, p.held)
			if plan == nil || plan.planDestination != "operating" {
				continue
			}
			invoice := knownDependency("invoices", row.invoiceID, p.open, p.held)
			if invoice != nil && (conflictingKnownIDs(plan.matterID, invoice.matterID) ||
				(payment != nil && conflictingKnownIDs(payment.matterID, invoice.matterID))) {
				row.invalidPlanInvoice = true
			}
			links := linked[planID]
			if complete && links != nil && !links.withheld && !links.ids[row.invoiceID] {
				row.invalidPlanInvoice = true
			}
		}
	}
}

func (p *parsedArchive) requireOriginalMatchGroups() {
	type matchGroup struct {
		account     string
		members     map[depRef]struct{}
		withheld    int
		conflicting bool
	}
	groups := make(map[string]matchGroup)
	unmatches := make(map[string]int)
	for _, row := range p.held {
		if row.entity != "trust_matches" || row.brokenRef || row.matchGroupID == "" {
			continue
		}
		if row.matchAction == "unmatch" {
			unmatches[row.matchGroupID]++
			continue
		}
		if row.matchAction != "match" {
			continue
		}
		group := groups[row.matchGroupID]
		if group.members == nil {
			group.members = make(map[depRef]struct{})
		}
		group.conflicting = group.conflicting || conflictingKnownIDs(group.account, row.accountID)
		if group.account == "" {
			group.account = row.accountID
		}
		for _, dep := range row.deps {
			if dep.entity != "trust_ledger" && dep.entity != "bank_statement_lines" {
				continue
			}
			if member := knownDependency(dep.entity, dep.id, p.open, p.held); member != nil {
				_, duplicate := group.members[dep]
				group.members[dep] = struct{}{}
				group.conflicting = group.conflicting || duplicate || conflictingKnownIDs(group.account, member.accountID)
				if group.account == "" {
					group.account = member.accountID
				}
			}
		}
		if row.matchMemberWithheld {
			group.withheld++
		}
		groups[row.matchGroupID] = group
	}
	if p.completeness == "complete" {
		ended := make(map[string]bool)
		for _, row := range p.held {
			if row.entity == "trust_matches" && row.matchAction == "unmatch" && !row.brokenRef {
				group, found := groups[row.matchGroupID]
				if found && !conflictingKnownIDs(row.accountID, group.account) {
					ended[row.matchGroupID] = true
				}
			}
		}
		owners := make(map[depRef]string)
		conflicts := make(map[string]bool)
		for id, group := range groups {
			if ended[id] || group.conflicting || len(group.members)+group.withheld-1 <= int(0) {
				continue
			}
			for member := range group.members {
				if owner := owners[member]; owner != "" {
					conflicts[id], conflicts[owner] = true, true
				} else {
					owners[member] = id
				}
			}
		}
		for id := range conflicts {
			group := groups[id]
			group.conflicting = true
			groups[id] = group
		}
	}
	for _, row := range p.held {
		if row.entity != "trust_matches" || row.matchGroupWithheld {
			continue
		}
		group, found := groups[row.matchGroupID]
		counterparts := len(group.members) + group.withheld - 1
		incomplete := p.completeness == "complete" && counterparts <= int(0)
		repeatedUnmatch := row.matchAction == "unmatch" && unmatches[row.matchGroupID]-1 > int(0)
		if repeatedUnmatch || group.conflicting || conflictingKnownIDs(row.accountID, group.account) {
			if row.holdCode != "invalid_dependency" && !invalidRequiredRelationship(row, p.open, p.held) {
				p.addFinding(Finding{Code: "invalid_dependency", Entity: row.entity, SourceID: row.sourceID})
			}
			continue
		}
		if incomplete || (row.matchAction == "unmatch" && !found) {
			row.brokenRef = true
		}
	}
}

func (p *parsedArchive) markPostedPayments() {
	for _, row := range p.held {
		var plan *decoded
		switch row.entity {
		case "payment_refunds":
			if row.refundStatus == "completed" {
				if payment := knownDependency("payments", row.paymentID, p.open, p.held); payment != nil {
					payment.postedByRelatedRecord = true
					payment.trustFromRelatedRecord = payment.trustFromRelatedRecord || row.trustEntryID != "" || row.trustEntryWithheld
				}
			}
			continue
		case "payment_plans":
			plan = row
		case "payment_plan_occurrences":
			if !row.postedOccurrence {
				continue
			}
			for _, dep := range row.deps {
				if dep.entity == "payment_plans" {
					plan = knownDependency(dep.entity, dep.id, p.open, p.held)
				}
			}
		default:
			continue
		}
		for _, dep := range row.deps {
			if dep.entity == "payments" {
				if payment := knownDependency(dep.entity, dep.id, p.open, p.held); payment != nil {
					payment.postedByRelatedRecord = true
					payment.trustFromRelatedRecord = payment.trustFromRelatedRecord || (plan != nil && plan.planDestination == "trust")
				}
			}
		}
	}
}

func (p *parsedArchive) markDuplicatePlanPayments() {
	firstByPayment := make(map[string]*decoded)
	for _, row := range p.held {
		if row.entity != "payment_plans" && (row.entity != "payment_plan_occurrences" || !row.postedOccurrence) {
			continue
		}
		for _, dep := range row.deps {
			if dep.entity != "payments" {
				continue
			}
			if first := firstByPayment[dep.id]; first != nil {
				first.duplicatePlanPayment, row.duplicatePlanPayment = true, true
			} else {
				firstByPayment[dep.id] = row
			}
		}
	}
}

func (p *parsedArchive) markDuplicateSignoffEvents() {
	seen := make(map[depRef]*decoded)
	for _, row := range p.held {
		if row.entity != "trust_reconciliation_signoffs" || row.brokenRef ||
			invalidRequiredRelationship(row, p.open, p.held) {
			continue
		}
		key := depRef{entity: "trust_reconciliations", id: row.reconciliationID}
		if !row.reconciliationSigned {
			key = depRef{}
			for _, dep := range row.deps {
				if dep.entity == "trust_reconciliation_signoffs" {
					key = dep
				}
			}
		}
		if key.id == "" {
			continue
		}
		if first := seen[key]; first != nil {
			first.duplicateSignoffEvent, row.duplicateSignoffEvent = true, true
		} else {
			seen[key] = row
		}
	}
}

func (p *parsedArchive) markExcessRefundTotals() {
	type refundTotal struct {
		amount big.Int
		limit  *big.Int
		rows   []*decoded
	}
	totals := make(map[string]*refundTotal)
	reversals := make(map[string]*decoded)
	for _, rows := range []map[string]*decoded{p.open, p.held} {
		for _, entry := range rows {
			if entry.entity != "trust_ledger" || !entry.trustReversal {
				continue
			}
			for _, dep := range entry.deps {
				if dep.entity != "trust_ledger" {
					continue
				}
				original := knownDependency(dep.entity, dep.id, p.open, p.held)
				if original != nil && original.trustKind == "deposit" && oppositeMinorUnits(entry.amount, original.amount) &&
					!invalidRequiredRelationship(entry, p.open, p.held) {
					reversals[dep.id] = entry
				}
			}
		}
	}
	reported := make(map[*decoded]bool)
	for _, row := range p.held {
		if row.entity != "payment_refunds" || row.refundStatus != "completed" {
			continue
		}
		amount, ok := new(big.Int).SetString(row.amount, decimalBase())
		validAmount := ok && amount.Sign() > int(0)
		if !validAmount {
			p.addFinding(Finding{Code: "invalid_refund_amount", Entity: row.entity, SourceID: row.sourceID})
			row.excessRefundTotal = true
		}
		payment := knownDependency("payments", row.paymentID, p.open, p.held)
		if payment == nil || conflictingKnownIDs(row.currency, payment.currency) {
			continue
		}
		if original := originalPaymentTrustEntry(payment, p.open, p.held); original != nil {
			if reversal := reversals[original.sourceID]; reversal != nil {
				for _, affected := range []*decoded{row, payment, reversal} {
					if !reported[affected] {
						p.addFinding(Finding{Code: "refund_with_full_reversal", Entity: affected.entity, SourceID: affected.sourceID})
						reported[affected] = true
					}
				}
			}
		}
		if !validAmount || payment.partial || payment.amount == "" {
			continue
		}
		total := totals[row.paymentID]
		if total == nil {
			limit, _ := new(big.Int).SetString(payment.amount, decimalBase())
			if limit == nil {
				continue
			}
			total = &refundTotal{limit: limit}
			totals[row.paymentID] = total
		}
		total.amount.Add(&total.amount, amount)
		total.rows = append(total.rows, row)
	}
	for _, total := range totals {
		if total.amount.Cmp(total.limit) > int(0) {
			for _, row := range total.rows {
				row.excessRefundTotal = true
			}
		}
	}
}

func (p *parsedArchive) checkHeldFinancialIntegrity(ctx context.Context, lim limits) error {
	allocs := paymentAllocations{open: indexPaymentAllocations(p.open), held: indexPaymentAllocations(p.held)}
	for _, row := range sortedDecoded(p.held) {
		if err := ctx.Err(); err != nil {
			return err
		}
		switch row.entity {
		case "payment_allocations", "invoice_lines", "trust_ledger", "payments":
		default:
			continue
		}
		if code := financialReason(ctx, row, p.open, p.held, allocs); code != row.holdCode && (code == "reconciliation_mismatch" || code == "unsupported_posting") {
			p.addFinding(Finding{Code: code, Entity: row.entity, SourceID: row.sourceID})
		}
	}
	return nil
}

func (p *parsedArchive) checkHeldRenditionMembers(members map[string]*zip.File, checksums map[string]string, lim limits) error {
	for _, id := range slices.Sorted(maps.Keys(p.excludedRenditions)) {
		if p.held[recordKey("file_renditions", id)] == nil {
			p.addFinding(Finding{Code: "missing_dependency", Entity: "file_renditions", SourceID: id})
		}
	}
	type renditionSlot struct {
		version, kind string
		number        uint64
	}
	seen := map[renditionSlot]*renditionMember{}
	for _, row := range p.held {
		if row.entity != "file_renditions" {
			continue
		}
		_, excluded := p.excludedRenditions[row.sourceID]
		parent := slices.IndexFunc(row.deps, func(dep depRef) bool { return dep.entity == "file_versions" })
		if parent == -1 {
			// An explicitly withheld reference does not exclude the rendition.
			if !p.excludeDocuments && !excluded {
				row.brokenRef = true
			}
			continue
		}
		versionID := row.deps[parent].id
		meta := row.rendition
		if meta != nil && meta.Kind != "" && meta.Number != nil {
			slot := renditionSlot{version: versionID, kind: meta.Kind, number: *meta.Number}
			if first := seen[slot]; first != nil {
				first.Duplicate, meta.Duplicate = true, true
			} else {
				seen[slot] = meta
			}
		}
		version := p.open[recordKey("file_versions", versionID)]
		if version == nil {
			version = p.held[recordKey("file_versions", versionID)]
		}
		if version == nil {
			row.brokenRef = true
			continue
		}
		_, parentExcluded := p.excludedVersions[versionID]
		wantBytes := !p.excludeDocuments && !excluded && !parentExcluded && !version.quarantined
		if version.fileID == "" && version.fileRefWithheld && !wantBytes {
			// The parent version exists and the bytes are explicitly
			// excluded. Without a file ID no member can be claimed.
			continue
		}
		if !pathSegment(version.fileID) || !pathSegment(versionID) || !pathSegment(row.sourceID) {
			row.brokenRef = true
			continue
		}
		path := "documents/" + version.fileID + "/" + versionID + "/renditions/" + row.sourceID
		member := members[path]
		if !wantBytes && member != nil {
			p.addFinding(Finding{Code: "unexpected_document_bytes", Entity: row.entity, SourceID: row.sourceID})
			continue
		}
		if wantBytes && member == nil {
			row.missingDocumentBytes = true
		}
		if meta == nil || (meta.Path != "" && meta.Path != path) {
			if row.holdCode != "malformed_record" {
				p.addFinding(Finding{Code: "malformed_record", Entity: row.entity, SourceID: row.sourceID})
			}
			continue
		}
		if (member != nil) != wantBytes {
			row.brokenRef = true
			continue
		}
		if !wantBytes {
			continue
		}
		if !validSHA256(meta.SHA) || meta.SHA != checksums[path] {
			row.holdCode = "checksum_mismatch"
			continue
		}
		if meta.Size == nil || *meta.Size != member.UncompressedSize64 {
			row.holdCode = "size_mismatch"
			continue
		}
		row.member = path
	}
	return nil
}

func (p *parsedArchive) latestQuarantineMarks() map[string]*decoded {
	latest := make(map[string]*decoded)
	for _, mark := range p.held {
		if mark.entity != "file_quarantine_marks" || mark.quarantineMark == nil ||
			mark.quarantineMarkedAt.IsZero() || mark.brokenRef || mark.holdCode != "unsupported_entity" {
			continue
		}
		for _, dep := range mark.deps {
			if dep.entity != "file_versions" {
				continue
			}
			previous := latest[dep.id]
			if previous == nil || mark.quarantineMarkedAt.After(previous.quarantineMarkedAt) ||
				(mark.quarantineMarkedAt.Equal(previous.quarantineMarkedAt) && mark.sourceID > previous.sourceID) {
				latest[dep.id] = mark
			}
		}
	}
	return latest
}

func (p *parsedArchive) holdExcludedDocumentVersions(members map[string]*zip.File, lim limits) error {
	for _, id := range slices.Sorted(maps.Keys(p.excludedVersions)) {
		key := recordKey("file_versions", id)
		if p.open[key] == nil && p.held[key] == nil {
			p.addFinding(Finding{Code: "missing_dependency", Entity: "file_versions", SourceID: id})
		}
	}
	latest := p.latestQuarantineMarks()
	for _, rows := range []map[string]*decoded{p.held, p.open} {
		for _, row := range sortedDecoded(rows) {
			key := recordKey(row.entity, row.sourceID)
			if row.entity != "file_versions" {
				continue
			}
			if mark := latest[row.sourceID]; mark != nil && !mark.quarantineMarkedAt.Before(row.documentSavedAt) && row.quarantined != *mark.quarantineMark {
				row.quarantined = *mark.quarantineMark
				if len(row.projection) != 0 {
					var version fileVersionBody
					if err := json.Unmarshal(row.projection, &version); err != nil {
						return err
					}
					version.Quarantined = mark.quarantineMark
					updated, err := project(version)
					if err != nil {
						return err
					}
					row.projection = updated
				}
			}
			path, pathOK := documentPath(row.fileID, row.sourceID)
			if !pathSegment(row.sourceID) || (row.fileID != "" && !pathOK) {
				row.brokenRef = true
			}
			_, excluded := p.excludedVersions[row.sourceID]
			if pathOK && members[path] != nil && (row.quarantined || p.excludeDocuments || excluded) {
				const code = "unexpected_document_bytes"
				if row.holdCode == "" {
					row.holdCode, row.holdMessage = code, shapeMessage(code)
				} else if row.holdCode != code {
					p.addFinding(Finding{Code: code, Entity: row.entity, SourceID: row.sourceID})
				}
				row.missingDocumentBytes = false
				p.held[key] = row
				delete(p.open, key)
				continue
			}
			if !row.quarantined {
				if pathOK && members[path] == nil && !p.excludeDocuments && !excluded && row.projection == nil {
					row.brokenRef = true
					row.missingDocumentBytes = true
				}
				continue
			}
			row.missingDocumentBytes = false
			if row.holdCode == "" || row.holdCode == "missing_dependency" && row.member != "" {
				row.holdCode = "withheld_required_reference"
				row.holdMessage = "the file version is quarantined"
			}
			p.held[key] = row
			delete(p.open, key)
		}
	}
	for _, row := range p.held {
		if row.entity != "file_versions" {
			continue
		}
		_, excluded := p.excludedVersions[row.sourceID]
		excluded = excluded || p.excludeDocuments
		if row.fileID == "" && !row.quarantined && !excluded {
			// A withheld file reference does not itself exclude the original.
			row.brokenRef = true
		}
		if row.holdCode == "missing_dependency" && row.member != "" && members[row.member] == nil && excluded {
			row.holdCode = "withheld_required_reference"
			row.holdMessage = "the manifest excludes this file version"
			row.missingDocumentBytes = false
		}
	}
	for key, row := range p.open {
		if row.entity != "file_versions" {
			continue
		}
		if _, excluded := p.excludedVersions[row.sourceID]; !p.excludeDocuments && !excluded {
			continue
		}
		row.holdCode = "unexpected_document_bytes"
		row.holdMessage = "the archive includes an original marked for exclusion"
		p.held[key] = row
		delete(p.open, key)
	}
	return nil
}

func (p *parsedArchive) holdInconsistentDocumentVersions() {
	type versionKey struct {
		file   string
		number uint64
	}
	versions := map[versionKey]*decoded{}
	highest := map[string]*decoded{}
	invalid := map[*decoded]string{}
	for _, records := range []map[string]*decoded{p.held, p.open} {
		for _, row := range records {
			if row.entity != "file_versions" || row.fileID == "" {
				continue
			}
			fileKey := recordKey("files", row.fileID)
			file := p.open[fileKey]
			if file == nil {
				file = p.held[fileKey]
			}
			if file != nil {
				if row.canonicalDoc && file.currentVersion == "" && !file.currentRefProvided {
					file.brokenRef = true
					invalid[file] = "canonical file requires a current version"
				}
				if !row.canonicalDoc && file.currentVersion != "" {
					invalid[row] = "canonical file requires canonical version metadata"
					invalid[file] = "canonical file requires canonical version metadata"
				}
			}
			if row.versionNumber == nil {
				continue
			}
			if previous := highest[row.fileID]; previous == nil || *row.versionNumber > *previous.versionNumber {
				highest[row.fileID] = row
			}
			key := versionKey{file: row.fileID, number: *row.versionNumber}
			if first := versions[key]; first != nil {
				first.duplicateVersionNumber, row.duplicateVersionNumber = true, true
				invalid[first] = "file version number is duplicated"
				invalid[row] = "file version number is duplicated"
				if file != nil {
					invalid[file] = "file version number is duplicated"
				}
			} else {
				versions[key] = row
			}
		}
	}
	for fileID, latest := range highest {
		file := knownDependency("files", fileID, p.open, p.held)
		if file == nil || file.currentVersion == "" {
			continue
		}
		current := knownDependency("file_versions", file.currentVersion, p.open, p.held)
		if current == nil || current.fileID != fileID || current.versionNumber == nil || *current.versionNumber >= *latest.versionNumber {
			continue
		}
		const code = "stale_current_version"
		if file.holdCode != "" {
			p.addFinding(Finding{Code: code, Entity: file.entity, SourceID: file.sourceID})
			continue
		}
		file.holdCode, file.holdMessage = code, shapeMessage(code)
		key := recordKey(file.entity, file.sourceID)
		p.held[key] = file
		delete(p.open, key)
	}
	for row, message := range invalid {
		if row.holdCode == "" {
			row.holdCode, row.holdMessage = "malformed_record", message
			key := recordKey(row.entity, row.sourceID)
			p.held[key] = row
			delete(p.open, key)
		}
	}
}

func (p *parsedArchive) readManifest(ctx context.Context, member *zip.File, header portabledata.ManifestHeader) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if member == nil {
		return errors.New("missing manifest")
	}
	if member.UncompressedSize64 > 1<<20 {
		return errors.New("manifest exceeds size limit")
	}
	body, err := readAll(member)
	if err != nil {
		return err
	}
	fields, err := portabledata.ReadJSONObject(body, "manifest")
	if err != nil {
		return err
	}
	p.exportID = header.ExportID
	encodedID, _ := json.Marshal(header.ExportID)
	p.exportIDBytes = len(encodedID)
	p.completeness = header.Completeness
	p.readManifestWarnings(fields["warnings"])
	if err := p.readDocumentExclusions(fields["exclusions"]); err != nil {
		return err
	}
	var entities []map[string]json.RawMessage
	if err := json.Unmarshal(fields["entities"], &entities); err != nil {
		return errors.New("manifest entities must be an array")
	}
	p.coverage = make([]EntityCoverage, len(entities))
	for i, entity := range entities {
		var coverage EntityCoverage
		if err := json.Unmarshal(entity["name"], &coverage.Entity); err != nil {
			return errors.New("invalid core entity name")
		}
		if err := json.Unmarshal(entity["count"], &coverage.Declared); err != nil {
			return errors.New("invalid core entity count")
		}
		p.coverage[i] = coverage
	}
	var system, dataset string
	if raw := fields["source_system"]; raw != nil && json.Unmarshal(raw, &system) != nil {
		return errors.New("invalid manifest source system")
	}
	if raw := fields["source_dataset_id"]; raw != nil && json.Unmarshal(raw, &dataset) != nil {
		return errors.New("invalid manifest source dataset")
	}
	if validProvenance(system) {
		p.system = system
	}
	if validProvenance(dataset) {
		p.dataset = dataset
	}
	return nil
}

func (p *parsedArchive) readManifestWarnings(raw json.RawMessage) {
	var warnings []json.RawMessage
	if json.Unmarshal(raw, &warnings) != nil {
		return
	}
	seen := make(map[string]bool)
	for _, entry := range warnings {
		var warning struct {
			Code   string `json:"code"`
			Detail string `json:"detail"`
		}
		if json.Unmarshal(entry, &warning) != nil {
			var legacy string
			if json.Unmarshal(entry, &legacy) != nil || legacy != portabledata.BasicContactsCoverageWarning {
				continue
			}
			warning.Code = "basic_contacts_only"
		}
		finding := Finding{Code: warning.Code, Entity: "contacts"}
		switch warning.Code {
		case "source_offline", "unavailable_identifier", "unavailable_contact_history", "basic_contacts_only":
		case "omitted_dependency":
			if warning.Detail != "matter_parties" {
				continue
			}
			finding.Entity = "matter_parties"
		case "unreconciled_source":
			if warning.Detail != "practice_records" {
				continue
			}
			finding.Entity = "practice_records"
		case "unsupported_category":
			switch warning.Detail {
			case "documents", "modules", "other":
				finding.Entity = warning.Detail
			default:
				continue
			}
		default:
			continue
		}
		key := recordKey(finding.Entity, finding.Code)
		if !seen[key] {
			seen[key] = true
			finding.Message = shapeMessage(finding.Code)
			p.manifestFindings = append(p.manifestFindings, finding)
		}
	}
}

var errRenditionExclusion = errors.New("invalid file rendition exclusion")

func documentExclusionError(entity, message string) error {
	if entity == "file_renditions" {
		return fmt.Errorf("%w: %s", errRenditionExclusion, message)
	}
	return errors.New(message)
}

func (p *parsedArchive) readDocumentExclusions(raw json.RawMessage) error {
	if raw == nil {
		return nil
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil || items == nil {
		return errors.New("invalid manifest exclusions")
	}
	for _, item := range items {
		fields, err := portabledata.ReadJSONObject(item, "manifest exclusion")
		if err != nil {
			return errors.New("invalid manifest exclusion")
		}
		var entity, source string
		if rawEntity, ok := fields["entity"]; ok && json.Unmarshal(rawEntity, &entity) != nil {
			return errors.New("invalid manifest exclusion entity")
		}
		if rawSource, ok := fields["source"]; ok && json.Unmarshal(rawSource, &source) != nil {
			return documentExclusionError(entity, "invalid manifest exclusion source")
		}
		if strings.TrimSpace(entity) == "" && strings.TrimSpace(source) == "" {
			return errors.New("manifest exclusion requires an entity or source")
		}
		if entity != "documents" && entity != "file_versions" && entity != "file_renditions" && source != "documents" {
			continue
		}
		if entity != "" && source != "" {
			return documentExclusionError(entity, "ambiguous document exclusion scope")
		}
		var reason string
		if err := json.Unmarshal(fields["reason"], &reason); err != nil || !documentReasonToken(reason) {
			return documentExclusionError(entity, "invalid document exclusion reason")
		}
		plannedOmission := source == "documents" && reason == "not_requested"
		if !plannedOmission && p.completeness != "partial" {
			return documentExclusionError(entity, "document exclusions require partial archive coverage")
		}
		switch {
		case entity == "documents", source == "documents":
			if id := fields["id"]; id != nil && string(id) != `""` {
				return errors.New("document scope exclusion cannot name a record")
			}
			if p.excludeDocuments {
				return errors.New("duplicate document scope exclusion")
			}
			p.excludeDocuments = true
		case entity == "file_versions":
			var id string
			if err := json.Unmarshal(fields["id"], &id); err != nil || !validID(id) || !pathSegment(id) {
				return errors.New("invalid file version exclusion")
			}
			if p.excludedVersions == nil {
				p.excludedVersions = make(map[string]struct{})
			}
			if _, exists := p.excludedVersions[id]; exists {
				return errors.New("duplicate file version exclusion")
			}
			p.excludedVersions[id] = struct{}{}
		case entity == "file_renditions":
			var id string
			if err := json.Unmarshal(fields["id"], &id); err != nil || !validID(id) || !pathSegment(id) {
				return errRenditionExclusion
			}
			if p.excludedRenditions == nil {
				p.excludedRenditions = make(map[string]struct{})
			}
			if _, exists := p.excludedRenditions[id]; exists {
				return fmt.Errorf("%w: duplicate rendition ID", errRenditionExclusion)
			}
			p.excludedRenditions[id] = struct{}{}
		}
	}
	return nil
}

func (p *parsedArchive) readStream(ctx context.Context, member *zip.File, entity string, lim limits, members map[string]*zip.File, checksums map[string]string) error {
	input, err := member.Open()
	if err != nil {
		return err
	}
	defer input.Close()
	lines := bufio.NewScanner(cancelReader{ctx, input})
	lines.Buffer(nil, maxRecordLine+len("\r\n"))
	var sourceRow uint64
	for lines.Scan() {
		sourceRow++
		if err := ctx.Err(); err != nil {
			return err
		}
		line := lines.Bytes()
		if len(bytes.TrimSpace(line)) == 0 {
			return errors.New("empty record")
		}
		row, err := decodeRecord(entity, append([]byte(nil), line...), members, checksums)
		if err != nil {
			return err
		}
		row.sourceRow = sourceRow
		if entity == "contacts" || entity == "matters" || entity == "time_entries" || entity == "expenses" {
			deps, valid := contactLinkDependencies(line)
			row.deps = append(row.deps, deps...)
			if !valid {
				if row.holdCode == "" {
					row.holdCode = "missing_dependency"
				} else {
					row.brokenRef = true
				}
			}
		}
		if entity == "trust_ledger" {
			// Check the complete ownership contract, even when the ledger
			// record's shape can be staged.
			row.deps = nil
			row.brokenRef = !p.recoverRequiredReferences(row, line) || row.brokenRef
			if row.brokenRef && row.holdCode == "" {
				row.holdCode = "missing_dependency"
			}
		} else if row.holdCode != "" && row.projection == nil {
			row.brokenRef = !p.recoverRequiredReferences(row, line) || row.brokenRef
		}
		switch entity {
		case "notes":
			checkRequiredActor(row, line, "author")
		case "deadlines":
			checkRequiredActor(row, line, "responsible_user")
		case "time_entries", "trust_ledger":
			checkRequiredActor(row, line, "user")
		}
		// The decoded row and its lookup key each retain the source identity.
		// The preview and stored projection also serialize the identities.
		identityBytes := (len(row.entity) + len(row.sourceID)) * 4
		if err := p.addProjection(lim, len(row.projection)+p.exportIDBytes+identityBytes); err != nil {
			return err
		}
		// Recovered financial values also stay resident even without a projection.
		financialBytes := len(row.paymentStatus) + len(row.paymentDestination) + len(row.paymentMethod) + len(row.planDestination) + len(row.planProcessor) + len(row.planDownPayment) + len(row.matchGroupID) + len(row.matchAction) +
			len(row.refundStatus) + len(row.invoiceStatus) + len(row.trustEffectiveDate) + len(row.paymentEffectiveDate) + len(row.statementOn) + len(row.trustKind) + len(row.amount) + len(row.currency) + len(row.unappliedAmount)
		if err := p.addProjection(lim, financialBytes); err != nil {
			return err
		}
		if row.rendition != nil {
			if err := p.addProjection(lim, len(row.rendition.Path)+len(row.rendition.SHA)+len(row.rendition.Kind)); err != nil {
				return err
			}
		}
		for _, dep := range row.deps {
			// Bound recovered reference storage even for rows with no projection.
			if err := p.addProjection(lim, len(dep.entity)+len(dep.id)); err != nil {
				return err
			}
		}
		key := recordKey(row.entity, row.sourceID)
		if _, exists := p.open[key]; exists {
			return errors.New("duplicate record ID")
		}
		if _, exists := p.held[key]; exists {
			return errors.New("duplicate record ID")
		}
		if row.holdCode != "" {
			p.held[key] = row
		} else {
			p.open[key] = row
		}
	}
	if err := lines.Err(); err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return err
		}
		return fmt.Errorf("read record stream: %w", err)
	}
	return nil
}

// Actor identities are checked even when a record is held for another reason.
func checkRequiredActor(row *decoded, line []byte, field string) {
	fields, err := portabledata.ReadJSONObject(line, "staged record")
	var actor ref
	_, actorErr := decodeStrict(fields[field], &actor)
	if err != nil || actorErr != nil {
		row.brokenRef = true
	} else {
		_, deps, code, message, _ := requiredRef(actor, "users")
		row.deps = append(row.deps, deps...)
		if code == "malformed_record" {
			row.brokenRef = true
		} else if code != "" && (row.holdCode == "" || row.holdCode == "unsupported_entity") {
			row.holdCode, row.holdMessage = code, message
		}
	}
	if row.brokenRef && row.holdCode == "" {
		row.holdCode = "missing_dependency"
	}
}

// A shape error can stop a decoder before it reads otherwise valid references.
// Recover only the known relationship fields, without accepting the record.
func (p *parsedArchive) recoverRequiredReferences(row *decoded, line []byte) bool {
	fields, err := portabledata.ReadJSONObject(line, "staged record")
	if err != nil {
		return false
	}
	required := map[string]string{}
	canonical := false
	valid := true
	switch row.entity {
	case "court_profiles":
		switch string(bytes.TrimSpace(fields["verified"])) {
		case "true", "1":
			required["verified_by"] = "users"
		default:
			if presentDocumentRef(fields["verified_by"]) {
				required["verified_by"] = "users"
			}
		}
	case "users":
		var roles []string
		_ = json.Unmarshal(fields["roles"], &roles)
		if slices.Contains(roles, "client") || presentDocumentRef(fields["contact"]) {
			required["contact"] = "contacts"
		}
	case "user_profiles":
		required["user"] = "users"
	case "fee_agreements":
		required["matter"] = "matters"
		if presentDocumentRef(fields["signed_file"]) {
			required["signed_file"] = "files"
		}
	case "contact_emails", "contact_phones", "contact_addresses", "contact_tags":
		required["contact"] = "contacts"
	case "trust_reconciliations", "bank_statement_imports", "bank_csv_mappings":
		required["account"] = "trust_accounts"
	case "bank_statement_lines":
		required["account"], required["import"] = "trust_accounts", "bank_statement_imports"
	case "trust_matches":
		required["account"] = "trust_accounts"
		_ = json.Unmarshal(fields["action"], &row.matchAction)
		if raw := fields["group_id"]; presentDocumentRef(raw) {
			if json.Unmarshal(raw, &row.matchGroupID) != nil || !validID(row.matchGroupID) {
				row.matchGroupID = ""
				_, _, code, _, _ := documentRef(raw, "trust_matches", false)
				row.matchGroupWithheld = code == "withheld_required_reference"
			}
		}
		var haveMember, multipleMembers bool
		for name, entity := range map[string]string{
			"ledger": "trust_ledger", "trust_entry": "trust_ledger",
			"bank_line": "bank_statement_lines", "bank_statement_line": "bank_statement_lines",
		} {
			if presentDocumentRef(fields[name]) {
				required[name] = entity
				multipleMembers = haveMember
				haveMember = true
			}
		}
		hasGroup := row.matchGroupID != "" || row.matchGroupWithheld
		switch row.matchAction {
		case "match":
			valid = hasGroup && haveMember && !multipleMembers
		case "unmatch":
			valid = hasGroup && !haveMember
		default:
			valid = false
		}
	case "trust_ledger_details":
		required["trust_entry"] = "trust_ledger"
	case "file_quarantine_marks":
		required["file_version"] = "file_versions"
		var quarantined *bool
		markErr := json.Unmarshal(fields["quarantined"], &quarantined)
		if json.Unmarshal(fields["created_at"], &row.quarantineMarkedAt) != nil {
			var micros int64
			if json.Unmarshal(fields["created_at"], &micros) == nil && micros != int64(0) {
				row.quarantineMarkedAt = time.UnixMicro(micros)
			}
		}
		if markErr == nil && quarantined != nil && !row.quarantineMarkedAt.IsZero() {
			row.quarantineMark = quarantined
		} else if row.holdCode != "malformed_record" {
			p.addFinding(Finding{Code: "malformed_record", Entity: row.entity, SourceID: row.sourceID})
		}
	case "doc_tender_units":
		required["file_version"] = "file_versions"
	case "doc_tender_results":
		required["file_version"] = "file_versions"
		// Older results can carry the category name as plain text.
		var category string
		if raw := fields["category"]; presentDocumentRef(raw) && json.Unmarshal(raw, &category) != nil {
			required["category"] = "doc_categories"
		}
		for name, entity := range map[string]string{"file": "files", "matter": "matters", "suggested_matter": "matters", "markdown_rendition": "file_renditions"} {
			if presentDocumentRef(fields[name]) {
				required[name] = entity
			}
		}
	case "doc_tender_exceptions":
		required["file"] = "files"
		if presentDocumentRef(fields["file_version"]) {
			required["file_version"] = "file_versions"
		}
		var status, resolution string
		_ = json.Unmarshal(fields["status"], &status)
		_ = json.Unmarshal(fields["resolution"], &resolution)
		// The worker emits automatic resolutions with no resolving user.
		if presentDocumentRef(fields["resolved_by"]) || (status == "resolved" && !strings.HasPrefix(resolution, "auto: ")) {
			required["resolved_by"] = "users"
		}
	case "doc_tender_group_members":
		required["group"], required["file"] = "doc_tender_groups", "files"
	case "doc_tender_groups":
		if presentDocumentRef(fields["matter"]) {
			required["matter"] = "matters"
		}
		if presentDocumentRef(fields["output_file"]) {
			required["output_file"] = "files"
		}

	case "trust_evergreen":
		required["matter"] = "matters"
	case "referral_sources":
		if presentDocumentRef(fields["contact"]) {
			required["contact"] = "contacts"
		}
	case "matters":
		required["client"] = "contacts"
		for name, entity := range map[string]string{
			"practice_area": "practice_areas", "county": "counties", "referral_source": "referral_sources",
		} {
			if presentDocumentRef(fields[name]) {
				required[name] = entity
			}
		}
		for _, name := range []string{"responsible_attorney", "assigned_staff"} {
			if presentDocumentRef(fields[name]) {
				required[name] = "users"
			}
		}
	case "matter_parties":
		required["matter"], required["contact"] = "matters", "contacts"
	case "conflict_audit_records", "core.conflict_audit_records":
		required["matter"], required["decided_by"] = "matters", "users"
		if presentDocumentRef(fields["contact_id"]) {
			required["contact_id"] = "contacts"
		}
		if required["contact_id"] == "" || presentDocumentRef(fields["contact"]) {
			required["contact"] = "contacts"
		}
	case "fee_items":
		if presentDocumentRef(fields["practice_area"]) {
			required["practice_area"] = "practice_areas"
		}
	case "conflict_records":
		if presentDocumentRef(fields["matter"]) {
			required["matter"] = "matters"
		}
	case "conflict_reviews":
		required["matter"], required["decided_by"] = "matters", "users"
		// Reviews of contact and matter-party hits have no conflict-record ID.
		for name, entity := range map[string]string{"conflict_record": "conflict_records", "contact": "contacts", "matter_party": "matter_parties"} {
			if presentDocumentRef(fields[name]) {
				required[name] = entity
			}
		}
		valid = required["conflict_record"] != "" || required["contact"] != "" || required["matter_party"] != ""
	case "notes":
		if presentDocumentRef(fields["matter"]) || !presentDocumentRef(fields["contact"]) {
			required["matter"] = "matters"
		}
		if presentDocumentRef(fields["contact"]) {
			required["contact"] = "contacts"
		}
	case "timers":
		required["user"] = "users"
		if presentDocumentRef(fields["activity_type"]) {
			required["activity_type"] = "activity_types"
		}
		stopped := false
		switch string(bytes.TrimSpace(fields["stopped_at"])) {
		case "", "null", "0", `"0"`, `""`:
		default:
			stopped = true
		}
		if stopped || presentDocumentRef(fields["matter"]) {
			required["matter"] = "matters"
		}
		if presentDocumentRef(fields["time_entry"]) {
			required["time_entry"] = "time_entries"
		}
	case "time_entries":
		required["matter"] = "matters"
		if presentDocumentRef(fields["activity_type"]) {
			required["activity_type"] = "activity_types"
		}
		if presentDocumentRef(fields["invoice"]) {
			required["invoice"] = "invoices"
		}
	case "invoices":
		required["matter"] = "matters"
		_ = json.Unmarshal(fields["status"], &row.invoiceStatus)
		if presentDocumentRef(fields["document_of_record_file"]) || presentDocumentRef(fields["document_of_record_version"]) {
			required["document_of_record_file"] = "files"
			required["document_of_record_version"] = "file_versions"
		}
	case "payments":
		required["contact"] = "contacts"
		var trustSynced, matterFee bool
		var date string
		if json.Unmarshal(fields["effective_date"], &date) == nil && validDate(date) {
			row.paymentEffectiveDate = date
		}
		_ = json.Unmarshal(fields["status"], &row.paymentStatus)
		_ = json.Unmarshal(fields["destination"], &row.paymentDestination)
		_ = json.Unmarshal(fields["method"], &row.paymentMethod)
		_ = json.Unmarshal(fields["trust_synced"], &trustSynced)
		_ = json.Unmarshal(fields["matter_fee"], &matterFee)
		row.syncedFlatFee = trustSynced && matterFee
		for name, entity := range map[string]string{
			"replenishment_request": "trust_replenishment_requests",
			"payment_plan":          "payment_plans",
		} {
			if presentDocumentRef(fields[name]) {
				required[name] = entity
			}
		}
		for _, name := range []string{"account", "trust_account"} {
			if presentDocumentRef(fields[name]) {
				required[name] = "trust_accounts"
			}
		}
		if presentDocumentRef(fields["invoice"]) ||
			(row.paymentMethod == "internal_transfer" && (row.paymentStatus == "completed" || row.paymentStatus == "reversed")) {
			required["invoice"] = "invoices"
		}
		if presentDocumentRef(fields["matter"]) || row.paymentDestination != "operating" ||
			row.paymentMethod == "internal_transfer" || required["invoice"] != "" || required["payment_plan"] != "" ||
			required["replenishment_request"] != "" ||
			presentDocumentRef(fields["trust_entry"]) {
			required["matter"] = "matters"
		}
		// A posted payment can establish its account through its ledger
		// evidence. Before posting, the payment must identify the account.
		if row.paymentDestination == "trust" && required["account"] == "" && required["trust_account"] == "" &&
			(row.paymentStatus == "pending" || !presentDocumentRef(fields["trust_entry"])) {
			required["trust_account"] = "trust_accounts"
		}
		postedTrustPayment := (row.paymentStatus == "completed" || row.paymentStatus == "reversed") &&
			(row.paymentDestination == "trust" || (row.paymentMethod == "internal_transfer" && !row.syncedFlatFee))
		if presentDocumentRef(fields["trust_entry"]) || postedTrustPayment || presentDocumentRef(fields["reversal_entry"]) {
			required["trust_entry"] = "trust_ledger"
		}
		if presentDocumentRef(fields["reversal_entry"]) ||
			(row.paymentStatus == "reversed" && required["trust_entry"] != "") {
			required["reversal_entry"] = "trust_ledger"
		}
		var partial bool
		if raw, supplied := fields["partial"]; !supplied || json.Unmarshal(raw, &partial) == nil {
			row.partial = partial
		}
		// A disclosed partial amount is held out of the projection, but it
		// still establishes evidence for linked installments and ledger rows.
		if row.partial && presentDocumentRef(fields["amount"]) && row.holdCode != "partial_payment_discloses_total" {
			p.addFinding(Finding{Code: "partial_payment_discloses_total", Entity: row.entity, SourceID: row.sourceID})
		}
		var suppliedAmount money
		if _, err := decodeStrict(fields["amount"], &suppliedAmount); err == nil {
			row.amount, row.currency, _ = canonicalMoney(suppliedAmount)
		}
		if row.currency != "" && row.paymentDestination == "operating" {
			var amount money
			var supplied bool
			if presentDocumentRef(fields["unapplied"]) {
				supplied = true
				if _, err := decodeStrict(fields["unapplied"], &amount); err != nil {
					row.invalidUnapplied = true
				}
			} else if raw := fields["unapplied_cents"]; presentDocumentRef(raw) {
				supplied = true
				minorUnits := string(bytes.TrimSpace(raw))
				if strings.HasPrefix(minorUnits, `"`) {
					if err := json.Unmarshal(raw, &minorUnits); err != nil {
						row.invalidUnapplied = true
					}
				}
				amount = money{MinorUnits: minorUnits, Currency: row.currency}
			}
			if supplied {
				value, currency, err := canonicalMoney(amount)
				if err != nil || currency != row.currency || strings.HasPrefix(value, "-") {
					row.invalidUnapplied = true
				} else {
					row.unappliedAmount = value
				}
			}
		}
	case "expenses":
		required["matter"] = "matters"
		if presentDocumentRef(fields["expense_type"]) {
			required["expense_type"] = "expense_types"
		}
		if presentDocumentRef(fields["contact"]) {
			required["contact"] = "contacts"
		}
		if presentDocumentRef(fields["invoice"]) {
			required["invoice"] = "invoices"
		}
		if presentDocumentRef(fields["receipt"]) {
			required["receipt"] = "files"
		}
	case "payment_refunds":
		required["payment"] = "payments"
		_ = json.Unmarshal(fields["status"], &row.refundStatus)
		if presentDocumentRef(fields["trust_entry"]) {
			required["trust_entry"] = "trust_ledger"
		}
	case "note_tags":
		required["note"] = "notes"
	case "invoice_lines":
		required["invoice"] = "invoices"
		if presentDocumentRef(fields["time_entry"]) {
			required["time_entry"] = "time_entries"
		}
		if presentDocumentRef(fields["expense"]) {
			required["expense"] = "expenses"
		}
		if presentDocumentRef(fields["fee_item"]) {
			required["fee_item"] = "fee_items"
		}
		var kind string
		_ = json.Unmarshal(fields["kind"], &kind)
		hasSource := false
		for field, want := range map[string]string{"time_entry": "time", "expense": "expense", "fee_item": "flat_fee"} {
			if required[field] != "" {
				row.invalidLineSource = row.invalidLineSource || hasSource || conflictingKnownIDs(kind, want)
				hasSource = true
			}
		}
	case "calendar_events":
		if presentDocumentRef(fields["matter"]) {
			required["matter"] = "matters"
		}
	case "calendar_event_attendees":
		required["event"], required["user"] = "calendar_events", "users"
	case "trust_replenishment_requests":
		required["matter"], required["client"] = "matters", "contacts"
		if presentDocumentRef(fields["invoice"]) {
			required["invoice"] = "invoices"
		}
	case "deadlines":
		required["matter"] = "matters"
		var status string
		_ = json.Unmarshal(fields["status"], &status)
		if status == "done" || status == "waived" || presentDocumentRef(fields["done_by"]) {
			required["done_by"] = "users"
		}
	case "payment_allocations":
		required["payment"], required["invoice"] = "payments", "invoices"
		if presentDocumentRef(fields["reversal_of"]) {
			required["reversal_of"] = "payment_allocations"
		}
	case "trust_flat_fee_applications":
		required["trust_entry"], required["matter"] = "trust_ledger", "matters"
	case "payment_plans":
		_ = json.Unmarshal(fields["destination"], &row.planDestination)
		_ = json.Unmarshal(fields["processor"], &row.planProcessor)
		required["matter"], required["payer_contact"] = "matters", "contacts"
		var status string
		_ = json.Unmarshal(fields["status"], &status)
		if status == "cancelled" || presentDocumentRef(fields["cancelled_by"]) {
			required["cancelled_by"] = "users"
		}
		var authorizationKind string
		_ = json.Unmarshal(fields["authorized_kind"], &authorizationKind)
		if authorizationKind == "staff_phone" || presentDocumentRef(fields["recorded_by"]) {
			required["recorded_by"] = "users"
		}
		if presentDocumentRef(fields["authorized_by"]) {
			required["authorized_by"] = "users"
		}
		if presentDocumentRef(fields["authorized_by_user_id"]) ||
			(required["authorized_by"] == "" && (authorizationKind == "staff_phone" || authorizationKind == "client_portal")) {
			required["authorized_by_user_id"] = "users"
		}
		var positiveDownPayment bool
		if raw := bytes.TrimSpace(fields["down_payment_cents"]); presentDocumentRef(raw) {
			minorUnits := string(raw)
			if bytes.HasPrefix(raw, []byte(`"`)) && json.Unmarshal(raw, &minorUnits) != nil {
				valid = false
			}
			if !minorPattern.MatchString(minorUnits) || strings.HasPrefix(minorUnits, "-") {
				valid = false
			} else {
				row.planDownPayment = minorUnits
				positiveDownPayment = minorUnits != "0"
			}
		}
		// Offered and withdrawn plans do not establish that a charge occurred.
		// Processors record the down payment even when recurring setup fails.
		chargedDownPayment := false
		switch status {
		case "setup_failed":
			chargedDownPayment = true
		case "active", "past_due", "completed", "cancelled":
			chargedDownPayment = positiveDownPayment
		}
		if chargedDownPayment || presentDocumentRef(fields["down_payment"]) {
			required["down_payment"] = "payments"
		}
	case "payment_plan_invoices":
		required["plan"], required["invoice"] = "payment_plans", "invoices"
	case "payment_plan_occurrences":
		required["plan"] = "payment_plans"
		_ = json.Unmarshal(fields["processor"], &row.planProcessor)
		var status string
		_ = json.Unmarshal(fields["status"], &status)
		row.postedOccurrence = status == "paid" || status == "taken"
		if row.postedOccurrence || presentDocumentRef(fields["payment"]) {
			required["payment"] = "payments"
		}
	case "trust_reconciliation_signoffs":
		required["account"], required["reconciliation"] = "trust_accounts", "trust_reconciliations"
		for _, name := range []string{"signed_by", "reopened_by"} {
			if presentDocumentRef(fields[name]) {
				required[name] = "users"
			}
		}
		for name, entity := range map[string]string{"report_file": "files", "report_version": "file_versions", "signoff": "trust_reconciliation_signoffs", "next_reconciliation": "trust_reconciliations"} {
			if presentDocumentRef(fields[name]) {
				required[name] = entity
			}
		}
		var action string
		_ = json.Unmarshal(fields["action"], &action)
		switch action {
		case "signoff":
			row.reconciliationSigned = true
			row.forbiddenSignoffRef = presentDocumentRef(fields["signoff"]) || presentDocumentRef(fields["next_reconciliation"])
			required["report_file"], required["report_version"] = "files", "file_versions"
		case "reopen":
			row.forbiddenSignoffRef = presentDocumentRef(fields["report_file"]) || presentDocumentRef(fields["report_version"])
			required["signoff"], required["next_reconciliation"] = "trust_reconciliation_signoffs", "trust_reconciliations"
		default:
			valid = false
		}
	case "trust_flag_parts":
		required["flag"], required["matter"] = "trust_flags", "matters"
	case "trust_flags":
		required["trust_entry"] = "trust_ledger"
		var scope string
		_ = json.Unmarshal(fields["scope"], &scope)
		switch scope {
		case "account":
			required["account"] = "trust_accounts"
		case "client":
			required["client"] = "contacts"
		default:
			required["matter"], required["client"] = "matters", "contacts"
		}
		for name, entity := range map[string]string{"matter": "matters", "client": "contacts", "account": "trust_accounts"} {
			if presentDocumentRef(fields[name]) {
				required[name] = entity
			}
		}
		var status string
		_ = json.Unmarshal(fields["status"], &status)
		resolvedAt := string(bytes.TrimSpace(fields["resolved_at"]))
		hasResolutionDate := presentDocumentRef(fields["resolved_at"]) && resolvedAt != "0" && resolvedAt != `"0"`
		if status == "resolved" || hasResolutionDate || presentDocumentRef(fields["resolved_by"]) {
			required["resolved_by"] = "users"
		}
	case "trust_ledger":
		required["account"], required["matter"], required["client"] = "trust_accounts", "matters", "contacts"
		var kind string
		_ = json.Unmarshal(fields["kind"], &kind)
		row.trustKind = kind
		row.trustReversal = kind == "reversal"
		var effectiveDate string
		if json.Unmarshal(fields["effective_date"], &effectiveDate) == nil && validDate(effectiveDate) {
			row.trustEffectiveDate = effectiveDate
		}
		if row.trustReversal || presentDocumentRef(fields["reversal_of"]) {
			required["reversal_of"] = "trust_ledger"
		}
	case "file_versions":
		required["file"] = "files"
		if presentDocumentRef(fields["saved_by"]) {
			required["saved_by"] = "users"
		}
		canonical = canonicalVersionFields(fields)
		var savedAt string
		if json.Unmarshal(fields["saved_at"], &savedAt) == nil {
			row.documentSavedAt, _ = time.Parse(time.RFC3339Nano, savedAt)
		}
		row.quarantined = string(bytes.TrimSpace(fields["quarantined"])) == "true"
	case "file_links":
		required["from_file"], required["to_file"] = "files", "files"
	case "file_renditions":
		required["file_version"] = "file_versions"
		if presentDocumentRef(fields["made_by"]) {
			required["made_by"] = "users"
		}
		var meta renditionMember
		if raw, supplied := fields["kind"]; supplied {
			if err := json.Unmarshal(raw, &meta.Kind); err != nil || !pathSegment(meta.Kind) {
				valid = false
			}
		}
		if raw, supplied := fields["number"]; supplied {
			var zero uint64
			if err := json.Unmarshal(raw, &meta.Number); err != nil || meta.Number == nil || *meta.Number == zero {
				valid = false
			}
		}
		shaErr := json.Unmarshal(fields["sha256"], &meta.SHA)
		sizeErr := json.Unmarshal(fields["size_bytes"], &meta.Size)
		var pathErr error
		if raw, supplied := fields["member"]; supplied {
			pathErr = json.Unmarshal(raw, &meta.Path)
			if pathErr == nil && meta.Path == "" {
				pathErr = errors.New("rendition member path is empty")
			}
		}
		const maxRenditionPathBytes = len("documents///renditions/") + 3*(1<<10)
		if shaErr != nil || !validSHA256(meta.SHA) || sizeErr != nil || meta.Size == nil || pathErr != nil || len(meta.Path) > maxRenditionPathBytes {
			valid = false
		}
		if valid {
			row.rendition = &meta
		}
		// The metadata check below owns the rendition anomaly. Recover the
		// required references independently so only absent targets look missing.
		valid = true
	case "folders":
		// ID-only folders are accepted by the preview decoder. Full records
		// require a matter or explicit withholding.
		required["matter"] = "matters"
	case "files":
		canonical = canonicalFileFields(fields)
		optional := map[string]string{
			"matter": "matters", "contact": "contacts", "folder": "folders",
			"current_version": "file_versions", "trashed_by": "users", "purged_by": "users",
		}
		for name, entity := range optional {
			if presentDocumentRef(fields[name]) {
				required[name] = entity
			}
		}
		var category string
		if raw := fields["category"]; presentDocumentRef(raw) && json.Unmarshal(raw, &category) != nil {
			required["category"] = "doc_categories"
		}
		for timestamp, actor := range map[string]string{"trashed_at": "trashed_by", "purged_at": "purged_by"} {
			switch string(bytes.TrimSpace(fields[timestamp])) {
			case "", "null", "0", `"0"`, `""`:
			default:
				required[actor] = "users"
			}
		}
		if canonical {
			required["current_version"] = "file_versions"
		}
	}
	if (row.entity == "trust_reconciliations" || row.entity == "trust_reconciliation_signoffs") &&
		presentDocumentRef(fields["statement_on"]) {
		var statementOn string
		if json.Unmarshal(fields["statement_on"], &statementOn) != nil || !validDate(statementOn) {
			p.addFinding(Finding{Code: "invalid_statement_date", Entity: row.entity, SourceID: row.sourceID, SourceRow: row.sourceRow})
		} else {
			row.statementOn = statementOn
		}
	}
	switch row.entity {
	case "invoice_lines", "trust_ledger", "payment_refunds", "trust_flat_fee_applications", "payment_plan_occurrences":
		var amount money
		if _, err := decodeStrict(fields["amount"], &amount); err == nil {
			row.amount, row.currency, _ = canonicalMoney(amount)
		}
	}
	if row.entity == "payment_plan_occurrences" && presentDocumentRef(fields["amount_cents"]) {
		raw := bytes.TrimSpace(fields["amount_cents"])
		cents := string(raw)
		if bytes.HasPrefix(raw, []byte(`"`)) && json.Unmarshal(raw, &cents) != nil {
			valid = false
		}
		if !minorPattern.MatchString(cents) || strings.HasPrefix(cents, "-") || conflictingKnownIDs(cents, row.amount) {
			valid = false
		} else {
			row.amount = cents
		}
	}
	if row.entity == "invoices" || row.entity == "trust_accounts" {
		var currency string
		if json.Unmarshal(fields["currency"], &currency) == nil && currencyPattern.MatchString(currency) {
			row.currency = currency
		}
	}
	for _, name := range slices.Sorted(maps.Keys(required)) {
		entity := required[name]
		var deps []depRef
		var code string
		if row.entity == "conflict_audit_records" || row.entity == "core.conflict_audit_records" ||
			((row.entity == "payment_plans" || row.entity == "trust_reconciliation_signoffs") && entity == "users") {
			var id string
			if json.Unmarshal(fields[name], &id) == nil && validID(id) {
				deps = []depRef{{entity: entity, id: id}}
			} else {
				_, deps, code, _, _ = documentRef(fields[name], entity, false)
			}
		} else if row.entity == "files" || row.entity == "file_versions" || row.entity == "folders" || (row.entity == "expenses" && name == "receipt") || (row.entity == "fee_agreements" && name == "signed_file") ||
			(row.entity == "trust_reconciliation_signoffs" && (name == "report_file" || name == "report_version")) ||
			row.entity == "file_quarantine_marks" || row.entity == "doc_tender_results" || row.entity == "doc_tender_exceptions" || row.entity == "doc_tender_units" ||
			(row.entity == "doc_tender_group_members" && name == "file") ||
			(row.entity == "doc_tender_groups" && name == "output_file") ||
			(row.entity == "payments" && (name == "replenishment_request" || name == "payment_plan")) ||
			(row.entity == "file_renditions" && name == "made_by") ||
			(row.entity == "invoices" && (name == "document_of_record_file" || name == "document_of_record_version")) ||
			(row.entity == "payment_plans" && name == "down_payment") ||
			(row.entity == "invoice_lines" && name == "fee_item") ||
			(row.entity == "fee_items" && name == "practice_area") ||
			(row.entity == "court_profiles" && name == "verified_by") ||
			name == "activity_type" || name == "expense_type" {
			var ref refProjection
			ref, deps, code, _, _ = documentRef(fields[name], entity, canonical && entity != "users")
			if name == "file" {
				row.fileRefWithheld = code == "withheld_required_reference"
			}
			if name == "current_version" && code != "malformed_record" {
				row.currentRefProvided = true
				row.currentVersion = ref.ID
			}
		} else {
			var value ref
			if _, err := decodeStrict(fields[name], &value); err != nil {
				valid = false
				continue
			}
			_, deps, code, _, _ = requiredRef(value, entity)
		}
		if row.entity == "payment_allocations" && name == "payment" {
			row.paymentRefWithheld = code == "withheld_required_reference"
		}
		row.deps = append(row.deps, deps...)
		if row.entity == "trust_matches" && name != "account" && code == "withheld_required_reference" {
			row.matchMemberWithheld = true
		}
		if name == "account" && len(deps) != 0 {
			switch row.entity {
			case "trust_reconciliations", "bank_statement_imports", "bank_statement_lines", "trust_matches":
				row.accountID = deps[0].id
			}
		}
		if row.entity == "trust_reconciliation_signoffs" && len(deps) != 0 {
			switch name {
			case "account":
				row.accountID = deps[0].id
			case "reconciliation":
				row.reconciliationID = deps[0].id
			case "next_reconciliation":
				row.nextReconciliationID = deps[0].id
			case "report_file":
				row.fileID = deps[0].id
			case "report_version":
				row.currentVersion = deps[0].id
			}
		}
		if (row.entity == "doc_tender_exceptions" || row.entity == "doc_tender_results") && len(deps) != 0 {
			switch name {
			case "file":
				row.fileID = deps[0].id
			case "file_version":
				row.currentVersion = deps[0].id
			}
		}
		if row.entity == "invoices" && len(deps) != 0 {
			switch name {
			case "document_of_record_file":
				row.fileID = deps[0].id
			case "document_of_record_version":
				row.currentVersion = deps[0].id
			}
		}
		if row.entity == "file_versions" && name == "file" && len(deps) != 0 {
			row.fileID = deps[0].id
		}
		if row.entity == "trust_flat_fee_applications" && len(deps) != 0 {
			switch name {
			case "trust_entry":
				row.trustEntryID = deps[0].id
			case "matter":
				row.matterID = deps[0].id
			}
		}
		if row.entity == "payment_refunds" {
			switch name {
			case "payment":
				if len(deps) != 0 {
					row.paymentID = deps[0].id
				}
			case "trust_entry":
				row.trustEntryWithheld = code == "withheld_required_reference"
				if len(deps) != 0 {
					row.trustEntryID = deps[0].id
				}
			}
		}
		if row.entity == "payments" {
			if (name == "account" || name == "trust_account") && code == "withheld_required_reference" {
				row.trustAccountWithheld = true
			}
			if name == "replenishment_request" {
				row.hasReplenishmentRequest = len(deps) != 0 || code == "withheld_required_reference"
			}
			if name == "trust_entry" {
				row.trustEntryWithheld = code == "withheld_required_reference"
			}
			if name == "matter" {
				row.paymentMatterWithheld = code == "withheld_required_reference"
			}
			if name == "invoice" {
				row.invoiceWithheld = code == "withheld_required_reference"
			}
			if len(deps) != 0 {
				switch name {
				case "invoice":
					row.invoiceID = deps[0].id
				case "trust_entry":
					row.trustEntryID = deps[0].id
				case "reversal_entry":
					row.reversalEntryID = deps[0].id
				case "matter":
					row.matterID = deps[0].id
				case "contact":
					row.clientID = deps[0].id
				case "account", "trust_account":
					if conflictingKnownIDs(row.accountID, deps[0].id) {
						valid = false
					}
					row.accountID = deps[0].id
				}
			}
		}
		if name == "matter" && len(deps) != 0 {
			switch row.entity {
			case "time_entries", "expenses", "fee_agreements", "files", "folders", "payment_plans", "trust_flags", "trust_replenishment_requests":
				row.matterID = deps[0].id
			}
		}
		if len(deps) != 0 {
			switch row.entity {
			case "payment_plans":
				if name == "payer_contact" {
					row.clientID = deps[0].id
				}
			case "trust_replenishment_requests":
				if name == "client" {
					row.clientID = deps[0].id
				}
			case "trust_flags":
				switch name {
				case "account":
					row.accountID = deps[0].id
				case "client":
					row.clientID = deps[0].id
				case "trust_entry":
					row.trustEntryID = deps[0].id
				}
			}
		}
		if name == "invoice" && len(deps) != 0 {
			switch row.entity {
			case "invoice_lines", "time_entries", "expenses":
				row.invoiceID = deps[0].id
			}
		}
		if row.entity == "trust_ledger" && len(deps) != 0 {
			switch name {
			case "reversal_of":
				row.trustReversalOf = deps[0].id
			case "account":
				row.accountID = deps[0].id
			case "client":
				row.clientID = deps[0].id
			case "matter":
				row.matterID = deps[0].id
			}
		}
		if row.entity == "trust_ledger" && (name == "matter" || name == "client") &&
			code == "withheld_required_reference" && row.holdCode == "" {
			row.holdCode = code
		}
		if row.entity == "deadlines" && name == "done_by" && code == "withheld_required_reference" && row.holdCode == "unsupported_entity" {
			row.holdCode = code
		}
		if code == "malformed_record" {
			valid = false
		}
	}
	return valid
}

func (p *parsedArchive) finishCoverage() error {
	ready := map[string]uint64{}
	held := map[string]uint64{}
	for _, row := range p.open {
		ready[row.entity]++
	}
	for _, row := range p.held {
		held[row.entity]++
	}
	for i := range p.coverage {
		entity := &p.coverage[i]
		if entity.Status == "unsupported" {
			continue
		}
		entity.Ready = ready[entity.Entity]
		entity.Held = held[entity.Entity]
		if entity.Ready+entity.Held != entity.Declared {
			return errors.New("record count does not match the declared stream")
		}
		if entity.Held > uint64(0) {
			entity.Status = "held"
		} else {
			entity.Status = "ready"
		}
	}
	return nil
}

func (p *parsedArchive) noteUnreferenced(lim limits, documents map[string]struct{}) error {
	referenced := map[string]struct{}{}
	for _, rows := range []map[string]*decoded{p.open, p.held} {
		for _, row := range rows {
			if row.member != "" {
				referenced[row.member] = struct{}{}
			}
		}
	}
	for path := range documents {
		if _, ok := referenced[path]; !ok {
			p.addFinding(Finding{Code: "unreferenced_document"})
			break
		}
	}
	return nil
}

func (p *parsedArchive) addFinding(finding Finding) {
	p.findings = append(p.findings, finding)
}

var errProjectionLimit = errors.New("portable import projection limit exceeded")

func (p *parsedArchive) addProjection(lim limits, n int) error {
	p.projectionBytes += n
	if p.projectionBytes > lim.projectionBytes {
		return errProjectionLimit
	}
	return nil
}

type allocBucket struct {
	items []*decoded
	at    map[*decoded]int
}

type paymentAllocations struct {
	open map[string]*allocBucket
	held map[string]*allocBucket
}

type allocationCountKey struct{}

func settle(ctx context.Context, open, held map[string]*decoded) error {
	guard := len(open) + len(held) + 1
	for i := 0; i < guard; i++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		// Dependencies settle before financial checks so a missing parent
		// always wins over a currency mismatch on the same record.
		movedDeps, err := holdSorted(ctx, open, held, paymentAllocations{}, dependencyReason)
		if err != nil {
			return err
		}
		allocs := paymentAllocations{open: indexPaymentAllocations(open), held: indexPaymentAllocations(held)}
		movedMoney, err := holdSorted(ctx, open, held, allocs, financialReason)
		if err != nil {
			return err
		}
		if !movedDeps && !movedMoney {
			return nil
		}
	}
	return errors.New("dependency resolution did not settle")
}

func (a *paymentAllocations) move(row *decoded) {
	if a.open == nil || row.entity != "payment_allocations" {
		return
	}
	bucket := a.open[row.paymentID]
	if bucket == nil {
		return
	}
	i, ok := bucket.at[row]
	if !ok {
		return
	}
	last := len(bucket.items) - 1
	swapped := bucket.items[last]
	bucket.items[i] = swapped
	bucket.at[swapped] = i
	bucket.items = bucket.items[:last]
	delete(bucket.at, row)
	if len(bucket.items) == 0 {
		delete(a.open, row.paymentID)
	}
	if a.held == nil {
		a.held = map[string]*allocBucket{}
	}
	held := a.held[row.paymentID]
	if held == nil {
		held = &allocBucket{at: map[*decoded]int{}}
		a.held[row.paymentID] = held
	}
	held.at[row] = len(held.items)
	held.items = append(held.items, row)
}

func indexPaymentAllocations(rows map[string]*decoded) map[string]*allocBucket {
	grouped := map[string][]*decoded{}
	for _, row := range rows {
		if row.entity != "payment_allocations" {
			continue
		}
		// A validated withheld payment identity cannot be assigned to a known payment.
		if row.paymentRefWithheld {
			continue
		}
		grouped[row.paymentID] = append(grouped[row.paymentID], row)
	}
	out := make(map[string]*allocBucket, len(grouped))
	for id, list := range grouped {
		bucket := &allocBucket{items: list, at: make(map[*decoded]int, len(list))}
		for i, row := range list {
			bucket.at[row] = i
		}
		out[id] = bucket
	}
	return out
}

func bucketItems(bucket *allocBucket) []*decoded {
	if bucket == nil {
		return nil
	}
	return bucket.items
}

func holdSorted(ctx context.Context, open, held map[string]*decoded, allocs paymentAllocations, reason func(context.Context, *decoded, map[string]*decoded, map[string]*decoded, paymentAllocations) string) (bool, error) {
	moved := false
	for _, row := range sortedDecoded(open) {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		code := reason(ctx, row, open, held, allocs)
		if code == "" {
			continue
		}
		row.holdCode = code
		held[recordKey(row.entity, row.sourceID)] = row
		delete(open, recordKey(row.entity, row.sourceID))
		allocs.move(row)
		moved = true
	}
	return moved, nil
}

func originalPaymentTrustEntry(row *decoded, open, held map[string]*decoded) *decoded {
	id := row.trustEntryID
	if id == "" && row.reversalEntryID != "" {
		reversal := knownDependency("trust_ledger", row.reversalEntryID, open, held)
		if reversal != nil && reversal.trustReversal {
			id = reversal.trustReversalOf
		}
	}
	return knownDependency("trust_ledger", id, open, held)
}

func trustTransferEntry(entry *decoded) bool {
	return entry != nil && (entry.trustKind == "transfer" || entry.trustKind == "transfer_to_operating")
}

func postedPayment(row, entry *decoded) bool {
	return row.postedByRelatedRecord || row.paymentStatus == "completed" || row.paymentStatus == "reversed" ||
		trustTransferEntry(entry) || (entry != nil && entry.trustKind == "deposit")
}

func isTrustPayment(row *decoded, open, held map[string]*decoded) bool {
	if row == nil {
		return false
	}
	if row.paymentDestination != "" {
		return row.paymentDestination == "trust"
	}
	if row.trustFromRelatedRecord || row.hasReplenishmentRequest {
		return true
	}
	entry := originalPaymentTrustEntry(row, open, held)
	if entry != nil && entry.trustKind == "deposit" {
		return true
	}
	if (row.accountID != "" || row.trustAccountWithheld) && row.paymentMethod != "internal_transfer" &&
		(entry == nil || (entry.trustKind != "transfer" && entry.trustKind != "transfer_to_operating")) {
		return true
	}
	for _, dep := range row.deps {
		switch dep.entity {
		case "trust_replenishment_requests":
			return true
		case "payment_plans":
			plan := knownDependency(dep.entity, dep.id, open, held)
			if plan != nil && plan.planDestination == "trust" {
				return true
			}
		}
	}
	return false
}

func absentRequiredRecord(row *decoded, open, held map[string]*decoded) bool {
	for _, dep := range row.deps {
		key := recordKey(dep.entity, dep.id)
		if open[key] == nil && held[key] == nil {
			return true
		}
	}
	if row.entity == "payments" {
		entry := originalPaymentTrustEntry(row, open, held)
		transfer := trustTransferEntry(entry) || row.paymentMethod == "internal_transfer" ||
			(row.paymentDestination == "operating" && (row.accountID != "" || row.trustAccountWithheld))
		posted := postedPayment(row, entry)
		if posted && transfer && row.invoiceID == "" && !row.invoiceWithheld {
			return true
		}
		if posted && row.trustEntryID == "" && !row.trustEntryWithheld &&
			(isTrustPayment(row, open, held) || (transfer && !row.syncedFlatFee)) {
			return true
		}
	}
	if row.entity == "payment_refunds" && row.refundStatus == "completed" &&
		row.trustEntryID == "" && !row.trustEntryWithheld {
		return isTrustPayment(knownDependency("payments", row.paymentID, open, held), open, held)
	}
	return false
}

func dependencyReason(_ context.Context, row *decoded, open, held map[string]*decoded, _ paymentAllocations) string {
	if absentRequiredRecord(row, open, held) {
		return "missing_dependency"
	}
	if row.entity == "contacts" {
		// Custom-field links are checked for archive integrity only. Contact
		// approval never writes these fields, so held targets need no cascade.
		return ""
	}
	if invalidRequiredRelationship(row, open, held) {
		return "invalid_dependency"
	}
	var reason string
	for _, dep := range row.deps {
		// Staff identities are checked for presence even though users are not imported.
		if dep.entity == "users" {
			continue
		}
		key := recordKey(dep.entity, dep.id)
		target := open[key]
		if target == nil {
			target = held[key]
			if target.holdCode == "withheld_required_reference" {
				if reason == "" {
					reason = "withheld_required_reference"
				}
			} else {
				reason = "dependency_held"
			}
		}
	}
	return reason
}

func markDuplicateReversals(groups ...map[string]*decoded) {
	first := map[string]*decoded{}
	for _, group := range groups {
		for _, row := range group {
			if !row.trustReversal && !row.allocationReversal {
				continue
			}
			for _, dep := range row.deps {
				if dep.entity != row.entity {
					continue
				}
				key := recordKey(dep.entity, dep.id)
				if previous := first[key]; previous != nil {
					previous.duplicateReversal, row.duplicateReversal = true, true
				} else {
					first[key] = row
				}
			}
		}
	}
}

func markDuplicateBillingTrustEntries(open, held map[string]*decoded) {
	groups := []map[string]*decoded{open, held}
	first := make(map[depRef]*decoded)
	for _, group := range groups {
		for _, payment := range group {
			postedCharge := payment.entity == "payments" && postedPayment(payment, originalPaymentTrustEntry(payment, open, held))
			postedRefund := payment.entity == "payment_refunds" && payment.refundStatus == "completed"
			flatFeeApplication := payment.entity == "trust_flat_fee_applications"
			if !postedCharge && !postedRefund && !flatFeeApplication {
				continue
			}
			originalID := payment.trustEntryID
			if postedCharge && originalID == "" && payment.reversalEntryID != "" {
				for _, records := range groups {
					reversal := records[recordKey("trust_ledger", payment.reversalEntryID)]
					if reversal != nil {
						originalID = reversal.trustReversalOf
						break
					}
				}
			}
			for _, entryID := range []string{originalID, payment.reversalEntryID} {
				if entryID == "" {
					continue
				}
				// A flat-fee application and its billing mirror can describe the
				// same transfer. Two applications cannot claim that transfer.
				key := depRef{entity: "payments", id: entryID}
				if flatFeeApplication {
					key.entity = payment.entity
				}
				if other := first[key]; other != nil && other != payment {
					other.duplicateBillingTrustEntry = true
					payment.duplicateBillingTrustEntry = true
				} else {
					first[key] = payment
				}
			}
		}
	}
}

func invalidRequiredRelationship(row *decoded, open, held map[string]*decoded) bool {
	if row.duplicateVersionNumber {
		return true
	}
	if row.entity == "file_renditions" {
		return row.rendition != nil && row.rendition.Duplicate
	}
	if row.entity == "trust_ledger" {
		if row.duplicateReversal {
			return true
		}
		for _, dep := range row.deps {
			if dep.entity != "trust_ledger" {
				continue
			}
			if !row.trustReversal || dep.id == row.sourceID {
				return true
			}
			key := recordKey(dep.entity, dep.id)
			target := open[key]
			if target == nil {
				target = held[key]
			}
			if target != nil && (target.trustReversal ||
				(row.trustEffectiveDate != "" && target.trustEffectiveDate != "" && row.trustEffectiveDate < target.trustEffectiveDate) ||
				conflictingKnownIDs(row.accountID, target.accountID) ||
				conflictingKnownIDs(row.clientID, target.clientID) ||
				conflictingKnownIDs(row.matterID, target.matterID) ||
				conflictingKnownIDs(row.currency, target.currency) ||
				(row.amount != "" && target.amount != "" && !oppositeMinorUnits(row.amount, target.amount))) {
				return true
			}
		}
		return false
	}
	if row.entity == "bank_statement_lines" || row.entity == "trust_matches" {
		for _, dep := range row.deps {
			switch dep.entity {
			case "bank_statement_imports", "bank_statement_lines", "trust_ledger":
				parent := knownDependency(dep.entity, dep.id, open, held)
				if parent != nil && conflictingKnownIDs(row.accountID, parent.accountID) {
					return true
				}
			}
		}
		return false
	}
	if row.entity == "time_entries" || row.entity == "expenses" || row.entity == "fee_agreements" {
		for _, dep := range row.deps {
			if dep.entity == "invoices" || dep.entity == "files" {
				target := knownDependency(dep.entity, dep.id, open, held)
				if target != nil && conflictingKnownIDs(row.matterID, target.matterID) {
					return true
				}
			}
		}
		return false
	}
	if row.entity == "payments" {
		if row.duplicateBillingTrustEntry || row.invalidPlanInvoice ||
			(row.hasReplenishmentRequest && conflictingKnownIDs(row.paymentDestination, "trust")) {
			return true
		}
		for _, dep := range row.deps {
			switch dep.entity {
			case "payment_plans", "trust_replenishment_requests":
				if dep.entity == "trust_replenishment_requests" && conflictingKnownIDs(row.paymentDestination, "trust") {
					return true
				}
				target := knownDependency(dep.entity, dep.id, open, held)
				if target != nil && (conflictingKnownIDs(row.matterID, target.matterID) ||
					conflictingKnownIDs(row.clientID, target.clientID) ||
					conflictingKnownIDs(row.paymentDestination, target.planDestination)) {
					return true
				}
			}
		}
	}
	if row.entity == "payment_plan_invoices" || row.entity == "payment_plan_occurrences" {
		var plan, target *decoded
		for _, dep := range row.deps {
			switch dep.entity {
			case "payment_plans":
				plan = knownDependency(dep.entity, dep.id, open, held)
			case "invoices", "payments":
				target = knownDependency(dep.entity, dep.id, open, held)
			}
		}
		// A completed charge can be reversed later without erasing the history
		// that the installment was paid. A withheld plan cannot hide a known failure.
		if row.duplicatePlanPayment || (row.postedOccurrence && (invalidPlanPaymentEvidence(target) ||
			(target != nil && (conflictingKnownIDs(row.amount, target.amount) || conflictingKnownIDs(row.currency, target.currency))))) {
			return true
		}
		if plan == nil {
			return false
		}
		if row.entity == "payment_plan_invoices" && plan.planDestination == "trust" {
			return true
		}
		if row.entity == "payment_plan_occurrences" && conflictingKnownIDs(row.planProcessor, plan.planProcessor) {
			return true
		}
		if target == nil {
			return false
		}
		return conflictingKnownIDs(plan.matterID, target.matterID) ||
			conflictingKnownIDs(plan.clientID, target.clientID) || conflictingKnownIDs(plan.planDestination, target.paymentDestination) ||
			(row.entity == "payment_plan_occurrences" && paymentNamesAnotherPlan(target, plan.sourceID))
	}
	if row.entity == "payment_plans" {
		if row.duplicatePlanPayment {
			return true
		}
		for _, dep := range row.deps {
			if dep.entity != "payments" {
				continue
			}
			payment := knownDependency(dep.entity, dep.id, open, held)
			if payment != nil && (invalidPlanPaymentEvidence(payment) ||
				conflictingKnownIDs(row.matterID, payment.matterID) || conflictingKnownIDs(row.clientID, payment.clientID) ||
				conflictingKnownIDs(row.planDestination, payment.paymentDestination) ||
				(!payment.partial && conflictingKnownIDs(row.planDownPayment, payment.amount)) ||
				paymentNamesAnotherPlan(payment, row.sourceID)) {
				return true
			}
		}
	}
	if row.entity == "trust_replenishment_requests" {
		for _, dep := range row.deps {
			if dep.entity == "invoices" {
				invoice := knownDependency(dep.entity, dep.id, open, held)
				return invoice != nil && conflictingKnownIDs(row.matterID, invoice.matterID)
			}
		}
	}
	if row.entity == "invoices" {
		fileID := row.fileID
		if version := knownDependency("file_versions", row.currentVersion, open, held); version != nil {
			if conflictingKnownIDs(fileID, version.fileID) {
				return true
			}
			if fileID == "" {
				fileID = version.fileID
			}
		}
		file := knownDependency("files", fileID, open, held)
		return file != nil && conflictingKnownIDs(row.matterID, file.matterID)
	}
	if row.entity == "trust_flags" {
		entry := knownDependency("trust_ledger", row.trustEntryID, open, held)
		return entry != nil && (conflictingKnownIDs(row.accountID, entry.accountID) ||
			conflictingKnownIDs(row.clientID, entry.clientID) ||
			conflictingKnownIDs(row.matterID, entry.matterID))
	}
	if row.entity == "invoice_lines" {
		if row.invalidLineSource {
			return true
		}
		invoice := knownDependency("invoices", row.invoiceID, open, held)
		if invoice == nil || invoice.invoiceStatus == "void" {
			return false
		}
		for _, dep := range row.deps {
			if dep.entity == "time_entries" || dep.entity == "expenses" {
				source := knownDependency(dep.entity, dep.id, open, held)
				if source != nil && (conflictingKnownIDs(invoice.matterID, source.matterID) ||
					conflictingKnownIDs(row.invoiceID, source.invoiceID)) {
					return true
				}
			}
		}
		return false
	}
	if row.entity == "trust_flat_fee_applications" {
		entry := knownDependency("trust_ledger", row.trustEntryID, open, held)
		return row.duplicateBillingTrustEntry || (entry != nil && (conflictingKnownIDs(row.matterID, entry.matterID) ||
			(entry.trustKind != "" && !trustTransferEntry(entry)) || conflictingKnownIDs(row.currency, entry.currency) ||
			(row.amount != "" && entry.amount != "" && !oppositeMinorUnits(row.amount, entry.amount))))
	}
	if row.entity == "payments" && row.paymentDestination == "operating" &&
		(row.accountID != "" || row.trustAccountWithheld) && conflictingKnownIDs(row.paymentMethod, "internal_transfer") {
		return true
	}
	if row.entity == "payments" && row.reversalEntryID != "" {
		if row.paymentStatus != "" && row.paymentStatus != "reversed" {
			return true
		}
		reversal := knownDependency("trust_ledger", row.reversalEntryID, open, held)
		if reversal == nil {
			return false
		}
		if !reversal.trustReversal || row.reversalEntryID == row.trustEntryID ||
			conflictingKnownIDs(reversal.trustReversalOf, row.trustEntryID) ||
			conflictingKnownIDs(reversal.accountID, row.accountID) ||
			conflictingKnownIDs(reversal.matterID, row.matterID) ||
			conflictingKnownIDs(reversal.clientID, row.clientID) ||
			conflictingKnownIDs(reversal.currency, row.currency) ||
			(isTrustPayment(row, open, held) && row.amount != "" && reversal.amount != "" && !oppositeMinorUnits(row.amount, reversal.amount)) ||
			(row.paymentDestination == "operating" && row.paymentMethod == "internal_transfer" &&
				conflictingKnownIDs(row.amount, reversal.amount)) {
			return true
		}
		original := originalPaymentTrustEntry(row, open, held)
		if original == nil {
			return false
		}
		switch row.paymentDestination {
		case "trust":
			if conflictingKnownIDs(original.trustKind, "deposit") {
				return true
			}
		case "operating":
			if conflictingKnownIDs(row.paymentMethod, "internal_transfer") ||
				(original.trustKind != "" && original.trustKind != "transfer" && original.trustKind != "transfer_to_operating") {
				return true
			}
		}
		return (trustTransferEntry(original) && row.amount != "" && original.amount != "" && !oppositeMinorUnits(row.amount, original.amount)) ||
			conflictingKnownIDs(original.accountID, row.accountID) ||
			conflictingKnownIDs(original.matterID, row.matterID) ||
			conflictingKnownIDs(original.clientID, row.clientID) ||
			conflictingKnownIDs(original.currency, row.currency) ||
			conflictingKnownIDs(original.accountID, reversal.accountID) ||
			conflictingKnownIDs(original.matterID, reversal.matterID) ||
			conflictingKnownIDs(original.clientID, reversal.clientID) ||
			conflictingKnownIDs(original.currency, reversal.currency) ||
			(original.amount != "" && reversal.amount != "" && !oppositeMinorUnits(original.amount, reversal.amount))
	}
	if row.entity == "payment_allocations" {
		if row.duplicateReversal || row.invalidPlanInvoice {
			return true
		}
		for _, dep := range row.deps {
			if dep.entity != "payment_allocations" {
				continue
			}
			original := knownDependency(dep.entity, dep.id, open, held)
			if dep.id == row.sourceID || original != nil &&
				(original.allocationReversal || conflictingKnownIDs(row.paymentID, original.paymentID) ||
					conflictingKnownIDs(row.invoiceID, original.invoiceID) ||
					conflictingKnownIDs(row.currency, original.currency) ||
					(row.amount != "" && original.amount != "" && !oppositeMinorUnits(row.amount, original.amount))) {
				return true
			}
		}
		return false
	}
	if row.entity == "payment_refunds" && row.refundStatus == "completed" {
		payment := knownDependency("payments", row.paymentID, open, held)
		if payment != nil && (cannotSupportPostedBilling(payment.paymentStatus) || conflictingKnownIDs(row.currency, payment.currency)) {
			return true
		}
		if row.duplicateBillingTrustEntry || row.excessRefundTotal {
			return true
		}
		entry := knownDependency("trust_ledger", row.trustEntryID, open, held)
		if entry == nil {
			return false
		}
		if (entry.trustKind != "" && entry.trustKind != "refund") ||
			conflictingKnownIDs(entry.currency, row.currency) ||
			(entry.amount != "" && row.amount != "" && !oppositeMinorUnits(row.amount, entry.amount)) {
			return true
		}
		if payment == nil {
			return false
		}
		if payment.paymentDestination == "operating" {
			return true
		}
		if conflictingKnownIDs(entry.accountID, payment.accountID) ||
			conflictingKnownIDs(entry.matterID, payment.matterID) || conflictingKnownIDs(entry.clientID, payment.clientID) {
			return true
		}
		original := originalPaymentTrustEntry(payment, open, held)
		return original != nil && (conflictingKnownIDs(entry.accountID, original.accountID) ||
			conflictingKnownIDs(entry.matterID, original.matterID) || conflictingKnownIDs(entry.clientID, original.clientID) ||
			(entry.trustEffectiveDate != "" && original.trustEffectiveDate != "" && entry.trustEffectiveDate < original.trustEffectiveDate))
	}
	if row.entity == "file_links" {
		var first, matter string
		for _, dep := range row.deps {
			if first != "" && dep.id == first {
				return true
			}
			first = dep.id
			if file := knownDependency(dep.entity, dep.id, open, held); file != nil {
				if conflictingKnownIDs(matter, file.matterID) {
					return true
				}
				if matter == "" {
					matter = file.matterID
				}
			}
		}
		return false
	}
	if row.entity == "doc_tender_exceptions" || row.entity == "doc_tender_results" {
		version := knownDependency("file_versions", row.currentVersion, open, held)
		if version != nil && conflictingKnownIDs(row.fileID, version.fileID) {
			return true
		}
		for _, dep := range row.deps {
			if dep.entity != "file_renditions" {
				continue
			}
			rendition := knownDependency(dep.entity, dep.id, open, held)
			if rendition == nil {
				continue
			}
			if rendition.rendition != nil && conflictingKnownIDs("markdown", rendition.rendition.Kind) {
				return true
			}
			if slices.ContainsFunc(rendition.deps, func(parent depRef) bool {
				if parent.entity != "file_versions" {
					return false
				}
				parentVersion := knownDependency(parent.entity, parent.id, open, held)
				return conflictingKnownIDs(row.currentVersion, parent.id) ||
					(parentVersion != nil && conflictingKnownIDs(row.fileID, parentVersion.fileID))
			}) {
				return true
			}
		}
		return false
	}
	if row.entity == "trust_reconciliation_signoffs" {
		if row.duplicateSignoffEvent || row.forbiddenSignoffRef {
			return true
		}
		if row.nextReconciliationID != "" && row.nextReconciliationID == row.reconciliationID {
			return true
		}
		if row.fileID != "" && row.currentVersion != "" {
			version := knownDependency("file_versions", row.currentVersion, open, held)
			if version != nil && conflictingKnownIDs(row.fileID, version.fileID) {
				return true
			}
		}
		account, statementOn := row.accountID, row.statementOn
		for _, dep := range row.deps {
			if dep.entity != "trust_reconciliations" && dep.entity != "trust_reconciliation_signoffs" {
				continue
			}
			linked := knownDependency(dep.entity, dep.id, open, held)
			if linked == nil {
				continue
			}
			linkedAccount, linkedStatement := linked.accountID, linked.statementOn
			if dep.entity == "trust_reconciliation_signoffs" {
				if original := knownDependency("trust_reconciliations", linked.reconciliationID, open, held); original != nil {
					if conflictingKnownIDs(linkedStatement, original.statementOn) {
						return true
					}
					if linkedStatement == "" {
						linkedStatement = original.statementOn
					}
					if linkedAccount == "" {
						linkedAccount = original.accountID
					}
				}
			}
			if conflictingKnownIDs(account, linkedAccount) || conflictingKnownIDs(statementOn, linkedStatement) {
				return true
			}
			if account == "" {
				account = linkedAccount
			}
			if statementOn == "" {
				statementOn = linkedStatement
			}
			if dep.entity == "trust_reconciliation_signoffs" && (dep.id == row.sourceID || !linked.reconciliationSigned ||
				conflictingKnownIDs(row.reconciliationID, linked.reconciliationID) ||
				(row.nextReconciliationID != "" && row.nextReconciliationID == linked.reconciliationID)) {
				return true
			}
		}
		return false
	}
	if row.entity != "files" {
		return false
	}
	for _, dep := range row.deps {
		if dep.entity == "folders" {
			folder := knownDependency(dep.entity, dep.id, open, held)
			if folder != nil && conflictingKnownIDs(row.matterID, folder.matterID) {
				return true
			}
		}
	}
	version := knownDependency("file_versions", row.currentVersion, open, held)
	return version != nil && conflictingKnownIDs(version.fileID, row.sourceID)
}

func cannotSupportPostedBilling(status string) bool {
	return status != "" && status != "completed" && status != "reversed"
}

func invalidPlanPaymentEvidence(payment *decoded) bool {
	return payment != nil && (cannotSupportPostedBilling(payment.paymentStatus) ||
		(payment.matterID == "" && !payment.paymentMatterWithheld))
}

func paymentNamesAnotherPlan(payment *decoded, planID string) bool {
	return slices.ContainsFunc(payment.deps, func(dep depRef) bool {
		return dep.entity == "payment_plans" && conflictingKnownIDs(planID, dep.id)
	})
}

func knownDependency(entity, id string, open, held map[string]*decoded) *decoded {
	key := recordKey(entity, id)
	if row := open[key]; row != nil {
		return row
	}
	return held[key]
}

// Amounts have already been parsed and normalized as signed integers.
func oppositeMinorUnits(a, b string) bool {
	if a == "0" {
		return b == "0"
	}
	if unsigned, negative := strings.CutPrefix(a, "-"); negative {
		return unsigned == b
	}
	return "-"+a == b
}

func conflictingKnownIDs(a, b string) bool {
	return a != "" && b != "" && a != b
}

func finishOpen(open map[string]*decoded) {
	for _, row := range open {
		switch row.entity {
		case "payments":
			if row.partial {
				row.reconciliation = "partial"
			} else {
				row.reconciliation = allocationsMatch
			}
		case "trust_ledger", "invoices", "invoice_lines", "payment_allocations":
			row.reconciliation = "not_checked"
		}
	}
}

func financialReason(ctx context.Context, row *decoded, open, held map[string]*decoded, allocs paymentAllocations) string {
	switch row.entity {
	case "invoice_lines", "payment_allocations":
		if conflictingKnownIDs(knownInvoiceCurrency(row.invoiceID, open, held), row.currency) {
			return "reconciliation_mismatch"
		}
	case "trust_ledger":
		if amount, ok := new(big.Int).SetString(row.amount, decimalBase()); ok && !trustLedgerSignOK(row.trustKind, amount.Sign()) {
			return "reconciliation_mismatch"
		}
		key := recordKey("trust_accounts", row.accountID)
		account := open[key]
		if account == nil {
			account = held[key]
		}
		if account != nil && conflictingKnownIDs(account.currency, row.currency) {
			return "reconciliation_mismatch"
		}
	case "payments":
		code, _ := paymentReason(ctx, row, open, held, allocs)
		return code
	}
	return ""
}

func trustLedgerSignOK(kind string, sign int) bool {
	var zero int
	switch kind {
	case "deposit":
		return sign > zero
	case "withdrawal", "refund", "transfer", "transfer_to_operating":
		return sign < zero
	case "adjustment", "reversal":
		return sign != zero
	default:
		return true
	}
}

func noteAllocations(ctx context.Context, rows []*decoded) {
	counter, _ := ctx.Value(allocationCountKey{}).(*int)
	if counter == nil {
		return
	}
	*counter += len(rows)
}

func paymentReason(ctx context.Context, row *decoded, open, held map[string]*decoded, allocs paymentAllocations) (string, string) {
	if row.invalidUnapplied {
		return "reconciliation_mismatch", "unapplied payment amount is invalid"
	}
	if row.unappliedAmount != "" && row.amount != "" {
		unapplied, _ := new(big.Int).SetString(row.unappliedAmount, decimalBase())
		amount, _ := new(big.Int).SetString(row.amount, decimalBase())
		if amount.Cmp(unapplied) == -1 {
			return "reconciliation_mismatch", "unapplied amount exceeds the payment amount"
		}
	}
	openAllocs := bucketItems(allocs.open[row.sourceID])
	heldAllocs := bucketItems(allocs.held[row.sourceID])
	noteAllocations(ctx, openAllocs)
	noteAllocations(ctx, heldAllocs)
	crossMatter := spansMatters(row, open, held, openAllocs, heldAllocs)
	trustReceipt := isTrustPayment(row, open, held)
	var entry *decoded
	if row.trustEntryID != "" {
		key := recordKey("trust_ledger", row.trustEntryID)
		entry = open[key]
		if entry == nil {
			entry = held[key]
		}
		if entry != nil && (entry.trustKind == "deposit" || trustTransferEntry(entry)) && cannotSupportPostedBilling(row.paymentStatus) {
			return "reconciliation_mismatch", "payment status contradicts its posted trust entry"
		}
		posted := postedPayment(row, entry)
		if entry != nil && posted && row.paymentDestination == "operating" {
			if conflictingKnownIDs(row.paymentMethod, "internal_transfer") ||
				(entry.trustKind != "" && entry.trustKind != "transfer" && entry.trustKind != "transfer_to_operating") {
				return "reconciliation_mismatch", "an operating payment can reference only its trust transfer"
			}
		}
		if entry != nil && posted {
			transfer := entry.trustKind == "transfer" || entry.trustKind == "transfer_to_operating"
			if entry.trustKind != "" && entry.trustKind != "deposit" && !transfer {
				return "reconciliation_mismatch", "payment does not reference a trust deposit or transfer"
			}
			if (transfer && conflictingKnownIDs(row.paymentMethod, "internal_transfer")) ||
				(row.paymentMethod == "internal_transfer" && entry.trustKind == "deposit") {
				return "reconciliation_mismatch", "payment method does not match the trust ledger entry"
			}
		}
		if entry != nil && posted && (row.paymentMethod == "internal_transfer" ||
			entry.trustKind == "transfer" || entry.trustKind == "transfer_to_operating") {
			if conflictingKnownIDs(entry.currency, row.currency) ||
				(entry.amount != "" && row.amount != "" && !oppositeMinorUnits(entry.amount, row.amount)) {
				return "reconciliation_mismatch", "trust transfer does not match the payment"
			}
		}
		if entry != nil && posted && trustReceipt &&
			entry.trustKind != "" && entry.trustKind != "deposit" {
			return "reconciliation_mismatch", "trust receipt does not reference a deposit"
		}
		if entry != nil && conflictingKnownIDs(entry.trustEffectiveDate, row.paymentEffectiveDate) {
			return "reconciliation_mismatch", "trust entry effective date does not match the payment"
		}
		if entry != nil && (conflictingKnownIDs(entry.accountID, row.accountID) ||
			conflictingKnownIDs(entry.matterID, row.matterID) || conflictingKnownIDs(entry.clientID, row.clientID)) {
			return "reconciliation_mismatch", "trust entry ownership does not match the payment"
		}
	}
	if entry != nil && entry.trustKind == "deposit" {
		if conflictingKnownIDs(entry.currency, row.currency) || conflictingKnownIDs(entry.amount, row.amount) {
			return "reconciliation_mismatch", "trust deposit does not match the payment"
		}
	}
	if trustReceipt && (row.invoiceID != "" || row.invoiceWithheld ||
		len(openAllocs) != 0 || len(heldAllocs) != 0) {
		return "reconciliation_mismatch", "trust deposits do not pay invoices directly"
	}
	directInvoiceDestination := row.paymentDestination == "" || row.paymentDestination == "operating"
	if directInvoiceDestination && row.invoiceID != "" {
		invoice := knownDependency("invoices", row.invoiceID, open, held)
		if invoice != nil && (conflictingKnownIDs(invoice.currency, row.currency) ||
			conflictingKnownIDs(invoice.matterID, row.matterID)) {
			return "reconciliation_mismatch", "direct invoice payment does not match the invoice"
		}
		for _, group := range [][]*decoded{openAllocs, heldAllocs} {
			noteAllocations(ctx, group)
			for _, allocation := range group {
				if conflictingKnownIDs(row.invoiceID, allocation.invoiceID) {
					return "reconciliation_mismatch", "allocation refers to a different invoice than the payment"
				}
			}
		}
	}
	// Known reference contradictions above still apply when money is hidden
	// or malformed. There is no amount to reconcile in that case.
	if !row.partial && row.amount == "" {
		return "", ""
	}
	if row.partial && crossMatter {
		return "unsupported_posting", "payment allocations span more than one matter"
	}
	if allocationCurrencyMismatch(ctx, row, open, held, openAllocs) ||
		allocationCurrencyMismatch(ctx, row, open, held, heldAllocs) {
		return "reconciliation_mismatch", "allocation currency does not match the invoice"
	}
	if allocs.held[""] != nil {
		return "reconciliation_mismatch", "a held allocation could not be linked to a payment"
	}
	allocationHold := ""
	for _, allocation := range heldAllocs {
		if allocation.brokenRef || absentRequiredRecord(allocation, open, held) ||
			invalidRequiredRelationship(allocation, open, held) {
			return "reconciliation_mismatch", "a payment allocation has an invalid dependency"
		}
		switch allocation.holdCode {
		case "unsupported_posting":
			allocationHold = allocation.holdCode
		case "dependency_held", "unsupported_field":
			if allocationHold != "unsupported_posting" {
				allocationHold = "dependency_held"
			}
		case "withheld_required_reference":
			if allocationHold == "" {
				allocationHold = allocation.holdCode
			}
		default:
			return "reconciliation_mismatch", "a payment allocation is not ready"
		}
	}
	if len(openAllocs) == 0 && len(heldAllocs) == 0 {
		if row.invoiceID == "" {
			if entry != nil && entry.trustKind == "deposit" {
				return "", ""
			}
			if row.trustEntryWithheld {
				return "withheld_required_reference", "payment trust entry is withheld"
			}
		}
		if directInvoiceDestination && row.invoiceWithheld {
			return "withheld_required_reference", "direct invoice reference is withheld"
		}
		if directInvoiceDestination && row.invoiceID != "" {
			return "", ""
		}
		if row.paymentDestination == "operating" && row.invoiceID == "" && row.trustEntryID == "" &&
			row.unappliedAmount == "" {
			return "", ""
		}
		if row.paymentStatus == "pending" || row.paymentStatus == "failed" {
			return "", ""
		}
	}
	if !row.partial {
		// A withheld invoice leaves the allocation's own money available.
		total := new(big.Int)
		for _, group := range [][]*decoded{openAllocs, heldAllocs} {
			noteAllocations(ctx, group)
			for _, alloc := range group {
				if alloc.currency != row.currency {
					return "reconciliation_mismatch", "allocation currency does not match the payment"
				}
				amount, ok := new(big.Int).SetString(alloc.amount, decimalBase())
				if !ok {
					return "reconciliation_mismatch", "allocation amount is invalid"
				}
				// The recorded amount of a reversed payment is its original
				// amount. Reversal rows are checked against their originals.
				if row.paymentStatus != "reversed" || !alloc.allocationReversal {
					total.Add(total, amount)
				}
			}
		}
		if row.unappliedAmount != "" {
			unapplied, _ := new(big.Int).SetString(row.unappliedAmount, decimalBase())
			total.Add(total, unapplied)
		}
		if total.String() != row.amount {
			return "reconciliation_mismatch", "allocations do not equal the payment amount"
		}
	}
	if crossMatter {
		return "unsupported_posting", "payment allocations span more than one matter"
	}
	if allocationHold != "" {
		return allocationHold, "a payment allocation has an unavailable reference"
	}
	return "", ""
}

func allocationCurrencyMismatch(ctx context.Context, payment *decoded, open, held map[string]*decoded, allocs []*decoded) bool {
	noteAllocations(ctx, allocs)
	for _, alloc := range allocs {
		currency := knownInvoiceCurrency(alloc.invoiceID, open, held)
		if conflictingKnownIDs(currency, alloc.currency) || conflictingKnownIDs(currency, payment.currency) {
			return true
		}
	}
	return false
}

func knownInvoiceCurrency(id string, open, held map[string]*decoded) string {
	key := recordKey("invoices", id)
	if invoice := open[key]; invoice != nil {
		return invoice.currency
	}
	if invoice := held[key]; invoice != nil {
		return invoice.currency
	}
	return ""
}

func spansMatters(row *decoded, open, held map[string]*decoded, groups ...[]*decoded) bool {
	matter := row.matterID
	for _, allocs := range groups {
		for _, alloc := range allocs {
			invoice := open[recordKey("invoices", alloc.invoiceID)]
			if invoice == nil {
				invoice = held[recordKey("invoices", alloc.invoiceID)]
			}
			if invoice == nil || invoice.matterID == "" {
				continue
			}
			if matter != "" && invoice.matterID != matter {
				return true
			}
			matter = invoice.matterID
		}
	}
	return false
}

func decodeRecord(entity string, line []byte, members map[string]*zip.File, checksums map[string]string) (*decoded, error) {
	switch entity {
	case "contacts":
		return decodeContact(line)
	case "matters":
		return decodeMatter(line)
	case "matter_parties":
		return decodeParty(line)
	case "notes":
		return decodeNote(line)
	case "time_entries":
		return decodeTime(line)
	case "invoices":
		return decodeInvoice(line)
	case "invoice_lines":
		return decodeLine(line)
	case "payments":
		return decodePayment(line)
	case "payment_allocations":
		return decodeAllocation(line)
	case "trust_accounts":
		return decodeTrustAccount(line)
	case "trust_ledger":
		return decodeTrustEntry(line)
	case "folders":
		// The import preview uses only the folder ID to check document references.
		var folder struct {
			ID string `json:"id"`
		}
		if fields, field, err := decodeDocumentRecord(line, &folder, "id"); err != nil {
			return heldDocumentDecode(entity, fields, field)
		}
		if !validID(folder.ID) || !pathSegment(folder.ID) {
			return heldRow(entity, folder.ID, "malformed_record", "folder identity is invalid"), nil
		}
		return accepted(entity, folder.ID, folder, nil, false)
	case "files":
		return decodeFile(line)
	case "file_versions":
		return decodeFileVersion(line, members, checksums)
	default:
		if !inspectHeldEntity(entity) {
			return nil, fmt.Errorf("unsupported entity %q reached the decoder", entity)
		}
		fields, err := portabledata.ReadJSONObject(line, "staged record")
		if err != nil {
			return nil, err
		}
		var id string
		if err := json.Unmarshal(fields["id"], &id); err != nil {
			return nil, errors.New("record ID is invalid")
		}
		if !validID(id) {
			return heldRow(entity, id, "malformed_record", "record identity is invalid"), nil
		}
		return heldRow(entity, id, "unsupported_entity", "core entity is not staged"), nil
	}
}

func decodeMatter(line []byte) (*decoded, error) {
	var row struct {
		ID     string `json:"id"`
		Title  string `json:"title"`
		Client ref    `json:"client"`
	}
	if field, err := decodeStrict(line, &row); err != nil {
		return heldDecode("matters", line, field, err)
	}
	if !validID(row.ID) || strings.TrimSpace(row.Title) == "" || !validText(row.Title, false) {
		return heldRow("matters", row.ID, "malformed_record", "matter fields are invalid"), nil
	}
	client, deps, code, message, ok := requiredRef(row.Client, "contacts")
	if !ok && code == "malformed_record" {
		return heldRow("matters", row.ID, code, message), nil
	}
	body, err := accepted("matters", row.ID, matterBody{ID: row.ID, Title: row.Title, Client: client}, deps, false)
	if err != nil || body == nil {
		return body, err
	}
	if !ok {
		body.holdCode, body.holdMessage = code, message
	}
	return body, nil
}

func decodeParty(line []byte) (*decoded, error) {
	var row struct {
		ID      string `json:"id"`
		Matter  ref    `json:"matter"`
		Contact ref    `json:"contact"`
		Role    string `json:"role"`
	}
	if field, err := decodeStrict(line, &row); err != nil {
		return heldDecode("matter_parties", line, field, err)
	}
	if !validID(row.ID) || strings.TrimSpace(row.Role) == "" || !validText(row.Role, false) {
		return heldRow("matter_parties", row.ID, "malformed_record", "matter party fields are invalid"), nil
	}
	matter, matterDeps, code, message, ok := requiredRef(row.Matter, "matters")
	if !ok && code == "malformed_record" {
		return heldRow("matter_parties", row.ID, code, message), nil
	}
	contact, contactDeps, contactCode, contactMessage, contactOK := requiredRef(row.Contact, "contacts")
	if !contactOK && contactCode == "malformed_record" {
		return heldRow("matter_parties", row.ID, contactCode, contactMessage), nil
	}
	body, err := accepted("matter_parties", row.ID, partyBody{ID: row.ID, Matter: matter, Contact: contact, Role: row.Role}, append(matterDeps, contactDeps...), false)
	if err != nil || body == nil {
		return body, err
	}
	if !ok {
		body.holdCode, body.holdMessage = code, message
	} else if !contactOK {
		body.holdCode, body.holdMessage = contactCode, contactMessage
	}
	return body, nil
}

func decodeNote(line []byte) (*decoded, error) {
	var row struct {
		ID     string `json:"id"`
		Matter ref    `json:"matter"`
		Body   string `json:"body"`
		Author ref    `json:"author"`
	}
	if field, err := decodeStrict(line, &row); err != nil {
		return heldDecode("notes", line, field, err)
	}
	if !validID(row.ID) || !validText(row.Body, true) {
		return heldRow("notes", row.ID, "malformed_record", "note fields are invalid"), nil
	}
	matter, deps, code, message, ok := requiredRef(row.Matter, "matters")
	if !ok && code == "malformed_record" {
		return heldRow("notes", row.ID, code, message), nil
	}
	author, _, _, _, _ := requiredRef(row.Author, "users")
	body, err := accepted("notes", row.ID, noteBody{ID: row.ID, Matter: matter, Author: author, Body: row.Body}, deps, false)
	if err != nil || body == nil {
		return body, err
	}
	if !ok {
		body.holdCode, body.holdMessage = code, message
	}
	return body, nil
}

func decodeTime(line []byte) (*decoded, error) {
	var row struct {
		ID          string `json:"id"`
		Matter      ref    `json:"matter"`
		WorkDate    string `json:"work_date"`
		Minutes     uint32 `json:"minutes"`
		Description string `json:"description"`
		User        ref    `json:"user"`
	}
	if field, err := decodeStrict(line, &row); err != nil {
		return heldDecode("time_entries", line, field, err)
	}
	if !validID(row.ID) || !validDate(row.WorkDate) || !validText(row.Description, true) {
		return heldRow("time_entries", row.ID, "malformed_record", "time entry fields are invalid"), nil
	}
	matter, deps, code, message, ok := requiredRef(row.Matter, "matters")
	if !ok && code == "malformed_record" {
		return heldRow("time_entries", row.ID, code, message), nil
	}
	user, _, _, _, _ := requiredRef(row.User, "users")
	body, err := accepted("time_entries", row.ID, timeBody{ID: row.ID, Matter: matter, User: user, WorkDate: row.WorkDate, Minutes: row.Minutes, Description: row.Description}, deps, false)
	if err != nil || body == nil {
		return body, err
	}
	body.matterID = matter.ID
	if !ok {
		body.holdCode, body.holdMessage = code, message
	}
	return body, nil
}

func decodeInvoice(line []byte) (*decoded, error) {
	var row struct {
		ID       string `json:"id"`
		Matter   ref    `json:"matter"`
		Number   string `json:"number"`
		IssuedOn string `json:"issued_on"`
		Currency string `json:"currency"`
	}
	if field, err := decodeStrict(line, &row); err != nil {
		held, err := heldDecode("invoices", line, field, err)
		if err != nil {
			return nil, err
		}
		fields, err := portabledata.ReadJSONObject(line, "staged invoice")
		if err == nil {
			held.matterID = canonicalReferenceID(fields["matter"], "matters")
		}
		return held, nil
	}
	matter, deps, code, message, ok := requiredRef(row.Matter, "matters")
	if !validID(row.ID) || strings.TrimSpace(row.Number) == "" || !validText(row.Number, false) || !validDate(row.IssuedOn) || !currencyPattern.MatchString(row.Currency) {
		held := heldRow("invoices", row.ID, "malformed_record", "invoice fields are invalid")
		held.matterID = matter.ID
		return held, nil
	}
	if !ok && code == "malformed_record" {
		return heldRow("invoices", row.ID, code, message), nil
	}
	body, err := accepted("invoices", row.ID, invoiceBody{ID: row.ID, Matter: matter, Number: row.Number, IssuedOn: row.IssuedOn, Currency: row.Currency}, deps, false)
	if err != nil || body == nil {
		return body, err
	}
	body.currency = row.Currency
	if matter.ID != "" {
		body.matterID = matter.ID
	}
	if !ok {
		body.holdCode, body.holdMessage = code, message
	}
	return body, nil
}

func decodeLine(line []byte) (*decoded, error) {
	var row struct {
		ID          string `json:"id"`
		Invoice     ref    `json:"invoice"`
		Description string `json:"description"`
		Amount      money  `json:"amount"`
	}
	if field, err := decodeStrict(line, &row); err != nil {
		return heldDecode("invoice_lines", line, field, err)
	}
	if !validID(row.ID) || !validText(row.Description, true) {
		return heldRow("invoice_lines", row.ID, "malformed_record", "invoice line fields are invalid"), nil
	}
	amount, currency, moneyErr := canonicalMoney(row.Amount)
	invoice, deps, code, message, ok := requiredRef(row.Invoice, "invoices")
	if moneyErr != nil || (!ok && code == "malformed_record") {
		if moneyErr != nil {
			return heldRow("invoice_lines", row.ID, "malformed_record", "invoice line amount is invalid"), nil
		}
		return heldRow("invoice_lines", row.ID, code, message), nil
	}
	body, err := accepted("invoice_lines", row.ID, lineBody{ID: row.ID, Invoice: invoice, Description: row.Description, Amount: moneyProjection{amount, currency}}, deps, false)
	if err != nil || body == nil {
		return body, err
	}
	body.invoiceID = invoice.ID
	body.currency = currency
	body.amount = amount
	if !ok {
		body.holdCode, body.holdMessage = code, message
	}
	return body, nil
}

func decodePayment(line []byte) (*decoded, error) {
	var row struct {
		ID            string `json:"id"`
		Matter        ref    `json:"matter"`
		Contact       ref    `json:"contact"`
		Amount        *money `json:"amount"`
		Partial       bool   `json:"partial"`
		EffectiveDate string `json:"effective_date"`
	}
	if field, err := decodeStrict(line, &row); err != nil {
		return heldDecode("payments", line, field, err)
	}
	if !validID(row.ID) || !optionalDate(row.EffectiveDate) {
		return heldRow("payments", row.ID, "malformed_record", "payment fields are invalid"), nil
	}
	matter, deps, code, message, ok := requiredRef(row.Matter, "matters")
	if !ok && code == "malformed_record" {
		return heldRow("payments", row.ID, code, message), nil
	}
	contact, contactDeps, payerCode, payerMessage, payerOK := requiredRef(row.Contact, "contacts")
	if !payerOK && payerCode == "malformed_record" {
		return heldRow("payments", row.ID, payerCode, payerMessage), nil
	}
	proj := paymentBody{ID: row.ID, Matter: matter, Contact: contact, Partial: row.Partial, EffectiveDate: row.EffectiveDate}
	deps = append(deps, contactDeps...)
	body, err := accepted("payments", row.ID, proj, deps, row.Partial)
	if err != nil || body == nil {
		return body, err
	}
	body.partial = row.Partial
	body.paymentEffectiveDate = row.EffectiveDate
	body.matterID = matter.ID
	body.paymentMatterWithheld = code == "withheld_required_reference"
	body.clientID = contact.ID
	if row.Partial && row.Amount != nil {
		body.amount, body.currency, _ = canonicalMoney(*row.Amount)
		body.holdCode = "partial_payment_discloses_total"
		body.holdMessage = "partial payment includes an amount and that amount was not staged"
		return body, nil
	}
	if !row.Partial {
		if row.Amount == nil {
			return heldRow("payments", row.ID, "malformed_record", "payment amount is required"), nil
		}
		amount, currency, moneyErr := canonicalMoney(*row.Amount)
		if moneyErr != nil {
			return heldRow("payments", row.ID, "malformed_record", "payment amount is invalid"), nil
		}
		proj.Amount = &moneyProjection{amount, currency}
		encoded, err := project(proj)
		if err != nil {
			return nil, err
		}
		body.projection = encoded
		body.amount = amount
		body.currency = currency
	}
	if !ok {
		body.holdCode, body.holdMessage = code, message
	} else if !payerOK {
		body.holdCode, body.holdMessage = payerCode, payerMessage
	}
	return body, nil
}

func decodeAllocation(line []byte) (*decoded, error) {
	var row struct {
		ID         string `json:"id"`
		Payment    ref    `json:"payment"`
		Invoice    ref    `json:"invoice"`
		Amount     money  `json:"amount"`
		ReversalOf *ref   `json:"reversal_of"`
	}
	if field, err := decodeStrict(line, &row); err != nil {
		held, err := heldDecode("payment_allocations", line, field, err)
		if err != nil {
			return nil, err
		}
		return withHeldAllocationRefs(held, line), nil
	}
	if !validID(row.ID) {
		held := heldRow("payment_allocations", row.ID, "malformed_record", "allocation fields are invalid")
		return withHeldAllocationRefs(held, line), nil
	}
	amount, currency, moneyErr := canonicalMoney(row.Amount)
	payment, paymentDeps, code, message, ok := requiredRef(row.Payment, "payments")
	if moneyErr != nil || (!ok && code == "malformed_record") {
		if moneyErr != nil {
			held := heldRow("payment_allocations", row.ID, "malformed_record", "allocation amount is invalid")
			return withHeldAllocationRefs(held, line), nil
		}
		return withHeldAllocationRefs(heldRow("payment_allocations", row.ID, code, message), line), nil
	}
	invoice, invoiceDeps, invoiceCode, invoiceMessage, invoiceOK := requiredRef(row.Invoice, "invoices")
	if !invoiceOK && invoiceCode == "malformed_record" {
		held := heldRow("payment_allocations", row.ID, invoiceCode, invoiceMessage)
		return withHeldAllocationRefs(held, line), nil
	}
	var reversalWithheld bool
	if row.ReversalOf != nil {
		_, _, reversalCode, reversalMessage, _ := requiredRef(*row.ReversalOf, "payment_allocations")
		switch reversalCode {
		case "withheld_required_reference":
			reversalWithheld = true
		case "malformed_record":
			return withHeldAllocationRefs(heldRow("payment_allocations", row.ID, reversalCode, reversalMessage), line), nil
		default:
			return withHeldAllocationRefs(heldRow("payment_allocations", row.ID, "unsupported_posting", "reversal is not staged"), line), nil
		}
	}
	body, err := accepted("payment_allocations", row.ID, allocationBody{
		ID: row.ID, Payment: payment, Invoice: invoice, Amount: moneyProjection{amount, currency},
	}, append(paymentDeps, invoiceDeps...), false)
	if err != nil || body == nil {
		return body, err
	}
	body.paymentID = payment.ID
	body.paymentRefWithheld = payment.Withheld
	body.allocationReversal = row.ReversalOf != nil
	body.invoiceID = invoice.ID
	body.amount = amount
	body.currency = currency
	if !ok {
		body.holdCode, body.holdMessage = code, message
	} else if !invoiceOK {
		body.holdCode, body.holdMessage = invoiceCode, invoiceMessage
	} else if reversalWithheld {
		body.holdCode, body.holdMessage = "withheld_required_reference", "allocation reversal reference is withheld"
	}
	return body, nil
}

// Held allocations still affect their payment's reconciliation and matter
// checks. Preserve exact reference identities without accepting the row.
func withHeldAllocationRefs(held *decoded, line []byte) *decoded {
	fields, err := portabledata.ReadJSONObject(line, "staged allocation")
	if err == nil {
		held.paymentID = canonicalReferenceID(fields["payment"], "payments")
		held.invoiceID = canonicalReferenceID(fields["invoice"], "invoices")
		held.allocationReversal = presentDocumentRef(fields["reversal_of"])
		var amount money
		if _, err := decodeStrict(fields["amount"], &amount); err == nil {
			held.amount, held.currency, _ = canonicalMoney(amount)
		}
	}
	return held
}

func canonicalReferenceID(raw []byte, expected string) string {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	start, err := decoder.Token()
	if err != nil || start != json.Delim('{') {
		return ""
	}
	// The enclosing record was already parsed. Only the exact identity
	// fields matter here, and each must occur once.
	identity := make(map[string]json.RawMessage)
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return ""
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return ""
		}
		if token == "id" || token == "entity" {
			name := token.(string)
			if _, exists := identity[name]; exists {
				return ""
			}
			identity[name] = value
		}
	}
	var entity, id string
	if json.Unmarshal(identity["entity"], &entity) != nil || entity != expected ||
		json.Unmarshal(identity["id"], &id) != nil || !validID(id) {
		return ""
	}
	return id
}

func decodeTrustAccount(line []byte) (*decoded, error) {
	var row struct {
		ID       string `json:"id"`
		Name     string `json:"name"`
		Currency string `json:"currency"`
	}
	if field, err := decodeStrict(line, &row); err != nil {
		return heldDecode("trust_accounts", line, field, err)
	}
	if !validID(row.ID) || strings.TrimSpace(row.Name) == "" || !validText(row.Name, false) || !currencyPattern.MatchString(row.Currency) {
		return heldRow("trust_accounts", row.ID, "malformed_record", "trust account fields are invalid"), nil
	}
	body, err := accepted("trust_accounts", row.ID, trustAccountBody{ID: row.ID, Name: row.Name, Currency: row.Currency}, nil, false)
	if err != nil || body == nil {
		return body, err
	}
	body.currency = row.Currency
	return body, nil
}

func decodeTrustEntry(line []byte) (*decoded, error) {
	var row struct {
		ID            string `json:"id"`
		Account       ref    `json:"account"`
		Matter        ref    `json:"matter"`
		Client        ref    `json:"client"`
		User          *ref   `json:"user"`
		Amount        money  `json:"amount"`
		Kind          string `json:"kind"`
		EffectiveDate string `json:"effective_date"`
		ReversalOf    *ref   `json:"reversal_of"`
	}
	if field, err := decodeStrict(line, &row); err != nil {
		return heldDecode("trust_ledger", line, field, err)
	}
	if !validID(row.ID) || !validDate(row.EffectiveDate) {
		return heldRow("trust_ledger", row.ID, "malformed_record", "trust entry fields are invalid"), nil
	}
	amount, currency, moneyErr := canonicalMoney(row.Amount)
	account, deps, code, message, ok := requiredRef(row.Account, "trust_accounts")
	if moneyErr != nil || (!ok && code == "malformed_record") {
		if moneyErr != nil {
			return heldRow("trust_ledger", row.ID, "malformed_record", "trust entry amount is invalid"), nil
		}
		return heldRow("trust_ledger", row.ID, code, message), nil
	}
	client, _, _, _, _ := requiredRef(row.Client, "contacts")
	matter, _, _, _, _ := requiredRef(row.Matter, "matters")
	proj := trustEntryBody{ID: row.ID, Account: account, Client: client, Matter: matter,
		Amount: moneyProjection{amount, currency}, Kind: row.Kind, EffectiveDate: row.EffectiveDate}
	if row.User != nil {
		user, _, userCode, userMessage, userOK := requiredRef(*row.User, "users")
		if !userOK && userCode == "malformed_record" {
			return heldRow("trust_ledger", row.ID, userCode, userMessage), nil
		}
		proj.User = &user
	}
	switch row.Kind {
	case "deposit", "withdrawal", "refund", "adjustment":
		if row.ReversalOf != nil {
			return heldRow("trust_ledger", row.ID, "malformed_record", "trust entry reversal does not match its kind"), nil
		}
	case "reversal":
		if row.ReversalOf == nil {
			return heldRow("trust_ledger", row.ID, "malformed_record", "trust reversal requires a target"), nil
		}
		target, targetDeps, targetCode, targetMessage, targetOK := requiredRef(*row.ReversalOf, "trust_ledger")
		if !targetOK && targetCode == "malformed_record" {
			return heldRow("trust_ledger", row.ID, targetCode, targetMessage), nil
		}
		if targetOK && target.ID == row.ID {
			return heldRow("trust_ledger", row.ID, "malformed_record", "trust reversal cannot target itself"), nil
		}
		proj.ReversalOf = &target
		deps = append(deps, targetDeps...)
		if ok && !targetOK {
			code, message, ok = targetCode, targetMessage, false
		}
	case "transfer", "transfer_to_operating":
		brokenRef := false
		if row.ReversalOf != nil {
			_, targetDeps, targetCode, _, _ := requiredRef(*row.ReversalOf, "trust_ledger")
			deps = append(deps, targetDeps...)
			brokenRef = targetCode == "malformed_record"
		}
		body, err := accepted("trust_ledger", row.ID, proj, deps, false)
		if err != nil || body == nil {
			return body, err
		}
		body.holdCode = "unsupported_posting"
		body.holdMessage = "transfer was held for reconciliation and was not staged as a ledger write"
		body.trustKind = row.Kind
		body.amount = amount
		body.trustEffectiveDate = row.EffectiveDate
		body.accountID = account.ID
		body.currency = currency
		body.brokenRef = brokenRef
		return body, nil
	default:
		return heldRow("trust_ledger", row.ID, "malformed_record", "trust entry kind is invalid"), nil
	}
	body, err := accepted("trust_ledger", row.ID, proj, deps, false)
	if err != nil || body == nil {
		return body, err
	}
	body.accountID = account.ID
	body.trustReversal = row.Kind == "reversal"
	body.trustEffectiveDate = row.EffectiveDate
	body.currency = currency
	body.amount = amount
	if !ok {
		body.holdCode, body.holdMessage = code, message
	}
	return body, nil
}

func decodeFile(line []byte) (*decoded, error) {
	var row struct {
		ID               string          `json:"id"`
		Name             string          `json:"name"`
		ArrivedName      *string         `json:"arrived_name"`
		Matter           json.RawMessage `json:"matter"`
		Contact          json.RawMessage `json:"contact"`
		Folder           json.RawMessage `json:"folder"`
		Current          json.RawMessage `json:"current_version"`
		AttorneyOnly     json.RawMessage `json:"attorney_only"`
		SharedWithClient json.RawMessage `json:"shared_with_client"`
		Library          json.RawMessage `json:"library"`
	}
	fields, field, err := decodeDocumentRecord(line, &row, "id", "name", "arrived_name", "matter", "contact", "folder", "current_version",
		"attorney_only", "shared_with_client", "library")
	if err != nil {
		return heldDocumentDecode("files", fields, field)
	}
	canonical := canonicalFileFields(fields)
	if !validID(row.ID) || ((!canonical || row.Name != "") && !validFileName(row.Name)) {
		return heldRow("files", row.ID, "malformed_record", "file fields are invalid"), nil
	}
	if canonical && !presentDocumentRef(row.Current) {
		return heldRow("files", row.ID, "malformed_record", "canonical file requires a current version"), nil
	}
	for _, flag := range []json.RawMessage{row.AttorneyOnly, row.SharedWithClient, row.Library} {
		switch string(flag) {
		case "", "false":
		case "true":
			return heldRow("files", row.ID, "unsupported_field", "file access cannot be preserved"), nil
		default:
			return heldRow("files", row.ID, "malformed_record", "file access flag is invalid"), nil
		}
	}
	proj := fileBody{ID: row.ID, Name: row.Name}
	if row.ArrivedName != nil && *row.ArrivedName != "" {
		if !validFileName(*row.ArrivedName) {
			return heldRow("files", row.ID, "malformed_record", "file fields are invalid"), nil
		}
		proj.ArrivedName = *row.ArrivedName
	}
	var deps []depRef
	var anchors int
	holdCode, holdMessage := "", ""
	if presentDocumentRef(row.Matter) {
		matter, matterDeps, code, message, ok := documentRef(row.Matter, "matters", canonical)
		if !ok && code == "malformed_record" {
			return heldRow("files", row.ID, code, message), nil
		}
		proj.Matter = &matter
		if ok {
			anchors++
			deps = append(deps, matterDeps...)
		} else {
			holdCode, holdMessage = code, message
		}
	}
	if presentDocumentRef(row.Contact) {
		contact, contactDeps, code, message, ok := documentRef(row.Contact, "contacts", canonical)
		if !ok && code == "malformed_record" {
			return heldRow("files", row.ID, code, message), nil
		}
		proj.Contact = &contact
		if ok {
			anchors++
			deps = append(deps, contactDeps...)
		} else if holdCode == "" {
			holdCode, holdMessage = code, message
		}
	}
	if anchors == int(0) && holdCode == "" {
		return heldRow("files", row.ID, "unsupported_field", "unassigned file requires destination review"), nil
	}
	if presentDocumentRef(row.Folder) {
		folder, folderDeps, code, message, _ := documentRef(row.Folder, "folders", canonical)
		if code == "malformed_record" {
			return heldRow("files", row.ID, code, message), nil
		}
		proj.Folder = &folder
		deps = append(deps, folderDeps...)
	}
	if presentDocumentRef(row.Current) {
		current, currentDeps, code, message, ok := documentRef(row.Current, "file_versions", canonical)
		if !ok {
			return heldRow("files", row.ID, code, message), nil
		}
		proj.Current = &current
		deps = append(deps, currentDeps...)
	}
	body, err := accepted("files", row.ID, proj, deps, false)
	if err != nil || body == nil {
		return body, err
	}
	if proj.Current != nil {
		body.currentVersion = proj.Current.ID
	}
	if proj.Matter != nil && proj.Matter.ID != "" {
		body.matterID = proj.Matter.ID
	}
	if anchors == int(0) {
		body.holdCode, body.holdMessage = holdCode, holdMessage
	}
	return body, nil
}

func decodeFileVersion(line []byte, members map[string]*zip.File, checksums map[string]string) (result *decoded, err error) {
	var row struct {
		ID          string          `json:"id"`
		File        json.RawMessage `json:"file"`
		SHA256      string          `json:"sha256"`
		Size        *uint64         `json:"size"`
		MIME        string          `json:"mime"`
		SizeBytes   *uint64         `json:"size_bytes"`
		MediaType   string          `json:"media_type"`
		Number      *uint64         `json:"number"`
		SavedAt     string          `json:"saved_at"`
		SavedBy     json.RawMessage `json:"saved_by"`
		Quarantined *bool           `json:"quarantined"`
		Member      json.RawMessage `json:"member"`
	}
	fields, field, err := decodeDocumentRecord(line, &row, "id", "file", "sha256", "size", "mime", "size_bytes", "media_type", "number", "saved_at", "saved_by", "quarantined", "member")
	canonical := canonicalVersionFields(fields)
	file, deps, code, message, ok := documentRef(fields["file"], "files", canonical)
	var zeroVersion uint64
	var versionNumber *uint64
	if rawNumber := fields["number"]; rawNumber != nil {
		// Keep the claimed number even when another field fails validation.
		if err := json.Unmarshal(rawNumber, &versionNumber); err != nil || versionNumber == nil || *versionNumber == zeroVersion {
			versionNumber = nil
		}
	}
	defer func() {
		if result != nil {
			result.fileID = file.ID
			result.canonicalDoc = canonical
			result.versionNumber = versionNumber
		}
	}()
	if err != nil {
		return heldDocumentDecode("file_versions", fields, field)
	}
	size, media := row.Size, row.MIME
	mediaOK := validMIME(media)
	if canonical {
		stamp, err := time.Parse(time.RFC3339Nano, row.SavedAt)
		if hasDocumentField(fields, "size", "mime") || versionNumber == nil || err != nil || stamp.IsZero() ||
			!strings.HasSuffix(row.SavedAt, "Z") || row.Quarantined == nil {
			return heldRow("file_versions", row.ID, "malformed_record", "file version fields are invalid"), nil
		}
		size, media = row.SizeBytes, row.MediaType
		mediaName, _, err := mime.ParseMediaType(media)
		mediaOK = err == nil && strings.Contains(mediaName, "/") && validText(media, false)
	}
	if !validID(row.ID) || !validSHA256(row.SHA256) || !mediaOK || size == nil {
		return heldRow("file_versions", row.ID, "malformed_record", "file version fields are invalid"), nil
	}
	if !ok && code == "malformed_record" {
		return heldRow("file_versions", row.ID, code, message), nil
	}
	var savedBy *refProjection
	if presentDocumentRef(row.SavedBy) {
		saver, saverDeps, saverCode, _, _ := documentRef(row.SavedBy, "users", false)
		if saverCode == "malformed_record" {
			return heldRow("file_versions", row.ID, saverCode, "file version saver reference is invalid"), nil
		}
		savedBy = &saver
		deps = append(deps, saverDeps...)
	}
	memberPath, pathOK := documentPath(file.ID, row.ID)
	if row.Member != nil {
		var declared string
		if err := json.Unmarshal(row.Member, &declared); err != nil || !pathOK || declared != memberPath {
			return heldRow("file_versions", row.ID, "malformed_record", "file version path is invalid"), nil
		}
	}
	proj := fileVersionBody{ID: row.ID, File: file, SHA256: row.SHA256, Size: *size, MIME: media, Member: memberPath,
		Number: row.Number, SavedAt: row.SavedAt, SavedBy: savedBy, Quarantined: row.Quarantined}
	body, err := accepted("file_versions", row.ID, proj, deps, false)
	if err != nil || body == nil {
		return body, err
	}
	body.quarantined = row.Quarantined != nil && *row.Quarantined
	body.documentSavedAt, _ = time.Parse(time.RFC3339Nano, row.SavedAt)
	body.fileRefWithheld = code == "withheld_required_reference"
	if pathOK {
		body.member = memberPath
	}
	if !ok {
		body.holdCode, body.holdMessage = code, message
		return body, nil
	}
	if !pathOK {
		body.holdCode = "malformed_record"
		body.holdMessage = "file version path is invalid"
		return body, nil
	}
	member := members[memberPath]
	if member == nil {
		body.missingDocumentBytes = true
		body.holdCode = "missing_dependency"
		body.holdMessage = "a required dependency is missing"
		return body, nil
	}
	if checksums[memberPath] != row.SHA256 {
		body.holdCode = "checksum_mismatch"
		body.holdMessage = "file version checksum does not match the archive member"
		return body, nil
	}
	if member.UncompressedSize64 != *size {
		body.holdCode = "size_mismatch"
		body.holdMessage = "file version size does not match the archive member"
	}
	return body, nil
}

func presentDocumentRef(raw json.RawMessage) bool {
	return len(raw) != 0 && string(raw) != "null"
}

func documentWithholding(raw json.RawMessage) (string, bool) {
	if !presentDocumentRef(raw) {
		return "", false
	}
	var withheld struct {
		Reason *string `json:"withheld"`
	}
	if _, _, err := decodeDocumentRecord(raw, &withheld, "withheld"); err != nil || withheld.Reason == nil {
		return "", false
	}
	return *withheld.Reason, true
}

func documentReasonToken(value string) bool {
	return pathSegment(value) && !strings.Contains(value, ".")
}

func documentRef(raw json.RawMessage, expected string, canonical bool) (refProjection, []depRef, string, string, bool) {
	if reason, withheld := documentWithholding(raw); withheld {
		if !documentReasonToken(reason) {
			return refProjection{}, nil, "malformed_record", "withheld reference is invalid", false
		}
		return refProjection{Entity: expected, Withheld: true, Reason: reason}, nil, "withheld_required_reference", "required reference is withheld", false
	}
	var value ref
	fields := []string{"entity", "id"}
	if !canonical {
		fields = append(fields, "withheld", "reason")
	}
	if _, _, err := decodeDocumentRecord(raw, &value, fields...); err != nil {
		return refProjection{}, nil, "malformed_record", "reference is invalid", false
	}
	return requiredRef(value, expected)
}

// JSON struct decoding matches fields case-insensitively. Document archives use exact keys.
func decodeDocumentRecord(line []byte, dest any, allowed ...string) (map[string]json.RawMessage, string, error) {
	fields, err := portabledata.ReadJSONObject(line, "document record")
	if err != nil {
		return nil, "", err
	}
	unknown := ""
	for field := range fields {
		if !slices.Contains(allowed, field) && (unknown == "" || field < unknown) {
			unknown = field
		}
	}
	if unknown != "" {
		return fields, unknown, errors.New("unknown document field")
	}
	field, err := decodeStrict(line, dest)
	return fields, field, err
}

func hasDocumentField(fields map[string]json.RawMessage, names ...string) bool {
	for _, name := range names {
		if _, ok := fields[name]; ok {
			return true
		}
	}
	return false
}

func canonicalFileFields(fields map[string]json.RawMessage) bool {
	_, matterWithheld := documentWithholding(fields["matter"])
	_, contactWithheld := documentWithholding(fields["contact"])
	return hasDocumentField(fields, "current_version", "arrived_name", "folder", "attorney_only", "shared_with_client", "library") || matterWithheld || contactWithheld
}

func canonicalVersionFields(fields map[string]json.RawMessage) bool {
	return hasDocumentField(fields, "size_bytes", "media_type", "number", "saved_at", "quarantined", "member")
}

func heldDocumentDecode(entity string, fields map[string]json.RawMessage, field string) (*decoded, error) {
	var id string
	if err := json.Unmarshal(fields["id"], &id); err != nil || !validID(id) {
		return nil, errors.New("document record ID is invalid")
	}
	if field != "" {
		return heldRow(entity, id, "unsupported_field", "record has a field that is not staged"), nil
	}
	return heldRow(entity, id, "malformed_record", "record does not match the staged fields"), nil
}

type matterBody struct {
	ID     string        `json:"id"`
	Title  string        `json:"title"`
	Client refProjection `json:"client"`
}

type partyBody struct {
	ID      string        `json:"id"`
	Matter  refProjection `json:"matter"`
	Contact refProjection `json:"contact"`
	Role    string        `json:"role"`
}

type noteBody struct {
	ID     string        `json:"id"`
	Matter refProjection `json:"matter"`
	Body   string        `json:"body"`
	Author refProjection `json:"author"`
}

type timeBody struct {
	ID          string        `json:"id"`
	Matter      refProjection `json:"matter"`
	WorkDate    string        `json:"work_date"`
	Minutes     uint32        `json:"minutes"`
	Description string        `json:"description"`
	User        refProjection `json:"user"`
}

type invoiceBody struct {
	ID       string        `json:"id"`
	Matter   refProjection `json:"matter"`
	Number   string        `json:"number"`
	IssuedOn string        `json:"issued_on"`
	Currency string        `json:"currency"`
}

type lineBody struct {
	ID          string          `json:"id"`
	Invoice     refProjection   `json:"invoice"`
	Description string          `json:"description"`
	Amount      moneyProjection `json:"amount"`
}

type paymentBody struct {
	ID            string           `json:"id"`
	Matter        refProjection    `json:"matter"`
	Contact       refProjection    `json:"contact"`
	Partial       bool             `json:"partial"`
	EffectiveDate string           `json:"effective_date,omitempty"`
	Amount        *moneyProjection `json:"amount,omitempty"`
}

type allocationBody struct {
	ID      string          `json:"id"`
	Payment refProjection   `json:"payment"`
	Invoice refProjection   `json:"invoice"`
	Amount  moneyProjection `json:"amount"`
}

type trustAccountBody struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Currency string `json:"currency"`
}

type trustEntryBody struct {
	ID            string          `json:"id"`
	Account       refProjection   `json:"account"`
	Client        refProjection   `json:"client"`
	Matter        refProjection   `json:"matter"`
	User          *refProjection  `json:"user,omitempty"`
	Amount        moneyProjection `json:"amount"`
	Kind          string          `json:"kind"`
	EffectiveDate string          `json:"effective_date"`
	ReversalOf    *refProjection  `json:"reversal_of,omitempty"`
}

type fileBody struct {
	ID          string         `json:"id"`
	Name        string         `json:"name"`
	ArrivedName string         `json:"arrived_name,omitempty"`
	Matter      *refProjection `json:"matter,omitempty"`
	Contact     *refProjection `json:"contact,omitempty"`
	Folder      *refProjection `json:"folder,omitempty"`
	Current     *refProjection `json:"current_version,omitempty"`
}

type fileVersionBody struct {
	ID          string         `json:"id"`
	File        refProjection  `json:"file"`
	SHA256      string         `json:"sha256"`
	Size        uint64         `json:"size"`
	MIME        string         `json:"mime"`
	Member      string         `json:"member,omitempty"`
	Number      *uint64        `json:"number,omitempty"`
	SavedAt     string         `json:"saved_at,omitempty"`
	SavedBy     *refProjection `json:"saved_by,omitempty"`
	Quarantined *bool          `json:"quarantined,omitempty"`
}

func accepted(entity, id string, body any, deps []depRef, partial bool) (*decoded, error) {
	encoded, err := project(body)
	if err != nil {
		return nil, err
	}
	posting, reason := classifyPosting(entity, partial)
	if deps == nil {
		deps = []depRef{}
	}
	return &decoded{entity: entity, sourceID: id, projection: encoded, deps: deps, posting: posting, postingReason: reason}, nil
}

func classifyPosting(entity string, partial bool) (string, string) {
	switch entity {
	case "trust_ledger":
		return "blocked", "ledger_append_not_in_this_slice"
	case "invoices", "invoice_lines", "payment_allocations":
		return "blocked", "domain_commit_not_in_this_slice"
	case "payments":
		if partial {
			return "blocked", "partial_payment"
		}
		return "blocked", "domain_commit_not_in_this_slice"
	default:
		return "not_applicable", ""
	}
}

func project(body any) ([]byte, error) {
	encoded, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("projection: %w", err)
	}
	return encoded, nil
}

func heldDecode(entity string, line []byte, field string, err error) (*decoded, error) {
	id := probeID(line)
	if field != "" {
		if id == "" {
			return nil, errors.New("record ID must be a nonempty string")
		}
		return heldRow(entity, id, "unsupported_field", fmt.Sprintf("field %q is not staged", field)), nil
	}
	valid := validID(id)
	if entity == "contacts" {
		valid = writerID(id)
	}
	if !valid {
		return nil, errors.New("record does not match the staged shape")
	}
	return heldRow(entity, id, "malformed_record", "record does not match the staged fields"), nil
}

func heldRow(entity, id, code, message string) *decoded {
	posting, reason := classifyPosting(entity, false)
	return &decoded{entity: entity, sourceID: id, holdCode: code, holdMessage: message, posting: posting, postingReason: reason}
}

func requiredRef(value ref, expected string) (refProjection, []depRef, string, string, bool) {
	if value.Entity != expected || !entityPattern.MatchString(value.Entity) {
		return refProjection{}, nil, "malformed_record", "reference entity is invalid", false
	}
	if value.Withheld {
		if value.ID != "" || strings.TrimSpace(value.Reason) == "" || !validText(value.Reason, false) || len(value.Reason) > 1<<7 {
			return refProjection{}, nil, "malformed_record", "withheld reference is invalid", false
		}
		return refProjection{Entity: value.Entity, Withheld: true, Reason: value.Reason}, nil, "withheld_required_reference", "required reference is withheld", false
	}
	if value.Reason != "" || !validID(value.ID) {
		return refProjection{}, nil, "malformed_record", "reference is invalid", false
	}
	proj := refProjection{Entity: value.Entity, ID: value.ID}
	return proj, []depRef{{entity: value.Entity, id: value.ID}}, "", "", true
}

func decodeStrict(line []byte, dest any) (string, error) {
	if field, err := validateWireFields(line, reflect.TypeOf(dest)); err != nil {
		return field, err
	}
	return "", json.Unmarshal(line, dest)
}

// Staged records use exact JSON tags recursively. Check the wire names before
// decoding the values, since encoding/json accepts case aliases and repeated
// object keys by default.
func validateWireFields(raw []byte, shape reflect.Type) (string, error) {
	for shape.Kind() == reflect.Pointer {
		shape = shape.Elem()
	}
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return "", nil
	}
	switch shape.Kind() {
	case reflect.Struct:
		fields, err := portabledata.ReadJSONObject(raw, "staged record")
		if err != nil {
			return "", err
		}
		for i := range shape.NumField() {
			field := shape.Field(i)
			name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
			if value, present := fields[name]; present {
				if unknown, err := validateWireFields(value, field.Type); err != nil {
					return unknown, err
				}
				delete(fields, name)
			}
		}
		var unknown string
		var hasUnknown bool
		for name := range fields {
			if !hasUnknown || name < unknown {
				unknown = name
				hasUnknown = true
			}
		}
		if hasUnknown {
			return unknown, errors.New("unknown field in staged record")
		}
	case reflect.Slice:
		if shape == reflect.TypeFor[json.RawMessage]() {
			return "", nil
		}
		var items []json.RawMessage
		if err := json.Unmarshal(raw, &items); err != nil {
			return "", err
		}
		for _, item := range items {
			if unknown, err := validateWireFields(item, shape.Elem()); err != nil {
				return unknown, err
			}
		}
	}
	return "", nil
}

func probeID(line []byte) string {
	fields, err := portabledata.ReadJSONObject(line, "staged record")
	if err != nil {
		return ""
	}
	var id string
	if err := json.Unmarshal(fields["id"], &id); err != nil {
		return ""
	}
	return id
}

// decimalBase is the fixed radix of a portable minor-unit string.
func decimalBase() int { return 1<<3 + 1<<1 }

func canonicalMoney(value money) (string, string, error) {
	if !currencyPattern.MatchString(value.Currency) || !minorPattern.MatchString(value.MinorUnits) {
		return "", "", errors.New("invalid money")
	}
	amount, ok := new(big.Int).SetString(value.MinorUnits, decimalBase())
	if !ok || amount.String() != value.MinorUnits {
		return "", "", errors.New("invalid money")
	}
	return amount.String(), value.Currency, nil
}

func validProvenance(value string) bool {
	if value == "" || len(value) > 1<<8 || strings.TrimSpace(value) != value {
		return false
	}
	return validText(value, false)
}

func validID(value string) bool {
	if value == "" || len(value) > 1<<10 || strings.TrimSpace(value) != value {
		return false
	}
	return validText(value, false)
}

func validText(value string, newlines bool) bool {
	if strings.TrimSpace(value) == "" && value != "" {
		return false
	}
	for _, r := range value {
		if r == '\n' || r == '\t' {
			if !newlines {
				return false
			}
			continue
		}
		if r < ' ' || r == '\u007f' {
			return false
		}
	}
	return true
}

func validDate(value string) bool {
	parsed, err := time.Parse("2006-01-02", value)
	return err == nil && parsed.Format("2006-01-02") == value
}

func optionalDate(value string) bool {
	return value == "" || validDate(value)
}

func validFileName(value string) bool {
	if strings.TrimSpace(value) == "" || strings.ContainsAny(value, "/\\") {
		return false
	}
	return validText(value, false)
}

func validMIME(value string) bool {
	if value == "" || len(value) > 1<<8-1 || !strings.Contains(value, "/") || strings.Contains(value, " ") {
		return false
	}
	return validText(value, false)
}

func validSHA256(value string) bool {
	if len(value) != 1<<6 || strings.ToLower(value) != value {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

func documentPath(fileID, versionID string) (string, bool) {
	if !pathSegment(fileID) || !pathSegment(versionID) {
		return "", false
	}
	return "documents/" + fileID + "/" + versionID + "/original", true
}

func pathSegment(value string) bool {
	return segmentPattern.MatchString(value) && value != "." && value != ".."
}

func zipMembers(archive io.ReaderAt, size int64, lim limits) (map[string]*zip.File, error) {
	reader, err := zip.NewReader(archive, size)
	if err != nil {
		return nil, fmt.Errorf("open portable ZIP: %w", err)
	}
	if len(reader.File) > lim.members {
		return nil, fmt.Errorf("portable import member limit exceeded")
	}
	// Check decoded size before checksum and schema verification open any members.
	const maxDecodedArchiveBytes = 256 << 20
	var decodedBytes uint64
	members := make(map[string]*zip.File, len(reader.File))
	for _, member := range reader.File {
		if member.UncompressedSize64 > maxDecodedArchiveBytes-decodedBytes {
			return nil, errors.New("portable import decoded archive limit exceeded")
		}
		decodedBytes += member.UncompressedSize64
		if members[member.Name] != nil {
			return nil, fmt.Errorf("duplicate archive member %q", member.Name)
		}
		members[member.Name] = member
	}
	return members, nil
}

func readChecksums(ctx context.Context, member *zip.File) (map[string]string, error) {
	if member == nil {
		return nil, errors.New("missing checksums")
	}
	input, err := member.Open()
	if err != nil {
		return nil, err
	}
	defer input.Close()
	lines := bufio.NewScanner(cancelReader{ctx, input})
	lines.Buffer(nil, 128<<10)
	out := map[string]string{}
	for lines.Scan() {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		hash, name, ok := strings.Cut(lines.Text(), "  ")
		if !ok || name == "" {
			return nil, errors.New("invalid checksum")
		}
		out[name] = hash
	}
	if err := lines.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func readAll(member *zip.File) ([]byte, error) {
	input, err := member.Open()
	if err != nil {
		return nil, err
	}
	defer input.Close()
	return io.ReadAll(input)
}

type cancelReader struct {
	ctx context.Context
	io.Reader
}

func (r cancelReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.Reader.Read(p)
}

func coverageLess(a, b EntityCoverage) bool {
	if rank, other := entityRank(a.Entity), entityRank(b.Entity); rank != other {
		return rank < other
	}
	return a.Entity < b.Entity
}
