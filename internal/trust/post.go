package trust

import (
	"context"
	"errors"
	"fmt"
	"log"
	"math"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/settings"
)

// posting is a validated, authorized entry waiting for the transaction.
type posting struct {
	in     PostInput
	signed domain.Cents
	matter domain.Matter
	// check, effective and invoiceID are the cleaned details. A blank effective date becomes
	// the entry's day in the firm's time zone when it posts. in keeps what the caller sent,
	// so an Idempotency-Key replay on a later day still matches.
	check, effective string
	invoiceID        domain.ID
}

// Post appends one deposit, withdrawal, transfer to operating, refund or adjustment.
// A debit that would take this client's matter balance below zero is refused. A
// below-zero balance left by restored records still flags.
// key is the Idempotency-Key; a replay returns the first result and emits nothing.
func (s *Service) Post(ctx context.Context, who domain.Principal, in PostInput, key string) (PostResult, error) {
	p, err := s.prepare(ctx, who, in)
	if err != nil {
		return PostResult{}, err
	}
	var res PostResult
	joined, err := s.tx(ctx, func(ctx context.Context) error {
		if err := s.lock(ctx); err != nil {
			return err
		}
		var err error
		res, _, err = idem(ctx, s, who, "trust.post", key, in, func() (PostResult, error) {
			return s.post(ctx, who, p)
		})
		return err
	})
	if err != nil {
		return PostResult{}, err
	}
	if !joined {
		s.Committed(ctx, res)
	}
	return res, nil
}

// PostBulk posts items in order in one transaction. Each item sees the balance the item
// before it left. Any invalid, denied or overdrawing item posts nothing.
func (s *Service) PostBulk(ctx context.Context, who domain.Principal, items []PostInput, key string) ([]PostResult, error) {
	if len(items) == 0 {
		return nil, domain.Invalid("items", "at least one item is required")
	}
	if err := s.checkBulk(ctx, len(items)); err != nil {
		return nil, err
	}
	ps := make([]posting, len(items))
	for i, in := range items {
		p, err := s.prepare(ctx, who, in)
		if err != nil {
			// An invalid item rejects the batch (batch_rejected, as bulkTrustEntry's
			// contract lists); access errors keep their own code.
			return nil, domain.BatchRejected(itemErr(i, err))
		}
		ps[i] = p
	}
	var out []PostResult
	joined, err := s.tx(ctx, func(ctx context.Context) error {
		if err := s.lock(ctx); err != nil {
			return err
		}
		var err error
		out, _, err = idem(ctx, s, who, "trust.post_bulk", key, items, func() ([]PostResult, error) {
			res := make([]PostResult, 0, len(ps))
			for i, p := range ps {
				r, err := s.post(ctx, who, p)
				if err != nil {
					return nil, domain.BatchRejected(itemErr(i, err))
				}
				res = append(res, r)
			}
			return res, nil
		})
		return err
	})
	if err != nil {
		return nil, err
	}
	if !joined {
		s.Committed(ctx, out...)
	}
	return out, nil
}

func itemErr(i int, err error) error {
	var api *domain.APIError
	if errors.As(err, &api) {
		c := *api
		c.Field = fmt.Sprintf("items[%d].%s", i, strings.TrimPrefix(api.Field, "items."))
		if api.Field == "" {
			c.Field = fmt.Sprintf("items[%d]", i)
		}
		return &c
	}
	return err
}

// checkBulk applies api.bulk_batch_max (registry default 500). A registry without the
// key, as in package tests, applies none.
func (s *Service) checkBulk(ctx context.Context, n int) error {
	max, err := s.intSetting(ctx, "api.bulk_batch_max")
	if errors.Is(err, settings.ErrUnknown) {
		return nil
	}
	if err != nil {
		return err
	}
	if n > max {
		return domain.Invalid("items", fmt.Sprintf("at most %d items", max))
	}
	return nil
}

