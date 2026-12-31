package help

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"path"
	"sort"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// The guide as an Open Knowledge Format bundle: a folder of Markdown files with YAML
// front matter that any agent can read (spec 0.3,
// https://github.com/open-knowledge-format/open-knowledge-format/blob/main/SPEC.md).
// It is made from the same source as the Help pages, so the two can't differ, and the
// help desk (ask.go) answers from that source too.

const okfVersion = "0.3"

// okfDir is a chapter's folder in the bundle.
func okfDir(t Topic) string {
	switch {
	case t.Module != "":
		return "modules/" + t.Module
	case t.Firm:
		return "firm-help"
	}
	return slug(t.Chapter)
}

func okfFile(t Topic) string {
	id := strings.TrimPrefix(t.ID, t.Module+".")
	if id == "index" || id == "log" { // names the format keeps for itself
		id += "-page"
	}
	return okfDir(t) + "/" + id + ".md"
}

func okfType(t Topic) string {
	switch {
	case t.ID == StartID:
		return "Start Page"
	case t.Module != "":
		return "Module Guide"
	case t.Firm:
		return "Firm Help"
	case t.Tutorial != "":
		return "Tutorial"
	case t.Tab != "":
		return "Settings Tab"
	case len(t.Templates) > 0 || len(t.Paths) > 0:
		return "Screen"
	}
	return "How-to"
}

// yamlString quotes a value. A JSON string is a YAML string too.
func yamlString(v any) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return `""`
	}
	return strings.TrimSpace(b.String())
}

// summaryOf is a topic's sentence for a listing. A module's page has none of its own, so
// its first sentence stands in.
func summaryOf(t Topic) string {
	if t.Summary != "" {
		return t.Summary
	}
	for _, line := range strings.Split(PlainText(t.Markdown), "\n") {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
			if first, _, ok := strings.Cut(line, ". "); ok {
				return first + "."
			}
			return line
		}
	}
	return t.Title
}

// okfBody turns links to screens and Help pages into links between the bundle's files. A
// link to a page that has no file in the bundle keeps its words and names the path.
func okfBody(t Topic, g *Guide, files map[string]string) string {
	return okfBodyAt(okfDir(t), t, g, files)
}

func okfBodyAt(from string, t Topic, g *Guide, files map[string]string) string {
	md := mdLink.ReplaceAllStringFunc(t.Markdown, func(m string) string {
		part := mdLink.FindStringSubmatch(m)
		text, href := part[mdLink.SubexpIndex("text")], part[mdLink.SubexpIndex("href")]
		if !strings.HasPrefix(href, "/") {
			return m
		}
		id, ok := strings.CutPrefix(href, "/help/topics/")
		if !ok {
			p, query, _ := strings.Cut(href, "?")
			var topic Topic
			if tab, isTab := strings.CutPrefix(query, "tab="); isTab && p == "/admin" {
				topic, ok = g.ForTab(tab)
			} else {
				topic, ok = g.ForPath(p)
			}
			id = topic.ID
		}
		if file := files[id]; ok && file != "" {
			return "[" + text + "](" + relative(from, file) + ")"
		}
		return text + " (`" + href + "`)"
	})
	return strings.ReplaceAll("\n"+md, "\n### ", "\n## ")
}

func relative(dir, file string) string {
	if dir == "" {
		return file
	}
	if path.Dir(file) == dir {
		return path.Base(file)
	}
	return strings.Repeat("../", strings.Count(dir, "/")+1) + file
}

// startHere tells an agent how to get from the top of the bundle to an answer.
const startHere = `# Start here

This bundle answers questions about using Togavsu. To answer one:

1. Find what the person wants to do in the list below, and open the file beside it. In the person's own words, a case is a matter, a bill is an invoice and a client is a contact.
2. If the list doesn't settle it, search the files named questions.md. They hold the ways people ask, each with the file that answers.
3. Read the whole file. x-togavsu-roles says who can open its screen, x-togavsu-where how to get there, and x-togavsu-screens its address.
4. Follow the file's links for a step that it only mentions.
5. Answer from the files alone. If none has the answer, say so. [What Togavsu doesn't do](%s) lists what isn't there.
%s
`

