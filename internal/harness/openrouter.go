package harness

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/url"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// OpenRouter's website makes an API key for Togavsu. With no return address, its page shows
// a code to paste here; the code works only with the secret half that stays on this server.

var openRouterExchange = "https://openrouter.ai/api/v1/auth/keys"

func (m *Manager) openRouterSignIn(ctx context.Context, f *flow, _ Info) error {
	verifier := rand.Text() + rand.Text()
	sum := sha256.Sum256([]byte(verifier))
	q := url.Values{"code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}, "code_challenge_method": {"S256"}, "key_label": {"Togavsu"}}
	f.waiting("https://openrouter.ai/auth?"+q.Encode(), "", true)
	var code string
	select {
	case code = <-f.codes:
	case <-ctx.Done():
		return ctx.Err()
	}
	body, err := json.Marshal(map[string]string{"code": code, "code_verifier": verifier, "code_challenge_method": "S256"})
	if err != nil {
		return err
	}
	wait, cancel := context.WithTimeout(ctx, domain.HarnessKeyWait)
	defer cancel()
	req, err := http.NewRequestWithContext(wait, http.MethodPost, openRouterExchange, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	client := m.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return failure("Togavsu could not reach OpenRouter. Check this server's internet connection, then try again.")
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxCode))
	if err != nil {
		return err
	}
	var out struct {
		Key string `json:"key"`
	}
	if resp.StatusCode != http.StatusOK || json.Unmarshal(raw, &out) != nil || out.Key == "" {
		return failure("OpenRouter did not accept that code. Start again.")
	}
	f.secret = out.Key
	return nil
}