// reversible refuses a reversal started in trust when the entry belongs to a billing payment
// or refund: reversing it here would put the money back and leave billing's payment
// completed. Billing reverses the payment and its entry together, through Reverse, so this
// check is not in Reverse. A lookup that fails refuses the reversal too.
func (s *Service) reversible(ctx context.Context, who domain.Principal, id domain.ID) error {
	if s.EntryOwners == nil {
		return nil
	}
	// Only a caller who could reverse the entry learns which payment it belongs to.
	e, err := s.entry(ctx, id)
	if err != nil {
		return err
	}
	if err := s.allow(ctx, who, domain.ResTrust, domain.ActionTrustWithdraw, e.MatterID); err != nil {
		return err
	}
	owners, err := s.EntryOwners(ctx, id)
	if err != nil {
		return fmt.Errorf("trust: which payment owns entry %s: %w", id, err)
	}
	o, owned := owners[id]
	if !owned {
		return nil
	}
	refused := domain.Conflict("This entry belongs to a payment. Reverse the payment instead.")
	if o.Refund {
		refused = domain.Conflict("This entry belongs to a refund and can't be reversed by itself.")
	}
	refused.Details = map[string]any{"payment_id": o.PaymentID}
	return refused
}

// Reversals maps each reversed ledger entry to the entry that reverses it.
func (s *Service) Reversals(ctx context.Context) (map[domain.ID]domain.ID, error) {
	rows, err := s.q(ctx).QueryContext(ctx, `SELECT reverses_id, id FROM trust_ledger WHERE reverses_id IS NOT NULL`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[domain.ID]domain.ID{}
	for rows.Next() {
		var entry, reversal domain.ID
		if err := rows.Scan(&entry, &reversal); err != nil {
			return nil, err
		}
		out[entry] = reversal
	}
	return out, rows.Err()
}

// Reverse appends the compensating entry for id. The original row never changes. A
// reversal cannot itself be reversed, and an entry is reversed at most once. Reversing a
// deposit that would take this client's matter balance below zero is refused. An entry
// that paid an invoice isn't reversed once its payment has a refund (Reversible).
func (s *Service) Reverse(ctx context.Context, who domain.Principal, id domain.ID, in ReverseInput, key string) (PostResult, error) {
	if trimmed(in.Reason) == "" {
		return PostResult{}, domain.Invalid("reason", "Type a reason for the reversal.")
	}
	effective := trimmed(in.EffectiveOn)
	if effective != "" {
		if _, err := time.Parse(time.DateOnly, effective); err != nil {
			return PostResult{}, domain.Invalid("effective_on", "Enter the effective date as YYYY-MM-DD, such as 2026-12-09.")
		}
	}
	orig, err := s.entry(ctx, id)
	if err != nil {
		return PostResult{}, err
	}
	if err := s.allow(ctx, who, domain.ResTrust, domain.ActionTrustWithdraw, orig.MatterID); err != nil {
		return PostResult{}, err
	}
	origOn := entryBookOn(orig, s.zone(ctx))
	if effective != "" && effective < origOn {
		return PostResult{}, domain.Invalid("effective_on", "reversal effective_on cannot be before the original entry's effective_on")
	}
	matter, err := s.practice.Matter(ctx, orig.MatterID)
	if err != nil {
		return PostResult{}, notFound(err, "matter")
	}
	var res PostResult
	joined, err := s.tx(ctx, func(ctx context.Context) error {
		if err := s.lock(ctx); err != nil {
			return err
		}
		var err error
		res, _, err = idem(ctx, s, who, "trust.reverse:"+string(id), key, in, func() (PostResult, error) {
			if orig.ReversesEntryID != nil {
				return PostResult{}, domain.Conflict("A reversal can't be reversed. Post a new entry instead.")
			}
			var reversed bool
			if err := s.q(ctx).QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM trust_ledger WHERE reverses_id = $1)`, string(id)).Scan(&reversed); err != nil {
				return PostResult{}, err
			}
			if reversed {
				return PostResult{}, domain.Conflict("This entry is already reversed.")
			}
			if s.Reversible != nil {
				var fee bool
				if err := s.q(ctx).QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM trust_flat_fee_applications WHERE trust_entry_id = $1)`, string(id)).Scan(&fee); err != nil {
					return PostResult{}, err
				}
				if err := s.Reversible(ctx, orig.MatterID, id, fee); err != nil {
					return PostResult{}, err
				}
			}
			back := -orig.Signed
			e, err := s.newEntry(who, orig.TrustAccountID, orig.ClientID, orig.MatterID, TypeReversal, back, orig.Method, trimmed(in.Reason))
			if err != nil {
				return PostResult{}, err
			}
			e.ReversesEntryID = &orig.ID
			// A reversal undoes the same check and invoice link, so it carries both.
			e.CheckNumber = orig.CheckNumber
			if effective == "" && orig.EffectiveOn != "" && orig.EffectiveOn > dateIn(s.now(), s.zone(ctx)) {
				// A leftover future original cannot be undone on today's date: that
				// would debit spendable funds the original never entered.
				effective = orig.EffectiveOn
			}
			e.EffectiveOn = effective
			if orig.InvoiceID != nil {
				invID := *orig.InvoiceID
				e.InvoiceID = &invID
			}
			e.EntryType, e.Direction, e.AmountCents = TypeReversal, direction(int64(back)), int64(back)
			e.AdjustmentDirection = ""
			return s.commitEntry(ctx, who, e, matter)
		})
		return err
	})
	if err != nil {
		return PostResult{}, err
	}
	if !joined {
		s.Committed(ctx, res)
	}
	return res, nil
}

