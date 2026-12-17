package portablerecon

import (
	"context"
	"errors"
	"sort"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/trust"
)

var errNilContext = errors.New("portablerecon: nil context")

type bucketKey struct {
	currency string
	account  string
	client   string
	matter   string
	start    string
	end      string
}

type target struct {
	key          bucketKey
	statementID  string
	statement    domain.Cents
	statementOK  bool
	statementUse bool
	opening      domain.Cents
	openingOK    bool
	openingSet   bool
	movementID   string
	movement     domain.Cents
	movementOK   bool
	closingID    string
	closing      domain.Cents
	closingOK    bool
	local        bool
}

type row struct {
	system    string
	dataset   string
	sourceID  string
	kind      string
	amount    domain.Cents
	amountOK  bool
	currency  string
	account   string
	client    string
	matter    string
	effective string
	reverses  string
	replay    bool
	trust     bool
	stage     bool
	bucket    *target
	placed    bool
	pair      *row
	pairOK    bool
}

type report struct {
	ids map[string]map[string]struct{}
}

func (r *report) add(code, id string) {
	if r.ids == nil {
		r.ids = map[string]map[string]struct{}{}
	}
	if r.ids[code] == nil {
		r.ids[code] = map[string]struct{}{}
	}
	if id != "" {
		r.ids[code][id] = struct{}{}
	}
}

func (r *report) has(code string) bool {
	_, ok := r.ids[code]
	return ok
}

func (r *report) stage(code string, item *row) {
	if item == nil {
		r.add(code, "")
		return
	}
	r.add(code, item.sourceID)
	item.stage = true
}

// Reconcile compares staged trust effects with the statement and control totals
// in req. A cancelled context returns a cancelled result and the context error.
// Business failures are blockers on the result, not inferred repairs.
func Reconcile(ctx context.Context, req Request) (Result, error) {
	if ctx == nil {
		return Result{}, errNilContext
	}
	if req.Cancelled || ctx.Err() != nil {
		return cancelledResult(req), ctx.Err()
	}
	if overLimit(req) {
		return blockedResult(req, CodeBoundExceeded), nil
	}
	rep := &report{}
	rows := buildRows(req, rep)
	markDuplicates(rows, rep)
	targets := buildTargets(req, rep)
	placeRows(rows, targets, rep)
	resolveLinks(req, rows, rep)
	resolveOriginals(rows, rep)
	releaseBrokenPairs(rows, rep)
	global := applyGlobals(req, rep)
	buckets := compare(rows, targets, rep, global)
	return finish(req, buckets, rep, global), nil
}

func overLimit(req Request) bool {
	return len(req.Effects)+len(req.Billing) > req.Limit
}

func cancelledResult(req Request) Result {
	return Result{
		Status:   StatusCancelled,
		ImportAt: req.ImportAt,
		Buckets:  []Bucket{},
		Blockers: []Blocker{{Code: CodeCancelled, SourceIDs: []string{}}},
		Dates:    listDates(req),
	}
}

func blockedResult(req Request, code string) Result {
	return Result{
		Status:   StatusBlocked,
		ImportAt: req.ImportAt,
		Buckets:  []Bucket{},
		Blockers: []Blocker{{Code: code, SourceIDs: []string{}}},
		Dates:    listDates(req),
	}
}

func listDates(req Request) []Dated {
	out := make([]Dated, 0)
	for _, e := range req.Effects {
		out = append(out, Dated{Stream: StreamTrust, SourceID: e.SourceID, EffectiveOn: e.EffectiveOn, ImportAt: req.ImportAt})
	}
	for _, e := range req.Billing {
		out = append(out, Dated{Stream: StreamBilling, SourceID: e.SourceID, EffectiveOn: e.EffectiveOn, ImportAt: req.ImportAt})
	}
	sortDates(out)
	return out
}

