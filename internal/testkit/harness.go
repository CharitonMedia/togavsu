package testkit

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

// HarnessProgram writes a stand-in for a provider's sign-in program.
func HarnessProgram(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "program")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), os.ModePerm); err != nil {
		t.Fatal(err)
	}
	return path
}

// GoogleSignInPage is the address GeminiProgram asks the person to open.
const GoogleSignInPage = "https://accounts.google.com/o/oauth2/auth?prompt=select_account&redirect_uri=https%3A%2F%2Fantigravity.google%2Foauth-callback&response_type=code&state=s1"

// GeminiProgram signs in, lists one model and answers, the way Antigravity does. The account
// is the code before @example.com.
const GeminiProgram = `case "$*" in *--login*)
  echo "Visit ` + GoogleSignInPage + ` now"; read code; mkdir -p "$HOME/antigravity-cli"
  echo "{\"token\":{\"access_token\":\"synthetic\"},\"id_token_email\":\"$code@example.com\"}" > "$HOME/antigravity-cli/antigravity-oauth-token"; exit 0 ;;
esac
while read -r line; do
  id=$(printf '%s' "$line" | sed -n 's/.*"id":\([0-9]*\).*/\1/p')
  case "$line" in
  *'"method":"initialize"'*) echo '{"jsonrpc":"2.0","id":'$id',"result":{}}' ;;
  *'"method":"session/new"'*)
    if [ -f "$HOME/antigravity-cli/antigravity-oauth-token" ]; then
      echo '{"jsonrpc":"2.0","id":'$id',"result":{"sessionId":"s","configOptions":[{"id":"model","category":"model","currentValue":"other","options":[{"value":"gemini-test","name":"Gemini Test"}]},{"id":"level","category":"thought_level","currentValue":"low","options":[{"value":"low"},{"value":"high"}]}]}}'
    else echo '{"jsonrpc":"2.0","id":'$id',"error":{"code":-32000,"message":"Authentication required"}}'; fi ;;
  *'"method":"session/set_config_option"'*) echo '{"jsonrpc":"2.0","id":'$id',"result":{"configOptions":[{"id":"level","category":"thought_level","currentValue":"low","options":[{"value":"low"},{"value":"high"}]}]}}' ;;
  *'"method":"session/prompt"'*)
    echo '{"jsonrpc":"2.0","method":"session/update","params":{"update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"GEMINI-SAYS-HI"}}}}'
    echo '{"jsonrpc":"2.0","id":'$id',"result":{"stopReason":"end_turn","usage":{"inputTokens":5,"outputTokens":2}}}' ;;
  esac
done`

// ModelServer is a model server on this machine's own network address.
func ModelServer(t *testing.T, model string) (string, func() string) {
	t.Helper()
	address := ""
	found, _ := net.InterfaceAddrs()
	for _, a := range found {
		if ip, ok := a.(*net.IPNet); ok && ip.IP.IsPrivate() && ip.IP.To4() != nil {
			address = ip.IP.String()
		}
	}
	if address == "" {
		t.Skip("this machine has no private network address")
	}
	listener, err := net.Listen("tcp", address+":0")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	asked := ""
	server := &httptest.Server{Listener: listener, Config: &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			fmt.Fprintf(w, `{"data":[{"id":%q}]}`, model)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		asked = string(raw)
		mu.Unlock()
		// A server often reports the file it loaded, not the name it was asked for.
		fmt.Fprint(w, `{"model":"/models/loaded.gguf","choices":[{"message":{"content":"OFFICE-SAYS-HI"}}],"usage":{"prompt_tokens":3,"completion_tokens":2}}`)
	})}}
	server.Start()
	t.Cleanup(server.Close)
	return server.URL, func() string { mu.Lock(); defer mu.Unlock(); return asked }
}
