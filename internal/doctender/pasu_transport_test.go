package doctender

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/harness"
	"github.com/CharitonMedia/togavsu/internal/pasu/inference"
)

func pasuTestRoots(servers ...*httptest.Server) *x509.CertPool {
	roots := x509.NewCertPool()
	for _, server := range servers {
		roots.AddCert(server.Certificate())
	}
	return roots
}

func TestPasuTransportDiscoveryAndOneShotPrivacy(t *testing.T) {
	var discover, calls atomic.Int32
	target := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(100)
	}))
	defer target.Close()
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			discover.Add(1)
			if r.Method != http.MethodGet || r.ContentLength > 0 {
				t.Error("discovery included payload")
			}
			_, _ = w.Write([]byte("{\"data\":[{\"id\":\"synthetic\"}]}"))
		case "/v1/chat/completions":
			calls.Add(1)
			if r.Method != http.MethodPost {
				t.Error("expected one POST")
			}
			http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
		default:
			t.Errorf("unexpected path %q", r.URL.Path)
		}
	}))
	defer server.Close()
	tr := PasuTransport{Timeout: 2 * time.Second, RootCAs: pasuTestRoots(server)}
	local := inference.Connection{Provider: inference.Local, BaseURL: server.URL + "/v1"}
	models, err := tr.Discover(context.Background(), local, func(context.Context) (string, error) { return "", nil })
	if err != nil || len(models) != 1 || models[0] != "synthetic" || discover.Load() != 1 {
		t.Fatalf("discover %v err %v", models, err)
	}
	req := Request{Parts: []Part{{Text: "synthetic confidential marker"}}}
	d := inference.Dispatch{Connection: local, Model: "synthetic"}
	_, _, err = tr.Call(context.Background(), d, func(context.Context) (string, error) { return "", nil }, nil, req)
	if !errors.Is(err, inference.ErrProvider) || calls.Load() != 1 {
		t.Fatalf("redirect was followed: calls %d err %v", calls.Load(), err)
	}
}

func TestPasuTransportPublicDNSIsPinnedAndPrivateAnswersAreRefused(t *testing.T) {
	ctx := context.Background()
	c := inference.Connection{Provider: inference.Compatible, BaseURL: "https://inference.example.test/v1", CredentialRef: "fixture"}
	lookups, dials := 0, 0
	tr := PasuTransport{Timeout: time.Second,
		Resolve: func(_ context.Context, host string) ([]net.IPAddr, error) {
			lookups++
			if host != "inference.example.test" {
				t.Fatalf("resolved unknown host %q", host)
			}
			return []net.IPAddr{{IP: net.ParseIP("1.1.1.1")}}, nil
		},
		Dial: func(_ context.Context, _, address string) (net.Conn, error) {
			dials++
			if address != "1.1.1.1:443" {
				t.Fatalf("resolved a second time or dialed different host: %q", address)
			}
			return nil, errors.New("synthetic dial stop")
		}}
	_, err := tr.Discover(ctx, c, func(context.Context) (string, error) { return "synthetic-key", nil })
	if err == nil || lookups != 1 || dials != 1 {
		t.Fatalf("resolve=%d dial=%d error=%v", lookups, dials, err)
	}
	tr.Resolve = func(context.Context, string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.ParseIP("1.1.1.1")}, {IP: net.ParseIP("169.254.1.2")}}, nil
	}
	_, err = tr.Discover(ctx, c, func(context.Context) (string, error) { return "synthetic-key", nil })
	if !errors.Is(err, inference.ErrDenied) || dials != 1 {
		t.Fatalf("reserved peer admitted: dial=%d err=%v", dials, err)
	}
}

func TestPasuTransportRawFailureIsNotPropagated(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		status     int
		want       error
	}{
		{"explicit rate limit", "synthetic-upstream-body-with-privileged-content", http.StatusTooManyRequests, inference.ErrProvider},
		{"unknown upstream outcome", "synthetic-gateway-timeout", http.StatusGatewayTimeout, inference.ErrProvider},
		{"mismatched model", `{"model":"other"}`, http.StatusTooManyRequests, inference.ErrProvider},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()
			tr := PasuTransport{Timeout: time.Second, RootCAs: pasuTestRoots(server)}
			d := inference.Dispatch{Connection: inference.Connection{Provider: inference.Local, BaseURL: server.URL + "/v1"}, Model: "synthetic"}
			_, _, err := tr.Call(context.Background(), d, func(context.Context) (string, error) { return "", nil }, nil, Request{Parts: []Part{{Text: "synthetic prompt"}}})
			if !errors.Is(err, tc.want) || strings.Contains(err.Error(), "privileged-content") {
				t.Fatalf("raw failure: %v", err)
			}
		})
	}
}

