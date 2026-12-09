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
	// A quarantined current version gives no excerpt.
	if _, err := e.svc.Quarantine(ctx, e.admin, f.ID, *f.CurrentVersionID, true); err != nil {
		t.Fatal(err)
	}
	if got, err := e.svc.SearchExcerpt(ctx, e.attorney, f.ID, "zephyr"); err != nil || got != "" {
		t.Fatalf("quarantined excerpt = %q %v", got, err)
	}
	if _, err := e.svc.Quarantine(ctx, e.admin, f.ID, *f.CurrentVersionID, false); err != nil {
		t.Fatal(err)
	}
	// A name-only match has no excerpt.
	if got, err := e.svc.SearchExcerpt(ctx, e.attorney, f.ID, "brief"); err != nil || got != "" {
		t.Fatalf("name match = %q %v", got, err)
	}
}

func TestExcerptOfSettlesOnceTheWindowIsRead(t *testing.T) {
	head := "the zephyr doctrine " + strings.Repeat("filler ", 20)
	if _, settled := excerptOf(head, "zephyr", 40); !settled {
		t.Fatal("a match with the whole window read isn't settled")
	}
	if _, settled := excerptOf("the zephyr", "zephyr", 40); settled {
		t.Fatal("a match at the end of what's read is settled")
	}
	if _, settled := excerptOf(strings.Repeat("filler ", 20), "zephyr", 40); settled {
		t.Fatal("no match yet is settled")
	}
}

// TestPGSearchExcerptReadsLittleAndNeverAlerts: a bad copy gives an error and no
// admin alert; a long copy is read only as far as the excerpt or the cap.
func TestPGSearchExcerptReadsLittleAndNeverAlerts(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	f := e.create(e.attorney, NewFile{Name: "memo.docx", MatterID: e.open}, "docx bytes")
	md := "Counsel cites the zephyr doctrine. " + strings.Repeat("more filler. ", 40)
	r, err := e.svc.AddRendition(ctx, e.attorney, f.ID, *f.CurrentVersionID, "markdown", strings.NewReader(md), int64(len(md)))
	if err != nil {
		t.Fatal(err)
	}
	corruptLocal(t, e, r.ID)
	mails := e.mail.count()
	for i := 0; i < 3; i++ {
		if got, err := e.svc.SearchExcerpt(ctx, e.attorney, f.ID, "zephyr"); err == nil || got != "" {
			t.Fatalf("corrupt copy = %q %v", got, err)
		}
	}
	if e.mail.count() != mails {
		t.Fatal("search emailed the admins about a corrupt copy")
	}
	if alerts, err := e.svc.Alerts(ctx, e.admin); err != nil || len(alerts) != 0 {
		t.Fatalf("search stored alerts: %+v %v", alerts, err)
	}

	// Past the cap, a match isn't found; before it, it is.
	long := e.create(e.attorney, NewFile{Name: "long.docx", MatterID: e.open}, "docx bytes")
	big := "early quartz note. " + strings.Repeat("x", searchReadCap) + " late zephyr note"
	if _, err := e.svc.AddRendition(ctx, e.attorney, long.ID, *long.CurrentVersionID, "markdown", strings.NewReader(big), int64(len(big))); err != nil {
		t.Fatal(err)
	}
	if got, err := e.svc.SearchExcerpt(ctx, e.attorney, long.ID, "quartz"); err != nil || !strings.Contains(got, "quartz") {
		t.Fatalf("early match = %q %v", got, err)
	}
	if got, err := e.svc.SearchExcerpt(ctx, e.attorney, long.ID, "zephyr"); err != nil || got != "" {
		t.Fatalf("match past the cap = %q %v", got, err)
	}
}

// TestPGSearchExcerptUsesTheCurrentVersion: an older version's Markdown copy isn't
// shown once a newer version has none.
func TestPGSearchExcerptUsesTheCurrentVersion(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	f := e.create(e.attorney, NewFile{Name: "old.docx", MatterID: e.open}, "docx bytes")
	md := "The old draft names the zephyr clause."
	if _, err := e.svc.AddRendition(ctx, e.attorney, f.ID, *f.CurrentVersionID, "markdown", strings.NewReader(md), int64(len(md))); err != nil {
		t.Fatal(err)
	}
	if got, _ := e.svc.SearchExcerpt(ctx, e.attorney, f.ID, "zephyr"); got == "" {
		t.Fatal("no excerpt from the current version")
	}
	if _, err := e.svc.SaveVersion(ctx, e.attorney, f.ID, strings.NewReader("new docx bytes"), 14, SaveOptions{}); err != nil {
		t.Fatal(err)
	}
	if got, err := e.svc.SearchExcerpt(ctx, e.attorney, f.ID, "zephyr"); err != nil || got != "" {
		t.Fatalf("old version's excerpt shown: %q %v", got, err)
	}
}

// about allows for the edge space the excerpt trims.
func about(s string, n int) bool {
	l := len([]rune(s))
	return l <= n && l >= n-2
}