func buildRows(req Request, rep *report) []*row {
	rows := make([]*row, 0)
	for _, e := range req.Effects {
		item := &row{
			system: e.SourceSystem, dataset: e.Dataset, sourceID: e.SourceID, kind: e.Kind,
			currency: e.Currency, account: e.AccountID, client: e.ClientID, matter: e.MatterID,
			effective: e.EffectiveOn, reverses: e.ReversesSourceID, replay: e.Replay, trust: true,
		}
		prepare(item, e.AmountMinor, true, rep)
		rows = append(rows, item)
	}
	for _, e := range req.Billing {
		item := &row{
			system: e.SourceSystem, dataset: e.Dataset, sourceID: e.SourceID, kind: e.Kind,
			currency: e.Currency, account: e.AccountID, client: e.ClientID, matter: e.MatterID,
			effective: e.EffectiveOn, replay: e.Replay, trust: false,
		}
		prepare(item, e.AmountMinor, false, rep)
		rows = append(rows, item)
	}
	return rows
}

func prepare(item *row, raw string, trustRow bool, rep *report) {
	if blank(item.system) || blank(item.dataset) || padded(item.system) || padded(item.dataset) {
		rep.stage(CodeMissingProvenance, item)
	}
	if blank(item.sourceID) {
		rep.stage(CodeMissingSourceID, item)
	} else if padded(item.sourceID) {
		rep.stage(CodeInvalidSourceID, item)
	}
	if item.replay {
		rep.stage(CodeReplay, item)
	}
	if padded(item.account) || padded(item.client) || padded(item.matter) {
		rep.stage(CodeInvalidSourceID, item)
	}
	if blank(item.account) || blank(item.client) || blank(item.matter) {
		rep.stage(CodeMissingRelationship, item)
	}
	if blank(item.currency) {
		rep.stage(CodeMissingCurrency, item)
	} else if !canonicalCurrency(item.currency) {
		rep.stage(CodeInvalidCurrency, item)
	}
	if !canonicalDate(item.effective) {
		rep.stage(CodeDateMismatch, item)
	}
	amount, err := parseMinor(raw)
	if err != nil {
		if errors.Is(err, domain.ErrOverflow) {
			rep.stage(CodeOverflow, item)
		} else {
			rep.stage(CodeInvalidAmount, item)
		}
	} else {
		item.amount = amount
		item.amountOK = true
	}
	if !trustRow {
		if blank(item.kind) {
			rep.stage(CodeUnknownKind, item)
		}
		return
	}
	if !knownTrustKind(item.kind) {
		rep.stage(CodeUnknownKind, item)
		return
	}
	if item.amountOK && !kindSignOK(item.kind, item.amount) {
		rep.stage(CodeSignMismatch, item)
	}
	if item.kind != trust.TypeRefund && item.kind != trust.TypeReversal && item.reverses != "" {
		rep.stage(CodeConflictingLink, item)
	}
}

func markDuplicates(rows []*row, rep *report) {
	type ident struct {
		system string
		set    string
		id     string
		trust  bool
	}
	counts := map[ident]int{}
	for _, item := range rows {
		if item.sourceID == "" || padded(item.sourceID) {
			continue
		}
		counts[ident{item.system, item.dataset, item.sourceID, item.trust}]++
	}
	for _, item := range rows {
		if item.sourceID == "" || padded(item.sourceID) {
			continue
		}
		if counts[ident{item.system, item.dataset, item.sourceID, item.trust}] > oneCount {
			rep.stage(CodeDuplicate, item)
		}
	}
}

func buildTargets(req Request, rep *report) []*target {
	found := map[bucketKey]*target{}
	order := make([]*target, 0)
	ensure := func(key bucketKey) *target {
		if existing, ok := found[key]; ok {
			return existing
		}
		created := &target{key: key}
		found[key] = created
		order = append(order, created)
		return created
	}
	var noTargets int
	if len(req.Statements)+len(req.Controls) == noTargets {
		rep.add(CodeMissingControl, "")
	}
	for _, stmt := range req.Statements {
		addStatement(stmt, ensure, rep)
	}
	for _, ctrl := range req.Controls {
		addControl(ctrl, ensure, rep)
	}
	return order
}

