package modulekit_test

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/pkg/modulekit"
)

type proxyDialerFunc func(context.Context, string, string) (net.Conn, error)

func (f proxyDialerFunc) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	return f(ctx, network, address)
}

func TestDialProxyTunnelAndBufferedBanner(t *testing.T) {
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect || r.Host != "mail.firm.example:993" {
			t.Errorf("request: %s %s", r.Method, r.Host)
		}
		conn, rw, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		if _, err := rw.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n* OK mail server\r\n"); err != nil {
			return
		}
		if rw.Flush() != nil {
			return
		}
		_, _ = io.Copy(conn, rw)
	}))
	defer proxy.Close()
	t.Setenv("HTTPS_PROXY", proxy.URL)
	t.Setenv("NO_PROXY", "*") // mail tunnels must always reach core's proxy
	ctx := context.WithValue(context.Background(), struct{}{}, "caller")
	dialed := 0
	dialer := proxyDialerFunc(func(got context.Context, network, address string) (net.Conn, error) {
		dialed++
		if got != ctx || network != "tcp" || address != proxy.Listener.Addr().String() {
			t.Errorf("dial bypassed caller/proxy: %s %s", network, address)
		}
		return (&net.Dialer{}).DialContext(got, network, address)
	})
	conn, err := modulekit.DialProxy(ctx, dialer, "mail.firm.example:993")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	reader := bufio.NewReader(conn)
	if banner, err := reader.ReadString('\n'); err != nil || banner != "* OK mail server\r\n" {
		t.Fatalf("banner %q %v", banner, err)
	}
	if _, err := io.WriteString(conn, "STARTTLS\r\n"); err != nil {
		t.Fatal(err)
	}
	if echo, err := reader.ReadString('\n'); err != nil || echo != "STARTTLS\r\n" {
		t.Fatalf("echo %q %v", echo, err)
	}
	if dialed != 1 {
		t.Fatal(dialed)
	}
}

func TestDialProxyConfigurationAndRefusal(t *testing.T) {
	for _, value := range []string{"", "https://core:3128", "http://user:pass@core:3128", "http://core:3128/path"} {
		t.Setenv("HTTPS_PROXY", value)
		dialer := proxyDialerFunc(func(context.Context, string, string) (net.Conn, error) {
			t.Error("dial with invalid proxy")
			return nil, errors.New("unexpected")
		})
		if _, err := modulekit.DialProxy(context.Background(), dialer, "mail.example:993"); err == nil || !strings.Contains(err.Error(), "HTTPS_PROXY") {
			t.Fatalf("%q: %v", value, err)
		}
	}
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "This connection was blocked.", http.StatusForbidden)
	}))
	defer proxy.Close()
	t.Setenv("HTTPS_PROXY", proxy.URL)
	if _, err := modulekit.DialProxy(context.Background(), &net.Dialer{}, "mail.example:993"); err == nil || !strings.Contains(err.Error(), "refused CONNECT: 403") {
		t.Fatalf("refusal: %v", err)
	}
	for _, address := range []string{"mail.example", "mail.example:0", "mail.example:65536", "mail.example:993\r\nInjected: yes"} {
		if _, err := modulekit.DialProxy(context.Background(), nil, address); err == nil {
			t.Fatalf("invalid target accepted: %q", address)
		}
	}
}

func TestDialProxyContextCancelsHandshake(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://core:3128")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	peerDone := make(chan struct{})
	dialer := proxyDialerFunc(func(context.Context, string, string) (net.Conn, error) {
		a, b := net.Pipe()
		go func() {
			defer close(peerDone)
			defer b.Close()
			r, err := http.ReadRequest(bufio.NewReader(b))
			if err != nil {
				t.Error(err)
				return
			}
			if r.Method != http.MethodConnect {
				t.Error(r.Method)
			}
			cancel()
			_, _ = io.Copy(io.Discard, b)
		}()
		return a, nil
	})
	conn, err := modulekit.DialProxy(ctx, dialer, "mail.example:993")
	if conn != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled CONNECT: %v %v", conn, err)
	}
	<-peerDone
}

func TestDialProxyDialFailureAndMalformedResponse(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://core:3128")
	sentinel := errors.New("caller dial refused")
	_, err := modulekit.DialProxy(context.Background(), proxyDialerFunc(func(context.Context, string, string) (net.Conn, error) { return nil, sentinel }), "mail.example:993")
	if !errors.Is(err, sentinel) {
		t.Fatal(err)
	}
	done := make(chan struct{})
	dialer := proxyDialerFunc(func(context.Context, string, string) (net.Conn, error) {
		a, b := net.Pipe()
		go func() {
			defer close(done)
			defer b.Close()
			_, _ = http.ReadRequest(bufio.NewReader(b))
			_, _ = io.WriteString(b, "bad response\r\n")
		}()
		return a, nil
	})
	if _, err := modulekit.DialProxy(context.Background(), dialer, "mail.example:993"); err == nil || !strings.Contains(err.Error(), "read proxy CONNECT") {
		t.Fatal(err)
	}
	<-done
}