// Bundle returns the bundle's files by path: the core guide with every firm setting, the
// guides of the modules turned on here, and the help that the firm wrote itself. It holds no
// client or matter records.
func (s *Service) Bundle(ctx context.Context, p domain.Principal) (map[string]string, error) {
	if err := staffOnly(p); err != nil {
		return nil, err
	}
	modules, err := s.ModuleTopics(ctx)
	if err != nil {
		return nil, err
	}
	chapters := append(append([]Chapter{}, s.d.Guide.Chapters...), modules...)
	own, err := s.FirmTopics(ctx)
	if err != nil {
		return nil, err
	}
	if len(own.Topics) > 0 {
		chapters = append(chapters, own)
	}
	files := map[string]string{} // topic id -> file
	for _, ch := range chapters {
		for _, t := range ch.Topics {
			files[t.ID] = okfFile(t)
		}
	}
	out := map[string]string{}
	var root strings.Builder
	root.WriteString("---\nokf_version: " + yamlString(okfVersion) +
		"\ntitle: \"Togavsu guide\"\ndescription: " + yamlString("How to use Togavsu, a law firm's practice management software: every screen, setting, role and common job. Use it to answer staff questions about the software, not about law or a client.") +
		"\nlicense: Apache-2.0\nx-togavsu-version: " + yamlString(s.d.Version) + "\n---\n\n")
	if start, ok := s.d.Guide.Topic(StartID); ok {
		_, list, _ := strings.Cut("\n"+start.Markdown, "\n### ")
		_, list, _ = strings.Cut(list, "\n### ") // the first section is about the page in Togavsu
		start.Markdown = "### " + list
		root.WriteString(fmt.Sprintf(startHere, files[notHereID], okfBodyAt("", start, s.d.Guide, files)))
	}
	root.WriteString("# Chapters\n\n")
	for _, ch := range chapters {
		if len(ch.Topics) == 0 {
			continue
		}
		dir := okfDir(ch.Topics[0])
		titles := make([]string, len(ch.Topics))
		for i, t := range ch.Topics {
			titles[i] = t.Title
		}
		root.WriteString("* [" + ch.Title + "](" + dir + "/) - " + strings.Join(titles, ", ") + "\n")
		var list strings.Builder
		list.WriteString("# " + ch.Title + "\n\n")
		for _, t := range ch.Topics {
			list.WriteString("* [" + t.Title + "](" + path.Base(files[t.ID]) + ") - " + summaryOf(t) + "\n")
			var b strings.Builder
			b.WriteString("---\ntype: " + yamlString(okfType(t)) + "\ntitle: " + yamlString(t.Title) + "\ndescription: " + yamlString(summaryOf(t)) + "\n")
			if len(t.Keywords) > 0 {
				b.WriteString("tags: " + yamlString(t.Keywords) + "\n")
			}
			b.WriteString("generated: { by: " + yamlString("togavsu/"+s.d.Version) + " }\n")
			for _, extra := range []struct {
				key   string
				value any
				has   bool
			}{
				{"x-togavsu-screens", t.Paths, len(t.Paths) > 0}, {"x-togavsu-where", t.Where, t.Where != ""},
				{"x-togavsu-roles", t.Roles, len(t.Roles) > 0}, {"x-togavsu-module", t.Module, t.Module != ""},
				{"x-togavsu-help", t.Path(), true},
			} {
				if extra.has {
					b.WriteString(extra.key + ": " + yamlString(extra.value) + "\n")
				}
			}
			b.WriteString("---\n\n# " + t.Title + "\n" + okfBody(t, s.d.Guide, files) + "\n")
			out[files[t.ID]] = b.String()
		}
		if asked := okfQuestions(ch, files); asked != "" {
			list.WriteString("* [Questions people ask](questions.md) - The ways people ask about these pages, each with the page that answers.\n")
			out[dir+"/questions.md"] = asked
		}
		out[dir+"/index.md"] = list.String()
	}
	out["index.md"] = root.String()
	return out, nil
}

// okfQuestions lists the ways people ask for each section of a chapter, for an agent that
// looks for a person's own words.
func okfQuestions(ch Chapter, files map[string]string) string {
	var b strings.Builder
	for _, t := range ch.Topics {
		for _, p := range passages(t) {
			asks := t.asks[p.Heading]
			if p.setting || len(asks) == 0 {
				continue
			}
			name := t.Title
			if p.Heading != "" {
				name += ": " + p.Heading
			}
			b.WriteString("* [" + name + "](" + path.Base(files[t.ID]) + ") - " + strings.Join(asks, "; ") + "\n")
		}
	}
	if b.String() == "" {
		return ""
	}
	return "---\ntype: \"Question List\"\ntitle: " + yamlString("Questions about "+ch.Title) + "\ndescription: " + yamlString("The ways people ask about "+ch.Title+", each with the page that answers.") + "\n---\n\n# Questions about " + ch.Title + "\n\n" + b.String()
}

// BundleZip is the bundle as a zip archive with its files under togavsu-guide/.
func (s *Service) BundleZip(ctx context.Context, p domain.Principal) ([]byte, error) {
	files, err := s.Bundle(ctx, p)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for _, name := range names {
		w, err := z.Create("togavsu-guide/" + name)
		if err != nil {
			return nil, err
		}
		if _, err := w.Write([]byte(files[name])); err != nil {
			return nil, err
		}
	}
	if err := z.Close(); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}