// prepare validates the body and checks the caller before the transaction starts.
func (s *Service) prepare(ctx context.Context, who domain.Principal, in PostInput) (posting, error) {
	p := posting{in: in}
	for field, id := range map[string]domain.ID{"trust_account_id": in.TrustAccountID, "client_id": in.ClientID, "matter_id": in.MatterID} {
		if _, err := domain.ParseID(string(id)); err != nil {
			return p, domain.Invalid(field, "a UUID is required")
		}
	}
	if in.ReversesEntryID != nil {
		return p, domain.Invalid("reverses_entry_id", "reverses_entry_id must be null; post a reversal through /api/v1/trust-ledger/{trust_entry_id}/reversals")
	}
	if !methods[in.Method] {
		return p, domain.Invalid("method", "method must be cash, check, card, ach, internal_transfer, or other")
	}
	if trimmed(in.Description) == "" {
		return p, domain.Invalid("description", "Type a description.")
	}
	amount := domain.Cents(in.AmountCents)
	action := domain.ActionTrustWithdraw
	switch in.EntryType {
	case TypeDeposit:
		action = domain.ActionTrustDeposit
		p.signed = amount
	case TypeWithdrawal, TypeTransfer, TypeRefund:
		p.signed = -amount
	case TypeAdjustment:
		if in.AmountCents == int64(0) {
			return p, domain.Invalid("amount_cents", "An adjustment amount can't be zero.")
		}
		if want := direction(in.AmountCents); in.AdjustmentDirection != want {
			return p, domain.Invalid("adjustment_direction", "credit needs a positive amount and debit a negative amount")
		}
		p.signed = amount
	case TypeReversal:
		return p, domain.Invalid("entry_type", "post a reversal through the entry's reversals route")
	default:
		return p, domain.Invalid("entry_type", "unknown entry type")
	}
	if in.EntryType != TypeAdjustment {
		if in.AdjustmentDirection != "" {
			return p, domain.Invalid("adjustment_direction", "only an adjustment takes a direction")
		}
		if !positive(in.AmountCents) {
			return p, domain.Invalid("amount_cents", "Enter an amount greater than zero. The entry type decides whether money goes in or out.")
		}
	}
	if err := s.allow(ctx, who, domain.ResTrust, action, in.MatterID); err != nil {
		return p, err
	}
	matter, err := s.practice.Matter(ctx, in.MatterID)
	if err != nil {
		return p, notFound(err, "matter")
	}
	p.matter = matter
	if err := s.onMatter(in); err != nil {
		return p, err
	}
	// After the access check, so a caller without the right gets forbidden or not_found,
	// not a hint about the entry.
	if p.check, p.effective, err = checkDetails(in); err != nil {
		return p, err
	}
	if in.InvoiceID != nil && !in.InvoiceID.IsZero() {
		if _, err := domain.ParseID(string(*in.InvoiceID)); err != nil {
			return p, domain.Invalid("invoice_id", "a UUID is required")
		}
		if in.EntryType != TypeTransfer {
			return p, domain.Invalid("invoice_id", "invoice_id is only allowed on transfer_to_operating entries")
		}
		invMatter, invStatus, err := s.lookupInvoice(ctx, *in.InvoiceID)
		if err != nil {
			return p, domain.Invalid("invoice_id", "unknown invoice")
		}
		if invMatter != in.MatterID {
			return p, domain.Invalid("invoice_id", "invoice must belong to this matter")
		}
		if invStatus == "draft" {
			return p, domain.Invalid("invoice_id", "cannot link a trust entry to a draft invoice")
		}
		p.invoiceID = *in.InvoiceID
	}
	return p, nil
}

