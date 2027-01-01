package help

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

type fakeSettings map[string]string

func (f fakeSettings) Get(_ context.Context, k string) (string, error) { return f[k], nil }

func newSvc(t *testing.T, s fakeSettings) *Service {
	t.Helper()
	n := 0
	svc, err := New(Deps{Store: NewMemory(), Settings: s, Version: "1.2.3", IDs: func() (domain.ID, error) {
		n++
		return domain.ID(fmt.Sprintf("0190c000-0000-7000-8000-%012d", n)), nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	return svc
}

var (
	admin  = domain.Principal{UserID: "a", Roles: []domain.Role{domain.RoleAdmin}}
	staff  = domain.Principal{UserID: "s", Roles: []domain.Role{domain.RoleStaff}}
	client = domain.Principal{UserID: "c", Roles: []domain.Role{domain.RoleClient}}
	module = domain.Principal{UserID: "m", Roles: []domain.Role{domain.RoleStaff}, Source: domain.SourceModule, ModuleID: "matter-clock"}
)

func codeOf(err error) string {
	var api *domain.APIError
	if errors.As(err, &api) {
		return api.Code
	}
	return ""
}

func TestGuideParsesAndRenders(t *testing.T) {
	g, err := LoadGuide()
	if err != nil {
		t.Fatal(err)
	}
	if len(g.Topics()) < 60 || len(g.Tutorials()) != 4 {
		t.Fatalf("guide: %d topics, %d tutorials", len(g.Topics()), len(g.Tutorials()))
	}
	pdf := g.GuidePDF("1.2.3")
	if !bytes.HasPrefix(pdf, []byte("%PDF-1.4")) || !bytes.HasSuffix(bytes.TrimSpace(pdf), []byte("%%EOF")) {
		t.Fatal("not a PDF")
	}
	for _, want := range []string{"(Contents)", "(Version 1.2.3)", "/Outlines", "/Subtype /Link", "(Home screen)", "(Getting started as an admin)"} {
		if !bytes.Contains(pdf, []byte(want)) {
			t.Fatalf("PDF lacks %s", want)
		}
	}
	// The xref offsets point at the objects they name.
	xref := bytes.Index(pdf, []byte("\nxref\n")) + 1
	lines := strings.Split(string(pdf[xref:]), "\n")
	for i, l := range lines[3:12] {
		var off int
		fmt.Sscanf(l, "%d", &off)
		if !bytes.HasPrefix(pdf[off:], []byte(fmt.Sprintf("%d 0 obj", i+1))) {
			t.Fatalf("xref entry %d is wrong", i+1)
		}
	}
}

func TestModuleReconnectGuideNamesTheControls(t *testing.T) {
	guide, err := LoadGuide()
	if err != nil {
		t.Fatal(err)
	}
	topic, ok := guide.Topic("admin-module-reconnect")
	if !ok {
		t.Fatal("missing module reconnect topic")
	}
	body := string(RenderMarkdown(topic.Markdown))
	for _, control := range []string{"Reconnect", "Turn off", "Turn on"} {
		if !strings.Contains(body, "<strong>"+control+"</strong>") {
			t.Errorf("module reconnect topic does not explain %s", control)
		}
	}
}

func TestPasuGuideCoversNativeWorkspace(t *testing.T) {
	g, err := LoadGuide()
	if err != nil {
		t.Fatal(err)
	}
	byPath, ok := g.ForPath("/pasu")
	if !ok || byPath.Path() != "/help/topics/pasu" {
		t.Fatalf("contextual help on Pasu resolves to %q", byPath.Path())
	}
	byTemplate, ok := g.ForTemplate("pasu/page.html")
	if !ok || byTemplate.ID != byPath.ID {
		t.Fatalf("Pasu template resolves to %q, want %q", byTemplate.ID, byPath.ID)
	}
	body := string(RenderMarkdown(byPath.Markdown))
	for _, want := range []string{"<h4>Make, move, assign, or hand off a task</h4>", "<strong>Move</strong>", "<h4>Find a task on a board</h4>", "<strong>Accept handoff</strong>", "<strong>Save panel preferences</strong>", "<strong>View workspace</strong>"} {
		if !strings.Contains(body, want) {
			t.Errorf("Pasu guide doesn't render %q", want)
		}
	}
}

func TestMarkdownEscapesEverything(t *testing.T) {
	out := RenderMarkdown("Hello <script>alert(1)</script> **bold** [x](javascript:alert(1)) [ok](/help)\n\n- a\n- b\n\n1. one")
	for _, bad := range []string{"<script>", `href="javascript`} {
		if strings.Contains(out, bad) {
			t.Fatalf("unsafe markdown output: %s", out)
		}
	}
	for _, want := range []string{"&lt;script&gt;", "<strong>bold</strong>", `<a href="/help">ok</a>`, "<ul>", "<ol>"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %s in %s", want, out)
		}
	}
}

// AC-022 at the service: staff read, admins write, clients get not_found.
func TestSectionsAndItems(t *testing.T) {
	ctx := context.Background()
	svc := newSvc(t, fakeSettings{})
	title := "Firm procedures"
	if _, err := svc.CreateSection(ctx, staff, SectionInput{Title: &title}); codeOf(err) != domain.CodeForbidden {
		t.Fatalf("staff wrote a section: %v", err)
	}
	sec, err := svc.CreateSection(ctx, admin, SectionInput{Title: &title})
	if err != nil {
		t.Fatal(err)
	}
	kind, it, body := "text", "Opening a file", "Every new matter gets a **conflict check** first."
	item, err := svc.CreateItem(ctx, admin, ItemInput{SectionID: &sec.ID, Title: &it, Kind: &kind, Body: &body})
	if err != nil {
		t.Fatal(err)
	}
	video, vt, empty := "video", "Intake walkthrough", ""
	if _, err := svc.CreateItem(ctx, admin, ItemInput{SectionID: &sec.ID, Title: &vt, Kind: &video, Body: &empty}); codeOf(err) != domain.CodeValidation {
		t.Fatalf("video without a file or link: %v", err)
	}
	link := "https://videos.firm.example/intake"
	if _, err := svc.CreateItem(ctx, admin, ItemInput{SectionID: &sec.ID, Title: &vt, Kind: &video, Body: &link}); err != nil {
		t.Fatal(err)
	}
	items, err := svc.Items(ctx, staff, sec.ID)
	if err != nil || len(items) != 2 || items[0].ID != item.ID {
		t.Fatalf("staff read: %v %+v", err, items)
	}
	if _, err := svc.Sections(ctx, client); codeOf(err) != domain.CodeNotFound {
		t.Fatalf("client read help: %v", err)
	}
	if _, err := svc.GuidePDF(client); codeOf(err) != domain.CodeNotFound {
		t.Fatalf("client got the guide: %v", err)
	}
	if err := svc.DeleteSection(ctx, admin, sec.ID); err != nil {
		t.Fatal(err)
	}
	if items, _ := svc.Items(ctx, staff, ""); len(items) != 0 {
		t.Fatal("deleting a section left its items")
	}
}

func TestModulePagesStayUnderTheirHeading(t *testing.T) {
	ctx := context.Background()
	svc := newSvc(t, fakeSettings{})
	pg := PageInput{ID: "start", Title: "Matter clock basics", Markdown: "Start the **clock** from the matter tab.", Keywords: []string{"chronograph"}, Covers: []string{"matter-clock.widget"}}
	if _, err := svc.RegisterPage(ctx, module, "other-module", pg); codeOf(err) != domain.CodeForbidden {
		t.Fatalf("module wrote under another heading: %v", err)
	}
	if _, err := svc.RegisterPage(ctx, staff, "matter-clock", pg); codeOf(err) != domain.CodeForbidden {
		t.Fatalf("staff wrote a module page: %v", err)
	}
	bad := pg
	bad.Covers = []string{"practice-matters"}
	if _, err := svc.RegisterPage(ctx, module, "matter-clock", bad); codeOf(err) != domain.CodeValidation {
		t.Fatalf("module page covered a core screen: %v", err)
	}
	if _, err := svc.RegisterPage(ctx, module, "matter-clock", pg); err != nil {
		t.Fatal(err)
	}
	hits, _ := svc.SearchTopics(ctx, staff, "chronograph", "")
	if len(hits) != 1 || hits[0].ID != "matter-clock.start" {
		t.Fatalf("module page not in guide search: %+v", hits)
	}
	if _, err := svc.Topic(ctx, staff, "matter-clock.start"); err != nil {
		t.Fatal(err)
	}
	// Update replaces the pages; disable hides them; uninstall removes them.
	if _, err := svc.ReplacePages(ctx, module, "matter-clock", []PageInput{{ID: "v2", Title: "Matter clock 2", Markdown: "New version."}}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Topic(ctx, staff, "matter-clock.start"); codeOf(err) != domain.CodeNotFound {
		t.Fatalf("old version's page survived the update: %v", err)
	}
	if err := svc.SetModuleEnabled(ctx, "matter-clock", false); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Topic(ctx, staff, "matter-clock.v2"); codeOf(err) != domain.CodeNotFound {
		t.Fatalf("disabled module's page shows: %v", err)
	}
	if err := svc.SetModuleEnabled(ctx, "matter-clock", true); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Topic(ctx, staff, "matter-clock.v2"); err != nil {
		t.Fatalf("re-enabled page hidden: %v", err)
	}
	if err := svc.RemoveModule(ctx, "matter-clock"); err != nil {
		t.Fatal(err)
	}
	if pages, _ := svc.ModulePages(ctx, admin, "matter-clock"); len(pages) != 0 {
		t.Fatal("uninstall left pages")
	}
}

func TestTopicSearchFindsScreensByWords(t *testing.T) {
	svc := newSvc(t, fakeSettings{})
	hits, err := svc.SearchTopics(context.Background(), staff, "time increment", "")
	if err != nil || len(hits) == 0 || hits[0].ID != "admin-time_billing" {
		t.Fatalf("search by words on the screen: %+v %v", hits, err)
	}
	hits, _ = svc.SearchTopics(context.Background(), staff, "", "/billing/invoices/0190")
	if len(hits) != 1 || hits[0].ID != "billing-invoice" {
		t.Fatalf("screen lookup: %+v", hits)
	}
}

// AC-028: llms.txt holds the product, version and agent pointers; the firm name only
// when shown; never a firm record.
func TestLLMsTxt(t *testing.T) {
	s := fakeSettings{"llms.show_firm_name": "true", "firm.name": "Synthetic Firm LLP", "llms.firm_paragraph": "We practice probate law.\nCall us."}
	svc := newSvc(t, s)
	out := svc.LLMsTxt(context.Background(), "https://firm.example")
	for _, want := range []string{"version 1.2.3", "Synthetic Firm LLP", "https://firm.example/api/v1/openapi.json", "https://firm.example/mcp", "bearer token", "We practice probate law. Call us."} {
		if !strings.Contains(out, want) {
			t.Fatalf("llms.txt lacks %q:\n%s", want, out)
		}
	}
	s["llms.show_firm_name"] = "false"
	if out := svc.LLMsTxt(context.Background(), "https://firm.example"); strings.Contains(out, "Synthetic Firm LLP") {
		t.Fatal("hidden firm name shown")
	}
}

type fakeFiles map[domain.ID]domain.ID

func (f fakeFiles) CurrentVersion(_ context.Context, p domain.Principal, file domain.ID) (domain.ID, error) {
	if p.HasRole(domain.RoleAccountant) {
		return "", domain.Forbidden("files")
	}
	v, ok := f[file]
	if !ok {
		return "", domain.NotFound("file")
	}
	return v, nil
}

// PRD 8.11 image and video items: images are uploaded files only (the CSP allows
// same-origin images), file-backed items need a readable file with a version, and
// MediaURL is the versioned download route resolved as the viewer.
func TestMediaItems(t *testing.T) {
	ctx := context.Background()
	title := "Screens"
	pic, noVer := domain.ID("0190c000-0000-7000-8000-0000000000f1"), domain.ID("0190c000-0000-7000-8000-0000000000f2")
	ptr := func(id domain.ID) **domain.ID { p := &id; return &p }
	image, video, name, link := "image", "video", "Matter screen", "https://cdn.example/logo.png"

	bare := newSvc(t, fakeSettings{})
	sec, err := bare.CreateSection(ctx, admin, SectionInput{Title: &title})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bare.CreateItem(ctx, admin, ItemInput{SectionID: &sec.ID, Title: &name, Kind: &image, FileID: ptr(pic)}); codeOf(err) != domain.CodeValidation {
		t.Fatalf("file item without a files service: %v", err)
	}

	svc := newSvc(t, fakeSettings{})
	svc.d.Files = fakeFiles{pic: "0190c000-0000-7000-8000-0000000000v1", noVer: ""}
	sec, err = svc.CreateSection(ctx, admin, SectionInput{Title: &title})
	if err != nil {
		t.Fatal(err)
	}
	for what, in := range map[string]ItemInput{
		"image link":   {SectionID: &sec.ID, Title: &name, Kind: &image, Body: &link},
		"unknown file": {SectionID: &sec.ID, Title: &name, Kind: &image, FileID: ptr("0190c000-0000-7000-8000-0000000000ff")},
		"no version":   {SectionID: &sec.ID, Title: &name, Kind: &video, FileID: ptr(noVer)},
	} {
		if _, err := svc.CreateItem(ctx, admin, in); codeOf(err) != domain.CodeValidation {
			t.Fatalf("%s: %v", what, err)
		}
	}
	it, err := svc.CreateItem(ctx, admin, ItemInput{SectionID: &sec.ID, Title: &name, Kind: &image, FileID: ptr(pic)})
	if err != nil {
		t.Fatal(err)
	}
	src, ok, err := svc.MediaURL(ctx, staff, it)
	if err != nil || !ok || src != "/api/v1/files/"+string(pic)+"/versions/0190c000-0000-7000-8000-0000000000v1/download" {
		t.Fatalf("media url: %q %v %v", src, ok, err)
	}
	acct := domain.Principal{UserID: "c", Roles: []domain.Role{domain.RoleAccountant}}
	if src, ok, err := svc.MediaURL(ctx, acct, it); err != nil || ok || src != "" {
		t.Fatalf("viewer without file access: %q %v %v", src, ok, err)
	}
	if !strings.Contains(CSP, "img-src 'self' data:;") {
		t.Fatalf("CSP and image sources disagree: %s", CSP)
	}
}

// A fenced block is kept line for line and escaped, so a prompt can be copied whole.
func TestMarkdownFencedBlock(t *testing.T) {
	got := RenderMarkdown("Paste this:\n\n```\n1. Keep **these** lines.\n<script>x</script>\n```\nAfter.")
	want := "<p>Paste this:</p>\n<pre><code>1. Keep **these** lines.\n&lt;script&gt;x&lt;/script&gt;</code></pre>\n<p>After.</p>\n"
	if got != want {
		t.Fatalf("got %q", got)
	}
	// An unclosed fence stays ordinary text instead of swallowing the page.
	got = RenderMarkdown("Before.\n\n```\n### Heading\nAfter.")
	if strings.Contains(got, "<pre>") || !strings.Contains(got, "<h4>Heading</h4>") {
		t.Fatalf("unclosed fence: %q", got)
	}
	if p := PlainText("Line one.\n```\nkept **bold**\n```"); p != "Line one.\nkept bold" {
		t.Fatalf("plain text: %q", p)
	}
}

// The guides name the matter's attorney the way the matter screen does, and their
// screen paths match the screens as they are now.
func TestGuideTermsAndScreenPaths(t *testing.T) {
	g, err := LoadGuide()
	if err != nil {
		t.Fatal(err)
	}
	for _, topic := range g.Topics() {
		if strings.Contains(strings.ToLower(topic.Markdown), "responsible attorney") {
			t.Errorf("topic %s says responsible attorney; the matter screen says Lead attorney", topic.ID)
		}
		for _, stale := range []string{"Matter screen > Files", "Matter screen > Close"} {
			if strings.HasPrefix(topic.Where, stale) && !strings.HasPrefix(topic.Where, "Matter screen > Close matter") {
				t.Errorf("topic %s still says where: %s", topic.ID, topic.Where)
			}
		}
	}
	for id, want := range map[string]string{
		"files-matter": "Matter screen > Documents > Open files", "practice-close": "Matter screen > Close matter",
		"trust-matter": "Matter screen > Trust > Open trust ledger",
	} {
		if topic, _ := g.Topic(id); topic.Where != want {
			t.Errorf("topic %s where: %q, want %q", id, topic.Where, want)
		}
	}
	topic, ok := g.Topic("billing-admin")
	if !ok {
		t.Fatal("no topic for the billing parts of the Administrative page")
	}
	text := PlainText(topic.Markdown)
	for _, must := range []string{"Time and billing", "Payments", "Migration import", "Opening invoices", "CSV upload", "Commit after preview", "Starting invoice number"} {
		if !strings.Contains(text, must) {
			t.Errorf("billing-admin topic does not cover %q", must)
		}
	}
}

// TestModuleGuidesUseTheManifestModuleID: guide writes and reads refuse a module id the
// manifest pattern refuses, such as a 64-character id.
func TestModuleGuidesUseTheManifestModuleID(t *testing.T) {
	long := "a" + strings.Repeat("b", 63)
	admin := domain.Principal{UserID: "admin", Roles: []domain.Role{domain.RoleAdmin}}
	if err := moduleWriter(admin, long); err == nil {
		t.Fatal("a 64-character module id passed the guide write check")
	}
	if err := moduleReader(admin, long); err == nil {
		t.Fatal("a 64-character module id passed the guide read check")
	}
	if err := moduleWriter(admin, "matter-clock"); err != nil {
		t.Fatalf("matter-clock: %v", err)
	}
}

func TestDecisionModelGuides(t *testing.T) {
	g, err := LoadGuide()
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"doc-tender-category-model", "doc-tender-cloud"} {
		if topic, ok := g.Topic(id); !ok || topic.Path() != "/help/topics/"+id {
			t.Errorf("missing decision model guide %s", id)
		}
	}
}