func addStatement(stmt Statement, ensure func(bucketKey) *target, rep *report) {
	key, ok := bucketOf(stmt.Currency, stmt.AccountID, stmt.ClientID, stmt.MatterID, stmt.PeriodStart, stmt.PeriodEnd, stmt.SourceID, rep)
	if !ok {
		return
	}
	item := ensure(key)
	if item.statementID != "" {
		item.local = true
		rep.add(CodeConflictingLink, stmt.SourceID)
		rep.add(CodeConflictingLink, item.statementID)
		item.statementUse = false
		return
	}
	item.statementID = stmt.SourceID
	if !canonicalDate(stmt.StatementOn) || stmt.StatementOn != stmt.PeriodEnd {
		item.local = true
		rep.add(CodeDateMismatch, stmt.SourceID)
	} else {
		item.statementUse = true
	}
	amount, good := mustAmount(stmt.BalanceMinor, stmt.SourceID, rep)
	item.statement = amount
	item.statementOK = good
	if !good {
		item.local = true
		item.statementUse = false
	}
	applyOpening(stmt.OpeningMinor, stmt.SourceID, item, rep, true)
}

func addControl(ctrl Control, ensure func(bucketKey) *target, rep *report) {
	key, ok := bucketOf(ctrl.Currency, ctrl.AccountID, ctrl.ClientID, ctrl.MatterID, ctrl.PeriodStart, ctrl.PeriodEnd, ctrl.SourceID, rep)
	if !ok {
		return
	}
	item := ensure(key)
	amount, good := mustAmount(ctrl.AmountMinor, ctrl.SourceID, rep)
	switch ctrl.Kind {
	case ControlMovement:
		if ctrl.OpeningMinor != "" {
			item.local = true
			rep.add(CodeInvalidControl, ctrl.SourceID)
			return
		}
		if item.movementID != "" {
			item.local = true
			rep.add(CodeConflictingLink, ctrl.SourceID)
			rep.add(CodeConflictingLink, item.movementID)
			item.movementOK = false
			return
		}
		item.movementID = ctrl.SourceID
		item.movement = amount
		item.movementOK = good
		if !good {
			item.local = true
		}
	case ControlClosing:
		if item.closingID != "" {
			item.local = true
			rep.add(CodeConflictingLink, ctrl.SourceID)
			rep.add(CodeConflictingLink, item.closingID)
			item.closingOK = false
			return
		}
		item.closingID = ctrl.SourceID
		item.closing = amount
		item.closingOK = good
		if !good {
			item.local = true
		}
		applyOpening(ctrl.OpeningMinor, ctrl.SourceID, item, rep, true)
	default:
		item.local = true
		rep.add(CodeInvalidControl, ctrl.SourceID)
	}
}

func bucketOf(currency, account, client, matter, start, end, sourceID string, rep *report) (bucketKey, bool) {
	bad := false
	if padded(sourceID) || padded(account) || padded(client) || padded(matter) {
		rep.add(CodeInvalidSourceID, sourceID)
		bad = true
	}
	if blank(sourceID) {
		rep.add(CodeMissingSourceID, sourceID)
		bad = true
	}
	if blank(account) || blank(client) || blank(matter) {
		rep.add(CodeMissingRelationship, sourceID)
		bad = true
	}
	if blank(currency) {
		rep.add(CodeMissingCurrency, sourceID)
		bad = true
	} else if !canonicalCurrency(currency) {
		rep.add(CodeInvalidCurrency, sourceID)
		bad = true
	}
	if !canonicalDate(start) || !canonicalDate(end) || start > end {
		rep.add(CodeDateMismatch, sourceID)
		bad = true
	}
	if bad {
		return bucketKey{}, false
	}
	return bucketKey{currency: currency, account: account, client: client, matter: matter, start: start, end: end}, true
}

func mustAmount(raw, sourceID string, rep *report) (domain.Cents, bool) {
	amount, err := parseMinor(raw)
	if err == nil {
		return amount, true
	}
	if errors.Is(err, domain.ErrOverflow) {
		rep.add(CodeOverflow, sourceID)
	} else {
		rep.add(CodeInvalidAmount, sourceID)
	}
	return 0, false
}

// applyOpening records an opening balance only when the input contains one.
// An empty field is not read as zero.
func applyOpening(raw, sourceID string, item *target, rep *report, required bool) {
	if raw == "" {
		if required {
			item.local = true
			rep.add(CodeMissingOpening, sourceID)
		}
		return
	}
	amount, good := mustAmount(raw, sourceID, rep)
	if !good {
		item.local = true
		return
	}
	if item.openingSet && item.opening != amount {
		item.local = true
		rep.add(CodeConflictingLink, sourceID)
		item.openingOK = false
		return
	}
	item.opening = amount
	item.openingOK = true
	item.openingSet = true
}

