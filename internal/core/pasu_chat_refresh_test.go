package core

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func nodeVisiblePath(path string) string {
	abs, err := filepath.Abs(path)
	if err != nil {
		return path
	}
	out, err := exec.Command("node", "-p", "process.platform").Output()
	if err != nil || strings.TrimSpace(string(out)) != "win32" {
		return abs
	}
	converted, err := exec.Command("wslpath", "-w", abs).Output()
	if err != nil {
		return abs
	}
	return strings.TrimSpace(string(converted))
}

func TestPasuChatRefreshClearsRevokedConversation(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node is not installed")
	}
	root := moduleRoot(t)
	cmd := exec.Command("node",
		nodeVisiblePath(filepath.Join(root, "internal", "core", "testdata", "pasu-chat-refresh.mjs")),
		nodeVisiblePath(filepath.Join(root, "web", "static", "pasu-chat.js")),
	)
	cmd.Dir = root
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("Pasu chat refresh: %v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(root, "web", "static", "pasu-chat.js")); err != nil {
		t.Fatal(err)
	}
}

func TestPasuChatHiddenControlsStayHidden(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node is not installed")
	}
	if os.Getenv("CHROME") == "" || os.Getenv("PLAYWRIGHT_MODULE") == "" {
		t.Skip("CHROME and PLAYWRIGHT_MODULE are required for the real-browser hidden CSS check")
	}
	root := moduleRoot(t)
	cmd := exec.Command("node",
		nodeVisiblePath(filepath.Join(root, "internal", "core", "testdata", "pasu-chat-css-hidden.mjs")),
		nodeVisiblePath(filepath.Join(root, "internal", "core", "testdata", "pasu-chat-hidden.html")),
	)
	cmd.Dir = root
	cmd.Env = os.Environ()
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("Pasu chat hidden CSS: %v\n%s", err, out)
	}
}