// onMatter refuses an entry whose client isn't a client party on the matter.
func (s *Service) onMatter(in PostInput) error {
	if !s.isClient(in.MatterID, in.ClientID) && !(in.SetAside && in.EntryType == TypeDeposit && s.isParty(in.MatterID, in.ClientID)) {
		return domain.Invalid("client_id", "the client must be a client party on the matter")
	}
	return nil
}

// checkDetails validates the check number and effective date (TRC-01, PRD batch 3
// section 7.3). A withdrawal or refund paid by check needs its check number; any other
// entry paid by check may carry one; an entry not paid by check can't.
func checkDetails(in PostInput) (check, effective string, err error) {
	check = trimmed(in.CheckNumber)
	switch {
	case check != "" && in.Method != "check":
		return "", "", domain.Invalid("check_number", "A check number goes only on an entry paid by check. Pick check as the method or clear the check number.")
	case check == "" && in.Method == "check" && (in.EntryType == TypeWithdrawal || in.EntryType == TypeRefund):
		return "", "", domain.Invalid("check_number", "Type the check number. A withdrawal or refund paid by check needs one.")
	}
	effective = trimmed(in.EffectiveOn)
	if effective != "" {
		if _, err := time.Parse(time.DateOnly, effective); err != nil {
			return "", "", domain.Invalid("effective_on", "Enter the date on the check or deposit slip as YYYY-MM-DD, such as 2026-12-09.")
		}
	}
	return check, effective, nil
}

func (s *Service) isClient(matter, client domain.ID) bool {
	for _, party := range s.practice.Parties(matter, client) {
		if party.MatterID == matter && party.ContactID == client && party.Role == "client" {
			return true
		}
	}
	return false
}

// isParty reports whether client is a party on matter in any role.
func (s *Service) isParty(matter, client domain.ID) bool {
	for _, party := range s.practice.Parties(matter, client) {
		if party.MatterID == matter && party.ContactID == client {
			return true
		}
	}
	return false
}

func (s *Service) newEntry(who domain.Principal, account, client, matter domain.ID, typ string, signed domain.Cents, method, desc string) (Entry, error) {
	id, err := s.newID()
	if err != nil {
		return Entry{}, err
	}
	e := Entry{
		ID: id, CreatedAt: s.now(), CreatedBy: actorID(who), TrustAccountID: account, ClientID: client, MatterID: matter,
		EntryType: typ, StoredType: typ, Signed: signed, AmountCents: int64(signed), Method: method, Description: desc,
	}
	switch {
	case typ == TypeAdjustment:
		e.AdjustmentDirection = direction(int64(signed))
	case isDebit(signed):
		e.AmountCents = -int64(signed)
	}
	return e, nil
}

// post runs inside the locked transaction. It checks the client again: taking someone off
// a matter holds the same lock, and may have happened since prepare.
func (s *Service) post(ctx context.Context, who domain.Principal, p posting) (PostResult, error) {
	if err := s.onMatter(p.in); err != nil {
		return PostResult{}, err
	}
	e, err := s.newEntry(who, p.in.TrustAccountID, p.in.ClientID, p.in.MatterID, p.in.EntryType, p.signed, p.in.Method, trimmed(p.in.Description))
	if err != nil {
		return PostResult{}, err
	}
	e.CheckNumber, e.EffectiveOn = p.check, p.effective
	if !p.invoiceID.IsZero() {
		invID := p.invoiceID
		e.InvoiceID = &invID
	}
	return s.commitEntry(ctx, who, e, p.matter)
}