func placeRows(rows []*row, targets []*target, rep *report) {
	for _, item := range rows {
		if !canonicalCurrency(item.currency) || blank(item.account) || blank(item.client) || blank(item.matter) || !canonicalDate(item.effective) {
			continue
		}
		var party, dated, full []*target
		for _, itemTarget := range targets {
			if itemTarget.key.account != item.account || itemTarget.key.client != item.client || itemTarget.key.matter != item.matter {
				continue
			}
			party = append(party, itemTarget)
			if itemTarget.key.currency != item.currency {
				continue
			}
			dated = append(dated, itemTarget)
			if item.effective >= itemTarget.key.start && item.effective <= itemTarget.key.end {
				full = append(full, itemTarget)
			}
		}
		chosen, ok := onlyTarget(full)
		switch {
		case ok:
			item.bucket = chosen
			item.placed = true
		case len(full) > oneCount:
			rep.stage(CodeConflictingLink, item)
		case len(dated) > 0:
			rep.stage(CodeDateMismatch, item)
		case len(party) > 0:
			rep.stage(CodeCurrencyMismatch, item)
		default:
			rep.stage(CodeUnmatchedEffect, item)
		}
	}
}

func onlyTarget(targets []*target) (*target, bool) {
	var n int
	var chosen *target
	for _, item := range targets {
		n++
		chosen = item
	}
	if n == oneCount {
		return chosen, true
	}
	return nil, false
}

func resolveLinks(req Request, rows []*row, rep *report) {
	byTrust := map[string][]*row{}
	byBill := map[string][]*row{}
	for _, item := range rows {
		if item.sourceID == "" {
			continue
		}
		if item.trust {
			byTrust[item.sourceID] = append(byTrust[item.sourceID], item)
		} else {
			byBill[item.sourceID] = append(byBill[item.sourceID], item)
		}
	}
	linksByTrust := map[string][]Link{}
	linkedBill := map[string]bool{}
	for _, link := range req.Links {
		if blank(link.TrustSourceID) || blank(link.BillingSourceID) || padded(link.TrustSourceID) || padded(link.BillingSourceID) {
			rep.add(CodeMissingSourceLink, link.TrustSourceID)
			rep.add(CodeMissingSourceLink, link.BillingSourceID)
			continue
		}
		linksByTrust[link.TrustSourceID] = append(linksByTrust[link.TrustSourceID], link)
		linkedBill[link.BillingSourceID] = true
	}
	for id, links := range linksByTrust {
		trustRows := byTrust[id]
		trustItem, trustOK := onlyRow(trustRows)
		link, linkOK := onlyLink(links)
		if !trustOK || !linkOK {
			for _, item := range trustRows {
				rep.stage(CodeConflictingLink, item)
			}
			for _, candidate := range links {
				for _, bill := range byBill[candidate.BillingSourceID] {
					rep.stage(CodeConflictingLink, bill)
				}
				if len(byBill[candidate.BillingSourceID]) == 0 {
					rep.add(CodeMissingSourceLink, candidate.BillingSourceID)
				}
			}
			continue
		}
		bills := byBill[link.BillingSourceID]
		bill, billOK := onlyRow(bills)
		if !billOK {
			rep.stage(CodeMissingSourceLink, trustItem)
			if len(bills) > oneCount {
				for _, item := range bills {
					rep.stage(CodeConflictingLink, item)
				}
			} else {
				rep.add(CodeMissingSourceLink, link.BillingSourceID)
			}
			continue
		}
		if billingLinkCount(req.Links, bill.sourceID) != oneCount {
			rep.stage(CodeConflictingLink, trustItem)
			rep.stage(CodeConflictingLink, bill)
			continue
		}
		applyProof(trustItem, bill, link.Proof, rep)
	}
	for _, item := range rows {
		if item.trust || item.sourceID == "" {
			continue
		}
		if !linkedBill[item.sourceID] {
			rep.stage(CodeMissingSourceLink, item)
		}
	}
}

