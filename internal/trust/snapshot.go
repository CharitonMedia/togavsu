package trust

import (
	"sort"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// signedFiguresChanged reports whether the live worksheet or the period's match
// groups differ from the frozen sign-off. Net totals alone are not enough:
// offsetting entries with no net change still count, and so does a change in
// matching state.
func signedFiguresChanged(so Signoff, current Worksheet, groups []Match) bool {
	return worksheetStateChanged(so.Worksheet, current) || matchStateChanged(so.MatchGroups, groups)
}

func worksheetStateChanged(signed, current Worksheet) bool {
	if signed.BookCents != current.BookCents || signed.ClientsCents != current.ClientsCents ||
		signed.DepositsInTransitCents != current.DepositsInTransitCents || signed.OutstandingOutCents != current.OutstandingOutCents ||
		signed.Balanced != current.Balanced {
		return true
	}
	if !sameCents(signed.StatementBalanceCents, current.StatementBalanceCents) || !sameCents(signed.AdjustedBankCents, current.AdjustedBankCents) {
		return true
	}
	if !sameIDs(entryIDs(signed.DepositsInTransit), entryIDs(current.DepositsInTransit)) {
		return true
	}
	if !sameIDs(entryIDs(signed.OutstandingOut), entryIDs(current.OutstandingOut)) {
		return true
	}
	if !sameIDs(bankLineIDs(signed.UnmatchedBankLines), bankLineIDs(current.UnmatchedBankLines)) {
		return true
	}
	return clientStateChanged(signed.Clients, current.Clients)
}

func matchStateChanged(signed []SignedMatch, current []Match) bool {
	if len(signed) != len(current) {
		return true
	}
	left := append([]SignedMatch(nil), signed...)
	right := append([]Match(nil), current...)
	sort.Slice(left, func(i, j int) bool { return left[i].ID < left[j].ID })
	sort.Slice(right, func(i, j int) bool { return right[i].ID < right[j].ID })
	for i := range left {
		if left[i].ID != right[i].ID || !sameIDs(left[i].BankLineIDs, right[i].BankLineIDs) || !sameIDs(left[i].LedgerIDs, right[i].LedgerIDs) {
			return true
		}
	}
	return false
}

func clientStateChanged(signed, current []ClientBalance) bool {
	if len(signed) != len(current) {
		return true
	}
	type row struct {
		client, matter domain.ID
		cents          int64
	}
	pack := func(in []ClientBalance) []row {
		out := make([]row, len(in))
		for i, c := range in {
			out[i] = row{c.ClientID, c.MatterID, c.BalanceCents}
		}
		sort.Slice(out, func(i, j int) bool {
			if out[i].client != out[j].client {
				return out[i].client < out[j].client
			}
			return out[i].matter < out[j].matter
		})
		return out
	}
	a, b := pack(signed), pack(current)
	for i := range a {
		if a[i] != b[i] {
			return true
		}
	}
	return false
}

func entryIDs(rows []WorksheetEntry) []domain.ID {
	out := make([]domain.ID, len(rows))
	for i, r := range rows {
		out[i] = r.EntryID
	}
	return out
}

func bankLineIDs(rows []BankLine) []domain.ID {
	out := make([]domain.ID, len(rows))
	for i, r := range rows {
		out[i] = r.ID
	}
	return out
}

func sameIDs(a, b []domain.ID) bool {
	if len(a) != len(b) {
		return false
	}
	left := append([]domain.ID(nil), a...)
	right := append([]domain.ID(nil), b...)
	sort.Slice(left, func(i, j int) bool { return left[i] < left[j] })
	sort.Slice(right, func(i, j int) bool { return right[i] < right[j] })
	for i := range left {
		if left[i] != right[i] {
			return false
		}
	}
	return true
}

func sameCents(a, b *int64) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}
