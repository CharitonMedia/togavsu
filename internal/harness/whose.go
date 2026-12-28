package harness

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// Whose tells which account a connection is signed in to, such as its email address, from
// what the sign-in left here. It starts no program and asks nobody. It is empty when the
// provider has not said.
func (m *Manager) Whose(ctx context.Context, endpoint string) string {
	own, mark := cut(endpoint)
	switch own {
	case ClaudeEndpoint:
		dir, err := m.account(ctx, claudeAccounts+mark)
		if err != nil {
			return ""
		}
		var saved struct {
			Account struct {
				Email string `json:"emailAddress"`
			} `json:"oauthAccount"`
		}
		if raw, err := os.ReadFile(filepath.Join(dir, ".claude.json")); err != nil || json.Unmarshal(raw, &saved) != nil {
			return ""
		}
		return shownAccount(saved.Account.Email)
	case GeminiEndpoint:
		dir, err := m.account(ctx, geminiAccounts+mark)
		if err != nil {
			return ""
		}
		for _, raw := range geminiTokens(dir) {
			var saved struct {
				Email string `json:"id_token_email"`
				Token struct {
					Email string `json:"id_token_email"`
				} `json:"token"`
			}
			if json.Unmarshal([]byte(raw), &saved) == nil && saved.Email+saved.Token.Email != "" {
				return shownAccount(cmp.Or(saved.Email, saved.Token.Email))
			}
		}
		return ""
	}
	provider, ok := strings.CutPrefix(own, openCodeEndpoint)
	if !ok || m.Vault == nil {
		return ""
	}
	raw, err := m.Vault.Load(ctx, mark)
	if err != nil || len(raw) == 0 {
		return ""
	}
	var saved []openCodeCredential
	if json.Unmarshal(raw, &saved) != nil {
		return ""
	}
	found := ""
	for _, c := range saved {
		if c.Integration == provider && (found == "" || c.Active) {
			found = c.whose()
		}
	}
	return found
}

// shownAccount keeps an account's name to one short line.
func shownAccount(s string) string {
	s = strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s))
	if r := []rune(s); len(r) > domain.PasuConnectionNameMaxBytes {
		s = string(r[:domain.PasuConnectionNameMaxBytes])
	}
	return s
}

// signedInAs marks a label that nameOpenCode wrote, apart from OpenCode's own.
const signedInAs = "signed in as "

type openCodeToken struct {
	Access   string `json:"access"`
	Metadata struct {
		Email   string `json:"email"`
		OrgName string `json:"orgName"`
	} `json:"metadata"`
}

// whose reads the account from the saved sign-in: OpenCode's own accounts carry it, and
// ChatGPT's token says it.
func (c openCodeCredential) whose() string {
	if name, ok := strings.CutPrefix(c.Label, signedInAs); ok {
		return shownAccount(name)
	}
	var token openCodeToken
	if json.Unmarshal(c.Value, &token) != nil {
		return ""
	}
	if token.Metadata.Email != "" {
		name := token.Metadata.Email
		if token.Metadata.OrgName != "" {
			name += ", " + token.Metadata.OrgName
		}
		return shownAccount(name)
	}
	var claims struct {
		Email   string `json:"email"`
		Profile struct {
			Email string `json:"email"`
		} `json:"https://api.openai.com/profile"`
	}
	if part := strings.Split(token.Access, "."); len(part) == len([]string{"header", "claims", "signature"}) {
		if raw, err := base64.RawURLEncoding.DecodeString(part[1]); err == nil {
			_ = json.Unmarshal(raw, &claims)
		}
	}
	return shownAccount(cmp.Or(claims.Profile.Email, claims.Email))
}

// accountPages are where a provider says whose token it is, when the token itself does not.
var accountPages = map[string]string{
	"xai":            "https://auth.x.ai/oauth2/userinfo",
	"github-copilot": "https://api.github.com/user",
}

// nameOpenCode asks a provider once for each token whose account it is, and keeps the answer
// with the sign-in.
func (m *Manager) nameOpenCode(ctx context.Context, s *server, at openCodeAPI) {
	ctx, cancel := context.WithTimeout(ctx, domain.HarnessKeyWait)
	defer cancel()
	list, err := at.credentials(ctx)
	if err != nil {
		return
	}
	for _, c := range list {
		page := accountPages[c.Integration]
		var token openCodeToken
		if page == "" || c.whose() != "" || json.Unmarshal(c.Value, &token) != nil || token.Access == "" {
			continue
		}
		sum := sha256.Sum256([]byte(token.Access))
		s.mu.Lock()
		asked := s.asked[sum]
		if s.asked == nil {
			s.asked = map[[sha256.Size]byte]bool{}
		}
		s.asked[sum] = true
		s.mu.Unlock()
		if asked {
			continue
		}
		name, err := m.askWhose(ctx, page, token.Access)
		if err == nil && name != "" {
			err = at.api(ctx, http.MethodPatch, "/api/credential/"+url.PathEscape(c.ID), map[string]any{"label": signedInAs + name}, nil)
		}
		if err != nil {
			m.logger().Warn("ask whose account this is", "provider", c.Integration, "error", err)
		}
	}
}

func (m *Manager) askWhose(ctx context.Context, page, token string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, page, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	client := http.DefaultClient
	if m.HTTP != nil {
		client = m.HTTP
	}
	// The token goes to this one address only.
	direct := *client
	direct.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := direct.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", errors.New(resp.Status)
	}
	var who struct {
		Email string `json:"email"`
		Login string `json:"login"`
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxInstructions))
	if err == nil {
		err = json.Unmarshal(raw, &who)
	}
	names := slices.DeleteFunc([]string{who.Login, who.Email}, func(s string) bool { return s == "" })
	return shownAccount(strings.Join(names, ", ")), err
}

// AskWhose asks the provider whose account a connection is, when the sign-in did not say so
// here and the provider has a page for it. Whose has the answer afterwards. It asks once for
// each server start.
func (m *Manager) AskWhose(ctx context.Context, endpoint string) {
	own, mark := cut(endpoint)
	provider, _ := strings.CutPrefix(own, openCodeEndpoint)
	if accountPages[provider] == "" || m.Whose(ctx, endpoint) != "" {
		return
	}
	m.mu.Lock()
	again := m.whoseAsked[endpoint]
	if m.whoseAsked == nil {
		m.whoseAsked = map[string]bool{}
	}
	m.whoseAsked[endpoint] = true
	m.mu.Unlock()
	if again {
		return
	}
	// Listing the models renews a token that ran out.
	if _, err := m.openCodeModels(ctx, mark, provider); err != nil {
		m.logger().Warn("ask whose account this is", "provider", provider, "error", err)
	}
}