func TestPasuDiscoveryRejectsMissingShapeAndSecretIdentifiers(t *testing.T) {
	const key = "synthetic-fixture-credential"
	authorize := func(context.Context) (string, error) { return key, nil }
	for _, tc := range []struct {
		name   string
		answer string
		ok     bool
	}{
		{"empty object", "{}", false},
		{"error object", `{"error":{"message":"synthetic error body"}}`, false},
		{"null array", `{"data":null}`, false},
		{"trailing value", `{"data":[]}{}`, false},
		{"malformed model", `{"data":[{}]}`, false},
		{"echo", `{"data":[{"id":"private-` + key + `"},{"id":"public-model"}]}`, false},
		{"valid model", `{"data":[{"id":"public-model"}]}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer "+key {
					t.Error("expected scoped fixture key")
				}
				_, _ = w.Write([]byte(tc.answer))
			}))
			defer s.Close()
			tr := PasuTransport{Timeout: time.Second, RootCAs: pasuTestRoots(s)}
			models, err := tr.Discover(context.Background(), inference.Connection{Provider: inference.Local, BaseURL: s.URL + "/v1", CredentialRef: "fixture"}, authorize)
			if tc.ok {
				if err != nil || len(models) != 1 || models[0] != "public-model" {
					t.Fatal("discovery exposed credential or dropped public model")
				}
			}
			if !tc.ok && !errors.Is(err, inference.ErrProvider) {
				t.Fatalf("malformed discovery success: %v", err)
			}
		})
	}
}

func TestPasuTransportLateAuthorizationDeniesBeforeWire(t *testing.T) {
	var checks, dials atomic.Int32
	tr := PasuTransport{Timeout: time.Second,
		Resolve: func(context.Context, string) ([]net.IPAddr, error) {
			checks.Add(1)
			return []net.IPAddr{{IP: net.ParseIP("1.1.1.1")}}, nil
		},
		Dial: func(context.Context, string, string) (net.Conn, error) { dials.Add(1); return nil, inference.ErrDenied }}
	d := inference.Dispatch{Connection: inference.Connection{Provider: inference.Compatible, BaseURL: "https://synthetic.example.test/v1", CredentialRef: "fixture"}, Model: "fixture-model"}
	_, facts, err := tr.Call(context.Background(), d, func(context.Context) (string, error) {
		if checks.Load() != 1 {
			t.Fatal("late authorization ran before endpoint was resolved")
		}
		return "", inference.ErrDenied
	}, nil, Request{Parts: []Part{{Text: "synthetic matter fixture"}}})
	if !errors.Is(err, inference.ErrDenied) || facts.Sent || dials.Load() != 0 {
		t.Fatalf("late policy refusal reached wire: %v %v %d", err, facts.Sent, dials.Load())
	}
}

func TestPasuTransportRechecksConnectedPeerAndRequiresIntent(t *testing.T) {
	for _, tc := range []string{"revoked after dial", "intent storage failed"} {
		t.Run(tc, func(t *testing.T) {
			var requests atomic.Int32
			var connected bool
			var intents, checks int
			server := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { requests.Add(1) }))
			defer server.Close()
			tr := PasuTransport{Timeout: time.Second, RootCAs: pasuTestRoots(server), Dial: func(ctx context.Context, network, addr string) (net.Conn, error) {
				c, err := (&net.Dialer{}).DialContext(ctx, network, addr)
				connected = err == nil
				return c, err
			}}
			want := inference.ErrDenied
			if tc == "intent storage failed" {
				want = inference.ErrConfig
			}
			_, facts, err := tr.Call(context.Background(), inference.Dispatch{Connection: inference.Connection{Provider: inference.Local, BaseURL: server.URL + "/v1"}, Model: "fixture"},
				func(context.Context) (string, error) {
					checks++
					if connected {
						return "", inference.ErrDenied
					}
					return "", nil
				}, func(context.Context) error {
					intents++
					if !connected {
						t.Fatal("intent was checked before the vetted socket connected")
					}
					if tc == "intent storage failed" {
						return inference.ErrConfig
					}
					return nil
				}, Request{Parts: []Part{{Text: "synthetic"}}})
			wantChecks := 2
			if tc == "intent storage failed" {
				wantChecks = 1
			}
			if !errors.Is(err, want) || intents != 1 || checks != wantChecks || facts.Sent || facts.WireState != "not_sent" || requests.Load() != 0 {
				t.Fatalf("blocked send: %v %#v intents=%d grants=%d requests=%d", err, facts, intents, checks, requests.Load())
			}
		})
	}
}

func TestPasuTransportAdmissionDeadlineIsTerminal(t *testing.T) {
	for _, phase := range []string{"intent", "grant"} {
		t.Run(phase, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls.Add(1) }))
			defer server.Close()
			checked := false
			waitThenRefuse := func(ctx context.Context) error { <-ctx.Done(); return inference.ErrDenied }
			tr := PasuTransport{Timeout: 250 * time.Millisecond, RootCAs: pasuTestRoots(server)}
			_, facts, err := tr.Call(context.Background(), inference.Dispatch{Connection: inference.Connection{Provider: inference.Local, BaseURL: server.URL + "/v1"}, Model: "fixture"},
				func(ctx context.Context) (string, error) {
					if checked && phase == "grant" {
						return "", waitThenRefuse(ctx)
					}
					checked = true
					return "", nil
				}, func(ctx context.Context) error {
					if phase == "intent" {
						return waitThenRefuse(ctx)
					}
					return nil
				}, Request{Parts: []Part{{Text: "synthetic request"}}})
			if !errors.Is(err, context.DeadlineExceeded) ||
				facts.WireState != "not_sent" || calls.Load() != 0 {
				t.Fatalf("local admission deadline was not terminal: %v %#v", err, facts)
			}
		})
	}
}

func TestPasuProviderModelAndErrorValidation(t *testing.T) {
	for _, tc := range []struct {
		name, meta                 string
		wantErr, reported, matched bool
	}{
		{"approved response and matched model", `,"model":"selected"`, false, true, true},
		{"explicit different model", `,"model":"different"`, true, true, false},
		{"provider error envelope with answer text", `,"error":{"message":"synthetic failure"}`, true, false, false},
		{"model omitted", "", false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"synthetic answer"}}]` + tc.meta + `}`))
			}))
			defer server.Close()
			tr := PasuTransport{Timeout: time.Second, RootCAs: pasuTestRoots(server)}
			ans, facts, err := tr.Call(context.Background(), inference.Dispatch{Connection: inference.Connection{Provider: inference.Local, BaseURL: server.URL + "/v1"}, Model: "selected"},
				func(context.Context) (string, error) { return "", nil }, nil, Request{Parts: []Part{{Text: "synthetic"}}})
			if (err != nil) != tc.wantErr || !facts.Sent || facts.ModelReported != tc.reported || facts.ModelMatched != tc.matched {
				t.Fatalf("answer %v facts %#v err %v", ans, facts, err)
			}
			if !tc.wantErr && ans.Model != "selected" {
				t.Fatal("approved request did not retain selected model")
			}
		})
	}
}

