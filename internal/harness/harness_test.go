package harness

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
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
	mu     sync.Mutex
	values map[string][]byte
}

func (v *memory) Load(_ context.Context, mark string) ([]byte, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.values[mark], nil
}

func (v *memory) Save(_ context.Context, mark string, value []byte) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.values == nil {
		v.values = map[string][]byte{}
	}
	v.values[mark] = value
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

func fine(_ context.Context, _ Info, _ string, keep func() error) (string, error) {
	return "claude", keep()
}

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
	f, err := m.SignIn(t.Context(), Claude, "", "pat", func(ctx context.Context, _ Info, _ string, _ func() error) (string, error) {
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
	if _, err := m.SignIn(t.Context(), Claude, "", "someone else", fine); !errors.Is(err, ErrBusy) {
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
			f, err := m.SignIn(t.Context(), Claude, "", "pat", fine)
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
	f, err := m.SignIn(t.Context(), Claude, "", "pat", fine)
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
	const link = "https://accounts.google.com/o/oauth2/auth?prompt=select_account&redirect_uri=https%3A%2F%2Fantigravity.google%2Foauth-callback&response_type=code&state=s1"
	m.Programs[programGemini] = script(t, `echo "Visit `+link+` now"; read code; mkdir -p "$HOME/antigravity-acp" "$HOME/antigravity-cli/brain" "$HOME/antigravity-cli/log"
echo "$code" > "$HOME/antigravity-acp/token"; echo secret > "$HOME/antigravity-cli/brain/t"; echo secret > "$HOME/antigravity-cli/log/l"`)
	f, err := m.SignIn(t.Context(), Gemini, "", "pat", fine)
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
	signIn := func(ready Ready, want Phase) {
		t.Helper()
		f, err := m.SignIn(t.Context(), Claude, "", "pat", ready)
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
	signIn(func(ctx context.Context, _ Info, _ string, _ func() error) (string, error) {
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

// A sign-in cancelled while its account is being checked is never put to use, and the next
// one waits until it has been taken back.
func TestCancelDuringTheCheck(t *testing.T) {
	m := manager(t)
	m.Programs[programClaude] = script(t, fakeClaude)
	begin := func(ready Ready) Flow {
		t.Helper()
		f, err := m.SignIn(t.Context(), Claude, "", "pat", ready)
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	code := func(f Flow) {
		t.Helper()
		await(t, m, f.ID, func(f Flow) bool { return f.Phase == Waiting })
		if _, err := m.SubmitCode(f.ID, "pat", "good-code#s1"); err != nil {
			t.Fatal(err)
		}
	}
	checking, finish := make(chan struct{}), make(chan struct{})
	saved := false
	slow := begin(func(_ context.Context, _ Info, _ string, keep func() error) (string, error) {
		close(checking)
		<-finish
		if err := keep(); err != nil {
			return "", err
		}
		saved = true
		return "claude", nil
	})
	code(slow)
	<-checking
	newer := begin(fine)
	if f, _ := m.SignInStatus(slow.ID, "pat"); f.Phase != Cancelled {
		t.Fatalf("%+v", f)
	}
	time.Sleep(50 * time.Millisecond)
	if f, _ := m.SignInStatus(newer.ID, "pat"); f.Phase != Starting {
		t.Fatalf("the newer sign-in did not wait: %+v", f)
	}
	close(finish)
	code(newer)
	if f := await(t, m, newer.ID, func(f Flow) bool { return f.Phase.over() }); f.Phase != Succeeded || saved {
		t.Fatalf("%+v, the cancelled one saved: %v", f, saved)
	}
	// Once it is being saved, a cancel comes too late and changes nothing.
	late := begin(nil)
	_ = m.CancelSignIn(late.ID, "pat")
	var id string
	kept := make(chan struct{})
	last := begin(func(_ context.Context, _ Info, _ string, keep func() error) (string, error) {
		err := keep()
		<-kept
		return "claude", err
	})
	id = last.ID
	code(last)
	await(t, m, id, func(f Flow) bool { return f.Phase == Verifying })
	time.Sleep(200 * time.Millisecond)
	if err := m.CancelSignIn(id, "pat"); err != nil {
		t.Fatal(err)
	}
	close(kept)
	if f := await(t, m, id, func(f Flow) bool { return f.Phase.over() }); f.Phase != Succeeded {
		t.Fatalf("%+v", f)
	}
}

// fakeOpenCode answers OpenCode's account calls; a sign-in there succeeds at once.
func fakeOpenCode(t *testing.T, m *Manager) {
	t.Helper()
	var mu sync.Mutex
	list, made, loading := []openCodeCredential{}, 0, false
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/credential", func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"data": list})
	})
	add := func(c openCodeCredential) {
		for i := range list {
			list[i].Active = list[i].Active && !c.Active
		}
		list, loading = append(list, c), true
	}
	mux.HandleFunc("POST /api/credential", func(_ http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		var in struct {
			openCodeCredential
			Activate bool `json:"activate"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		in.Active = in.Activate
		add(in.openCodeCredential)
	})
	mux.HandleFunc("PATCH /api/credential/{id}", func(_ http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		for i := range list {
			if list[i].ID == r.PathValue("id") {
				_ = json.NewDecoder(r.Body).Decode(&list[i])
			}
		}
	})
	mux.HandleFunc("DELETE /api/credential/{id}", func(_ http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		list = slices.DeleteFunc(list, func(c openCodeCredential) bool { return c.ID == r.PathValue("id") })
	})
	mux.HandleFunc("GET /api/model", func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		// Right after an account is added OpenCode lists every model of the provider.
		more := ""
		if loading {
			loading, more = false, `,{"id":"not-in-this-plan","providerID":"xai","name":"Not in this plan","enabled":true}`
		}
		_, _ = io.WriteString(w, `{"data":[{"id":"grok-test","providerID":"xai","name":"Grok Test","enabled":true}`+more+`]}`)
	})
	mux.HandleFunc("POST /api/integration/xai/connect/oauth", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"data":{"attemptID":"a","url":"https://accounts.x.ai/device","mode":"auto"}}`)
	})
	mux.HandleFunc("GET /api/integration/xai/connect/oauth/a", func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		made++
		id := fmt.Sprint("account-", made)
		add(openCodeCredential{ID: id, Integration: "xai", Label: "SuperGrok Subscription", Active: true, Value: json.RawMessage(`{"access":"token-` + id + `"}`)})
		_, _ = io.WriteString(w, `{"data":{"status":"complete"}}`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	t.Cleanup(m.serverFor("").stop)
	m.HTTP = &http.Client{Transport: answer(func(r *http.Request) (*http.Response, error) {
		return nil, errors.New("no test goes to " + r.URL.Host)
	})}
	m.Programs[programOpenCode] = script(t, `echo "listening on `+srv.URL+`"; sleep 60`)
}

// failing is a vault that can't save while broken is set.
type failing struct {
	memory
	broken atomic.Bool
}

func (v *failing) Save(ctx context.Context, mark string, value []byte) error {
	if v.broken.Load() {
		return errors.New("disk full")
	}
	return v.memory.Save(ctx, mark, value)
}

func TestOpenCodeSavesOnlyProvenAccounts(t *testing.T) {
	m := manager(t)
	vault := &failing{}
	m.Vault = vault
	fakeOpenCode(t, m)
	saved := func() (ids []string) {
		raw, _ := vault.Load(t.Context(), "")
		var list []openCodeCredential
		_ = json.Unmarshal(raw, &list)
		for _, c := range list {
			ids = append(ids, fmt.Sprint(c.ID, c.Active))
		}
		return ids
	}
	signIn := func(want Phase, fail error, seen ...string) {
		t.Helper()
		f, err := m.SignIn(t.Context(), Grok, "", "pat", func(ctx context.Context, _ Info, _ string, keep func() error) (string, error) {
			// Any call may save the accounts while this one is still being checked.
			if err := m.openCode(ctx, "", func(openCodeAPI) error { return nil }); err != nil {
				t.Error(err)
			}
			if got := saved(); !slices.Equal(got, seen) {
				t.Errorf("saved during the check: %v, want %v", got, seen)
			}
			return "grok", errors.Join(fail, keep())
		})
		if err != nil {
			t.Fatal(err)
		}
		if f = await(t, m, f.ID, func(f Flow) bool { return f.Phase.over() }); f.Phase != want {
			t.Fatalf("%+v, want %s", f, want)
		}
		m.mu.Lock()
		done := m.turns[Grok]
		m.mu.Unlock()
		<-done
	}
	signIn(Succeeded, nil)
	signIn(Failed, errors.New("no models"), "account-1true")
	if got := saved(); !slices.Equal(got, []string{"account-1true"}) {
		t.Fatalf("a failed sign-in changed what is saved: %v", got)
	}
	vault.broken.Store(true)
	signIn(Failed, nil, "account-1true")
	if err := m.SignOut(t.Context(), openCodeEndpoint+"xai"); err == nil {
		t.Fatal("a sign-out that was not saved reads as done")
	}
	// The next save finishes that sign-out.
	vault.broken.Store(false)
	signIn(Succeeded, nil)
	if got := saved(); !slices.Equal(got, []string{"account-4true"}) {
		t.Fatalf("saved %v", got)
	}
}

// Another plan's models never reach a picker, not even the ones OpenCode lists for a moment.
func TestOpenCodeListsOnlyTheAccountsModels(t *testing.T) {
	m := manager(t)
	fakeOpenCode(t, m)
	first := signedIn(t, m, Grok, 1, "")
	models, err := m.Models(t.Context(), first)
	if err != nil || len(models) != 1 || models[0].ID != "grok-test" {
		t.Fatalf("%+v %v", models, err)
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
	started := map[string]string{filepath.Join(geminiTokenDir, "token"): "one"}
	home := folder("one")
	m.keepGeminiToken(folder("one"), home, started)
	m.keepGeminiToken(folder("two"), home, started)
	m.keepGeminiToken(folder("one"), home, started)
	m.keepGeminiToken(folder("late"), home, started)
	if got := geminiTokens(home)[filepath.Join(geminiTokenDir, "token")]; got != "two" {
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
