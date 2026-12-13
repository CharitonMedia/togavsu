package core

import (
	"context"
	service "github.com/CharitonMedia/togavsu/marketplace"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func configureMarketplaceTestScanner(t *testing.T, cfg *service.Config) {
	t.Helper()
	cfg.ScannerTokenFile = filepath.Join(t.TempDir(), "scanner-token")
	const token = "synthetic-scanner-token-0123456789abcdef"
	if err := os.WriteFile(cfg.ScannerTokenFile, []byte(token), 0600); err != nil {
		t.Fatal(err)
	}
	scanner := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/v1/scan" || r.Header.Get("Authorization") != "Bearer "+token {
			t.Error("bad scanner request")
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"verdict":"clean","image":{"available":true,"digest_matches":true,"exposed_ports":["8080/tcp"]}}`)
	}))
	t.Cleanup(scanner.Close)
	cfg.ScannerURL = scanner.URL
}

func verifyMarketplaceTestAuthor(t *testing.T, m *service.Market, call func(string, string, string, any) (int, []byte)) {
	t.Helper()
	var token string
	m.SetMailSender(func(_ context.Context, msg service.Message) error {
		if msg.To == "author@example.test" && strings.Contains(msg.Body, "token=") {
			token = strings.TrimSpace(strings.SplitN(msg.Body, "token=", 2)[1])
		}
		return nil
	})
	if err := m.MailTick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if token == "" {
		t.Fatal("verification email missing")
	}
	if code, b := call("GET", "/verify-email?token="+token, "", nil); code != http.StatusOK {
		t.Fatalf("verify email: %d %s", code, b)
	}
}
