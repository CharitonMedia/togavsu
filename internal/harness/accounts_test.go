package harness

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// signedIn finishes one sign-in to the nth account of a service.
func signedIn(t *testing.T, m *Manager, service Service, n int, code string) string {
	t.Helper()
	info, _ := Lookup(service)
	at := info.Account(n)
	f, err := m.SignIn(t.Context(), service, at, "pat", func(_ context.Context, info Info, _ string, keep func() error) (string, error) {
		return info.Endpoint, keep()
	})
	if err != nil {
		t.Fatal(err)
	}
	if code != "" {
		await(t, m, f.ID, func(f Flow) bool { return f.Phase == Waiting })
		if _, err := m.SubmitCode(f.ID, "pat", code); err != nil {
			t.Fatal(err)
		}
	}
	if f = await(t, m, f.ID, func(f Flow) bool { return f.Phase.over() }); f.Phase != Succeeded || f.ConnectionID != at {
		t.Fatalf("%+v, want %s", f, at)
	}
	return at
}

type answer func(*http.Request) (*http.Response, error)

func (a answer) RoundTrip(r *http.Request) (*http.Response, error) { return a(r) }

// Two accounts of one provider stay apart: each has its own name, switching one leaves the
// other alone, and so does removing one.
func TestTwoAccountsOfOneProvider(t *testing.T) {
	for _, tc := range []struct {
		service Service
		prepare func(t *testing.T, m *Manager)
		codes   []string
	}{
		{Claude, func(t *testing.T, m *Manager) {
			m.Programs[programClaude] = script(t, `case "$1 $2" in
"auth login") echo "https://claude.com/cai/oauth/authorize?state=s1"; read code; echo "{\"oauthAccount\":{\"emailAddress\":\"$code@example.com\"}}" > "$CLAUDE_CONFIG_DIR/.claude.json" ;;
"auth status") echo '{"loggedIn":true}' ;;
esac`)
		}, []string{"person-one", "person-two", "person-three"}},
		{Gemini, func(t *testing.T, m *Manager) {
			m.Programs[programGemini] = script(t, `echo "https://accounts.google.com/o/oauth2/auth?response_type=code&redirect_uri=https%3A%2F%2Fantigravity.google%2Foauth-callback&state=s1"
read code; mkdir -p "$HOME/antigravity-cli"; echo "{\"token\":{},\"id_token_email\":\"$code@example.com\"}" > "$HOME/antigravity-cli/antigravity-oauth-token"`)
		}, []string{"person-one", "person-two", "person-three"}},
		{Grok, func(t *testing.T, m *Manager) {
			fakeOpenCode(t, m)
			m.HTTP = &http.Client{Transport: answer(func(r *http.Request) (*http.Response, error) {
				people := map[string]string{"account-1": "one", "account-2": "two", "account-3": "three"}
				who := people[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer token-")]
				if r.URL.String() != "https://auth.x.ai/oauth2/userinfo" || who == "" {
					return nil, errors.New("not expected: " + r.URL.String())
				}
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"email":"person-` + who + `@example.com"}`))}, nil
			})}
		}, []string{"", "", ""}},
	} {
		t.Run(string(tc.service), func(t *testing.T) {
			m := manager(t)
			tc.prepare(t, m)
			whose := func(want ...string) {
				t.Helper()
				info, _ := Lookup(tc.service)
				for i, w := range want {
					if got := m.Whose(t.Context(), info.Account(i+1)); got != w {
						t.Errorf("account %d is %q, want %q", i+1, got, w)
					}
				}
			}
			first := signedIn(t, m, tc.service, 1, tc.codes[0])
			second := signedIn(t, m, tc.service, 2, tc.codes[1])
			whose("person-one@example.com", "person-two@example.com")
			signedIn(t, m, tc.service, 1, tc.codes[2])
			whose("person-three@example.com", "person-two@example.com")
			if err := m.SignOut(t.Context(), first); err != nil {
				t.Fatal(err)
			}
			whose("", "person-two@example.com")
			if _, err := m.Models(t.Context(), first); !errors.Is(err, ErrSignedOut) {
				t.Errorf("the removed account still answers: %v", err)
			}
			if err := m.SignOut(t.Context(), second); err != nil {
				t.Fatal(err)
			}
			whose("", "")
			// Nothing of a removed account stays on the disk or in the sealed list.
			for _, dir := range []string{"claude", "claude_2", "gemini", "gemini_2"} {
				if _, err := os.Stat(filepath.Join(m.Dir, dir)); !os.IsNotExist(err) {
					t.Errorf("%s is still there: %v", dir, err)
				}
			}
			for _, mark := range []string{"", "_2"} {
				if raw, _ := m.Vault.Load(t.Context(), mark); len(raw) != 0 {
					t.Errorf("still saved: %s", raw)
				}
			}
		})
	}
}

func TestWhoseSignIn(t *testing.T) {
	token := "h." + base64.RawURLEncoding.EncodeToString([]byte(`{"https://api.openai.com/profile":{"email":"pat@example.com"}}`)) + ".s"
	saved, err := json.Marshal([]map[string]any{
		{"integrationID": "opencode", "active": true, "label": "Office", "value": map[string]any{"metadata": map[string]any{"email": "pat@example.com", "orgName": "Office\nLLC"}}},
		{"integrationID": "openai", "active": false, "label": "older", "value": map[string]any{"access": "none"}},
		{"integrationID": "openai", "active": true, "label": "Codex device code", "value": map[string]any{"access": token}},
		{"integrationID": "github-copilot", "active": true, "label": "Login with GitHub Copilot", "value": map[string]any{"access": "x"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	m := manager(t)
	m.Vault = &memory{values: map[string][]byte{"": saved}}
	for service, want := range map[Service]string{OpenCode: "pat@example.com, Office LLC", ChatGPT: "pat@example.com", Copilot: "", Grok: ""} {
		info, _ := Lookup(service)
		if got := m.Whose(t.Context(), info.Endpoint); got != want {
			t.Errorf("%s: %q, want %q", service, got, want)
		}
	}
}

func TestAccountEndpoints(t *testing.T) {
	for _, info := range Services() {
		if info.Endpoint == "" {
			continue
		}
		for n := 1; n < 12; n += 5 {
			at := info.Account(n)
			if got, ok := ForEndpoint(at); !ok || got.Service != info.Service || got.Endpoint != at || !Known(at) {
				t.Errorf("%s: %+v %v", at, got, ok)
			}
		}
	}
	for _, wrong := range []string{"", "_2", "claude", "nobody_2"} {
		if got, ok := ForEndpoint(wrong); ok {
			t.Errorf("%q: %+v", wrong, got)
		}
	}
	m := manager(t)
	if _, err := m.SignIn(t.Context(), Claude, GeminiEndpoint, "pat", fine); !errors.Is(err, ErrFlow) {
		t.Errorf("signed in to another service's account: %v", err)
	}
}

// Google otherwise goes straight on with the account that the browser used last.
func TestGeminiLinkLetsThePersonChoose(t *testing.T) {
	const page = "https://accounts.google.com/o/oauth2/auth?redirect_uri=https%%3A%%2F%%2Fantigravity.google%%2Foauth-callback&response_type=code&state=s1%s"
	for given, want := range map[string]string{"": "select_account", "&prompt=consent": "select_account consent", "&prompt=select_account+consent": "select_account consent"} {
		link, state, ok := geminiLink(fmt.Sprintf(page, given))
		if !ok || state != "s1" || must(prompt(link)) != want {
			t.Errorf("%q: %s", given, link)
		}
	}
}

func prompt(link string) (string, error) {
	u, err := url.Parse(link)
	if err != nil {
		return "", err
	}
	return u.Query().Get("prompt"), nil
}

// An account that was signed in before Togavsu asked for names gets its name later, once.
func TestAskWhoseOlderAccount(t *testing.T) {
	m := manager(t)
	m.Vault = &memory{values: map[string][]byte{"": []byte(`[{"id":"a","integrationID":"xai","label":"SuperGrok Subscription","value":{"access":"token-account-1"}}]`)}}
	fakeOpenCode(t, m)
	asked := 0
	m.HTTP = &http.Client{Transport: answer(func(*http.Request) (*http.Response, error) {
		asked++
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"email":"pat@example.com"}`))}, nil
	})}
	at := openCodeEndpoint + "xai"
	if got := m.Whose(t.Context(), at); got != "" {
		t.Fatalf("named %q before anyone asked", got)
	}
	for range 2 {
		m.AskWhose(t.Context(), at)
	}
	if got := m.Whose(t.Context(), at); got != "pat@example.com" || asked != 1 {
		t.Fatalf("%q after %d questions", got, asked)
	}
}