func TestPasuDiscoverySeparatesProviderTimeoutFromCallerCancellation(t *testing.T) {
	conn := inference.Connection{Provider: inference.Compatible, BaseURL: "https://synthetic.example.test/v1", CredentialRef: "fixture"}
	tr := PasuTransport{Timeout: 20 * time.Millisecond, Resolve: func(ctx context.Context, _ string) ([]net.IPAddr, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}}
	key := func(context.Context) (string, error) { return "synthetic-key", nil }
	if _, _, err := tr.DiscoverCatalog(context.Background(), conn, key); !errors.Is(err, inference.ErrProvider) {
		t.Fatalf("provider timeout: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := tr.DiscoverCatalog(ctx, conn, key); !errors.Is(err, context.Canceled) {
		t.Fatalf("caller cancellation: %v", err)
	}
}

func TestPasuTransportRefusesCredentialInCompletion(t *testing.T) {
	const key = "synthetic-private-provider-credential"
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"model":"fixture","choices":[{"message":{"content":"echo ` + key + `"}}]}`))
	}))
	defer server.Close()
	tr := PasuTransport{Timeout: time.Second, RootCAs: pasuTestRoots(server)}
	dispatch := inference.Dispatch{Connection: inference.Connection{Provider: inference.Local, BaseURL: server.URL + "/v1", CredentialRef: "fixture"}, Model: "fixture"}
	ans, _, err := tr.Call(t.Context(), dispatch, func(context.Context) (string, error) { return key, nil }, nil, Request{Parts: []Part{{Text: "synthetic"}}})
	if !errors.Is(err, inference.ErrProvider) || ans.Text != "" {
		t.Fatal("credential-bearing completion was not rejected")
	}
}

func TestPasuDiscoveryReadsDocumentedAnthropicCursor(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.URL.Path != "/v1/models" {
			t.Error("model listing changed endpoint")
		}
		switch r.URL.Query().Get("after_id") {
		case "":
			_, _ = w.Write([]byte(`{"data":[{"id":"first"}],"has_more":true,"last_id":"first"}`))
		case "first":
			_, _ = w.Write([]byte(`{"data":[{"id":"second"}],"has_more":false,"last_id":"second"}`))
		default:
			t.Error("unexpected model cursor")
		}
	}))
	defer server.Close()
	wire := &pasuRoundTripper{}
	ctx := t.Context()
	got, err := discoverPasuPages(ctx, ctx, server.Client(), wire, server.URL+"/v1", ProviderAnthropic)
	if err != nil || !got.Complete || strings.Join(got.IDs, ",") != "first,second" || requests.Load() != 2 {
		t.Fatalf("expected complete two-page inventory: %v %v %v", got.IDs, got.Complete, err)
	}
	got, err = discoverPasuPages(ctx, ctx, server.Client(), wire, server.URL+"/v1", ProviderCompatible)
	if err != nil || got.Complete || strings.Join(got.IDs, ",") != "first" || requests.Load() != 3 {
		t.Fatalf("unknown provider pagination should stay partial: %v %v %v", got.IDs, got.Complete, err)
	}
}

func TestPasuLocalRequiresTrustedHTTPS(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		_, _ = w.Write([]byte(`{"data":[{"id":"fixture"}]}`))
	}))
	defer server.Close()
	c := inference.Connection{Provider: inference.Local, BaseURL: server.URL + "/v1"}
	auth := func(context.Context) (string, error) { return "", nil }
	tr := PasuTransport{Timeout: time.Second}
	if _, err := tr.Discover(t.Context(), c, auth); !errors.Is(err, inference.ErrProvider) || requests.Load() != 0 {
		t.Fatalf("untrusted TLS reached the provider's HTTP handler: %v", err)
	}
	tr.RootCAs = pasuTestRoots(server)
	if ids, err := tr.Discover(t.Context(), c, auth); err != nil || len(ids) != 1 || requests.Load() != 1 {
		t.Fatalf("trusted local TLS did not discover a model: %v %v", ids, err)
	}
	c.BaseURL = "http://192.168.10.2/v1"
	if _, err := tr.Discover(t.Context(), c, auth); !errors.Is(err, inference.ErrDenied) || requests.Load() != 1 {
		t.Fatalf("private HTTP discovery accepted without approval: %v", err)
	}
}

func TestPasuLocalTailnetDNSRequiresPrivateTailnetPeers(t *testing.T) {
	c := inference.Connection{Provider: inference.Local, BaseURL: "https://model.fixture.ts.net:8443/v1"}
	tr := PasuTransport{Timeout: time.Second, Resolve: func(context.Context, string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.ParseIP("100.64.0.18")}, {IP: net.ParseIP("fd7a:115c:a1e0::18")}}, nil
	}}
	if _, _, err := tr.client(t.Context(), c, false); err != nil {
		t.Fatal("existing TLS tailnet address is not accepted")
	}
	tr.Resolve = func(context.Context, string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.ParseIP("100.64.0.18")}, {IP: net.ParseIP("192.168.0.18")}}, nil
	}
	if _, _, err := tr.client(t.Context(), c, false); !errors.Is(err, inference.ErrDenied) {
		t.Fatal("mixed address scopes unexpectedly accepted")
	}
}

func TestPasuTransportEffortMetadataAndDispatch(t *testing.T) {
	var gotBody map[string]any
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			_, _ = w.Write([]byte(`{"data":[` +
				`{"id":"reasoner","efforts":["low","medium","high","bogus"]},` +
				`{"id":"auto-reasoner","capabilities":{"reasoning_efforts":["auto","high"]}},` +
				`{"id":"plain"}` +
				`]}`))
		case "/v1/chat/completions":
			if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
				t.Errorf("decode request: %v", err)
			}
			_, _ = w.Write([]byte(`{"model":"reasoner","choices":[{"message":{"content":"synthetic answer"}}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	c := inference.Connection{Provider: inference.Local, BaseURL: server.URL + "/v1"}
	tr := PasuTransport{Timeout: time.Second, RootCAs: pasuTestRoots(server)}
	auth := func(context.Context) (string, error) { return "", nil }
	list, err := tr.DiscoverCatalogMetadata(t.Context(), c, auth)
	ids, efforts, complete := list.IDs, list.Efforts, list.Complete
	if err != nil || !complete || len(ids) != 3 {
		t.Fatalf("DiscoverCatalogMetadata = %v, %v, %v, %v", ids, efforts, complete, err)
	}
	if strings.Join(efforts["reasoner"], ",") != "low,medium,high" {
		t.Fatalf("reasoner efforts = %v, want [low medium high]", efforts["reasoner"])
	}
	if strings.Join(efforts["auto-reasoner"], ",") != "auto,high" {
		t.Fatalf("auto-reasoner efforts = %v, want [auto high]", efforts["auto-reasoner"])
	}
	if plainEfforts, present := efforts["plain"]; !present || len(plainEfforts) != 0 {
		t.Fatalf("plain efforts = %v (present=%v), want present empty", plainEfforts, present)
	}
	dispatch := inference.Dispatch{Connection: c, Model: "reasoner"}
	if _, _, err := tr.Call(t.Context(), dispatch, auth, nil, Request{Parts: []Part{{Text: "synthetic"}}, Effort: "high", MaxTokens: 512}); err != nil {
		t.Fatalf("Call with effort: %v", err)
	}
	if gotBody["reasoning_effort"] != "high" {
		t.Fatalf("reasoning_effort sent = %v, want high", gotBody["reasoning_effort"])
	}
	if gotBody["max_tokens"] != float64(512) {
		t.Fatalf("max_tokens sent = %v, want 512", gotBody["max_tokens"])
	}
	gotBody = nil
	if _, _, err := tr.Call(t.Context(), dispatch, auth, nil, Request{Parts: []Part{{Text: "synthetic"}}, Effort: "auto"}); err != nil {
		t.Fatalf("Call with auto effort: %v", err)
	}
	if _, present := gotBody["reasoning_effort"]; present {
		t.Fatalf("auto effort unexpectedly set reasoning_effort: %v", gotBody["reasoning_effort"])
	}
	if _, present := gotBody["max_tokens"]; present {
		t.Fatalf("unset MaxTokens unexpectedly set max_tokens: %v", gotBody["max_tokens"])
	}
}

func TestPasuTransportAcceptsArrayContent(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"model":"fixture","choices":[{"message":{"content":[{"type":"text","text":"52"}]}}]}`))
	}))
	defer server.Close()
	tr := PasuTransport{Timeout: time.Second, RootCAs: pasuTestRoots(server)}
	ans, _, err := tr.Call(t.Context(), inference.Dispatch{Connection: inference.Connection{Provider: inference.Local, BaseURL: server.URL + "/v1"}, Model: "fixture"},
		func(context.Context) (string, error) { return "", nil }, nil, Request{Parts: []Part{{Text: "synthetic"}}})
	if err != nil || ans.Text != "52" || ans.Model != "fixture" {
		t.Fatalf("array content answer = %#v err %v", ans, err)
	}
}

func TestChatContentText(t *testing.T) {
	if got, err := chatContentText([]byte(`"52"`)); err != nil || got != "52" {
		t.Fatalf("string content = %q err %v", got, err)
	}
	if got, err := chatContentText([]byte(`[{"type":"text","text":"5"},{"type":"text","text":"2"}]`)); err != nil || got != "52" {
		t.Fatalf("array content = %q err %v", got, err)
	}
	if got, err := chatContentText([]byte(`null`)); err != nil || got != "" {
		t.Fatalf("null content = %q err %v", got, err)
	}
	if got, err := chatContentText(nil); err != nil || got != "" {
		t.Fatalf("absent content = %q err %v", got, err)
	}
	for _, raw := range []string{`{"text":"52"}`, `52`, `true`} {
		if got, err := chatContentText([]byte(raw)); err == nil {
			t.Fatalf("malformed content %s returned %q with no error", raw, got)
		}
	}
}

func TestPasuTransportRetriesUnsupportedMaxTokens(t *testing.T) {
	var bodies []map[string]any
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode request: %v", err)
		}
		bodies = append(bodies, body)
		if _, ok := body["max_tokens"]; ok {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"Unsupported parameter: 'max_tokens' is not supported with this model. Use 'max_completion_tokens' instead.","type":"invalid_request_error","param":"max_tokens","code":"unsupported_parameter"}}`))
			return
		}
		if body["max_completion_tokens"] != float64(512) {
			t.Errorf("retry max_completion_tokens = %v, want 512", body["max_completion_tokens"])
		}
		_, _ = w.Write([]byte(`{"model":"reasoner","choices":[{"message":{"content":"synthetic answer"}}]}`))
	}))
	defer server.Close()
	tr := PasuTransport{Timeout: time.Second, RootCAs: pasuTestRoots(server)}
	ans, _, err := tr.Call(t.Context(), inference.Dispatch{Connection: inference.Connection{Provider: inference.Local, BaseURL: server.URL + "/v1"}, Model: "reasoner"},
		func(context.Context) (string, error) { return "", nil }, nil, Request{Parts: []Part{{Text: "synthetic"}}, MaxTokens: 512})
	if err != nil || ans.Text != "synthetic answer" {
		t.Fatalf("max_tokens rejection retry = %#v err %v", ans, err)
	}
	if len(bodies) != 2 {
		t.Fatalf("provider calls = %d, want 2", len(bodies))
	}
	if bodies[0]["max_tokens"] != float64(512) {
		t.Fatalf("first request omitted configured max_tokens: %v", bodies[0])
	}
}

