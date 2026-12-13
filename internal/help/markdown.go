package help

import (
	"html"
	"regexp"
	"strings"
)

// The guide and module help pages use a small Markdown subset: paragraphs, "- " and
// "1. " lists, ### headings, **bold**, `code`, [text](link) and ``` fenced blocks for
// text a reader copies whole, such as a prompt. Everything is escaped first, so a
// module page cannot inject markup or script.

var (
	mdBold = regexp.MustCompile(`\*\*(.+?)\*\*`)
	mdCode = regexp.MustCompile("`([^`]+)`")
	mdLink = regexp.MustCompile(`\[(?P<text>[^\]]+)\]\((?P<href>[^)\s]+)\)`)
	mdNum  = regexp.MustCompile(`^\d+\.\s+`)
)

func safeHref(u string) string {
	switch {
	case strings.HasPrefix(u, "/") && !strings.HasPrefix(u, "//"), strings.HasPrefix(u, "#"),
		strings.HasPrefix(u, "https://"), strings.HasPrefix(u, "http://"):
		return u
	}
	return "#"
}

func inline(s string) string {
	s = html.EscapeString(s)
	s = mdCode.ReplaceAllString(s, "<code>$1</code>")
	s = mdBold.ReplaceAllString(s, "<strong>$1</strong>")
	s = mdLink.ReplaceAllStringFunc(s, func(m string) string {
		p := mdLink.FindStringSubmatch(m)
		href := safeHref(html.UnescapeString(p[mdLink.SubexpIndex("href")]))
		return `<a href="` + html.EscapeString(href) + `">` + p[mdLink.SubexpIndex("text")] + `</a>`
	})
	return s
}

// RenderMarkdown renders the subset to HTML.
func RenderMarkdown(src string) string {
	var b strings.Builder
	var para []string
	list := ""
	closeList := func() {
		if list != "" {
			b.WriteString("</" + list + ">\n")
			list = ""
		}
	}
	flush := func() {
		if len(para) > 0 {
			b.WriteString("<p>" + inline(strings.Join(para, " ")) + "</p>\n")
			para = nil
		}
	}
	var fence []string
	inFence := false
	lines := strings.Split(strings.ReplaceAll(src, "\r\n", "\n"), "\n")
	fences := fenceLines(lines)
	for i, line := range lines {
		t := strings.TrimSpace(line)
		if fences[i] {
			if inFence {
				b.WriteString("<pre><code>" + html.EscapeString(strings.Join(fence, "\n")) + "</code></pre>\n")
				fence, inFence = nil, false
			} else {
				flush()
				closeList()
				inFence = true
			}
			continue
		}
		if inFence {
			fence = append(fence, strings.TrimRight(line, " \t"))
			continue
		}
		switch {
		case t == "":
			flush()
			closeList()
		case strings.HasPrefix(t, "### "):
			flush()
			closeList()
			b.WriteString("<h4>" + inline(strings.TrimPrefix(t, "### ")) + "</h4>\n")
		case strings.HasPrefix(t, "- ") || strings.HasPrefix(t, "* "):
			flush()
			if list != "ul" {
				closeList()
				list = "ul"
				b.WriteString("<ul>\n")
			}
			item := strings.TrimPrefix(strings.TrimPrefix(t, "- "), "* ")
			b.WriteString("<li>" + inline(item) + "</li>\n")
		case mdNum.MatchString(t):
			flush()
			if list != "ol" {
				closeList()
				list = "ol"
				b.WriteString("<ol>\n")
			}
			b.WriteString("<li>" + inline(mdNum.ReplaceAllString(t, "")) + "</li>\n")
		default:
			if list != "" {
				closeList()
			}
			para = append(para, t)
		}
	}
	flush()
	closeList()
	return b.String()
}

// fenceLines marks the ``` lines that open or close a fenced block. A fence
// with no closing line after it is left as ordinary text, so a stray ```
// cannot turn the rest of a page into a code block.
func fenceLines(lines []string) map[int]bool {
	out := map[int]bool{}
	var open []int
	for i, line := range lines {
		if !strings.HasPrefix(strings.TrimSpace(line), "```") {
			continue
		}
		if open == nil {
			open = []int{i}
			continue
		}
		out[open[len(open)-1]], out[i] = true, true
		open = nil
	}
	return out
}

// PlainText strips the subset's markup, for search and the PDF.
func PlainText(src string) string {
	lines := strings.Split(strings.ReplaceAll(src, "\r\n", "\n"), "\n")
	fences := fenceLines(lines)
	var kept []string
	for i, line := range lines {
		if !fences[i] {
			kept = append(kept, line)
		}
	}
	s := strings.Join(kept, "\n")
	s = mdLink.ReplaceAllString(s, "$1")
	s = mdBold.ReplaceAllString(s, "$1")
	s = mdCode.ReplaceAllString(s, "$1")
	return s
}
