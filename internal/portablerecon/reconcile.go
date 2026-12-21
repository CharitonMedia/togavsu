package portablerecon

import (
	"context"
	"errors"
	"sort"
	"time"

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
	openingIDs   []string
	movementID   string
	movement     domain.Cents
	movementOK   bool
	closingID    string
	closing      domain.Cents
	closingOK    bool
	local        bool
}

type row struct {
	system          string
	dataset         string
	sourceID        string
	kind            string
	amount          domain.Cents
	amountOK        bool
	currency        string
	account         string
	client          string
	matter          string
	effective       string
	reversesSystem  string
	reversesDataset string
	reverses        string
	replay          bool
	trust           bool
	stage           bool
	bucket          *target
	placed          bool
	pair            *row
	pairOK          bool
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
	if halted(ctx, req) {
		return cancelledResult(req), ctx.Err()
	}
	if overLimit(req) {
		return boundResult(req), nil
	}
	rep := &report{}
	rows := buildRows(req, rep)
	if halted(ctx, req) {
		return cancelledResult(req), ctx.Err()
	}
	markDuplicates(rows, rep)
	targets := buildTargets(req, rep)
	if halted(ctx, req) {
		return cancelledResult(req), ctx.Err()
	}
	placeRows(rows, targets, rep)
	resolveLinks(req, rows, rep)
	if halted(ctx, req) {
		return cancelledResult(req), ctx.Err()
	}
	originals, err := resolveOriginals(ctx, rows, rep)
	if err != nil {
		return cancelledResult(req), err
	}
	if err := closeStaged(ctx, rows, originals, rep); err != nil {
		return cancelledResult(req), err
	}
	if halted(ctx, req) {
		return cancelledResult(req), ctx.Err()
	}
	global := applyGlobals(req, rep)
	buckets := compare(rows, targets, rep, global)
	if halted(ctx, req) {
		return cancelledResult(req), ctx.Err()
	}
	return finish(req, buckets, rep, global), nil
}

func halted(ctx context.Context, req Request) bool {
	return req.Cancelled || ctx.Err() != nil
}