func TestPasuTransportKeepsMaxTokensWhenAccepted(t *testing.T) {
	var got map[string]any
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Errorf("decode request: %v", err)
		}
		_, _ = w.Write([]byte(`{"model":"plain","choices":[{"message":{"content":"ok"}}]}`))
	}))
	defer server.Close()
	tr := PasuTransport{Timeout: time.Second, RootCAs: pasuTestRoots(server)}
	if _, _, err := tr.Call(t.Context(), inference.Dispatch{Connection: inference.Connection{Provider: inference.Local, BaseURL: server.URL + "/v1"}, Model: "plain"},
		func(context.Context) (string, error) { return "", nil }, nil, Request{Parts: []Part{{Text: "synthetic"}}, MaxTokens: 256}); err != nil {
		t.Fatal(err)
	}
	if got["max_tokens"] != float64(256) {
		t.Fatalf("accepted provider max_tokens = %v, want 256", got["max_tokens"])
	}
	if _, present := got["max_completion_tokens"]; present {
		t.Fatalf("accepted provider unexpectedly received max_completion_tokens: %v", got)
	}
}

func TestPasuTransportKeepsCapWhenMaxCompletionTokensValueRejected(t *testing.T) {
	var bodies []map[string]any
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode request: %v", err)
		}
		bodies = append(bodies, body)
		if _, ok := body["max_tokens"]; ok {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"Unsupported parameter: 'max_tokens' is not supported with this model. Use 'max_completion_tokens' instead.","type":"invalid_request_error","param":"max_tokens","code":"unsupported_parameter"}}`))
			return
		}
		if _, ok := body["max_completion_tokens"]; ok {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"max_completion_tokens must be at least 16","type":"invalid_request_error","param":"max_completion_tokens","code":"invalid_value"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"model":"reasoner","choices":[{"message":{"content":"uncapped"}}]}`))
	}))
	defer server.Close()
	tr := PasuTransport{Timeout: time.Second, RootCAs: pasuTestRoots(server)}
	ans, _, err := tr.Call(t.Context(), inference.Dispatch{Connection: inference.Connection{Provider: inference.Local, BaseURL: server.URL + "/v1"}, Model: "reasoner"},
		func(context.Context) (string, error) { return "", nil }, nil, Request{Parts: []Part{{Text: "synthetic"}}, MaxTokens: 8})
	if err == nil {
		t.Fatalf("value-range rejection of max_completion_tokens succeeded: %#v bodies=%v", ans, bodies)
	}
	if len(bodies) != 2 {
		t.Fatalf("provider calls = %d, want 2 (no uncapped third request): %v", len(bodies), bodies)
	}
	if bodies[0]["max_tokens"] != float64(8) {
		t.Fatalf("first request omitted configured max_tokens: %v", bodies[0])
	}
	if bodies[1]["max_completion_tokens"] != float64(8) {
		t.Fatalf("retry omitted supported max_completion_tokens cap: %v", bodies[1])
	}
}

