package help

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"html"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/settings"
)

func guideForTest(t *testing.T) *Guide {
	t.Helper()
	g, err := LoadGuide()
	if err != nil {
		t.Fatal(err)
	}
	return g
}

type asked struct {
	question string
	topics   []string
}

func staffQuestions(t *testing.T, file string) []asked {
	t.Helper()
	raw, err := os.ReadFile("testdata/" + file)
	if err != nil {
		t.Fatal(err)
	}
	var out []asked
	for _, line := range strings.Split(string(raw), "\n") {
		if part := strings.Split(line, "|"); len(part) > 1 && !strings.HasPrefix(line, "#") {
			out = append(out, asked{strings.TrimSpace(part[len(part)-2]), strings.Fields(part[len(part)-1])})
		}
	}
	return out
}

// The help desk finds the right part of the guide for questions as staff type them, and
// sends little enough of it for a small local model.
func TestHelpDeskFindsTheRightSections(t *testing.T) {
	svc := newSvc(t, fakeSettings{})
	missed, first := 0, 0
	qs := staffQuestions(t, "questions.txt")
	for _, q := range qs {
		b, err := svc.Brief(context.Background(), staff, Question{Text: q.question})
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, p := range b.Passages {
			got = append(got, p.TopicID+"/"+p.Heading)
		}
		at := slices.IndexFunc(b.Passages, func(p Passage) bool { return slices.Contains(q.topics, p.TopicID) })
		if at < 0 {
			missed++
			t.Errorf("%q: want one of %v, got %v", q.question, q.topics, got)
		} else if at == 0 {
			first++
		}
		if most := map[bool]int{true: 9000, false: 15000}[!strings.Contains(b.Prompt, "The start page:")]; len(b.Prompt) > most { // the start page goes along when the search isn't sure
			t.Errorf("%q sends %d characters", q.question, len(b.Prompt))
		}
	}
	t.Logf("%d of %d questions found their section, %d of them first", len(qs)-missed, len(qs), first)
}

// The questions here were written without the guide at hand, so they show how the search
// does with words nobody tuned it for.
func TestHelpDeskFindsEverydayQuestions(t *testing.T) {
	svc := newSvc(t, fakeSettings{})
	var missed []string
	qs := staffQuestions(t, "everyday_questions.txt")
	for _, q := range qs {
		b, err := svc.Brief(context.Background(), staff, Question{Text: q.question})
		if err != nil {
			t.Fatal(err)
		}
		if !slices.ContainsFunc(b.Passages, func(p Passage) bool { return slices.Contains(q.topics, p.TopicID) }) {
			missed = append(missed, q.question)
		}
		for _, id := range q.topics {
			if _, ok := svc.Guide().Topic(id); !ok {
				t.Errorf("%q wants the topic %s, which isn't in the guide", q.question, id)
			}
		}
	}
	t.Logf("%d of %d everyday questions found their section", len(qs)-len(missed), len(qs))
	if len(missed)*10 > len(qs) {
		t.Errorf("more than one in ten missed:\n%s", strings.Join(missed, "\n"))
	}
}

// Every line of asks/ is for a section the guide has. A heading that was renamed has to be
// renamed there too, or its questions are lost.
func TestAsksMatchTheGuide(t *testing.T) {
	g := guideForTest(t)
	for _, topic := range g.Topics() {
		for _, p := range passages(topic) {
			delete(topic.asks, p.Heading)
		}
		for heading := range topic.asks {
			t.Errorf("asks/ has questions for %q in topic %s, which has no such section", heading, topic.ID)
		}
	}
	entries, err := fs.ReadDir(asksFS, "asks")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		raw, _ := fs.ReadFile(asksFS, "asks/"+e.Name())
		for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
			id, _, _ := strings.Cut(line, " |")
			if _, ok := g.Topic(id); !ok {
				t.Errorf("asks/%s has questions for the topic %s, which isn't in the guide", e.Name(), id)
			}
		}
	}
}

// A new setting reaches the guide by itself, and so the help desk: its page is made from
// the settings registry. A setting on a tab without a topic fails here.
func TestEverySettingIsInTheGuide(t *testing.T) {
	g := guideForTest(t)
	have := map[string]bool{}
	for _, topic := range g.Topics() {
		for _, s := range topic.Settings {
			have[s.Key] = true
			if !strings.Contains(topic.Markdown, "**"+s.Label+":**") {
				t.Errorf("topic %s doesn't show the setting %s", topic.ID, s.Label)
			}
		}
	}
	for _, d := range settings.Definitions() {
		if !have[d.Key] {
			t.Errorf("setting %s (%s) has no guide page: give tab %s a topic in internal/help/guide with tab: %s", d.Key, d.Label, d.Tab, d.Tab)
		}
	}
}