func overLimit(req Request) bool {
	return len(req.Effects)+len(req.Billing)+len(req.Statements)+len(req.Controls)+len(req.Links) > req.Limit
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

func boundResult(req Request) Result {
	return Result{
		Status:   StatusBlocked,
		ImportAt: req.ImportAt,
		Buckets:  []Bucket{},
		Blockers: []Blocker{{Code: CodeBoundExceeded, SourceIDs: []string{}}},
		Dates:    []Dated{},
	}
}

func listDates(req Request) []Dated {
	if overLimit(req) {
		return []Dated{}
	}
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
			effective: e.EffectiveOn, reversesSystem: e.ReversesSourceSystem, reversesDataset: e.ReversesDataset,
			reverses: e.ReversesSourceID, replay: e.Replay, trust: true,
		}
		prepare(item, e.AmountMinor, true, rep)
		rows = append(rows, item)
	}
	for _, e := range req.Billing {
		item := &row{
			system: e.SourceSystem, dataset: e.Dataset, sourceID: e.SourceID, kind: e.Kind,
			currency: e.Currency, account: e.AccountID, client: e.ClientID, matter: e.MatterID,
			effective: e.EffectiveOn, reversesSystem: e.ReversesSourceSystem, reversesDataset: e.ReversesDataset,
			reverses: e.ReversesSourceID, replay: e.Replay, trust: false,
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
		if billingTrustKind(item.kind) == "" {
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
	item.openingIDs = append(item.openingIDs, sourceID)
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
		if trustItem.stage {
			rep.stage(CodeUnverifiedLinkage, trustItem)
			rep.stage(CodeUnverifiedLinkage, bill)
			return
		}
		// Keep the pair so a billing row that is already staged can be applied
		// before settlement, without dropping the original-reference graph.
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
		trustItem.kind == billingTrustKind(bill.kind) &&
		trustItem.reversesSystem == bill.reversesSystem &&
		trustItem.reversesDataset == bill.reversesDataset &&
		trustItem.reverses == bill.reverses &&
		trustItem.amount == bill.amount &&
		trustItem.currency == bill.currency &&
		trustItem.account == bill.account &&
		trustItem.client == bill.client &&
		trustItem.matter == bill.matter &&
		trustItem.effective == bill.effective
}

type provKey struct {
	system  string
	dataset string
	id      string
}

func (item *row) identity() provKey {
	return provKey{system: item.system, dataset: item.dataset, id: item.sourceID}
}

func namedProvenance(system, dataset, id string) bool {
	if blank(system) || blank(dataset) || blank(id) {
		return false
	}
	return !padded(system) && !padded(dataset) && !padded(id)
}

func resolveOriginals(ctx context.Context, rows []*row, rep *report) (map[*row]*row, error) {
	byKey := map[provKey][]*row{}
	for _, item := range rows {
		if item.trust && namedProvenance(item.system, item.dataset, item.sourceID) {
			byKey[item.identity()] = append(byKey[item.identity()], item)
		}
	}
	link := map[*row]*row{}
	for _, item := range rows {
		if !item.trust || (item.kind != trust.TypeRefund && item.kind != trust.TypeReversal) {
			continue
		}
		original, ok := verifiedOriginal(item, byKey, rep)
		if !ok {
			rep.stage(CodeUnverifiedOriginal, item)
			continue
		}
		link[item] = original
	}
	if err := rejectCycles(ctx, link, rep); err != nil {
		return nil, err
	}
	// A billing pair that is already staged must leave settlement. The original
	// reference stays in the graph so later propagation can still reach dependents.
	stageKnownPairFailures(rows, rep)
	groups := map[provKey][]*row{}
	var order []provKey
	seen := map[provKey]bool{}
	for item, original := range link {
		if item.stage {
			continue
		}
		key := original.identity()
		if !seen[key] {
			seen[key] = true
			order = append(order, key)
		}
		groups[key] = append(groups[key], item)
	}
	sort.Slice(order, func(i, j int) bool {
		if order[i].system != order[j].system {
			return order[i].system < order[j].system
		}
		if order[i].dataset != order[j].dataset {
			return order[i].dataset < order[j].dataset
		}
		return order[i].id < order[j].id
	})
	for _, key := range order {
		original, ok := onlyRow(byKey[key])
		if !ok || original.stage {
			for _, item := range groups[key] {
				rep.stage(CodeUnverifiedOriginal, item)
			}
			continue
		}
		deps := groups[key]
		sort.Slice(deps, func(i, j int) bool { return deps[i].sourceID < deps[j].sourceID })
		settleGroup(original, deps, rep)
	}
	return link, nil
}

// rejectCycles stages every refund or reversal that reaches itself through
// original references. Each effect is walked once. A pair cannot verify each other.
func rejectCycles(ctx context.Context, link map[*row]*row, rep *report) error {
	done := map[*row]bool{}
	nodes := make([]*row, 0, len(link))
	for item := range link {
		nodes = append(nodes, item)
	}
	sort.Slice(nodes, func(i, j int) bool { return nodes[i].sourceID < nodes[j].sourceID })
	for _, start := range nodes {
		if done[start] {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		visiting := map[*row]bool{}
		var path []*row
		cur := start
		for cur != nil && !done[cur] {
			if err := ctx.Err(); err != nil {
				return err
			}
			if visiting[cur] {
				inCycle := false
				for _, item := range path {
					if item == cur {
						inCycle = true
					}
					if !inCycle {
						continue
					}
					rep.stage(CodeUnverifiedOriginal, item)
					delete(link, item)
				}
				break
			}
			visiting[cur] = true
			path = append(path, cur)
			cur = link[cur]
		}
		for _, item := range path {
			done[item] = true
		}
	}
	return nil
}

// propagateStagedOriginals stages dependents of an original blocked by
// settlement or by the later link check, then walks those dependents once.
func propagateStagedOriginals(ctx context.Context, link map[*row]*row, rep *report) error {
	dependents := map[*row][]*row{}
	for item, original := range link {
		if original == nil {
			continue
		}
		dependents[original] = append(dependents[original], item)
	}
	for _, deps := range dependents {
		sort.Slice(deps, func(i, j int) bool { return deps[i].sourceID < deps[j].sourceID })
	}
	var queue []*row
	for original := range dependents {
		if original.stage {
			queue = append(queue, original)
		}
	}
	sort.Slice(queue, func(i, j int) bool { return queue[i].sourceID < queue[j].sourceID })
	queued := map[*row]bool{}
	for _, item := range queue {
		queued[item] = true
	}
	var index int
	for index < len(queue) {
		if err := ctx.Err(); err != nil {
			return err
		}
		cur := queue[index]
		index++
		if !cur.stage {
			continue
		}
		for _, dep := range dependents[cur] {
			if !dep.stage {
				rep.stage(CodeUnverifiedOriginal, dep)
			}
			if queued[dep] {
				continue
			}
			queued[dep] = true
			queue = append(queue, dep)
		}
	}
	return nil
}

// verifiedOriginal accepts one unstaged original in the named source system
// and dataset. A bare source ID is not a reference. The original's own
// provenance is never copied from the dependent effect.
func verifiedOriginal(item *row, byKey map[provKey][]*row, rep *report) (*row, bool) {
	if !namedProvenance(item.reversesSystem, item.reversesDataset, item.reverses) {
		return nil, false
	}
	key := provKey{system: item.reversesSystem, dataset: item.reversesDataset, id: item.reverses}
	if key == item.identity() {
		return nil, false
	}
	chosen, ok := onlyRow(byKey[key])
	if !ok || chosen.replay || chosen.stage || item.stage || !chosen.amountOK || !item.amountOK {
		return nil, false
	}
	if chosen.currency != item.currency || chosen.account != item.account || chosen.client != item.client || chosen.matter != item.matter {
		return nil, false
	}
	if !chronologyOK(chosen.effective, item.effective) {
		rep.stage(CodeDateMismatch, item)
		return nil, false
	}
	return chosen, true
}

func chronologyOK(original, dependent string) bool {
	if !canonicalDate(original) || !canonicalDate(dependent) {
		return false
	}
	return dependent >= original
}

// settleGroup accepts every shape-valid refund and reversal of one original,
// or blocks all of them. It does not keep a subset chosen by source ID order.
func settleGroup(original *row, deps []*row, rep *report) {
	var refunds []*row
	var reversals []*row
	for _, item := range deps {
		if item.stage {
			continue
		}
		if item.kind == trust.TypeReversal {
			if original.kind == trust.TypeReversal {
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
				continue
			}
			reversals = append(reversals, item)
			continue
		}
		if !credit(original.amount) || credit(item.amount) {
			rep.stage(CodeUnverifiedOriginal, item)
			continue
		}
		refunds = append(refunds, item)
	}
	reversalCount := rowCount(reversals)
	refundCount := rowCount(refunds)
	var none int
	if reversalCount > oneCount || (reversalCount == oneCount && refundCount != none) {
		stageAll(rep, CodeAmountConflict, reversals)
		stageAll(rep, CodeAmountConflict, refunds)
		return
	}
	if reversalCount == oneCount || refundCount == none {
		return
	}
	var total domain.Cents
	for _, item := range refunds {
		mag, err := magnitude(item.amount)
		if err != nil {
			stageAll(rep, CodeOverflow, refunds)
			return
		}
		next, err := total.Add(mag)
		if err != nil {
			stageAll(rep, CodeOverflow, refunds)
			return
		}
		total = next
	}
	origMag, err := magnitude(original.amount)
	if err != nil {
		stageAll(rep, CodeOverflow, refunds)
		return
	}
	left, err := origMag.Sub(total)
	var zero domain.Cents
	if err != nil || left < zero {
		stageAll(rep, CodeAmountConflict, refunds)
	}
}

func rowCount(rows []*row) int {
	var n int
	for range rows {
		n++
	}
	return n
}

func stageAll(rep *report, code string, rows []*row) {
	for _, item := range rows {
		rep.stage(code, item)
	}
}

func stageKnownPairFailures(rows []*row, rep *report) {
	for _, item := range rows {
		if !item.trust || !item.pairOK || item.pair == nil || item.stage || !item.pair.stage {
			continue
		}
		rep.stage(CodeUnverifiedLinkage, item)
	}
}

// closeStaged repeats one order until it holds: propagate staged originals,
// then stage the other side of any billing pair that lost one side. A pass
// that stages nothing is done. The walk stops when the run is cancelled.
func closeStaged(ctx context.Context, rows []*row, link map[*row]*row, rep *report) error {
	var last int
	var seen bool
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := propagateStagedOriginals(ctx, link, rep); err != nil {
			return err
		}
		releaseBrokenPairs(rows, rep)
		if effectsClosed(rows, link) {
			return nil
		}
		staged := countStaged(rows)
		if seen && staged == last {
			return nil
		}
		seen = true
		last = staged
	}
}

func countStaged(rows []*row) int {
	var n int
	for _, item := range rows {
		if item.stage {
			n++
		}
	}
	return n
}

// effectsClosed is the pass invariant: a staged original has staged dependents,
// and a staged side of a billing pair is not still paired.
func effectsClosed(rows []*row, link map[*row]*row) bool {
	for _, item := range rows {
		if item.pairOK && item.pair != nil && (item.stage || item.pair.stage) {
			return false
		}
	}
	for item, original := range link {
		if original != nil && original.stage && !item.stage {
			return false
		}
	}
	return true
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
	checkBalanceContinuity(targets, rep)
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

func checkBalanceContinuity(targets []*target, rep *report) {
	byEnd := make(map[bucketKey][]*target)
	for _, item := range targets {
		key := item.key
		key.start = ""
		byEnd[key] = append(byEnd[key], item)
	}
	// Validate earlier periods first so a verified closing balance can
	// carry through consecutive movement-only periods.
	ordered := append([]*target(nil), targets...)
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].key.start < ordered[j].key.start })
	carried := make(map[*target]domain.Cents)
	for _, next := range ordered {
		start, err := time.Parse(time.DateOnly, next.key.start)
		if err != nil {
			continue
		}
		key := next.key
		key.start = ""
		year, month, day := start.Date()
		key.end = time.Date(year, month, day-1, 0, 0, 0, 0, time.UTC).Format(time.DateOnly)
		preceding := byEnd[key]
		if !next.openingSet && !next.statementUse && next.closingID == "" &&
			next.movementID != "" && next.movementOK && len(preceding)-1 == int(0) {
			previous := preceding[0]
			if opening, ok := continuityClosing(previous, carried); ok {
				closing, err := opening.Add(next.movement)
				if err != nil {
					next.local = true
					rep.add(CodeOverflow, next.movementID)
				} else {
					carried[next] = closing
				}
			}
		}
		if !next.openingSet || !next.openingOK {
			continue
		}
		for _, previous := range preceding {
			statementMismatch := previous.statementUse && previous.statementOK && previous.statement != next.opening
			closingMismatch := previous.closingID != "" && previous.closingOK && previous.closing != next.opening
			inferred, hasInferred := carried[previous]
			movementMismatch := hasInferred && inferred != next.opening
			if statementMismatch || closingMismatch || movementMismatch {
				previous.local = true
				next.local = true
				for _, id := range next.openingIDs {
					rep.add(CodeBalanceMismatch, id)
				}
				if statementMismatch {
					rep.add(CodeBalanceMismatch, previous.statementID)
				}
				if closingMismatch {
					rep.add(CodeBalanceMismatch, previous.closingID)
				}
				if movementMismatch {
					rep.add(CodeBalanceMismatch, previous.movementID)
				}
			}
		}
	}
}

func continuityClosing(item *target, carried map[*target]domain.Cents) (domain.Cents, bool) {
	if item.statementUse && item.statementOK {
		return item.statement, item.closingID == "" || !item.closingOK || item.closing == item.statement
	}
	if item.closingID != "" && item.closingOK {
		return item.closing, true
	}
	closing, ok := carried[item]
	return closing, ok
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
	sort.Slice(ordered, func(i, j int) bool {
		left, right := ordered[i], ordered[j]
		if left.sourceID != right.sourceID {
			return left.sourceID < right.sourceID
		}
		if left.system != right.system {
			return left.system < right.system
		}
		return left.dataset < right.dataset
	})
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
