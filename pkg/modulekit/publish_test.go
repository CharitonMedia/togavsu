package modulekit_test

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/marketplace"
	"github.com/CharitonMedia/togavsu/pkg/modulekit"
)

func marketServer(t *testing.T) (*httptest.Server, string, *marketplace.Market) {
	t.Helper()
	dir := t.TempDir()
	m, err := marketplace.Open(dir, time.Hour, nil)
	if err != nil {
		t.Fatal(err)
	}
	tokenPath := filepath.Join(dir, "operator_token")
	if err := os.WriteFile(tokenPath, []byte(strings.Repeat("x", 32)), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := marketplace.Defaults()
	// SMTP is synthetic; verification still gates publishing and the tests consume the outbox.
	cfg.SMTPHost = "smtp.example.test"
	cfg.MailFrom = "market@example.test"
	cfg.OperatorEmail = "operator@example.test"
	cfg.AllowedInsecureRegistries = []string{"ghcr.io"}
	cfg.DataDir = dir
	cfg.OperatorTokenFile = tokenPath
	cfg.SecureCookies = false
	scanner := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/v1/scan" || r.Header.Get("Authorization") != "Bearer "+strings.Repeat("s", 32) {
			t.Error("bad scanner request")
		}
		io.WriteString(w, `{"verdict":"clean","image":{"available":true,"digest_matches":true,"exposed_ports":["8080/tcp"]}}`)
	}))
	t.Cleanup(scanner.Close)
	cfg.ScannerURL = scanner.URL
	cfg.ScannerTokenFile = filepath.Join(dir, "scanner-token")
	if err := os.WriteFile(cfg.ScannerTokenFile, []byte(strings.Repeat("s", 32)), 0600); err != nil {
		t.Fatal(err)
	}
	srv, err := marketplace.NewServer(m, cfg, strings.Repeat("x", 32), nil)
	if err != nil {
		t.Fatal(err)
	}
	hs := httptest.NewServer(srv.Handler())
	t.Cleanup(hs.Close)
	return hs, hs.URL, m
}

func signedMatterClock(t *testing.T, priv ed25519.PrivateKey) []byte {
	t.Helper()
	signed, err := modulekit.Build(priv, sample(t))
	if err != nil {
		t.Fatal(err)
	}
	return signed
}

func TestPublishEndToEnd(t *testing.T) {
	hs, url, m := marketServer(t)
	_ = hs
	pub, priv := key(t)
	signed := signedMatterClock(t, priv)

	// New authors must verify their email before Publish can upload.
	_, err := modulekit.Publish(modulekit.PublishRequest{Market: url, Priv: priv, Name: "Pub Author", Email: "pub@example.test", Password: "a long enough password", Files: [][]byte{signed}, HTTP: hs.Client()})
	if err == nil || !strings.Contains(err.Error(), "email_unverified") {
		t.Fatalf("unverified author: %v", err)
	}
	verifyPublishAuthor(t, m, hs, "pub@example.test")
	// Verified author: prove key and upload.
	got, err := modulekit.Publish(modulekit.PublishRequest{
		Market: url, Priv: priv, Name: "Pub Author", Email: "pub@example.test",
		Password: "a long enough password", Files: [][]byte{signed}, HTTP: hs.Client(),
	})
	if err != nil || len(got) != 1 || got[0].ModuleID != "matter-clock" || got[0].Version != "1.0.0" || got[0].Already || !got[0].Pending {
		t.Fatalf("new author: %+v %v", got, err)
	}
	res, err := hs.Client().Get(url + "/v1/listings/matter-clock")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusNotFound {
		t.Fatalf("pending listing: %d", res.StatusCode)
	}
	if err := m.ScanTick(context.Background()); err != nil {
		t.Fatal(err)
	}
	res, err = hs.Client().Get(url + "/v1/listings/matter-clock")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var listing struct {
		PriceNote string `json:"price_note"`
		Author    string `json:"author"`
	}
	if err := json.NewDecoder(res.Body).Decode(&listing); err != nil {
		t.Fatal(err)
	}
	if listing.Author != "Pub Author" || listing.PriceNote != marketplace.WirePriceNote("Free sample", "Pub Author") {
		t.Fatalf("listing %+v (key %s)", listing, modulekit.KeyID(pub))
	}

	// Existing author, key already verified: upload is already listed.
	again, err := modulekit.Publish(modulekit.PublishRequest{
		Market: url, Priv: priv, Name: "Pub Author", Email: "pub@example.test",
		Password: "a long enough password", Files: [][]byte{signed}, HTTP: hs.Client(),
	})
	if err != nil || len(again) != 1 || !again[0].Already {
		t.Fatalf("already listed: %+v %v", again, err)
	}

	// Conflicting bytes for the same version.
	other := edit(sample(t), func(f map[string][]byte) {
		replaceIn(f, modulekit.ManifestFile, `version: "1.0.0"`, `version: "1.0.0"`)
		// Change a migration comment so the archive digest changes while version stays.
		replaceIn(f, "migrations/0001_matter_targets.sql", "--", "-- changed")
	})
	conflict, err := modulekit.Build(priv, other)
	if err != nil {
		t.Fatal(err)
	}
	_, err = modulekit.Publish(modulekit.PublishRequest{
		Market: url, Priv: priv, Name: "Pub Author", Email: "pub@example.test",
		Password: "a long enough password", Files: [][]byte{conflict}, HTTP: hs.Client(),
	})
	if !errors.Is(err, modulekit.ErrListedConflict) {
		t.Fatalf("conflicting bytes: %v", err)
	}
}

