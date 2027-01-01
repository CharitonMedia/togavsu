package help

import (
	"cmp"
	"context"
	"regexp"
	"slices"
	"sort"
	"strings"
)

// StartID is the topic that leads to every other one, for a person and for a bot. A bot
// that isn't given the answer with a question goes there and opens pages from it.
const StartID = "start"

// notHereID is the topic about what Togavsu doesn't do. The other two say which module does what.
const (
	notHereID     = "not-here"
	whichModuleID = "which-module"
	modulesListID = "modules-list"
)

// firmChapter heads what the firm wrote on Administrative > Help.
const firmChapter = "Your firm's own help"

// firmHelpID is the name by which a model opens all that the firm wrote. Even a title there
// can name a client, so a model has to ask before it is shown any of it.
const firmHelpID = "firm-help"

// HelpID names a firm help section, on the Help page and to a bot.
func (s Section) HelpID() string {
	id := strings.ReplaceAll(string(s.ID), "-", "")
	if len(id) > fixed.FirmID {
		id = id[len(id)-fixed.FirmID:]
	}
	return "firm-" + id
}

// FirmTopics is the firm's own help, one topic for each section and one heading for each item.
func (s *Service) FirmTopics(ctx context.Context) (Chapter, error) {
	ch := Chapter{Title: firmChapter}
	sections, err := s.d.Store.Sections(ctx)
	if err != nil {
		return ch, err
	}
	items, err := s.d.Store.Items(ctx, "")
	if err != nil {
		return ch, err
	}
	sort.SliceStable(sections, func(i, j int) bool { return sections[i].SortOrder < sections[j].SortOrder })
	sort.SliceStable(items, func(i, j int) bool { return items[i].SortOrder < items[j].SortOrder })
	for _, sec := range sections {
		var body strings.Builder
		for _, it := range items {
			if it.SectionID != sec.ID {
				continue
			}
			body.WriteString("### " + oneLine(it.Title) + "\n")
			if it.Kind == "text" {
				body.WriteString(strings.TrimSpace(it.Body) + "\n\n")
			} else {
				body.WriteString("This is " + map[string]string{"video": "a video", "image": "a picture"}[it.Kind] + " on the Help & Training page.\n\n")
			}
		}
		if body.String() == "" {
			continue
		}
		ch.Topics = append(ch.Topics, Topic{ID: sec.HelpID(), Title: oneLine(sec.Title), Chapter: ch.Title, Firm: true, Where: "Help & Training > " + firmChapter,
			Markdown: strings.TrimSpace(body.String()), Summary: "Written by this firm's administrator."})
	}
	return ch, nil
}

// openFence opens the block in which a model names the pages it wants to read.
const openFence = "```guide"

// Briefing is what a model is given with one question so it can answer as the help desk.
type Briefing struct {
	// Prompt holds the rules and the sections. It is empty for a message that doesn't look
	// like a question about the software, such as a letter to write.
	Prompt   string
	Passages []Passage
	known    map[string]bool
	topics   []Topic
	index    *index
	q        Question
	opened   int
	firm     bool
}

// HoldsFirmHelp reports whether something that the firm wrote itself goes to the model. The
// conversation is then as private as one about a client.
func (b *Briefing) HoldsFirmHelp() bool { return b.firm }

var pageName = regexp.MustCompile(`[a-z0-9][a-z0-9_.-]*`)

// Wants reads which pages an answer asks for, and gives the rest of the answer.
func (b Briefing) Wants(answer string) (rest string, pages []string) {
	before, block, asks := strings.Cut(answer, openFence)
	if !asks || b.topics == nil {
		return answer, nil
	}
	block, after, _ := strings.Cut(block, "```")
	for _, line := range strings.FieldsFunc(block, func(r rune) bool { return r == '\n' || r == ',' }) {
		line = strings.ToLower(strings.TrimSpace(line))
		if _, id, ok := strings.Cut(line, "/help/topics/"); ok {
			line = id
		}
		if name := pageName.FindString(line); name != "" && !slices.Contains(pages, name) && len(pages) < fixed.AskOpen {
			pages = append(pages, name)
		}
	}
	return strings.TrimSpace(before + after), pages
}

// Open gives the pages that a model asked for, to add to what it was given. It is empty when
// the model has opened enough, or named no page.
func (b *Briefing) Open(names []string) string {
	if len(names) == 0 || b.opened == fixed.AskRounds {
		return ""
	}
	b.opened++
	var w strings.Builder
	w.WriteString("--- PAGES OF THE TOGAVSU GUIDE THAT YOU OPENED ---\n")
	for _, name := range names {
		t, ok := topicNamed(b.topics, name)
		switch {
		case name == StartID:
			w.WriteString(startMap(b.topics))
		case name == firmHelpID && slices.ContainsFunc(b.topics, func(t Topic) bool { return t.Firm }):
			b.firm = true
			w.WriteString(b.index.page(allFirmHelp(b.topics), b.q))
		case !ok:
			w.WriteString("\nThere is no page called " + name + ".\n")
		default:
			b.firm = b.firm || t.Firm
			w.WriteString(b.index.page(t, b.q))
		}
	}
	w.WriteString("--- END OF THE PAGES ---\nNow answer the person's message by the same rules. ")
	if b.opened < fixed.AskRounds {
		w.WriteString("If the answer is on another page, you can open pages once more.")
	} else {
		w.WriteString("You can't open more pages. If the answer isn't here, say that the guide doesn't have it and link the closest page.")
	}
	return w.String() + "\n"
}