// Other work isn't slowed down or steered by the guide.
func TestHelpDeskStaysOutOfOtherWork(t *testing.T) {
	svc := newSvc(t, fakeSettings{})
	raw, err := os.ReadFile("testdata/not_questions.txt")
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if strings.HasPrefix(line, "#") {
			continue
		}
		if b, err := svc.Brief(context.Background(), staff, Question{Text: line}); err != nil || b.Prompt != "" {
			t.Errorf("%q brought %d characters of the guide (%v)", line, len(b.Prompt), err)
		}
	}
}

// Every topic says in one sentence what it is and who can open it, and is cut into
// sections short enough to send with a question.
func TestEveryTopicIsReadyForTheHelpDesk(t *testing.T) {
	g := guideForTest(t)
	for _, topic := range g.Topics() {
		if topic.Summary == "" {
			t.Errorf("topic %s has no summary: in its comment line", topic.ID)
		}
		if len(topic.Roles) == 0 {
			t.Errorf("topic %s has no roles: in its comment line", topic.ID)
		}
		for _, r := range topic.Roles {
			if !slices.Contains([]string{string(domain.RoleAdmin), string(domain.RoleAttorney), string(domain.RoleStaff), string(domain.RoleAccountant)}, r) {
				t.Errorf("topic %s names an unknown role %q", topic.ID, r)
			}
		}
		for _, p := range passages(topic) {
			if len(p.Text) > 1700 {
				t.Errorf("topic %s, section %q is %d characters; split it", topic.ID, p.Heading, len(p.Text))
			}
		}
		for _, m := range mdLink.FindAllStringSubmatch(topic.Markdown, -1) {
			if id, ok := strings.CutPrefix(m[mdLink.SubexpIndex("href")], "/help/topics/"); ok {
				if _, found := g.Topic(id); !found {
					t.Errorf("topic %s links to %s, which isn't in the guide", topic.ID, id)
				}
			}
		}
	}
}