// commitEntry appends e and applies every consequence in the same transaction: the cached
// balance, below-zero flags with their notifications and email, evergreen replenishment,
// the audit rows and the commit events.
func (s *Service) commitEntry(ctx context.Context, who domain.Principal, e Entry, matter domain.Matter) (PostResult, error) {
	acct, err := s.account(ctx, e.TrustAccountID)
	if err != nil {
		return PostResult{}, err
	}
	if !acct.Active {
		return PostResult{}, domain.Invalid("trust_account_id", "This trust account is inactive. Pick an active one.")
	}
	if e.EffectiveOn == "" {
		e.EffectiveOn = dateIn(e.CreatedAt, s.zone(ctx))
	}
	if err := s.refuseUnsupportedSchedule(ctx, e); err != nil {
		return PostResult{}, err
	}
	if err := s.requireAvailable(ctx, e); err != nil {
		return PostResult{}, err
	}
	if err := s.insertEntry(ctx, e); err != nil {
		return PostResult{}, err
	}
	bal, err := s.balances(ctx, e.TrustAccountID, e.ClientID, e.MatterID)
	if err != nil {
		return PostResult{}, err
	}
	cached, err := s.cache(ctx, who, e.TrustAccountID, e.ClientID, e.MatterID, bal.MatterCents, bal.day)
	if err != nil {
		return PostResult{}, err
	}
	field := "posted"
	if e.ReversesEntryID != nil {
		field = "reversal_of:" + string(*e.ReversesEntryID)
	}
	if err := s.record(ctx, who, "trust_entry", e.ID, field, "",
		fmt.Sprintf("%s %s account=%s client=%s matter=%s", e.EntryType, e.Signed, e.TrustAccountID, e.ClientID, e.MatterID), e.Description); err != nil {
		return PostResult{}, err
	}
	res := PostResult{Entry: e, Balances: bal.Balances, Flags: []Flag{}, cached: []domain.TrustBalance{cached}}
	res.Events = append(res.Events, stampActor(who, Event{
		Name: "trust.entry_posted", RecordID: e.ID, MatterID: e.MatterID,
		Summary: entryPostedSummary(e, matter),
		Data: map[string]string{
			"trust_account_id": string(e.TrustAccountID), "client_id": string(e.ClientID),
			"entry_type": e.EntryType, "amount_cents": e.Signed.String(),
		},
	}))
	if isDebit(e.Signed) {
		flags, events, err := s.raise(ctx, who, e, bal, matter, raiseCause{})
		if err != nil {
			return PostResult{}, err
		}
		if flags == nil {
			flags = []Flag{}
		}
		res.Flags = flags
		res.Events = append(res.Events, stampActors(who, events)...)
	}
	events, err := s.evergreenCheck(ctx, who, e, matter)
	if err != nil {
		return PostResult{}, err
	}
	res.Events = append(res.Events, stampActors(who, events)...)
	return res, nil
}

// Committed runs the after-commit effects of results: commit events and the balance
// sink. Post, PostBulk and Reverse call it themselves. A caller that posts inside its own
// audit.WithTx transaction calls it after that transaction commits.
func (s *Service) Committed(ctx context.Context, results ...PostResult) {
	var events []Event
	var rows []domain.TrustBalance
	for _, r := range results {
		events = append(events, r.Events...)
		rows = append(rows, r.cached...)
	}
	if err := s.syncBalances(ctx, rows); err != nil {
		log.Printf("trust: balance sink: %v (RebuildBalances repushes every row)", err)
	}
	s.publish(ctx, false, events)
}

