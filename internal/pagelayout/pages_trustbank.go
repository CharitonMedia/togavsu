package pagelayout

// The trust bank statement, worksheet, sign-off and notification pages' panels
// (web/templates/trust). Like the other trust pages, each panel frames a section the
// screen already drew, in the order it drew them, so a page's standard arrangement
// looks as it did before panels. Ledger rows, bank lines, matches and sign-offs are read
// and posted exactly as before; panels only regroup them.

// Trust bank and notification page ids.
const (
	PageTrustBank          = "trust-bank"
	PageTrustBankLines     = "trust-bank-lines"
	PageTrustBankImport    = "trust-bank-import"
	PageTrustWorksheet     = "trust-worksheet"
	PageTrustSignoff       = "trust-signoff"
	PageTrustNotifications = "trust-notifications"
)

// Trust bank and notification panel ids, unique across every trust page. Where a
// screen's section had an id, the panel keeps it, so links to it still land.
const (
	PanelTrustBankAbout    = "bank-about"
	PanelTrustBankAccounts = "bank-accounts"

	PanelTrustMatchHelp   = "match-help"
	PanelTrustSuggestions = "suggestions"
	PanelTrustUnmatched   = "unmatched-lines"
	PanelTrustMatchByHand = "match-by-hand"
	PanelTrustMatched     = "matched"
	PanelTrustImports     = "imports"

	PanelTrustImportResult = "import-result"
	PanelTrustImportNext   = "import-next"
	PanelTrustImportChoose = "import-choose"
	PanelTrustImportSample = "import-sample"

	PanelTrustWorksheetForm = "worksheet-form"
	PanelTrustThreeWay      = "three-way"
	PanelTrustInTransit     = "in-transit"
	PanelTrustOutstanding   = "outstanding"
	PanelTrustClients       = "client-balances"
	PanelTrustWorksheetSign = "sign-off"
	PanelTrustBankOnly      = "bank-only"

	PanelTrustReconFacts  = "reconciliation"
	PanelTrustReconSign   = "recon-sign"
	PanelTrustReconReport = "recon-report"
	PanelTrustReopen      = "reopen"
	PanelTrustVersions    = "versions"

	PanelTrustNotesActions = "notes-actions"
	PanelTrustNotesList    = "notes-list"
)

// TrustBank is the Bank statements screen: how importing works, and the trust accounts
// with their import forms.
func TrustBank() Page {
	return trustPage(PageTrustBank, "Bank statements",
		trustPanel(PanelTrustBankAbout, "How importing works"),
		trustPanel(PanelTrustBankAccounts, "Trust accounts"))
}

// TrustBankLines is one account's bank lines: how matching works, suggested matches,
// unmatched lines, matching by hand, the matches, and the imported statements.
func TrustBankLines() Page {
	return trustPage(PageTrustBankLines, "Bank lines",
		trustPanel(PanelTrustMatchHelp, "How matching works"),
		trustPanel(PanelTrustSuggestions, "Suggested matches"),
		trustPanel(PanelTrustUnmatched, "Unmatched bank lines"),
		trustPanel(PanelTrustMatchByHand, "Match by hand"),
		trustPanel(PanelTrustMatched, "Matched"),
		trustPanel(PanelTrustImports, "Imported statements"))
}

// TrustBankImport is the statement import screen: what an import did and where to go
// next, or the choices a file needs before it imports and its first rows.
func TrustBankImport() Page {
	return trustPage(PageTrustBankImport, "Import a bank statement",
		trustPanel(PanelTrustImportResult, "Statement imported"),
		trustPanel(PanelTrustImportNext, "Next steps"),
		trustPanel(PanelTrustImportChoose, "Import choices"),
		trustPanel(PanelTrustImportSample, "First rows of the file"))
}

// TrustWorksheet is the reconciliation worksheet: the statement form, the three-way
// totals, their detail lists, the sign-off, and bank lines with no ledger entry.
func TrustWorksheet() Page {
	return trustPage(PageTrustWorksheet, "Reconciliation worksheet",
		trustPanel(PanelTrustWorksheetForm, "Statement"),
		trustPanel(PanelTrustThreeWay, "Three-way reconciliation"),
		trustPanel(PanelTrustInTransit, "Deposits in transit"),
		trustPanel(PanelTrustOutstanding, "Outstanding checks and withdrawals"),
		trustPanel(PanelTrustClients, "Client balances"),
		trustPanel(PanelTrustWorksheetSign, "Sign off"),
		trustPanel(PanelTrustBankOnly, "Bank lines with no ledger entry"))
}

// TrustSignoff is one saved reconciliation: its figures, its sign-off, the report, the
// Reopen form, and the other versions for the date.
func TrustSignoff() Page {
	return trustPage(PageTrustSignoff, "Trust reconciliation",
		trustPanel(PanelTrustReconFacts, "Reconciliation"),
		trustPanel(PanelTrustReconSign, "Sign-off"),
		trustPanel(PanelTrustReconReport, "Report"),
		trustPanel(PanelTrustReopen, "Reopen"),
		trustPanel(PanelTrustVersions, "Versions"))
}

// TrustNotifications is the trust notifications screen: Mark all read and the list.
func TrustNotifications() Page {
	return trustPage(PageTrustNotifications, "Trust notifications",
		trustPanel(PanelTrustNotesActions, "Mark as read"),
		trustPanel(PanelTrustNotesList, "Notifications"))
}

// TrustBankPages lists the bank, worksheet, sign-off and notification pages.
func TrustBankPages() []Page {
	return []Page{TrustBank(), TrustBankLines(), TrustBankImport(), TrustWorksheet(), TrustSignoff(), TrustNotifications()}
}
