package doctender

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/pasu/inference"
)

func TestPasuTransportDiscoveryAndOneShotPrivacy(t *testing.T) {
	var discover, calls atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(100)
	}))
	defer target.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
	tr := PasuTransport{Timeout: 2 * time.Second}
	local := inference.Connection{Provider: inference.Local, BaseURL: server.URL + "/v1"}
	models, err := tr.Discover(context.Background(), local, "")
	if err != nil || len(models) != 1 || models[0] != "synthetic" || discover.Load() != 1 {
		t.Fatalf("discover %v err %v", models, err)
	}
	req := Request{Parts: []Part{{Text: "synthetic confidential marker"}}}
	d := inference.Dispatch{Connection: local, Model: "synthetic"}
	_, err = tr.Call(context.Background(), d, "", req)
	if !errors.Is(err, inference.ErrProvider) || calls.Load() != 1 {
		t.Fatalf("redirect was followed: calls %d err %v", calls.Load(), err)
	}
}

func TestPasuTransportPublicDNSIsPinnedAndPrivateAnswersAreRefused(t *testing.T) {
	ctx := context.Background()
	c := inference.Connection{Provider: inference.Compatible, BaseURL: "https://inference.example.test/v1"}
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
	_, err := tr.Discover(ctx, c, "synthetic-key")
	if err == nil || lookups != 1 || dials != 1 {
		t.Fatalf("resolve=%d dial=%d error=%v", lookups, dials, err)
	}
	tr.Resolve = func(context.Context, string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.ParseIP("1.1.1.1")}, {IP: net.ParseIP("169.254.1.2")}}, nil
	}
	_, err = tr.Discover(ctx, c, "synthetic-key")
	if !errors.Is(err, inference.ErrDenied) || dials != 1 {
		t.Fatalf("reserved peer admitted: dial=%d err=%v", dials, err)
	}
}

func TestPasuTransportRawFailureIsNotPropagated(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte("synthetic-upstream-body-with-privileged-content"))
	}))
	defer server.Close()
	tr := PasuTransport{Timeout: time.Second}
	d := inference.Dispatch{Connection: inference.Connection{Provider: inference.Local, BaseURL: server.URL + "/v1"}, Model: "synthetic"}
	_, err := tr.Call(context.Background(), d, "", Request{Parts: []Part{{Text: "synthetic prompt"}}})
	if !errors.Is(err, inference.ErrRetryableProvider) || strings.Contains(err.Error(), "privileged-content") {
		t.Fatalf("raw failure: %v", err)
	}
}