// The guide never names a button, field or page that the product doesn't have: every
// bold name is in a template, a script or a Go file, letter for letter.
func TestGuideNamesOnlyWhatIsOnTheScreens(t *testing.T) {
	flat := func(s string) string {
		s = strings.NewReplacer("’", "'", "…", "...", `\u0026`, "&", `\"`, `"`).Replace(html.UnescapeString(s))
		return strings.ToLower(strings.Join(strings.Fields(s), " "))
	}
	var all strings.Builder
	root := filepath.Join("..", "..")
	for _, dir := range []string{"web", "internal"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(name string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || strings.Contains(name, "_test.") || strings.Contains(name, "testdata") {
				return err
			}
			if slices.Contains([]string{".html", ".js", ".go", ".json"}, filepath.Ext(name)) {
				raw, err := os.ReadFile(name)
				all.Write(raw)
				all.WriteByte('\n')
				return err
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	source := flat(all.String())
	if len(source) < 1<<20 {
		t.Skip("the product's source isn't here")
	}
	bare := flat(regexp.MustCompile(`<[^<>]+>|\{\{[^{}]*\}\}`).ReplaceAllString(all.String(), ""))
	core, err := ParseGuide(guideFS, "guide") // without the settings, whose names are the registry's own
	if err != nil {
		t.Fatal(err)
	}
	for _, topic := range core.Topics() {
		for _, m := range mdBold.FindAllStringSubmatch(topic.Markdown, -1) {
			name := strings.TrimRight(flat(mdLink.ReplaceAllString(m[1], "$1")), ".:,")
			if !strings.Contains(source, name) && !strings.Contains(bare, name) {
				t.Errorf("topic %s names **%s**, which no screen has", topic.ID, m[1])
			}
		}
	}
}

func withClockModule(t *testing.T) *Service {
	t.Helper()
	svc := newSvc(t, fakeSettings{})
	if _, err := svc.ReplacePages(context.Background(), admin, "matter-clock", []PageInput{
		{ID: "start", Title: "Matter clock basics", Markdown: "Open the **Clock** tab.\n\n### Wind the chronograph\nPress **Wind** twice.", Covers: []string{"/modules/matter-clock/tabs/clock"}},
		{ID: "agents", Title: "Agent endpoints", Markdown: "POST a chronograph."},
	}); err != nil {
		t.Fatal(err)
	}
	return svc
}

// A bot answers about a module only while the firm has it on.
func TestHelpDeskKnowsTheModulesTurnedOn(t *testing.T) {
	ctx := context.Background()
	svc := withClockModule(t)
	q := Question{Text: "how do I wind the chronograph?"}
	b, err := svc.Brief(ctx, staff, q)
	if err != nil {
		t.Fatal(err)
	}
	if len(b.Passages) == 0 || b.Passages[0].TopicID != "matter-clock.start" || b.Passages[0].Heading != "Wind the chronograph" {
		t.Fatalf("got %+v", b.Passages)
	}
	for _, want := range []string{"Modules turned on here: matter-clock.", "(/modules/matter-clock/tabs/clock)", "The person's role: staff."} {
		if !strings.Contains(b.Prompt, want) {
			t.Errorf("the briefing lacks %q", want)
		}
	}
	if err := svc.SetModuleEnabled(ctx, "matter-clock", false); err != nil {
		t.Fatal(err)
	}
	if b, err = svc.Brief(ctx, staff, q); err != nil || strings.Contains(b.Prompt, "Press **Wind**") || !strings.Contains(b.Prompt, "Modules turned on here: none.") {
		t.Fatalf("a module that is off is still in the briefing (%v)", err)
	}
	if _, err := svc.Brief(ctx, client, q); codeOf(err) != domain.CodeNotFound {
		t.Fatalf("a client reached the help desk: %v", err)
	}
}

// A module without help pages is still named as turned on.
func TestHelpDeskNamesAModuleWithoutHelpPages(t *testing.T) {
	ctx := context.Background()
	svc := withClockModule(t)
	if err := svc.SetModuleEnabled(ctx, "quiet-module", true); err != nil {
		t.Fatal(err)
	}
	b, err := svc.Brief(ctx, staff, Question{Text: "how do I wind the chronograph?"})
	if err != nil || !strings.Contains(b.Prompt, "Modules turned on here: matter-clock, quiet-module.") {
		t.Fatalf("%v %s", err, b.Prompt)
	}
}

// When a module moves a screen, the next answer links to the new place.
func TestHelpDeskFollowsAModulesScreenThatMoved(t *testing.T) {
	ctx := context.Background()
	svc := withClockModule(t)
	q := Question{Text: "how do I wind the chronograph?"}
	if _, err := svc.Brief(ctx, staff, q); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ReplacePages(ctx, admin, "matter-clock", []PageInput{
		{ID: "start", Title: "Matter clock basics", Markdown: "Open the **Clock** tab.\n\n### Wind the chronograph\nPress **Wind** twice.", Covers: []string{"/modules/matter-clock/tabs/watch"}},
		{ID: "agents", Title: "Agent endpoints", Markdown: "POST a chronograph."},
	}); err != nil {
		t.Fatal(err)
	}
	b, err := svc.Brief(ctx, staff, q)
	if err != nil || !strings.Contains(b.Prompt, "(/modules/matter-clock/tabs/watch)") || strings.Contains(b.Prompt, "/tabs/clock)") {
		t.Fatalf("%v %s", err, b.Prompt)
	}
}

// Turning two-factor on for oneself and requiring it of everyone are two screens. The one
// that the question means comes first.
func TestHelpDeskTellsOnesOwnTwoFactorFromTheFirmsRule(t *testing.T) {
	svc := newSvc(t, fakeSettings{})
	for text, topic := range map[string]string{
		"How do I turn on two-factor sign-in?":     "profile",
		"how do i turn on two factor":              "profile",
		"set up mfa":                               "profile",
		"enable 2fa":                               "profile",
		"require two-factor for all the attorneys": "admin-security",
		"make everyone use two factor":             "admin-security",
	} {
		b, err := svc.Brief(context.Background(), admin, Question{Text: text})
		if err != nil || len(b.Passages) == 0 || b.Passages[0].TopicID != topic {
			t.Errorf("%q: want %s first, got %+v (%v)", text, topic, b.Passages, err)
		}
	}
}

// A bot that can offer to do a thing does so, and isn't told to recite the steps for it.
func TestHelpDeskLeavesWhatABotCanDoToTheBot(t *testing.T) {
	ctx := context.Background()
	svc := newSvc(t, fakeSettings{})
	for text, guide := range map[string]bool{
		"Add a task to call the clerk tomorrow":                                          false,
		"can you mark the task about the letter done?":                                   false,
		"Remember that I like short letters":                                             false,
		"Remind me to file the answer on Friday":                                         false,
		"call the Pruitts, order toner, file the deed, get the trust ready for Thursday": false,
		"how do I add a task?":                                                           true,
		"remind me how to void an invoice":                                               true,
		"can you show me where to add a task?":                                           true,
		"bank file keeps getting rejected":                                               true,
		"what is the difference between a bot and chat":                                  true,
	} {
		b, err := svc.Brief(ctx, staff, Question{Text: text, Offers: true})
		if err != nil || (b.Prompt != "") != guide {
			t.Errorf("%q: guide %v, want %v (%v)", text, b.Prompt != "", guide, err)
		}
	}
	if b, err := svc.Brief(ctx, staff, Question{Text: "Add a task to a matter"}); err != nil || b.Prompt == "" {
		t.Errorf("AI Chat can't add a task, so it has to say how (%v)", err)
	}
}

func TestHelpDeskFollowsTheConversationAndTheScreen(t *testing.T) {
	ctx := context.Background()
	svc := newSvc(t, fakeSettings{})
	b, err := svc.Brief(ctx, staff, Question{Text: "and can I undo that?", Before: "How do I void an invoice?"})
	if err != nil || len(b.Passages) == 0 || b.Passages[0].TopicID != "billing-invoice" {
		t.Fatalf("follow-up: %v %+v", err, b.Passages)
	}
	b, err = svc.Brief(ctx, staff, Question{Text: "what is this page for?", Screen: "/trust/replenishment"})
	if err != nil || len(b.Passages) == 0 || b.Passages[0].TopicID != "trust-replenishment" || !strings.Contains(b.Prompt, "They're on the Trust Replenishment screen.") {
		t.Fatalf("screen: %v %+v", err, b.Passages)
	}
	b, err = svc.Brief(ctx, staff, Question{Text: "how do I flibbertigibbet the zorgon?"})
	if err != nil || len(b.Passages) != 0 || !strings.Contains(b.Prompt, "No section of the guide matches") {
		t.Fatalf("unknown: %v %+v", err, b.Passages)
	}
}

// An answer keeps the links that lead somewhere and loses the ones that don't.
func TestHelpDeskTakesOutLinksToPagesThatAreNotThere(t *testing.T) {
	svc := newSvc(t, fakeSettings{})
	b, err := svc.Brief(context.Background(), staff, Question{Text: "How do I void an invoice?"})
	if err != nil {
		t.Fatal(err)
	}
	got := b.Clean("Open [Invoices](/billing/invoices), then [Void center](/billing/void-center). See [Help](/help/topics/billing-invoice), [Mail](/admin?tab=notifications_mail) and [IRS](https://www.irs.gov/).")
	want := "Open [Invoices](/billing/invoices), then Void center. See [Help](/help/topics/billing-invoice), [Mail](/admin?tab=notifications_mail) and [IRS](https://www.irs.gov/)."
	if got != want {
		t.Fatalf("got %s", got)
	}
	if same := (Briefing{}).Clean("[x](/nowhere)"); same != "[x](/nowhere)" {
		t.Fatalf("an answer without the guide was changed: %s", same)
	}
}

// The guide is also an Open Knowledge Format bundle: every topic is a concept with a type,
// every folder has a listing, and every link between files leads to a file.
func TestGuideIsAnOKFBundle(t *testing.T) {
	svc := withClockModule(t)
	files, err := svc.Bundle(context.Background(), staff)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(files["index.md"], "---\nokf_version: \"0.3\"\n") {
		t.Fatalf("index.md: %.80s", files["index.md"])
	}
	if n := len(svc.Guide().Topics()); len(files) < n+len(svc.Guide().Chapters) {
		t.Fatalf("%d files for %d topics", len(files), n)
	}
	link := regexp.MustCompile(`\]\(([^)\s]+)\)`)
	for name, text := range files {
		if path.Base(name) != "index.md" {
			head, _, ok := strings.Cut(strings.TrimPrefix(text, "---\n"), "\n---\n")
			if !ok || !strings.HasPrefix(text, "---\n") {
				t.Errorf("%s has no front matter", name)
			}
			seen := map[string]bool{}
			for _, line := range strings.Split(head, "\n") {
				key, value, _ := strings.Cut(line, ": ")
				if seen[key] {
					t.Errorf("%s: two %s keys", name, key)
				}
				seen[key] = true
				if key != "generated" && !json.Valid([]byte(value)) {
					t.Errorf("%s: %s isn't quoted: %s", name, key, value)
				}
			}
			if !seen["type"] || !seen["title"] || !seen["description"] {
				t.Errorf("%s lacks a type, title or description", name)
			}
		} else if name != "index.md" && strings.HasPrefix(text, "---") {
			t.Errorf("%s: only the listing at the top may have front matter", name)
		}
		for _, m := range link.FindAllStringSubmatch(text, -1) {
			if strings.Contains(m[1], ":") {
				continue
			}
			to := path.Join(path.Dir(name), m[1])
			if strings.HasSuffix(m[1], "/") {
				to += "/index.md"
			}
			if _, ok := files[to]; !ok {
				t.Errorf("%s links to %s, which isn't in the bundle", name, m[1])
			}
		}
	}
	if !strings.Contains(files["modules/matter-clock/start.md"], `type: "Module Guide"`) {
		t.Error("a module that is on isn't in the bundle")
	}
	raw, err := svc.BundleZip(context.Background(), staff)
	if err != nil {
		t.Fatal(err)
	}
	z, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil || len(z.File) != len(files) {
		t.Fatalf("zip: %v", err)
	}
	if _, err := svc.BundleZip(context.Background(), client); codeOf(err) != domain.CodeNotFound {
		t.Fatalf("a client got the bundle: %v", err)
	}
}