func applyProof(trustItem, bill *row, proof string, rep *report) {
	switch proof {
	case ProofVerified:
		if !sameEconomics(trustItem, bill) {
			rep.stage(CodeConflictingLink, trustItem)
			rep.stage(CodeConflictingLink, bill)
			return
		}
		if trustItem.stage || bill.stage {
			rep.stage(CodeUnverifiedLinkage, trustItem)
			rep.stage(CodeUnverifiedLinkage, bill)
			return
		}
		trustItem.pair = bill
		trustItem.pairOK = true
	case ProofUnverified, "":
		rep.stage(CodeUnverifiedLinkage, trustItem)
		rep.stage(CodeUnverifiedLinkage, bill)
	default:
		rep.stage(CodeConflictingLink, trustItem)
		rep.stage(CodeConflictingLink, bill)
	}
}

func sameEconomics(trustItem, bill *row) bool {
	return trustItem.amountOK && bill.amountOK &&
		trustItem.amount == bill.amount &&
		trustItem.currency == bill.currency &&
		trustItem.account == bill.account &&
		trustItem.client == bill.client &&
		trustItem.matter == bill.matter &&
		trustItem.effective == bill.effective
}

func resolveOriginals(rows []*row, rep *report) {
	byID := map[string][]*row{}
	for _, item := range rows {
		if item.trust && item.sourceID != "" {
			byID[item.sourceID] = append(byID[item.sourceID], item)
		}
	}
	var needs []*row
	for _, item := range rows {
		if !item.trust {
			continue
		}
		if item.kind != trust.TypeRefund && item.kind != trust.TypeReversal {
			continue
		}
		needs = append(needs, item)
	}
	sort.Slice(needs, func(i, j int) bool { return needs[i].sourceID < needs[j].sourceID })
	remaining := map[string]domain.Cents{}
	for _, item := range needs {
		original, ok := verifiedOriginal(item, byID)
		if !ok || original == item {
			rep.stage(CodeUnverifiedOriginal, item)
			continue
		}
		if item.kind == trust.TypeReversal {
			if original.kind == trust.TypeReversal || !original.amountOK || !item.amountOK {
				rep.stage(CodeUnverifiedOriginal, item)
				continue
			}
			opposite, err := negate(original.amount)
			if err != nil {
				rep.stage(CodeOverflow, item)
				continue
			}
			if item.amount != opposite {
				rep.stage(CodeAmountConflict, item)
			}
			continue
		}
		if !original.amountOK || !item.amountOK || !credit(original.amount) || credit(item.amount) {
			rep.stage(CodeUnverifiedOriginal, item)
			continue
		}
		origMag, err := magnitude(original.amount)
		if err != nil {
			rep.stage(CodeOverflow, item)
			continue
		}
		refundMag, err := magnitude(item.amount)
		if err != nil {
			rep.stage(CodeOverflow, item)
			continue
		}
		left, seen := remaining[original.sourceID]
		if !seen {
			left = origMag
		}
		next, err := left.Sub(refundMag)
		var zero domain.Cents
		if err != nil || next < zero {
			rep.stage(CodeAmountConflict, item)
			continue
		}
		remaining[original.sourceID] = next
	}
}

func verifiedOriginal(item *row, byID map[string][]*row) (*row, bool) {
	if item.reverses == "" || item.reverses == item.sourceID {
		return nil, false
	}
	chosen, ok := onlyRow(byID[item.reverses])
	if !ok || chosen.replay || !chosen.amountOK {
		return nil, false
	}
	if chosen.currency != item.currency || chosen.account != item.account || chosen.client != item.client || chosen.matter != item.matter {
		return nil, false
	}
	return chosen, true
}

func releaseBrokenPairs(rows []*row, rep *report) {
	for _, item := range rows {
		if !item.pairOK || item.pair == nil {
			continue
		}
		if item.stage || item.pair.stage {
			rep.stage(CodeUnverifiedLinkage, item)
			rep.stage(CodeUnverifiedLinkage, item.pair)
			item.pairOK = false
		}
	}
}

func applyGlobals(req Request, rep *report) bool {
	global := false
	if req.ImportAt.IsZero() {
		rep.add(CodeMissingImportTime, "")
		global = true
	}
	switch req.Completeness {
	case CompletenessComplete:
	case CompletenessPartial:
		rep.add(CodePartialCompleteness, "")
		global = true
	default:
		rep.add(CodeUnknownCompleteness, "")
		global = true
	}
	return global
}

