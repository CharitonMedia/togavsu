package modulekit

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/bootstrap"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

// ProxyDialer is implemented by net.Dialer. It dials the proxy, never the target.
type ProxyDialer interface {
	DialContext(context.Context, string, string) (net.Conn, error)
}

// DialProxy opens a raw TCP tunnel to address (host:port) through HTTPS_PROXY.
// Pass the caller's context and dialer; nil uses a net.Dialer with no time limit.
// The context controls establishment, including the CONNECT exchange. The caller
// owns the returned connection and may wrap it in TLS or use it for STARTTLS.
// No TLS is performed here. NO_PROXY is deliberately ignored for these tunnels.
func DialProxy(ctx context.Context, dialer ProxyDialer, address string) (net.Conn, error) {
	configured := strings.TrimSpace(bootstrap.ModuleHTTPSProxy())
	if configured == "" {
		return nil, errors.New("modulekit: HTTPS_PROXY is not configured")
	}
	proxy, err := url.Parse(configured)
	if err != nil || proxy.Scheme != "http" || proxy.Hostname() == "" || proxy.User != nil || proxy.RawQuery != "" || proxy.Fragment != "" || (proxy.Path != "" && proxy.Path != "/") {
		return nil, errors.New("modulekit: HTTPS_PROXY must be an http proxy URL")
	}
	proxyPort := proxy.Port()
	if proxyPort == "" {
		proxyPort = "80"
	}
	host, port, err := net.SplitHostPort(address)
	if err != nil || host == "" || strings.ContainsAny(host, " /\\\t\r\n") {
		return nil, errors.New("modulekit: target must be host:port")
	}
	number, err := strconv.Atoi(port)
	if err != nil || number <= int(0) || number > domain.ModuleNetworkMaxPort {
		return nil, errors.New("modulekit: target port must be from 1 to 65535")
	}
	if dialer == nil {
		dialer = &net.Dialer{}
	}
	conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(proxy.Hostname(), proxyPort))
	if err != nil {
		return nil, fmt.Errorf("modulekit: dial core proxy: %w", err)
	}
	keep := false
	defer func() {
		if !keep {
			conn.Close()
		}
	}()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	request := &http.Request{Method: http.MethodConnect, URL: &url.URL{Opaque: address}, Host: address, Header: make(http.Header)}
	if err := request.Write(conn); err != nil {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		return nil, fmt.Errorf("modulekit: send proxy CONNECT: %w", err)
	}
	reader := bufio.NewReader(conn)
	response, err := http.ReadResponse(reader, request)
	if err != nil {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		return nil, fmt.Errorf("modulekit: read proxy CONNECT: %w", err)
	}
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("modulekit: core proxy refused CONNECT: %s", response.Status)
	}
	if !stop() {
		return nil, fmt.Errorf("modulekit: proxy CONNECT: %w", ctx.Err())
	}
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("modulekit: proxy CONNECT: %w", err)
	}
	keep = true
	return &proxyConn{Conn: conn, reader: reader}, nil
}

type proxyConn struct {
	net.Conn
	reader *bufio.Reader
}

func (c *proxyConn) Read(p []byte) (int, error) { return c.reader.Read(p) }
