package core

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

func TestPasuChatTitle(t *testing.T) {
	user := func(body string) []pasuChatMessageRecord {
		return []pasuChatMessageRecord{{Role: "assistant", Body: "not this"}, {Role: "user", Body: body}}
	}
	for _, c := range []struct{ body, want string }{
		{"  What is\n a  trust? ", "What is a trust?"},
		{" \n ", ""},
		{strings.Repeat("word ", 30), strings.TrimSpace(strings.Repeat("word ", 12)) + "…"},
		{strings.Repeat("é", 200), strings.Repeat("é", domain.PasuChatAutoTitleChars) + "…"},
	} {
		got := pasuChatTitleOf(user(c.body))
		if got != c.want || !utf8.ValidString(got) {
			t.Errorf("%q is named %q, want %q", c.body, got, c.want)
		}
	}
	if got := pasuChatTitle(pasuChatRecord{Title: "Kept", Messages: user("Asked")}); got != "Kept" {
		t.Errorf("a given name became %q", got)
	}
}

func TestPasuMarkdownDrawsReplies(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node is not installed")
	}
	root := moduleRoot(t)
	cmd := exec.Command("node",
		nodeVisiblePath(filepath.Join(root, "internal", "core", "testdata", "pasu-markdown.mjs")),
		nodeVisiblePath(filepath.Join(root, "web", "static", "pasu-markdown.js")),
	)
	cmd.Dir = root
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("Pasu replies: %v\n%s", err, out)
	}
}