func TestPublishExistingAuthorNewKey(t *testing.T) {
	hs, url, m := marketServer(t)
	_, first := key(t)
	signed := signedMatterClock(t, first)
	if _, err := modulekit.Publish(modulekit.PublishRequest{
		Market: url, Priv: first, Name: "Same Author", Email: "same@example.test",
		Password: "a long enough password", Files: [][]byte{signed}, HTTP: hs.Client(),
	}); err == nil || !strings.Contains(err.Error(), "email_unverified") {
		t.Fatalf("unverified author: %v", err)
	}
	verifyPublishAuthor(t, m, hs, "same@example.test")
	if _, err := modulekit.Publish(modulekit.PublishRequest{Market: url, Priv: first, Name: "Same Author", Email: "same@example.test", Password: "a long enough password", Files: [][]byte{signed}, HTTP: hs.Client()}); err != nil {
		t.Fatal(err)
	}
	if err := m.ScanTick(context.Background()); err != nil {
		t.Fatal(err)
	}
	// Same author, a second key: Publish proves it. Ship a new version with that key.
	_, second := key(t)
	files := edit(sample(t), func(f map[string][]byte) {
		replaceIn(f, modulekit.ManifestFile, `version: "1.0.0"`, `version: "1.1.0"`)
	})
	next, err := modulekit.Build(second, files)
	if err != nil {
		t.Fatal(err)
	}
	got, err := modulekit.Publish(modulekit.PublishRequest{
		Market: url, Priv: second, Name: "Same Author", Email: "same@example.test",
		Password: "a long enough password", Files: [][]byte{next}, HTTP: hs.Client(),
	})
	if err != nil || len(got) != 1 || got[0].Version != "1.1.0" || got[0].Already || !got[0].Pending {
		t.Fatalf("existing author new key: %+v %v", got, err)
	}
	if err := m.ScanTick(context.Background()); err != nil {
		t.Fatal(err)
	}
	res, err := hs.Client().Get(url + "/v1/listings/matter-clock")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var listing struct {
		Version string `json:"version"`
	}
	json.NewDecoder(res.Body).Decode(&listing)
	if listing.Version != "1.1.0" {
		t.Fatalf("listing %+v", listing)
	}
}

func verifyPublishAuthor(t *testing.T, m *marketplace.Market, hs *httptest.Server, email string) {
	t.Helper()
	var token string
	m.SetMailSender(func(_ context.Context, msg marketplace.Message) error {
		if msg.To == email && strings.Contains(msg.Body, "token=") {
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
	res, err := hs.Client().Get(hs.URL + "/verify-email?token=" + token)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("email verification: %d", res.StatusCode)
	}
}
