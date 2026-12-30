package doctender

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/pasu/inference"
)

// standInFor serves a provider's own address, so a test takes the same road as the real one.
func standInFor(t *testing.T, host string, h http.HandlerFunc) PasuTransport {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	about := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: []string{host}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, about, about, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(h)
	server.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
	server.StartTLS()
	t.Cleanup(server.Close)
	roots := x509.NewCertPool()
	roots.AddCert(cert)
	return PasuTransport{Timeout: 5 * time.Second, RootCAs: roots,
		Resolve: func(context.Context, string) ([]net.IPAddr, error) {
			return []net.IPAddr{{IP: net.ParseIP("8.8.8.8")}}, nil
		},
		Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, server.Listener.Addr().String())
		}}
}

func TestGeminiKey(t *testing.T) {
	status, body := 200, `{"data":[{"id":"models/gemini-4-pro"},{"id":"models/gemini-4-flash"}]}`
	decision, answer := 200, `{"model":"gemini-decision-2","answers":{"category":{"type":"choice","choice":"correspondence","confidence":0.97}}}`
	tr := standInFor(t, "generativelanguage.googleapis.com", func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v1beta/openai/models" && r.Header.Get("Authorization") == "Bearer made-up-key":
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
		case r.URL.Path == "/v1beta/decisions" && r.Header.Get("x-goog-api-key") == "made-up-key" && r.Header.Get("Authorization") == "":
			w.WriteHeader(decision)
			_, _ = w.Write([]byte(answer))
		case r.URL.Path == "/v1beta/models" && r.Header.Get("x-goog-api-key") == "made-up-key": // for pictures and videos (withMakers)
			http.NotFound(w, r)
		default:
			t.Errorf("unexpected request to %s", r.URL)
		}
	})
	c := inference.Connection{ID: "gemini-key", Provider: inference.Compatible, BaseURL: geminiBase, EndpointID: "gemini", CredentialRef: "ref"}
	key := func(context.Context) (string, error) { return "made-up-key", nil }

	// The key's connection has Gemini's chat models and its decision models, which Google's
	// own list leaves out, and Gemini Decision 2 answers through it.
	list, err := tr.DiscoverCatalogMetadata(t.Context(), c, key)
	if err != nil {
		t.Fatal(err)
	}
	for id, decides := range map[string]bool{"gemini-4-pro": false, "gemini-4-flash": false, "gemini-decision-1": true, "gemini-decision-2": true} {
		if !slices.Contains(list.IDs, id) || list.Decision[id] != decides {
			t.Errorf("%s: %+v", id, list)
		}
	}
	if list.Names["gemini-decision-2"] != "Gemini Decision 2" {
		t.Error(list.Names)
	}
	got, _, err := tr.Call(t.Context(), inference.Dispatch{Connection: c, Model: "gemini-decision-2", Operation: inference.Automation}, key, nil, twoFolders)
	if err != nil || got.Text != `{"category":"correspondence","confidence":0.97}` {
		t.Fatalf("%+v %v", got, err)
	}

	// A question that Google turns away says why too.
	for _, no := range []struct {
		status     int
		body, want string
	}{
		{429, `{"error":{"code":429,"status":"RESOURCE_EXHAUSTED"}}`, "limit is used up"},
		{429, `{"error":{"code":429,"message":"Quota exceeded for metric: generate_content_free_tier_requests, limit: 0"}}`, "free plan"},
		{403, `{"error":{"code":403,"status":"PERMISSION_DENIED"}}`, "doesn't offer this model"},
		{400, `{"error":{"code":400,"message":"Your prepay credit balance is empty for 1234"}}`, "out of credit"},
		{503, `{"error":{"code":503,"status":"UNAVAILABLE"}}`, "problem of its own"},
	} {
		decision, answer = no.status, no.body
		_, _, err := tr.Call(t.Context(), inference.Dispatch{Connection: c, Model: "gemini-decision-2", Operation: inference.Automation}, key, nil, twoFolders)
		var why Refusal
		if !errors.Is(err, inference.ErrProvider) || !errors.As(err, &why) || !strings.Contains(string(why), no.want) || strings.Contains(err.Error(), "1234") || !strings.Contains(err.Error(), fmt.Sprint("HTTP ", no.status)) {
			t.Errorf("%d: %v", no.status, err)
		}
	}

	// A key that Google turns away says why, and never repeats what Google wrote.
	for _, no := range []struct {
		status     int
		body, want string
		refused    bool
	}{
		{400, `{"error":{"code":400,"message":"Please pass a valid API key","status":"INVALID_ARGUMENT"}}`, "", true},
		{403, `{"error":{"message":"Your API key was reported as leaked. Please use another API key.","status":"PERMISSION_DENIED"}}`, "found somewhere public", true},
		{403, `{"error":{"message":"Gemini API has not been used in project 1234 before or it is disabled.","details":[{"reason":"SERVICE_DISABLED"}]}}`, "switched off", true},
		{403, `{"error":{"message":"Requests from referer <empty> are blocked.","details":[{"reason":"API_KEY_HTTP_REFERRER_BLOCKED"}]}}`, "own limits", true},
		{403, `{"error":{"message":"Your project has been denied access."}}`, "restricted the project", true},
		{402, `{"error":{"message":"Payment required"}}`, "out of credit", true},
		{429, `{"error":{"status":"RESOURCE_EXHAUSTED"}}`, "limit is used up", false},
		{500, `{"error":{"status":"INTERNAL"}}`, "", false},
	} {
		status, body = no.status, no.body
		_, err := tr.DiscoverCatalogMetadata(t.Context(), c, key)
		var why Refusal
		if said := errors.As(err, &why); !errors.Is(err, inference.ErrProvider) || errors.Is(err, ErrKeyRefused) != no.refused || said != (no.want != "") || !strings.Contains(string(why), no.want) || strings.Contains(string(why), "1234") {
			t.Errorf("%d %s: %v", no.status, no.body, err)
		}
	}
}