func compare(rows []*row, targets []*target, rep *report, global bool) []Bucket {
	out := make([]Bucket, 0)
	for _, item := range targets {
		for _, effect := range rows {
			if effect.placed && effect.bucket == item && effect.stage {
				item.local = true
			}
		}
		counted, countedOK, countedIDs := sumCounted(rows, item, rep)
		bucket := Bucket{
			Currency:          item.key.currency,
			AccountID:         item.key.account,
			ClientID:          item.key.client,
			MatterID:          item.key.matter,
			PeriodStart:       item.key.start,
			PeriodEnd:         item.key.end,
			CountedTrustIDs:   countedIDs,
			StagedTrustIDs:    idsFor(rows, item, true, true),
			StagedBillingIDs:  idsFor(rows, item, false, true),
			PairedBillingIDs:  pairedIDs(rows, item),
			StatementID:       item.statementID,
			MovementControlID: item.movementID,
			ClosingControlID:  item.closingID,
		}
		if countedOK {
			bucket.CountedMinor = formatMinor(counted)
		}
		if item.openingSet && item.openingOK {
			bucket.OpeningMinor = formatMinor(item.opening)
		}
		matched := countedOK && !item.local
		if item.movementOK && item.movementID != "" {
			bucket.MovementMinor = formatMinor(item.movement)
			if countedOK {
				diff, err := counted.Sub(item.movement)
				if err != nil {
					rep.add(CodeOverflow, item.movementID)
					item.local = true
					matched = false
				} else if !zeroCents(diff) {
					bucket.MovementDifferenceMinor = formatMinor(diff)
					rep.add(CodeBalanceMismatch, item.movementID)
					item.local = true
					matched = false
				}
			}
		}
		if item.statementUse && item.statementOK {
			bucket.StatementMinor = formatMinor(item.statement)
			if countedOK && item.openingSet && item.openingOK {
				if diff, ok := balanceDiff(item.opening, counted, item.statement, item.statementID, rep); ok {
					if !zeroCents(diff) {
						bucket.StatementDifferenceMinor = formatMinor(diff)
						rep.add(CodeBalanceMismatch, item.statementID)
						item.local = true
						matched = false
					}
				} else {
					item.local = true
					matched = false
				}
			} else if !item.openingSet || !item.openingOK {
				matched = false
			}
		}
		if item.closingOK && item.closingID != "" {
			bucket.ClosingMinor = formatMinor(item.closing)
			if countedOK && item.openingSet && item.openingOK {
				if diff, ok := balanceDiff(item.opening, counted, item.closing, item.closingID, rep); ok {
					if !zeroCents(diff) {
						bucket.ClosingDifferenceMinor = formatMinor(diff)
						rep.add(CodeBalanceMismatch, item.closingID)
						item.local = true
						matched = false
					}
				} else {
					item.local = true
					matched = false
				}
			} else {
				matched = false
			}
		}
		if item.movementID == "" && !item.statementUse && item.closingID == "" {
			rep.add(CodeMissingControl, firstID(item))
			item.local = true
			matched = false
		}
		bucket.Reconciled = matched && !item.local && !global
		out = append(out, bucket)
	}
	sort.Slice(out, func(i, j int) bool { return bucketLess(out[i], out[j]) })
	return out
}

func balanceDiff(opening, counted, target domain.Cents, sourceID string, rep *report) (domain.Cents, bool) {
	expected, err := opening.Add(counted)
	if err != nil {
		rep.add(CodeOverflow, sourceID)
		return 0, false
	}
	diff, err := expected.Sub(target)
	if err != nil {
		rep.add(CodeOverflow, sourceID)
		return 0, false
	}
	return diff, true
}

func countable(effect *row, item *target) bool {
	return effect.trust && effect.placed && effect.bucket == item && !effect.stage && effect.amountOK
}

func sumCounted(rows []*row, item *target, rep *report) (domain.Cents, bool, []string) {
	var total domain.Cents
	ok := true
	ids := make([]string, 0)
	ordered := make([]*row, 0)
	for _, effect := range rows {
		if countable(effect, item) {
			ordered = append(ordered, effect)
		}
	}
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].sourceID < ordered[j].sourceID })
	for _, effect := range ordered {
		next, err := total.Add(effect.amount)
		if err != nil {
			rep.add(CodeOverflow, effect.sourceID)
			ok = false
			break
		}
		total = next
		ids = append(ids, effect.sourceID)
	}
	return total, ok, ids
}

