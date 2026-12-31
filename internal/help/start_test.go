package help

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// withFirmHelp is a guide beside which the firm wrote help of its own.
func withFirmHelp(t *testing.T) (*Service, string) {
	t.Helper()
	svc := newSvc(t, fakeSettings{})
	section, title, body, kind := "Front desk", "Where does the postage meter live?", "The postage meter is in the blue cabinet. "+strings.Repeat("Weigh the envelope first, and write the matter's number in the log beside it. ", 60)+"The log goes to the office manager on Fridays.", "text"
	sec, err := svc.CreateSection(context.Background(), admin, SectionInput{Title: &section})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreateItem(context.Background(), admin, ItemInput{SectionID: &sec.ID, Title: &title, Kind: &kind, Body: &body}); err != nil {
		t.Fatal(err)
	}
	return svc, sec.HelpID()
}

// A bot that begins at the start page can get to every page of the guide.
func TestStartPageLeadsToEveryTopic(t *testing.T) {
	g := guideForTest(t)
	start, ok := g.Topic(StartID)
	if !ok || g.Topics()[0].ID != StartID {
		t.Fatal("the guide doesn't begin with its start page")
	}
	for _, id := range []string{notHereID, whichModuleID, modulesListID} {
		if _, ok := g.Topic(id); !ok {
			t.Fatalf("a bot is sent to %s, which isn't there", id)
		}
	}
	for _, topic := range g.Topics() {
		if topic.ID != StartID && !strings.Contains(start.Markdown, "](/help/topics/"+topic.ID+")") {
			t.Errorf("the start page doesn't lead to %s (%s)", topic.ID, topic.Title)
		}
	}
	for _, topic := range g.Topics() {
		if topic.ID != StartID && !strings.Contains(startMap(g.Topics()), "("+topic.ID+")") {
			t.Errorf("a model that reads the start page can't open %s", topic.ID)
		}
	}
}

func TestModelOpensPagesByName(t *testing.T) {
	svc := newSvc(t, fakeSettings{})
	b, err := svc.Brief(context.Background(), staff, Question{Text: "How do I void an invoice?"})
	if err != nil || !strings.Contains(b.Prompt, "(start)") {
		t.Fatalf("a question doesn't come with the way to the start page: %v", err)
	}
	rest, pages := b.Wants("I'll look that up.\n```guide\nbilling-invoice\n- /help/topics/trust-ledger\nBILLING-INVOICE, calendar\nroles\n```")
	if rest != "I'll look that up." || !slices.Equal(pages, []string{"billing-invoice", "trust-ledger", "calendar"}) {
		t.Fatalf("wants %q, %q", rest, pages)
	}
	if rest, pages := b.Wants("```offer\n{}\n```"); rest != "```offer\n{}\n```" || pages != nil {
		t.Fatalf("an offer was taken for pages: %q %q", rest, pages)
	}
	if rest, pages := (Briefing{}).Wants("```guide\nstart\n```"); !strings.Contains(rest, "start") || pages != nil {
		t.Fatal("a message without the guide opened pages")
	}
	if got := b.Open([]string{"billing-invoice", "no-such-page"}); !strings.Contains(got, "You can't undo a void.") || !strings.Contains(got, "There is no page called no-such-page") {
		t.Errorf("opened: %.400s", got)
	}
	if got := b.Open([]string{StartID}); !strings.Contains(got, "(trust-ledger)") || !strings.Contains(got, "You can't open more pages") {
		t.Errorf("the start page: %.400s", got)
	}
	if got := b.Open([]string{"billing"}); got != "" {
		t.Error("a model can go on opening pages for ever")
	}
}

// "Yes, the PDF module does that" is no help to someone who has it, so its pages go along.
func TestModelIsLedToAModulesOwnPages(t *testing.T) {
	ctx := context.Background()
	svc := newSvc(t, fakeSettings{})
	const ask = "is there a way to combine these pdfs into one"
	b, err := svc.Brief(ctx, staff, Question{Text: ask})
	if err != nil || strings.Contains(b.Prompt, "pdf.overview") {
		t.Fatalf("a module that isn't there: %v", err)
	}
	for _, page := range []Page{{ID: "overview", Title: "PDF", Markdown: "PDF opens and marks up files."}, {ID: "pages", Title: "Pages", Markdown: "### Merge\nClick **Combine**."}} {
		page.ModuleID = "pdf"
		if err := svc.d.Store.PutPage(ctx, page); err != nil {
			t.Fatal(err)
		}
	}
	if err := svc.SetModuleEnabled(ctx, "pdf", true); err != nil {
		t.Fatal(err)
	}
	b, err = svc.Brief(ctx, staff, Question{Text: ask})
	if err != nil || !strings.Contains(b.Prompt, "turned on here: PDF (pdf).") || !strings.Contains(b.Prompt, "- Pages (pdf.pages)") {
		t.Fatalf("%v\n%s", err, b.Prompt)
	}
	if got := b.Open([]string{"pdf.pages"}); !strings.Contains(got, "Click **Combine**.") {
		t.Errorf("opened: %s", got)
	}
}

