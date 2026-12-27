package trust

import (
	"context"
	"fmt"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// The signed reconciliation report (PRD batch 3 section 7.8). It is drawn from the
// frozen sign-off alone, so the PDF and each CSV section read the same whenever they
// are opened, and a reopened version keeps its own report.

// signedMatch writes a match group out for the snapshot.
func (s *Service) signedMatch(ctx context.Context, b *book, m Match) SignedMatch {
	out := SignedMatch{ID: m.ID, Automatic: m.Automatic, AmountCents: m.AmountCents, BankLineIDs: m.BankLineIDs, LedgerIDs: m.LedgerIDs,
		BankLines: []string{}, LedgerEntries: []string{}}
	for _, id := range m.BankLineIDs {
		if l, ok := b.line(id); ok {
			out.BankLines = append(out.BankLines, l.PostedOn+" "+l.Description+" "+domain.Cents(l.AmountCents).String())
		}
	}
	for _, id := range m.LedgerIDs {
		if e, ok := b.entry(id); ok {
			who := clientMatter(s.clientName(ctx, e.ClientID), s.matterLabel(ctx, e.MatterID))
			out.LedgerEntries = append(out.LedgerEntries, e.BookOn+" "+who+": "+e.Description+" "+e.Signed.String())
		}
	}
	return out
}

func money(v int64) string { return domain.Cents(v).String() }

func worksheetType(e WorksheetEntry) string {
	if e.EntryType != "" {
		return e.EntryType
	}
	if e.ReversesEntryID != nil {
		return TypeReversal
	}
	return ""
}

func worksheetReverses(e WorksheetEntry) string {
	if e.ReversesEntryID == nil {
		return ""
	}
	return string(*e.ReversesEntryID)
}

func clientMatter(client, matter string) string {
	if client == "" {
		return matter
	}
	return client + ", " + matter
}

// reportDoc builds the report from a sign-off.
func (s *Service) reportDoc(ctx context.Context, a Account, so Signoff) ReportDoc {
	ws := so.Worksheet
	result := "Balanced"
	if !so.Balanced {
		result = "Doesn't balance"
	}
	doc := ReportDoc{
		Title: "Trust account reconciliation",
		Facts: []ReportFact{
			{"Account", a.Bank + " " + a.Name + " ****" + a.LastFour},
			{"Statement end date", so.StatementOn},
			{"Version", fmt.Sprint(so.Version)},
			{"Signed by", so.SignerName},
			{"Signed at", so.SignedAt.In(s.zone(ctx)).Format("2006-01-02 15:04 MST")},
			{"Result", result},
		},
		Footer: fmt.Sprintf("Signed trust reconciliation for %s, version %d. Reopening keeps this version and this report.", so.StatementOn, so.Version),
	}
	statement, adjusted := "", ""
	if ws.StatementBalanceCents != nil {
		statement = money(*ws.StatementBalanceCents)
	}
	if ws.AdjustedBankCents != nil {
		adjusted = money(*ws.AdjustedBankCents)
	}
	amount := []ReportColumn{{Name: "Item", Share: 0.7}, {Name: "Amount", Share: 0.3, Right: true}}
	raw := ""
	if ws.StatementBalanceCents != nil {
		raw = money(rawDifference(*ws.StatementBalanceCents, ws.BookCents))
	}
	adjDiff := ""
	if d := adjustedDifference(ws); d != nil {
		adjDiff = money(*d)
	}
	doc.Sections = append(doc.Sections, ReportSection{key: SectionSummary, Heading: "Three-way reconciliation", Columns: amount, Rows: [][]string{
		{"Statement balance", statement},
		{"Plus deposits in transit", money(ws.DepositsInTransitCents)},
		{"Less outstanding checks and withdrawals", money(ws.OutstandingOutCents)},
		{"Adjusted bank balance", adjusted},
		{"Trust ledger balance", money(ws.BookCents)},
		{"Sum of client balances", money(ws.ClientsCents)},
		{"Raw difference", raw},
		{"Adjusted difference", adjDiff},
	}})
	if !so.Balanced {
		doc.Sections = append(doc.Sections, ReportSection{key: "explanation", Heading: "Why it doesn't balance", Text: []string{so.Explanation}})
	}
	dated := []ReportColumn{{Name: "Date", Share: 0.12}, {Name: "Type", Share: 0.12}, {Name: "Reverses", Share: 0.16}, {Name: "Client and matter", Share: 0.25}, {Name: "Description", Share: 0.2}, {Name: "Amount", Share: 0.15, Right: true}}
	var rows [][]string
	for _, e := range ws.DepositsInTransit {
		rows = append(rows, []string{e.BookOn, worksheetType(e), worksheetReverses(e), clientMatter(e.ClientName, e.MatterLabel), e.Description, money(e.AmountCents)})
	}
	doc.Sections = append(doc.Sections, ReportSection{key: SectionInTransit, Heading: "Deposits in transit", Columns: dated, Rows: rows,
		Total: []string{"Total", "", "", "", "", money(ws.DepositsInTransitCents)}, Empty: "None."})
	checks := []ReportColumn{{Name: "Date", Share: 0.1}, {Name: "Check", Share: 0.08}, {Name: "Type", Share: 0.1}, {Name: "Reverses", Share: 0.16}, {Name: "Client and matter", Share: 0.22}, {Name: "Description", Share: 0.2}, {Name: "Amount", Share: 0.14, Right: true}}
	rows = nil
	for _, e := range ws.OutstandingOut {
		rows = append(rows, []string{e.BookOn, e.CheckNumber, worksheetType(e), worksheetReverses(e), clientMatter(e.ClientName, e.MatterLabel), e.Description, money(e.AmountCents)})
	}
	doc.Sections = append(doc.Sections, ReportSection{key: SectionOutstanding, Heading: "Outstanding checks and withdrawals", Columns: checks, Rows: rows,
		Total: []string{"Total", "", "", "", "", "", money(ws.OutstandingOutCents)}, Empty: "None."})
	clients := []ReportColumn{{Name: "Client", Share: 0.35}, {Name: "Matter", Share: 0.45}, {Name: "Balance", Share: 0.2, Right: true}}
	rows = nil
	for _, c := range ws.Clients {
		rows = append(rows, []string{c.ClientName, c.MatterLabel, money(c.BalanceCents)})
	}
	doc.Sections = append(doc.Sections, ReportSection{key: SectionClients, Heading: "Client balances", Columns: clients, Rows: rows,
		Total: []string{"Total", "", money(ws.ClientsCents)}, Empty: "No client has money in this account."})
	rows = nil
	for _, d := range ws.Differences {
		rows = append(rows, []string{d.Label, money(d.AmountCents)})
	}
	doc.Sections = append(doc.Sections, ReportSection{key: SectionDifferences, Heading: "Differences", Columns: amount, Rows: rows, Empty: "None. The three balances agree."})
	groups := []ReportColumn{{Name: "Bank lines", Share: 0.36}, {Name: "Ledger entries", Share: 0.36}, {Name: "How", Share: 0.12}, {Name: "Amount", Share: 0.16, Right: true}}
	rows = nil
	for _, m := range so.MatchGroups {
		how := "By hand"
		if m.Automatic {
			how = "Automatic"
		}
		bank := "None"
		if len(m.BankLines) > 0 {
			bank = strings.Join(m.BankLines, "; ")
		}
		rows = append(rows, []string{bank, strings.Join(m.LedgerEntries, "; "), how, money(m.AmountCents)})
	}
	doc.Sections = append(doc.Sections, ReportSection{key: SectionMatches, Heading: "Match groups", Columns: groups, Rows: rows, Empty: "No matches in this period."})
	return doc
}