// syncBalances pushes the current cache row for each changed owner to the balance sink.
// It does not push the snapshot a post computed: two posts on one matter may run their
// after-commit effects in either order, and an older snapshot pushed last would leave the
// practice copy (close warning, At a Glance) stale. Each push holds the trust write lock
// and re-reads the committed cache row, so the last push always carries the newest value,
// in this process or another.
func (s *Service) syncBalances(ctx context.Context, rows []domain.TrustBalance) error {
	if s.sink == nil || len(rows) == 0 {
		return nil
	}
	type owner struct{ account, client, matter domain.ID }
	seen := map[owner]bool{}
	var firstErr error
	for _, row := range rows {
		k := owner{row.TrustAccountID, row.ClientID, row.MatterID}
		if seen[k] {
			continue
		}
		seen[k] = true
		err := s.balanceTx(ctx, func(ctx context.Context) error {
			cur, _, ok, err := s.cacheRow(ctx, k.account, k.client, k.matter)
			if err != nil || !ok {
				return err
			}
			return s.sink(ctx, cur)
		})
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// raise adds the flags for a debit that left a negative balance: the matter balance in
// the account, the client's balance overall, and the account balance. The admins and the
// responsible attorney get an in-app notification and an email; the email cannot be
// turned off (PRD 8.17). Each flag stores the overall balance it was raised for.
//
// cause says why: a posting, or a balance rebuild after records were brought back from a
// backup (RebuildBalances), where e is the newest entry on the owner and a scope that
// already has an open flag gets no second one.
func (s *Service) raise(ctx context.Context, who domain.Principal, e Entry, bal snapshot, matter domain.Matter, cause raiseCause) ([]Flag, []Event, error) {
	var flags []Flag
	var events []Event
	add := func(scope string, cents int64, parts scopeParts) error {
		id, err := s.newID()
		if err != nil {
			return err
		}
		now := s.now()
		f := Flag{ID: id, CreatedAt: now, UpdatedAt: now, CreatedBy: actorID(who), TrustEntryID: e.ID, Scope: scope, BalanceCents: cents, Status: "open",
			entryMatter: e.MatterID, entryClient: e.ClientID, entryAccount: e.TrustAccountID,
			reason: fmt.Sprintf("%s balance %s after %s", scope, domain.Cents(cents), cause.after(e))}
		if err := s.insertFlag(ctx, f); err != nil {
			return err
		}
		if err := s.insertFlagParts(ctx, f.ID, parts); err != nil {
			return err
		}
		if err := s.record(ctx, who, "trust_flag", f.ID, "raised", "", f.reason, "below-zero trust balance"); err != nil {
			return err
		}
		f.expose()
		flags = append(flags, f)
		events = append(events, Event{Name: "trust.flag_raised", RecordID: f.ID, MatterID: e.MatterID, Data: map[string]string{
			"matter_id": string(e.MatterID), "client_id": string(e.ClientID), "trust_account_id": string(e.TrustAccountID),
			"balance_cents": domain.Cents(cents).String(), "trust_entry_id": string(e.ID), "balance_scope": scope,
		}})
		return nil
	}
	if negative(bal.MatterCents) && !cause.open[ScopeMatter] {
		if err := add(ScopeMatter, bal.MatterCents, nil); err != nil {
			return nil, nil, err
		}
	}
	if negative(bal.ClientCents) && !cause.open[ScopeClient] {
		if err := add(ScopeClient, bal.ClientCents, bal.client); err != nil {
			return nil, nil, err
		}
	}
	if negative(bal.AccountCents) && !cause.open[ScopeAccount] {
		if err := add(ScopeAccount, bal.AccountCents, bal.account); err != nil {
			return nil, nil, err
		}
	}
	if len(flags) == 0 {
		return []Flag{}, nil, nil
	}
	people, err := s.flagRecipients(ctx, matter)
	if err != nil {
		return nil, nil, err
	}
	title := fmt.Sprintf("Trust below zero: %s %s", matter.Number, matter.Name)
	link := "/trust/flags/" + string(flags[0].ID)
	for _, u := range people {
		if ok, err := s.noticeWanted(ctx, u.ID, NotifyTrustFlag, "in_app"); err != nil {
			return nil, nil, err
		} else if !ok {
			continue // the email below still goes: nobody can turn that off
		}
		if err := s.notify(ctx, who, u.ID, NotifyTrustFlag, title, link, matter.ID); err != nil {
			return nil, nil, err
		}
	}
	var lines []string
	for _, f := range flags {
		lines = append(lines, fmt.Sprintf("- %s balance: %s", f.Scope, domain.Cents(f.BalanceCents)))
	}
	text := fmt.Sprintf("A trust %s of %s on matter %s %s took a balance below zero. The entry was not blocked.\n\n%s\n\nAn admin, attorney or staff member clears the flag by typing a note on its page and clicking Resolve flag: %s\n",
		e.EntryType, absCents(e.Signed), matter.Number, matter.Name, strings.Join(lines, "\n"), link)
	if cause.restored {
		text = fmt.Sprintf("Trust records brought back from a backup left a balance below zero on matter %s %s. Nothing was blocked; the flag points to the matter's newest entry.\n\n%s\n\nAn admin, attorney or staff member clears the flag by typing a note on its page and clicking Resolve flag: %s\n",
			matter.Number, matter.Name, strings.Join(lines, "\n"), link)
	}
	for _, addr := range s.flagAddresses(ctx, people) {
		if err := s.queueMail(ctx, who, MailKindTrustFlag, flags[0].ID, addr, title, text); err != nil {
			return nil, nil, err
		}
	}
	return flags, events, nil
}

// raiseCause is why raise runs. The zero value is a posting: every scope below zero gets
// a flag and the text names the entry type. restored is a balance rebuild after records
// were brought back from a backup: the text says so, and a scope marked in open already
// has an open flag, so it gets no second one.
type raiseCause struct {
	restored bool
	open     map[string]bool
}

// after is what the flag reason says took the balance below zero.
func (c raiseCause) after(e Entry) string {
	if c.restored {
		return "records were brought back from a backup"
	}
	return e.EntryType
}

func absCents(c domain.Cents) domain.Cents {
	if int64(c) == math.MinInt64 {
		return c
	}
	if isDebit(c) {
		return -c
	}
	return c
}