func TestPasuTransportKeepsCapWhenMaxCompletionTokensUnsupportedValueRejected(t *testing.T) {
	var bodies []map[string]any
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode request: %v", err)
		}
		bodies = append(bodies, body)
		if _, ok := body["max_tokens"]; ok {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"Unsupported parameter: 'max_tokens' is not supported with this model. Use 'max_completion_tokens' instead.","type":"invalid_request_error","param":"max_tokens","code":"unsupported_parameter"}}`))
			return
		}
		if _, ok := body["max_completion_tokens"]; ok {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"code":"invalid_value","message":"Unsupported value: max_completion_tokens does not support 8 with this model."}}`))
			return
		}
		_, _ = w.Write([]byte(`{"model":"reasoner","choices":[{"message":{"content":"uncapped"}}]}`))
	}))
	defer server.Close()
	tr := PasuTransport{Timeout: time.Second, RootCAs: pasuTestRoots(server)}
	ans, _, err := tr.Call(t.Context(), inference.Dispatch{Connection: inference.Connection{Provider: inference.Local, BaseURL: server.URL + "/v1"}, Model: "reasoner"},
		func(context.Context) (string, error) { return "", nil }, nil, Request{Parts: []Part{{Text: "synthetic"}}, MaxTokens: 8})
	if err == nil {
		t.Fatalf("unsupported-value rejection of max_completion_tokens succeeded: %#v bodies=%v", ans, bodies)
	}
	if len(bodies) != 2 {
		t.Fatalf("provider calls = %d, want 2 (no uncapped third request): %v", len(bodies), bodies)
	}
	if bodies[0]["max_tokens"] != float64(8) {
		t.Fatalf("first request omitted configured max_tokens: %v", bodies[0])
	}
	if bodies[1]["max_completion_tokens"] != float64(8) {
		t.Fatalf("retry omitted supported max_completion_tokens cap: %v", bodies[1])
	}
}