// allFirmHelp is all that the firm wrote, as one page.
func allFirmHelp(topics []Topic) Topic {
	all := Topic{ID: firmHelpID, Title: firmChapter, Firm: true}
	for _, t := range topics {
		if t.Firm {
			all.Markdown += t.Markdown + "\n\n"
		}
	}
	return all
}

func topicNamed(topics []Topic, id string) (Topic, bool) {
	for _, t := range topics {
		if t.ID == id {
			return t, true
		}
	}
	return Topic{}, false
}

// page is one page of the guide for a model: the sections closest to the question, in the
// page's own order, and the names of those there was no room for.
func (x *index) page(t Topic, q Question) string {
	parts := passages(t)
	rank := map[string]int{}
	hits, _ := x.rank(q, "")
	for i, h := range hits {
		if h.TopicID == t.ID || t.ID == firmHelpID && h.firm {
			if _, ok := rank[h.Heading+h.Text]; !ok {
				rank[h.Heading+h.Text] = len(hits) - i
			}
		}
	}
	order := make([]int, len(parts))
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(i, j int) bool {
		return rank[parts[order[i]].Heading+parts[order[i]].Text] > rank[parts[order[j]].Heading+parts[order[j]].Text]
	})
	var used int
	take := map[int]bool{}
	for _, i := range order {
		if used+len(parts[i].Text) <= fixed.AskPage {
			used += len(parts[i].Text)
			take[i] = true
		}
	}
	var w strings.Builder
	var left []string
	for i, p := range parts {
		if take[i] {
			w.WriteString(p.forModel())
		} else if p.Heading != "" && !slices.Contains(left, p.Heading) {
			left = append(left, p.Heading)
		}
	}
	if len(left) > 0 {
		w.WriteString("\nAlso on the page " + t.Title + ": " + strings.Join(left, "; ") + ".\n")
	}
	return w.String()
}

// startMap is the start page as a model reads it: what people want to do, each with the page
// that has it and the name to open that page by.
func startMap(topics []Topic) string {
	var w strings.Builder
	w.WriteString("\nThe start page: every page of the guide, by what a person wants to do. The name to open a page by is in parentheses.\n")
	for _, t := range topics {
		if t.ID != StartID {
			continue
		}
		first := true
		for _, p := range passages(t) {
			if first { // it is about reading the page
				first = false
				continue
			}
			w.WriteString("\n" + p.Heading + "\n" + mdLink.ReplaceAllStringFunc(p.Text, func(m string) string {
				part := mdLink.FindStringSubmatch(m)
				if id, ok := strings.CutPrefix(part[mdLink.SubexpIndex("href")], "/help/topics/"); ok {
					return part[mdLink.SubexpIndex("text")] + " (" + id + ")"
				}
				return part[mdLink.SubexpIndex("text")]
			}) + "\n")
		}
	}
	w.WriteString(modulePages(topics))
	return w.String()
}

// modulePages lists the pages of the modules turned on here, and says how to open the firm's
// own help when there is some.
func modulePages(topics []Topic) string {
	var w strings.Builder
	chapter := ""
	for _, t := range topics {
		if t.Module == "" || strings.HasSuffix(t.ID, ".agents") {
			continue
		}
		if t.Chapter != chapter {
			chapter = t.Chapter
			w.WriteString("\n" + chapter + "\n")
		}
		w.WriteString("- " + t.Title + " (" + t.ID + ")\n")
	}
	if slices.ContainsFunc(topics, func(t Topic) bool { return t.Firm }) {
		w.WriteString("\n" + firmHelpLine)
	}
	return w.String()
}

const firmHelpLine = "How this office does things, written by its own administrator (" + firmHelpID + ")\n"

// Opener shows a reply to the person as it is written, but never a block that asks for pages.
type Opener struct {
	Show func(string)
	// Fence opens the block that is never shown. Empty means a block that asks for pages.
	Fence string
	held  string
	shut  bool
}

// Add takes the next piece of the reply.
func (o *Opener) Add(piece string) {
	if o.shut {
		return
	}
	o.held += piece
	fence := cmp.Or(o.Fence, openFence)
	if before, _, found := strings.Cut(o.held, fence); found {
		o.show(before)
		o.held, o.shut = "", true
		return
	}
	var keep int // the end may be the start of a block
	for n := min(len(fence)-1, len(o.held)); n > 0; n-- {
		if strings.HasSuffix(o.held, fence[:n]) {
			keep = n
			break
		}
	}
	o.show(o.held[:len(o.held)-keep])
	o.held = o.held[len(o.held)-keep:]
}

// Next ends one reply, and lets the next one show.
func (o *Opener) Next() {
	if !o.shut {
		o.show(o.held)
	}
	o.held, o.shut = "", false
}

func (o *Opener) show(words string) {
	if words != "" && o.Show != nil {
		o.Show(words)
	}
}
