package pagelayout

// The trust pages' panels (web/templates/trust). Each trust screen is its own page with
// its own arrangement and named setups per user. The panels split a screen's existing
// content and keep its order, so a page's standard arrangement looks as it did before
// panels. A panel only frames what the trust handler already reads; ledger rows and
// totals are read exactly as before.

// Trust page ids.
const (
	PageTrustLedger         = "trust-ledger"
	PageTrustBalances       = "trust-balances"
	PageTrustReplenishment  = "trust-replenishment"
	PageTrustFlags          = "trust-flags"
	PageTrustFlag           = "trust-flag"
	PageTrustReconciliation = "trust-reconciliation"
	PageTrustMatter         = "trust-matter"
)

// Trust panel ids. Each is unique across the trust pages, so one panel template draws
// them all.
const (
	PanelTrustNewEntry      = "new-entry"
	PanelTrustEntries       = "entries"
	PanelTrustBalanceFilter = "balance-filter"
	PanelTrustBalances      = "balances"
	PanelTrustReplFilter    = "request-filter"
	PanelTrustRequests      = "requests"
	PanelTrustFlagFilter    = "flag-filter"
	PanelTrustFlagList      = "flag-list"
	PanelTrustFlag          = "flag"
	PanelTrustFlagEntry     = "flag-entry"
	PanelTrustReconcile     = "reconcile"
	PanelTrustReconFilter   = "recon-filter"
	PanelTrustReconHistory  = "recon-history"
	PanelTrustSummary       = "summary"
	PanelTrustApplyFee      = "apply-fee"
	PanelTrustEvergreen     = "evergreen"
	PanelTrustPost          = "post-entry"
	PanelTrustMatterLedger  = "matter-ledger"
)

func trustPage(id, title string, panels ...Panel) Page {
	return Page{ID: id, Title: title, Panels: panels}
}

func trustPanel(id, title string) Panel { return Panel{ID: id, Title: title} }

// TrustLedger is the trust ledger: the New entry form and the entries.
func TrustLedger() Page {
	return trustPage(PageTrustLedger, "Trust ledger",
		trustPanel(PanelTrustNewEntry, "New entry"),
		trustPanel(PanelTrustEntries, "Entries"))
}

// TrustBalances is the balances report: the account filter and the balances.
func TrustBalances() Page {
	return trustPage(PageTrustBalances, "Trust balances",
		trustPanel(PanelTrustBalanceFilter, "Account"),
		trustPanel(PanelTrustBalances, "Balances"))
}

// TrustReplenishment is the replenishment requests and their status filter.
func TrustReplenishment() Page {
	return trustPage(PageTrustReplenishment, "Trust replenishment",
		trustPanel(PanelTrustReplFilter, "Show"),
		trustPanel(PanelTrustRequests, "Requests"))
}

// TrustFlags is the list of trust flags and its status filter.
func TrustFlags() Page {
	return trustPage(PageTrustFlags, "Trust flags",
		trustPanel(PanelTrustFlagFilter, "Show"),
		trustPanel(PanelTrustFlagList, "Flags"))
}

// TrustFlag is one flag: its facts with the resolve form, and the entry that raised it.
func TrustFlag() Page {
	return trustPage(PageTrustFlag, "Trust flag",
		trustPanel(PanelTrustFlag, "Flag"),
		trustPanel(PanelTrustFlagEntry, "Entry that raised it"))
}

// TrustReconciliation is the statement form and the reconciliation history.
func TrustReconciliation() Page {
	return trustPage(PageTrustReconciliation, "Trust reconciliation",
		trustPanel(PanelTrustReconcile, "Reconcile a statement"),
		trustPanel(PanelTrustReconFilter, "Account"),
		trustPanel(PanelTrustReconHistory, "History"))
}

// TrustMatter is a matter's trust page: its summary, the flat fee and evergreen forms,
// posting to the matter, and the matter's ledger.
func TrustMatter() Page {
	return trustPage(PageTrustMatter, "Matter trust",
		trustPanel(PanelTrustSummary, "Summary"),
		trustPanel(PanelTrustApplyFee, "Apply flat fee"),
		trustPanel(PanelTrustEvergreen, "Evergreen minimum"),
		trustPanel(PanelTrustPost, "Post to this matter"),
		trustPanel(PanelTrustMatterLedger, "Ledger"))
}

// TrustPages lists every trust page, for the core to register at start.
func TrustPages() []Page {
	pages := []Page{TrustLedger(), TrustBalances(), TrustReplenishment(), TrustFlags(), TrustFlag(), TrustReconciliation(), TrustMatter()}
	return append(pages, TrustBankPages()...)
}