func TestPasuTransportKeepsCapWhenMaxCompletionTokensSettingRejected(t *testing.T) {
	var bodies []map[string]any
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode request: %v", err)
		}
		bodies = append(bodies, body)
		if _, ok := body["max_tokens"]; ok {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"Unsupported parameter: 'max_tokens' is not supported with this model. Use 'max_completion_tokens' instead.","type":"invalid_request_error","param":"max_tokens","code":"unsupported_parameter"}}`))
			return
		}
		if _, ok := body["max_completion_tokens"]; ok {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`A max_completion_tokens setting of 8 is not supported by this model`))
			return
		}
		_, _ = w.Write([]byte(`{"model":"reasoner","choices":[{"message":{"content":"uncapped"}}]}`))
	}))
	defer server.Close()
	tr := PasuTransport{Timeout: time.Second, RootCAs: pasuTestRoots(server)}
	ans, _, err := tr.Call(t.Context(), inference.Dispatch{Connection: inference.Connection{Provider: inference.Local, BaseURL: server.URL + "/v1"}, Model: "reasoner"},
		func(context.Context) (string, error) { return "", nil }, nil, Request{Parts: []Part{{Text: "synthetic"}}, MaxTokens: 8})
	if err == nil {
		t.Fatalf("max_completion_tokens setting rejection succeeded: %#v bodies=%v", ans, bodies)
	}
	if len(bodies) != 2 {
		t.Fatalf("provider calls = %d, want 2 (no uncapped third request): %v", len(bodies), bodies)
	}
	if bodies[0]["max_tokens"] != float64(8) {
		t.Fatalf("first request omitted configured max_tokens: %v", bodies[0])
	}
	if bodies[1]["max_completion_tokens"] != float64(8) {
		t.Fatalf("retry omitted supported max_completion_tokens cap: %v", bodies[1])
	}
}

func TestPasuTransportKeepsCapWhenMaxCompletionTokensErrorNamesOtherParam(t *testing.T) {
	var bodies []map[string]any
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode request: %v", err)
		}
		bodies = append(bodies, body)
		if _, ok := body["max_tokens"]; ok {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"Unsupported parameter: 'max_tokens' is not supported with this model. Use 'max_completion_tokens' instead.","type":"invalid_request_error","param":"max_tokens","code":"unsupported_parameter"}}`))
			return
		}
		if _, ok := body["max_completion_tokens"]; ok {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"code":"unsupported_parameter","param":"reasoning_effort","message":"Unsupported parameter reasoning_effort when combined with max_completion_tokens"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"model":"reasoner","choices":[{"message":{"content":"uncapped"}}]}`))
	}))
	defer server.Close()
	tr := PasuTransport{Timeout: time.Second, RootCAs: pasuTestRoots(server)}
	ans, _, err := tr.Call(t.Context(), inference.Dispatch{Connection: inference.Connection{Provider: inference.Local, BaseURL: server.URL + "/v1"}, Model: "reasoner"},
		func(context.Context) (string, error) { return "", nil }, nil, Request{Parts: []Part{{Text: "synthetic"}}, MaxTokens: 8})
	if err == nil {
		t.Fatalf("reasoning_effort rejection on max_completion_tokens retry succeeded: %#v bodies=%v", ans, bodies)
	}
	if len(bodies) != 2 {
		t.Fatalf("provider calls = %d, want 2 (no uncapped third request): %v", len(bodies), bodies)
	}
	if bodies[0]["max_tokens"] != float64(8) {
		t.Fatalf("first request omitted configured max_tokens: %v", bodies[0])
	}
	if bodies[1]["max_completion_tokens"] != float64(8) {
		t.Fatalf("retry omitted supported max_completion_tokens cap: %v", bodies[1])
	}
}

func TestPasuTransportRetriesUnknownMaxCompletionTokensParameter(t *testing.T) {
	var bodies []map[string]any
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode request: %v", err)
		}
		bodies = append(bodies, body)
		if _, ok := body["max_tokens"]; ok {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"Unsupported parameter: 'max_tokens' is not supported with this model. Use 'max_completion_tokens' instead.","type":"invalid_request_error","param":"max_tokens","code":"unsupported_parameter"}}`))
			return
		}
		if _, ok := body["max_completion_tokens"]; ok {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"unknown parameter 'max_completion_tokens'","type":"invalid_request_error","param":"max_completion_tokens","code":"unknown_parameter"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"model":"reasoner","choices":[{"message":{"content":"synthetic answer"}}]}`))
	}))
	defer server.Close()
	tr := PasuTransport{Timeout: time.Second, RootCAs: pasuTestRoots(server)}
	ans, _, err := tr.Call(t.Context(), inference.Dispatch{Connection: inference.Connection{Provider: inference.Local, BaseURL: server.URL + "/v1"}, Model: "reasoner"},
		func(context.Context) (string, error) { return "", nil }, nil, Request{Parts: []Part{{Text: "synthetic"}}, MaxTokens: 512})
	if err != nil || ans.Text != "synthetic answer" {
		t.Fatalf("unknown max_completion_tokens retry = %#v err %v", ans, err)
	}
	if len(bodies) != 3 {
		t.Fatalf("provider calls = %d, want 3 after both token-cap fields were rejected: %v", len(bodies), bodies)
	}
	if bodies[1]["max_completion_tokens"] != float64(512) {
		t.Fatalf("retry omitted max_completion_tokens: %v", bodies[1])
	}
	if _, present := bodies[2]["max_tokens"]; present {
		t.Fatalf("uncapped retry still sent max_tokens: %v", bodies[2])
	}
	if _, present := bodies[2]["max_completion_tokens"]; present {
		t.Fatalf("uncapped retry still sent max_completion_tokens: %v", bodies[2])
	}
}

func TestPasuTransportRejectsMalformedLaterChoiceContent(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"model":"fixture","choices":[{"message":{"content":"52"}},{"message":{"content":true}}]}`))
	}))
	defer server.Close()
	tr := PasuTransport{Timeout: time.Second, RootCAs: pasuTestRoots(server)}
	ans, _, err := tr.Call(t.Context(), inference.Dispatch{Connection: inference.Connection{Provider: inference.Local, BaseURL: server.URL + "/v1"}, Model: "fixture"},
		func(context.Context) (string, error) { return "", nil }, nil, Request{Parts: []Part{{Text: "synthetic"}}})
	if err == nil {
		t.Fatalf("boolean content in choices[1] returned answer %#v with no error", ans)
	}
}