func TestOpenerNeverShowsTheAsking(t *testing.T) {
	for reply, want := range map[string]string{
		"Let me look.\n```guide\nstart\n```":      "Let me look.\n",
		"Run this:\n```\nls\n```\nand see":        "Run this:\n```\nls\n```\nand see",
		"It ends with a quote `":                  "It ends with a quote `",
		"```guide\nstart\n```\nand more after it": "",
	} {
		for size := 1; size < 9; size++ {
			var got strings.Builder
			o := Opener{Show: func(s string) { got.WriteString(s) }}
			for i := 0; i < len(reply); i += size {
				o.Add(reply[i:min(i+size, len(reply))])
			}
			o.Next()
			o.Add("Next.")
			o.Next()
			if got.String() != want+"Next." {
				t.Errorf("in pieces of %d, %q shows %q", size, reply, got.String())
			}
		}
	}
}

func TestBotsReadTheFirmsOwnHelp(t *testing.T) {
	ctx := context.Background()
	svc, id := withFirmHelp(t)
	const ask = "How do I use the postage meter?"
	with, err := svc.Brief(ctx, staff, Question{Text: ask, Firm: true})
	if err != nil || !strings.Contains(with.Prompt, "blue cabinet") || !strings.Contains(with.Prompt, "(/help#"+id+")") || !strings.Contains(with.Prompt, "says how this office does things") {
		t.Fatalf("the firm's own help isn't there: %v\n%s", err, with.Prompt)
	}
	for _, p := range with.Passages {
		if len(p.Text) > fixed.AskSection {
			t.Errorf("a section of %d characters goes along whole", len(p.Text))
		}
	}
	if got := with.Clean("[Front desk](/help#" + id + ")"); !strings.Contains(got, id) {
		t.Errorf("a link to the firm's own help was taken out: %s", got)
	}
	without, err := svc.Brief(ctx, staff, Question{Text: ask})
	if err != nil || strings.Contains(without.Prompt, "blue cabinet") || strings.Contains(without.Prompt, "Front desk") || !strings.Contains(without.Prompt, "can't read over this connection") {
		t.Fatalf("a connection that may not read client files: %v\n%s", err, without.Prompt)
	}
	if got := without.Open([]string{id}); strings.Contains(got, "blue cabinet") {
		t.Error("a model opened the firm's own help over a connection that may not read client files")
	}
	if !with.HoldsFirmHelp() || without.HoldsFirmHelp() {
		t.Error("nobody is told that the firm's own help goes along")
	}
	// Until the model asks, it isn't even shown a title that the firm wrote.
	other, err := svc.Brief(ctx, staff, Question{Text: "How do I void an invoice?", Firm: true})
	if err != nil || other.HoldsFirmHelp() || strings.Contains(other.Prompt, "Front desk") || !strings.Contains(other.Prompt, "(firm-help)") {
		t.Fatalf("a question about something else: %v\n%s", err, other.Prompt)
	}
	if got := other.Open([]string{"firm-help"}); !strings.Contains(got, "blue cabinet") || !other.HoldsFirmHelp() {
		t.Errorf("opening the firm's own help: %.300s", got)
	}
	files, err := svc.Bundle(ctx, staff)
	if err != nil || !strings.Contains(files["firm-help/"+id+".md"], "blue cabinet") || !strings.Contains(files["index.md"], "firm-help/") {
		t.Fatalf("the firm's own help isn't in the OKF bundle: %v", err)
	}
}

// An agent outside Togavsu walks the guide over the API.
func TestAPIReadsOnePage(t *testing.T) {
	svc, id := withFirmHelp(t)
	who := staff
	mux := (&Handler{Svc: svc, Principal: func(*http.Request) (domain.Principal, error) { return who, nil }}).Routes()
	get := func(name string) (int, topicPage) {
		t.Helper()
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/help/topics/"+name, nil))
		var got topicPage
		_ = json.Unmarshal(w.Body.Bytes(), &got)
		return w.Code, got
	}
	for name, want := range map[string]string{StartID: "/help/topics/billing-invoice", "billing-invoice": "You can't undo a void.", id: "blue cabinet"} {
		if code, page := get(name); code != http.StatusOK || page.ID != name || page.Roles == nil || !strings.Contains(page.Markdown, want) {
			t.Errorf("%s: %d %.200s", name, code, page.Markdown)
		}
	}
	if code, _ := get("no-such-page"); code != http.StatusNotFound {
		t.Errorf("a page that isn't there: %d", code)
	}
	who = client
	if code, _ := get(StartID); code != http.StatusNotFound {
		t.Errorf("a client got the guide: %d", code)
	}
}
