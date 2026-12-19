package trust

import (
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pagelayout"
	"github.com/CharitonMedia/togavsu/internal/trust/bankstatement"
)

// bankSample fills the bank, worksheet, sign-off and notification screens with
// synthetic data, so every one of their panels has something to draw.
func bankSample(v *view) {
	bal := int64(500_00)
	line := BankLine{ID: "bl-1", PostedOn: "2026-03-02", AmountCents: 75_00, Description: "Synthetic bank fee"}
	entry := ReconEntry{ID: "re-1", BookOn: "2026-03-01", MatterLabel: "2026-0001", ClientName: "Pat Example", Description: "Synthetic deposit"}
	v.Bank = &bankView{CanMatch: true, Key: "k", Account: Account{ID: "acct-1", Name: "IOLTA", LastFour: "4242"}, AccountLabel: "IOLTA ****4242", Days: 3,
		Rows:        []bankAccountRow{{Account: Account{ID: "acct-1", Name: "IOLTA", Active: true}, Label: "IOLTA ****4242", Imports: 2}},
		Lines:       []bankLineRow{{BankLine: line}},
		Entries:     []ReconEntry{entry},
		Suggestions: []suggestionRow{{Line: line, Entries: []ReconEntry{entry}}},
		Matched:     []matchRow{{Lines: []BankLine{line}, Entries: []ReconEntry{entry}}},
		Imports:     []BankImport{{FileName: "synthetic.ofx", Format: "ofx"}},
		Result:      &ImportResult{Import: BankImport{FileName: "synthetic.ofx", StatementEndOn: "2026-03-31"}, Imported: 4},
		Preview: &ImportPreview{Proposal: &bankstatement.Proposal{Headers: []string{"Date", "Amount"},
			Sample: [][]string{{"03/02/2026", "75.00"}}}},
		FileName: "synthetic.csv", End: "2026-03-31",
		Worksheet: &Worksheet{EndOn: "2026-03-31", StatementBalanceCents: &bal, Balanced: true, UnmatchedBankLines: []BankLine{line}},
		Sign:      &worksheetSign{Show: true, CanSign: true},
	}
	so := Signoff{ReconciliationID: "rec-1", Version: 1, SignerName: "Avery Attorney", Balanced: true, SignedAt: time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)}
	v.Signoff = &signoffScreen{Recon: Reconciliation{ID: "rec-1", StatementOn: "2026-03-31"}, AccountLabel: "First Bank IOLTA ****4242",
		Signoff: &so, Versions: []Signoff{so}, CanReopen: true, Sections: []reportLink{{Label: "Summary", Href: "/trust/reconciliations/rec-1/report?section=summary"}}}
	v.Notes = []Notification{{ID: "n-1", Kind: "trust_flag", Title: "Synthetic flag raised"}}
}