func idsFor(rows []*row, item *target, trustRow, staged bool) []string {
	seen := map[string]struct{}{}
	for _, effect := range rows {
		if effect.placed && effect.bucket == item && effect.trust == trustRow && effect.stage == staged && effect.sourceID != "" {
			seen[effect.sourceID] = struct{}{}
		}
	}
	return sortedSet(seen)
}

func pairedIDs(rows []*row, item *target) []string {
	seen := map[string]struct{}{}
	for _, effect := range rows {
		if effect.trust && effect.placed && effect.bucket == item && effect.pairOK && effect.pair != nil && effect.pair.sourceID != "" {
			seen[effect.pair.sourceID] = struct{}{}
		}
	}
	return sortedSet(seen)
}

func firstID(item *target) string {
	if item.statementID != "" {
		return item.statementID
	}
	if item.movementID != "" {
		return item.movementID
	}
	return item.closingID
}

func zeroCents(c domain.Cents) bool {
	var zero domain.Cents
	return c == zero
}

func finish(req Request, buckets []Bucket, rep *report, global bool) Result {
	blockers := rep.list()
	status := StatusBlocked
	if !global && noBlockers(blockers) && hasBucket(buckets) && allReconciled(buckets) {
		status = StatusReconciled
	}
	if global {
		for i := range buckets {
			buckets[i].Reconciled = false
		}
	}
	return Result{
		Status:   status,
		ImportAt: req.ImportAt,
		Buckets:  buckets,
		Blockers: blockers,
		Dates:    listDates(req),
	}
}

func (r *report) list() []Blocker {
	if len(r.ids) == 0 {
		return []Blocker{}
	}
	codes := make([]string, 0, len(r.ids))
	for code := range r.ids {
		codes = append(codes, code)
	}
	sort.Strings(codes)
	out := make([]Blocker, 0, len(codes))
	for _, code := range codes {
		out = append(out, Blocker{Code: code, SourceIDs: sortedSet(r.ids[code])})
	}
	return out
}

func sortedSet(ids map[string]struct{}) []string {
	out := make([]string, 0, len(ids))
	for id := range ids {
		out = append(out, id)
	}
	sort.Strings(out)
	if out == nil {
		return []string{}
	}
	return out
}

func noBlockers(blockers []Blocker) bool {
	var zero int
	return len(blockers) == zero
}

func hasBucket(buckets []Bucket) bool {
	var zero int
	return len(buckets) > zero
}

func allReconciled(buckets []Bucket) bool {
	for _, bucket := range buckets {
		if !bucket.Reconciled {
			return false
		}
	}
	return true
}

func bucketLess(a, b Bucket) bool {
	if a.Currency != b.Currency {
		return a.Currency < b.Currency
	}
	if a.AccountID != b.AccountID {
		return a.AccountID < b.AccountID
	}
	if a.ClientID != b.ClientID {
		return a.ClientID < b.ClientID
	}
	if a.MatterID != b.MatterID {
		return a.MatterID < b.MatterID
	}
	if a.PeriodStart != b.PeriodStart {
		return a.PeriodStart < b.PeriodStart
	}
	return a.PeriodEnd < b.PeriodEnd
}

func sortDates(dates []Dated) {
	sort.Slice(dates, func(i, j int) bool {
		if dates[i].Stream != dates[j].Stream {
			return dates[i].Stream < dates[j].Stream
		}
		if dates[i].SourceID != dates[j].SourceID {
			return dates[i].SourceID < dates[j].SourceID
		}
		return dates[i].EffectiveOn < dates[j].EffectiveOn
	})
}

func onlyRow(rows []*row) (*row, bool) {
	var n int
	var chosen *row
	for _, item := range rows {
		n++
		chosen = item
	}
	if n == oneCount {
		return chosen, true
	}
	return nil, false
}

func onlyLink(links []Link) (Link, bool) {
	var n int
	var chosen Link
	for _, item := range links {
		n++
		chosen = item
	}
	if n == oneCount {
		return chosen, true
	}
	return Link{}, false
}

func billingLinkCount(links []Link, billingID string) int {
	var n int
	for _, link := range links {
		if link.BillingSourceID == billingID {
			n++
		}
	}
	return n
}