type localHTTPSettings map[string]string

func (s localHTTPSettings) Get(_ context.Context, k string) (string, error) { return s[k], nil }

func TestLocalHTTPPolicyAndTransport(t *testing.T) {
	ctx := t.Context()
	tr := PasuTransport{Timeout: time.Second}
	for _, tc := range []struct {
		host      string
		allow, ok bool
	}{
		{"localhost", false, true}, {"[::1]", false, true}, {"192.168.1.5", false, false}, {"192.168.1.5", true, true}, {"100.64.0.7", false, false}, {"100.64.0.7", true, true}, {"169.254.1.1", true, false}, {"example.org", true, false}, {"8.8.8.8", true, false},
	} {
		c := inference.Connection{Provider: inference.Local, BaseURL: "http://" + tc.host + "/v1", AllowPrivateHTTP: tc.allow}
		_, _, err := tr.client(ctx, c, false)
		if (err == nil) != tc.ok {
			t.Errorf("%+v: %v", tc, err)
		}
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			w.Write([]byte(`{"data":[{"id":"fixture"}]}`))
		case "/v1/chat/completions":
			w.Write([]byte(`{"model":"fixture","choices":[{"message":{"content":"ok"}}]}`))
		default:
			t.Error(r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	c := inference.Connection{Provider: inference.Local, BaseURL: server.URL + "/v1"}
	auth := func(context.Context) (string, error) { return "", nil }
	if models, err := tr.Discover(ctx, c, auth); err != nil || len(models) != 1 {
		t.Fatal(models, err)
	}
	req := Request{Parts: []Part{{Text: "test"}}}
	if _, facts, err := tr.Call(ctx, inference.Dispatch{Connection: c, Model: "fixture"}, auth, nil, req); err != nil || !facts.Sent {
		t.Fatal(facts, err)
	}
	s := localHTTPSettings{"ai.local_base_url": c.BaseURL, "ai.timeout": "2s"}
	router := Router{Settings: s}
	if err := router.Health(ctx, ProviderLocal); err != nil {
		t.Fatal(err)
	}
	if _, err := router.callRoute(ctx, Route{Provider: ProviderLocal, Model: "fixture"}, req); err != nil {
		t.Fatal(err)
	}
	scoped, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	for _, allow := range []bool{false, true} {
		if allow {
			s["ai.allow_private_http"] = "true"
		}
		if _, err := router.localRouter(scoped, ProviderLocal, "http://10.0.0.6/v1"); (err == nil) != allow {
			t.Fatal(allow, err)
		}
		if _, err := router.localRouter(scoped, ProviderLocal, "http://example.org/v1"); err == nil {
			t.Fatal("public HTTP")
		}
	}
}

// A silent recording is an answer; a refused key is told apart from a provider that is down.
func TestPasuTransportSilenceAndRefusedKey(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer synthetic-key" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"text":"","duration":600,"segments":[]}`))
	}))
	defer server.Close()
	tr := PasuTransport{Timeout: time.Second, RootCAs: pasuTestRoots(server)}
	to := inference.Dispatch{Connection: inference.Connection{Provider: inference.Local, BaseURL: server.URL + "/v1", CredentialRef: "fixture"}, Model: "speech", Operation: inference.Automation}
	ask := func(key string, req Request) error {
		_, _, err := tr.Call(t.Context(), to, func(context.Context) (string, error) { return key, nil }, nil, req)
		return err
	}
	if err := ask("synthetic-key", Request{Task: TaskTranscription, Parts: []Part{{Name: "a.wav", MediaType: "audio/wav", Data: []byte("RIFF")}}}); err != nil {
		t.Fatal(err)
	}
	if err := ask("old-key", Request{Parts: []Part{{Text: "synthetic"}}}); !errors.Is(err, ErrKeyRefused) || !errors.Is(err, inference.ErrProvider) {
		t.Fatal(err)
	}
}

func TestAccountAnswerKeepsToTheTokenLimit(t *testing.T) {
	long := strings.Repeat("word ", 100)
	for _, tc := range []struct {
		name          string
		tokens, limit int
		cut           bool
	}{{"no limit", 0, 0, false}, {"within", 40, 50, false}, {"over", 125, 50, true}, {"tokens unknown", 0, 50, true}, {"mostly thinking", 900, 200, false}} {
		got := withinTokens(harness.Reply{Text: long, OutputTokens: tc.tokens}, tc.limit)
		if cut := got != long; cut != tc.cut || cut && len(got) > tc.limit*4 {
			t.Errorf("%s: %d characters", tc.name, len(got))
		}
	}
}