// Each bank, worksheet, sign-off and notification screen draws its panels in the
// declared order with the setup bar, and in Customize mode each panel carries the move
// and hide forms and a hidden panel is offered to show again.
func TestTrustBankScreensDrawPanels(t *testing.T) {
	h := templatesForTest(t)
	screens := []struct {
		file string
		page pagelayout.Page
		text string
	}{
		{"bank.html", pagelayout.TrustBank(), `action="/trust/bank/acct-1/import"`},
		{"banklines.html", pagelayout.TrustBankLines(), "Synthetic bank fee"},
		{"bankimport.html", pagelayout.TrustBankImport(), "03/02/2026"},
		{"worksheet.html", pagelayout.TrustWorksheet(), "<strong>Balanced.</strong>"},
		{"signoff.html", pagelayout.TrustSignoff(), "Signed, version 1"},
		{"notifications.html", pagelayout.TrustNotifications(), "Synthetic flag raised"},
	}
	for _, s := range screens {
		for _, edit := range []bool{false, true} {
			v := sampleView()
			bankSample(v)
			f := &fakeLayouts{edit: edit, hide: map[string]bool{}}
			last := s.page.Panels[len(s.page.Panels)-1].ID
			if edit {
				f.hide[last] = true
			}
			h.Layouts = f
			r := httptest.NewRequest("GET", "/trust/x?end=2026-03-31&edit=1", nil)
			if !h.arrange(httptest.NewRecorder(), r, domain.Principal{UserID: "u-1"}, v, s.page) {
				t.Fatal("arrange failed")
			}
			var b strings.Builder
			if err := h.Templates.ExecuteTemplate(&b, s.file, v); err != nil {
				t.Fatalf("%s: %v", s.file, err)
			}
			body := b.String()
			if !strings.Contains(body, `id="page-setups"`) || !strings.Contains(body, `aria-label="Trust"`) || (!edit && !strings.Contains(body, s.text)) {
				t.Fatalf("%s edit=%v:\n%s", s.file, edit, body)
			}
			at := -1
			for _, p := range s.page.Panels {
				i := strings.Index(body, `data-panel="`+p.ID+`"`)
				if edit && p.ID == last {
					if i >= 0 || !strings.Contains(body, `action="/pages/`+s.page.ID+`/panels/`+p.ID+`/show"`) {
						t.Fatalf("%s: hidden panel %s drawn, or no Show", s.file, p.ID)
					}
					continue
				}
				if i <= at {
					t.Fatalf("%s: panel %s missing or out of order:\n%s", s.file, p.ID, body)
				}
				at = i
				if hide := `action="/pages/` + s.page.ID + `/panels/` + p.ID + `/hide"`; strings.Contains(body, hide) != edit {
					t.Fatalf("%s edit=%v: hide form for %s", s.file, edit, p.ID)
				}
			}
			if got, want := strings.Count(body, `<div class="panel-body">`), strings.Count(body, `data-panel="`); got != want {
				t.Fatalf("%s edit=%v: %d panel bodies for %d panels", s.file, edit, got, want)
			}
			if edit && !strings.Contains(body, `name="back" value="/trust/x?end=2026-03-31"`) {
				t.Fatalf("%s: panel forms do not return to the screen", s.file)
			}
		}
	}
}

// Panels with nothing to show on a visit are left off, as their sections were.
func TestTrustBankScreenDrops(t *testing.T) {
	v := sampleView()
	bankSample(v)
	bv := v.Bank
	got := importDrops(bv)
	if !slices.Equal(got, []string{pagelayout.PanelTrustImportChoose, pagelayout.PanelTrustImportSample}) {
		t.Fatalf("after an import: %v", got)
	}
	bv.Result = nil
	if got = importDrops(bv); !slices.Equal(got, []string{pagelayout.PanelTrustImportResult, pagelayout.PanelTrustImportNext}) {
		t.Fatalf("mapping step: %v", got)
	}
	bv.Preview.Proposal = nil
	if got = importDrops(bv); !slices.Contains(got, pagelayout.PanelTrustImportSample) {
		t.Fatalf("statement picker keeps the sample: %v", got)
	}
	bv.Preview = nil
	if got = importDrops(bv); got != nil {
		t.Fatalf("customize view drops %v", got)
	}

	if got = worksheetDrops(bv); got != nil {
		t.Fatalf("full worksheet drops %v", got)
	}
	bv.Sign.Show, bv.Worksheet.UnmatchedBankLines = false, nil
	if got = worksheetDrops(bv); !slices.Equal(got, []string{pagelayout.PanelTrustWorksheetSign, pagelayout.PanelTrustBankOnly}) {
		t.Fatalf("no sign-off, no bank-only lines: %v", got)
	}
	bv.Worksheet = nil
	if got = worksheetDrops(bv); slices.Contains(got, pagelayout.PanelTrustWorksheetForm) || len(got) != len(pagelayout.TrustWorksheet().Panels)-1 {
		t.Fatalf("no worksheet: %v", got)
	}

	sv := v.Signoff
	if got = signoffDrops(sv); got != nil {
		t.Fatalf("signed, reopenable: %v", got)
	}
	sv.Signoff.Reopened = true
	if got = signoffDrops(sv); !slices.Equal(got, []string{pagelayout.PanelTrustReopen}) {
		t.Fatalf("reopened: %v", got)
	}
	sv.Signoff, sv.Versions = nil, nil
	if got = signoffDrops(sv); !slices.Equal(got, []string{pagelayout.PanelTrustReconReport, pagelayout.PanelTrustReopen, pagelayout.PanelTrustVersions}) {
		t.Fatalf("unsigned: %v", got)
	}
}
