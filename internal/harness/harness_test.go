package harness

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestMain lets the test binary stand in for "core harness-exec".
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "harness-exec" {
		if err := Exec(os.Args[2:], os.Environ()); err != nil {
			println(err.Error())
			os.Exit(1)
		}
	}
	os.Exit(m.Run())
}

type memory struct {
	mu    sync.Mutex
	value []byte
}

func (v *memory) Load(context.Context) ([]byte, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.value, nil
}

func (v *memory) Save(_ context.Context, value []byte) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.value = value
	return nil
}

func manager(t *testing.T) *Manager {
	t.Helper()
	m := &Manager{Dir: t.TempDir(), Vault: &memory{}, Programs: map[string]string{}}
	t.Cleanup(m.Close)
	return m
}

// script writes a stand-in program.
func script(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "program")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func await(t *testing.T, m *Manager, id string, want func(Flow) bool) Flow {
	t.Helper()
	var f Flow
	for range 200 {
		var err error
		if f, err = m.SignInStatus(id, "pat"); err != nil {
			t.Fatal(err)
		}
		if want(f) {
			return f
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("sign-in stayed at %+v", f)
	return f
}

func fine(context.Context, Info, string) (string, error) { return "claude", nil }

const fakeClaude = `case "$1 $2" in
"auth login") echo "Opening browser"; echo "If it did not open, visit: https://claude.com/cai/oauth/authorize?code=true&state=s1"; read code
  [ "$code" = "good-code#s1" ] || exit 1; echo ok > "$CLAUDE_CONFIG_DIR/account" ;;
"auth status") [ -f "$CLAUDE_CONFIG_DIR/account" ] && echo '{"loggedIn":true}' || { echo '{"loggedIn":false}'; exit 1; } ;;
"auth logout") rm -f "$CLAUDE_CONFIG_DIR/account" ;;
esac`

func TestClaudeSignIn(t *testing.T) {
	m := manager(t)
	m.Programs[programClaude] = script(t, fakeClaude)
	checked := false
	f, err := m.SignIn(t.Context(), Claude, "pat", func(ctx context.Context, _ Info, _ string) (string, error) {
		checked = m.claudeSignedIn(ctx, m.Programs[programClaude], must(m.account(ctx, claudeAccounts)))
		return "claude", nil
	})
	if err != nil || f.Phase != Starting {
		t.Fatalf("%+v %v", f, err)
	}
	f = await(t, m, f.ID, func(f Flow) bool { return f.Phase == Waiting })
	if f.URL != "https://claude.com/cai/oauth/authorize?code=true&state=s1" || !f.Paste {
		t.Fatalf("link not offered: %+v", f)
	}
	if _, err := m.SignInStatus(f.ID, "someone else"); !errors.Is(err, ErrFlow) {
		t.Fatalf("another person read the sign-in: %v", err)
	}
	if _, err := m.SignIn(t.Context(), Claude, "someone else", fine); !errors.Is(err, ErrBusy) {
		t.Fatalf("a second sign-in started: %v", err)
	}
	if _, err := m.SubmitCode(f.ID, "pat", " good-code#s1 "); err != nil {
		t.Fatal(err)
	}
	f = await(t, m, f.ID, func(f Flow) bool { return f.Phase.over() })
	if f.Phase != Succeeded || !checked || f.URL != "" || f.ConnectionID != "claude" {
		t.Fatalf("%+v checked=%v", f, checked)
	}
	if err := m.SignOut(t.Context(), ClaudeEndpoint); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Models(t.Context(), ClaudeEndpoint); !errors.Is(err, ErrSignedOut) {
		t.Fatalf("still signed in: %v", err)
	}
}

func TestSignInFailures(t *testing.T) {
	for name, tc := range map[string]struct {
		program, code, message string
	}{
		"emailed code":  {fakeClaude, "123456", "not the code"},
		"refused":       {fakeClaude, "wrong-code-here", "did not accept"},
		"foreign link":  {`echo "https://claude.ai.example.com/login"; sleep 5`, "", ""},
		"plain address": {`echo "http://claude.ai/login"; sleep 5`, "", ""},
		"no link":       {`echo nothing`, "", "did not finish"},
	} {
		t.Run(name, func(t *testing.T) {
			m := manager(t)
			m.Programs[programClaude] = script(t, tc.program)
			f, err := m.SignIn(t.Context(), Claude, "pat", fine)
			if err != nil {
				t.Fatal(err)
			}
			if tc.message == "" {
				time.Sleep(300 * time.Millisecond)
				if f, _ = m.SignInStatus(f.ID, "pat"); f.URL != "" || f.Phase != Starting {
					t.Fatalf("offered a link that is not Claude's: %+v", f)
				}
				return
			}
			if tc.code != "" {
				await(t, m, f.ID, func(f Flow) bool { return f.Phase == Waiting })
				if _, err := m.SubmitCode(f.ID, "pat", tc.code); err != nil {
					t.Fatal(err)
				}
			}
			f = await(t, m, f.ID, func(f Flow) bool { return f.Phase.over() })
			if f.Phase != Failed || !strings.Contains(f.Message, tc.message) {
				t.Fatalf("%+v", f)
			}
		})
	}
}

func TestCancelStopsTheProgram(t *testing.T) {
	m := manager(t)
	pid := filepath.Join(t.TempDir(), "pid")
	m.Programs[programClaude] = script(t, `echo $$ > `+pid+`; echo "https://claude.ai/login"; sleep 60`)
	f, err := m.SignIn(t.Context(), Claude, "pat", fine)
	if err != nil {
		t.Fatal(err)
	}
	await(t, m, f.ID, func(f Flow) bool { return f.Phase == Waiting })
	if err := m.CancelSignIn(f.ID, "pat"); err != nil {
		t.Fatal(err)
	}
	if f, _ = m.SignInStatus(f.ID, "pat"); f.Phase != Cancelled || f.URL != "" {
		t.Fatalf("%+v", f)
	}
	raw, _ := os.ReadFile(pid)
	for range 100 {
		if exec.Command("kill", "-0", strings.TrimSpace(string(raw))).Run() != nil {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("the program is still running")
}

func TestGeminiSignInKeepsOnlyTheAccount(t *testing.T) {
	m := manager(t)
	const link = "https://accounts.google.com/o/oauth2/auth?response_type=code&redirect_uri=https%3A%2F%2Fantigravity.google%2Foauth-callback&state=s1"
	m.Programs[programGemini] = script(t, `echo "Visit `+link+` now"; read code; mkdir -p "$HOME/antigravity-acp" "$HOME/antigravity-cli/brain" "$HOME/antigravity-cli/log"
echo "$code" > "$HOME/antigravity-acp/token"; echo secret > "$HOME/antigravity-cli/brain/t"; echo secret > "$HOME/antigravity-cli/log/l"`)
	f, err := m.SignIn(t.Context(), Gemini, "pat", fine)
	if err != nil {
		t.Fatal(err)
	}
	f = await(t, m, f.ID, func(f Flow) bool { return f.Phase == Waiting })
	if f.URL != link {
		t.Fatalf("link %q", f.URL)
	}
	if _, err := m.SubmitCode(f.ID, "pat", geminiRedirect+"?state=s1&code=4%2F0abc"); err != nil {
		t.Fatal(err)
	}
	if f = await(t, m, f.ID, func(f Flow) bool { return f.Phase.over() }); f.Phase != Succeeded {
		t.Fatalf("%+v", f)
	}
	home := must(m.account(t.Context(), geminiAccounts))
	if raw, err := os.ReadFile(filepath.Join(home, "antigravity-acp", "token")); err != nil || !strings.Contains(string(raw), "code=4") {
		t.Fatalf("token not kept: %q %v", raw, err)
	}
	for _, gone := range []string{"brain", "log"} {
		if _, err := os.Stat(filepath.Join(home, geminiData, gone)); !os.IsNotExist(err) {
			t.Errorf("%s was kept", gone)
		}
	}
	if left, _ := filepath.Glob(filepath.Join(m.runDir, "run-*")); len(left) != 0 {
		t.Errorf("a run folder was left behind: %v", left)
	}
}

func TestGeminiInput(t *testing.T) {
	for _, tc := range []struct {
		in string
		ok bool
	}{
		{"4/0AbCdEf_-g", true},
		{geminiRedirect + "?code=4%2F0a&state=s1", true},
		{geminiRedirect + "?code=4%2F0a&state=other", false},
		{geminiRedirect + "?error=access_denied", false},
		{"https://example.com/oauth-callback?code=1234", false},
		{"two words", false},
	} {
		if _, err := geminiInput(tc.in, "s1"); (err == nil) != tc.ok {
			t.Errorf("%q: %v", tc.in, err)
		}
	}
}

func TestDownloadIsCheckedBeforeUse(t *testing.T) {
	if _, _, err := digester("md5:00"); err == nil {
		t.Error("an unknown digest was accepted")
	}
	for name, rel := range releases {
		for arch, b := range rel.builds {
			if _, sum, err := digester(b.digest); err != nil || len(sum) < 32 || !strings.HasPrefix(b.url, "https://") {
				t.Errorf("%s %s: %v", name, arch, err)
			}
		}
	}
}

func TestConfinedProgramCannotReadOutside(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	m := manager(t)
	m.Confine = []string{self, "harness-exec"}
	secret := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(secret, []byte("synthetic"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir, err := m.scratch()
	if err != nil {
		t.Fatal(err)
	}
	out, err := m.output(t.Context(), "/bin/sh", []string{"-c", "cat " + secret + " 2>/dev/null || echo refused; truncate -s 0 " + secret + " 2>/dev/null; echo x > ./mine && cat ./mine"}, dir, []string{dir})
	if err != nil {
		t.Fatal(err)
	}
	if err := ConfineSupported(); err != nil {
		t.Skip("this kernel has no Landlock:", err)
	}
	if got := strings.Fields(string(out)); len(got) != 2 || got[0] != "refused" || got[1] != "x" {
		t.Fatalf("%q", out)
	}
	if left, _ := os.ReadFile(secret); string(left) != "synthetic" {
		t.Fatalf("a file outside was changed: %q", left)
	}
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// An account that works stays in use until a newer one has proved itself.
func TestUnprovenSignInChangesNothing(t *testing.T) {
	m := manager(t)
	m.Programs[programClaude] = script(t, fakeClaude)
	signIn := func(ready func(context.Context, Info, string) (string, error), want Phase) {
		t.Helper()
		f, err := m.SignIn(t.Context(), Claude, "pat", ready)
		if err != nil {
			t.Fatal(err)
		}
		await(t, m, f.ID, func(f Flow) bool { return f.Phase == Waiting })
		if _, err := m.SubmitCode(f.ID, "pat", "good-code#s1"); err != nil {
			t.Fatal(err)
		}
		if f = await(t, m, f.ID, func(f Flow) bool { return f.Phase.over() }); f.Phase != want {
			t.Fatalf("%+v", f)
		}
	}
	signIn(fine, Succeeded)
	first := must(m.account(t.Context(), claudeAccounts))
	signIn(func(ctx context.Context, _ Info, _ string) (string, error) {
		if must(m.account(ctx, claudeAccounts)) == first {
			t.Error("the check used the older account")
		}
		return "", errors.New("no models")
	}, Failed)
	if now := must(m.account(t.Context(), claudeAccounts)); now != first {
		t.Fatalf("a failed sign-in changed the account: %s", now)
	}
	signIn(fine, Succeeded)
	if now := must(m.account(t.Context(), claudeAccounts)); now == first {
		t.Fatal("the new account is not in use")
	}
	if left, _ := filepath.Glob(filepath.Join(m.Dir, "claude", "account-*")); len(left) != 1 {
		t.Fatalf("older accounts are still here: %v", left)
	}
}

// A run saves the token it renewed, never the one it only copied.
func TestGeminiKeepsTheNewestToken(t *testing.T) {
	m := manager(t)
	folder := func(token string) string {
		dir := t.TempDir()
		if err := errors.Join(os.Mkdir(filepath.Join(dir, geminiTokenDir), 0o700), os.WriteFile(filepath.Join(dir, geminiTokenDir, "token"), []byte(token), 0o600)); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	started := map[string]string{"token": "one"}
	home := folder("one")
	m.keepGeminiToken(folder("one"), home, started)
	m.keepGeminiToken(folder("two"), home, started)
	m.keepGeminiToken(folder("one"), home, started)
	m.keepGeminiToken(folder("late"), home, started)
	if got := geminiTokens(home)["token"]; got != "two" {
		t.Fatalf("saved token is %q", got)
	}
}

func TestGeminiStep(t *testing.T) {
	for raw, stop := range map[string]bool{
		`{"update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"hi"}}}`:                            false,
		`{"update":{"sessionUpdate":"agent_thought_chunk","content":{"type":"text","text":"hm"}}}`:                            false,
		`{"update":{"sessionUpdate":"available_commands_update","availableCommands":[]}}`:                                     false,
		`{"update":{"sessionUpdate":"tool_call","name":"search_web","content":{}}}`:                                           true,
		`{"update":{"sessionUpdate":"tool_call","status":"failed","content":[{"type":"content","content":{"type":"text"}}]}}`: true,
		`{"update":{"sessionUpdate":"tool_call_update","content":[]}}`:                                                        true,
		`{"update":{"sessionUpdate":"agent_message_chunk","content":[]}}`:                                                     true,
		`{"update":[]}`: true,
	} {
		if _, err := geminiStep([]byte(raw)); (err != nil) != stop {
			t.Errorf("%s: %v", raw, err)
		}
	}
}

// Something a program leaves running can't hold up the call that started it.
func TestLeftoverChildDoesNotHoldACall(t *testing.T) {
	m := manager(t)
	p, err := m.start(script(t, "setsid sleep 30 & echo started"), nil, t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	defer p.watch(ctx)()
	began := time.Now()
	for lines := p.lines(); lines.Scan(); {
	}
	p.stop()
	if took := time.Since(began); took > 2*stopWait {
		t.Fatalf("the call took %s", took)
	}
}

// An update starts a new server while the older one still works on the same folder.
func TestTidyLeavesARunningServerAlone(t *testing.T) {
	older, newer := manager(t), manager(t)
	newer.Dir = older.Dir
	busy := must(older.scratch())
	left := filepath.Join(older.Dir, "runs", "server-gone", "run-1")
	if err := errors.Join(os.MkdirAll(left, 0o700), newer.Tidy()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(busy); err != nil {
		t.Error("the running server's folder is gone")
	}
	if _, err := os.Stat(left); err == nil {
		t.Error("the stopped server's folder is still here")
	}
	older.Close()
	if _, err := older.scratch(); err == nil {
		t.Error("work started after Close")
	}
}

func TestOpenCodeSignInStartIsRetried(t *testing.T) {
	for _, tc := range []struct {
		name          string
		status, calls int
		works         bool
	}{
		{"server error once", http.StatusInternalServerError, 2, true},
		{"refusal", http.StatusBadRequest, 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls int
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if calls++; calls == 1 {
					w.WriteHeader(tc.status)
					return
				}
				_, _ = io.WriteString(w, `{"ok":true}`)
			}))
			defer srv.Close()
			var out struct{ OK bool }
			err := openCodeAPI{base: srv.URL}.begin(t.Context(), "/start", "device", &out)
			if out.OK != tc.works || (err == nil) != tc.works || calls != tc.calls {
				t.Fatalf("ok %v, error %v, calls %d", out.OK, err, calls)
			}
		})
	}
}
