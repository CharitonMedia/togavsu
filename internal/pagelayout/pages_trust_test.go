package pagelayout

import "testing"

// Every trust page has a storable id, distinct panels in one main column (so its
// standard arrangement is the screen as it was), and the core registers each once.
func TestTrustPagesRegistry(t *testing.T) {
	want := map[string][]string{
		PageTrustLedger:         {PanelTrustNewEntry, PanelTrustEntries},
		PageTrustBalances:       {PanelTrustBalanceFilter, PanelTrustBalances},
		PageTrustReplenishment:  {PanelTrustReplFilter, PanelTrustRequests},
		PageTrustFlags:          {PanelTrustFlagFilter, PanelTrustFlagList},
		PageTrustFlag:           {PanelTrustFlag, PanelTrustFlagEntry},
		PageTrustReconciliation: {PanelTrustReconcile, PanelTrustReconFilter, PanelTrustReconHistory},
		PageTrustMatter:         {PanelTrustSummary, PanelTrustApplyFee, PanelTrustEvergreen, PanelTrustPost, PanelTrustMatterLedger},
		PageTrustBank:           {PanelTrustBankAbout, PanelTrustBankAccounts},
		PageTrustBankLines:      {PanelTrustMatchHelp, PanelTrustSuggestions, PanelTrustUnmatched, PanelTrustMatchByHand, PanelTrustMatched, PanelTrustImports},
		PageTrustBankImport:     {PanelTrustImportResult, PanelTrustImportNext, PanelTrustImportChoose, PanelTrustImportSample},
		PageTrustWorksheet: {PanelTrustWorksheetForm, PanelTrustThreeWay, PanelTrustInTransit, PanelTrustOutstanding, PanelTrustClients,
			PanelTrustWorksheetSign, PanelTrustBankOnly},
		PageTrustSignoff:       {PanelTrustReconFacts, PanelTrustReconSign, PanelTrustReconReport, PanelTrustReopen, PanelTrustVersions},
		PageTrustNotifications: {PanelTrustNotesActions, PanelTrustNotesList},
	}
	pages := TrustPages()
	if len(pages) != len(want) {
		t.Fatalf("%d trust pages, want %d", len(pages), len(want))
	}
	seenPanel := map[string]string{}
	for _, pg := range pages {
		ids, ok := want[pg.ID]
		if !ok || !ValidPageID(pg.ID) || pg.Title == "" || len(pg.Tabs) != 0 {
			t.Fatalf("page %+v", pg)
		}
		delete(want, pg.ID)
		if len(pg.Panels) != len(ids) {
			t.Fatalf("%s panels %+v", pg.ID, pg.Panels)
		}
		a := Default(pg, "/trust")
		for i, p := range pg.Panels {
			if p.ID != ids[i] || p.Title == "" || p.Side || p.Hidden || p.Module != "" || IsModulePanel(p.ID) {
				t.Fatalf("%s panel %d: %+v", pg.ID, i, p)
			}
			// One panel template draws every trust page, so ids are unique across them.
			if other, dup := seenPanel[p.ID]; dup {
				t.Fatalf("panel %s on %s and %s", p.ID, other, pg.ID)
			}
			seenPanel[p.ID] = pg.ID
			if a.Panels[i].ID != p.ID || a.Panels[i].Order != i || !a.Visible(p.ID) {
				t.Fatalf("%s default place %+v", pg.ID, a.Panels[i])
			}
		}
		if len(a.In("", true, false)) != 0 || len(a.HiddenIn("")) != 0 {
			t.Fatalf("%s starts with side or hidden panels", pg.ID)
		}
	}
}
