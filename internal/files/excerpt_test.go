package files

import (
	"context"
	"strings"
	"testing"
)

func TestExcerptCentersTheFirstMatch(t *testing.T) {
	text := strings.Repeat("alpha ", 30) + "the Zephyr doctrine\n\napplies " + strings.Repeat("omega ", 30)
	got := excerpt(text, "zephyr", 40)
	if len([]rune(got)) > 40 || !strings.Contains(got, "Zephyr doctrine applies") {
		t.Fatalf("excerpt = %q", got)
	}
	if got := excerpt("short Zephyr text", "zephyr", 120); got != "short Zephyr text" {
		t.Fatalf("short text = %q", got)
	}
	if got := excerpt("nothing here", "zephyr", 120); got != "" {
		t.Fatalf("no match = %q", got)
	}
	// A match at the very end keeps the full length before it.
	end := strings.Repeat("x", 100) + " zephyr"
	if got := excerpt(end, "ZEPHYR", 50); len([]rune(got)) != 50 || !strings.HasSuffix(got, "zephyr") {
		t.Fatalf("end match = %q", got)
	}
}

// TestPGSearchExcerptUsesTheSetting is AC-050-P2's excerpt: it comes from the Markdown
// copy and is search.excerpt_chars long.
func TestPGSearchExcerptUsesTheSetting(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	f := e.create(e.attorney, NewFile{Name: "brief.docx", MatterID: e.open}, "docx bytes")
	md := strings.Repeat("filler words here. ", 20) + "Counsel cites the zephyr doctrine. " + strings.Repeat("more filler. ", 20)
	if _, err := e.svc.AddRendition(ctx, e.attorney, f.ID, *f.CurrentVersionID, "markdown", strings.NewReader(md), int64(len(md))); err != nil {
		t.Fatal(err)
	}
	got, err := e.svc.SearchExcerpt(ctx, e.attorney, f.ID, "zephyr")
	if err != nil || !about(got, 120) || !strings.Contains(got, "zephyr doctrine") {
		t.Fatalf("default excerpt = %q %v", got, err)
	}
	if _, err := e.reg.Set(ctx, "search.excerpt_chars", "40", e.admin); err != nil {
		t.Fatal(err)
	}
	if got, err := e.svc.SearchExcerpt(ctx, e.attorney, f.ID, "zephyr"); err != nil || !about(got, 40) || !strings.Contains(got, "zephyr") {
		t.Fatalf("40-character excerpt = %q %v", got, err)
	}
	// A name-only match has no excerpt.
	if got, err := e.svc.SearchExcerpt(ctx, e.attorney, f.ID, "brief"); err != nil || got != "" {
		t.Fatalf("name match = %q %v", got, err)
	}
}

// about allows for the edge space the excerpt trims.
func about(s string, n int) bool {
	l := len([]rune(s))
	return l <= n && l >= n-2
}
