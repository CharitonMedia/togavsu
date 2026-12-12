package supervisor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"
)

// caddyAdminTimeout bounds one admin request, including the response headers
// and the body. Scheduled updates pass a context with no deadline.
var caddyAdminTimeout = 30 * time.Second

var errLoadRejected = errors.New("caddy rejected the load")

// errNotSent marks a switch that failed before its /load request went out.
var errNotSent = errors.New("caddy load not sent")

// errConfigUnread marks a switch that stopped because the live config couldn't
// be read. /load never went out, but where Caddy sends requests isn't known
// until a later read confirms it.
var errConfigUnread = errors.New("caddy config not read")

// CaddyProxy switches the public upstream and records it so a Caddy restart
// keeps the same core.
type CaddyProxy struct {
	AdminURL     string
	AdminSocket  string
	AdminListen  string
	UpstreamFile string
	HTTP         *http.Client
}

func (c *CaddyProxy) Switch(ctx context.Context, upstream string) error {
	if err := validUpstream(upstream); err != nil {
		return fmt.Errorf("%w: %w", ErrSwitchNotApplied, err)
	}
	prev, _ := os.ReadFile(c.UpstreamFile)
	prevUpstream := strings.TrimSpace(string(prev))
	if prevUpstream == "" {
		prevUpstream = "core:8080"
	}
	err := c.post(ctx, upstream)
	if errors.Is(err, errConfigUnread) {
		// /load never went out, so the new core took no requests from this
		// switch. Confirm the route before calling it not switched.
		dials, getErr := c.activeDials(ctx)
		if getErr != nil {
			return fmt.Errorf("%w: %w: %v", ErrSwitchNotApplied, ErrProxyUnreconciled, err)
		}
		if containsDial(dials, upstream) {
			return c.reconcile(ctx, upstream, prevUpstream, prev, err)
		}
		c.restoreFile(prev)
		return fmt.Errorf("%w: %w", ErrSwitchNotApplied, err)
	}
	if err != nil {
		if errors.Is(err, errLoadRejected) || errors.Is(err, errNotSent) {
			// Caddy refused the load, or it was never sent: the new core took no requests.
			c.restoreFile(prev)
			return fmt.Errorf("%w: %w", ErrSwitchNotApplied, err)
		}
		return c.reconcile(ctx, upstream, prevUpstream, prev, err)
	}
	if err := writeFileAtomic(c.UpstreamFile, []byte(upstream+"\n"), 0o644); err != nil {
		// /load already succeeded. A later file error must not let the
		// updater delete the core Caddy is still serving.
		return c.reconcile(ctx, upstream, prevUpstream, prev, err)
	}
	return nil
}

// reconcile runs when /load does not return a usable response. Caddy may
// already have applied the new upstream. Roll that live config back before
// the caller deletes the new core.
func (c *CaddyProxy) reconcile(ctx context.Context, upstream, prevUpstream string, prev []byte, loadErr error) error {
	dials, getErr := c.activeDials(ctx)
	if getErr != nil {
		return fmt.Errorf("%w: %v", ErrProxyUnreconciled, loadErr)
	}
	if containsDial(dials, upstream) {
		if err := c.post(ctx, prevUpstream); err != nil {
			return fmt.Errorf("%w: %v", ErrProxyUnreconciled, err)
		}
		dials, getErr = c.activeDials(ctx)
		if getErr != nil || containsDial(dials, upstream) {
			return fmt.Errorf("%w: live upstream is still %s", ErrProxyUnreconciled, upstream)
		}
	}
	c.restoreFile(prev)
	return loadErr
}

func (c *CaddyProxy) post(ctx context.Context, upstream string) error {
	// The Caddyfile and its entrypoint own TLS selection, default SNI and log
	// redaction. Preserve the live config rather than rebuilding those settings
	// here, including when reconciliation switches back to the previous core.
	cfg, err := c.activeConfig(ctx)
	if err != nil {
		// Switch confirms the live route before it calls this not switched.
		return fmt.Errorf("%w: %w", errConfigUnread, err)
	}
	var targets []map[string]any
	collectProxyUpstreams(cfg, &targets)
	if len(targets) != 1 || targets[0] == nil {
		return fmt.Errorf("%w: %w", errNotSent, ErrProxyUnknown)
	}
	targets[0]["dial"] = upstream
	body, err := json.Marshal(cfg)
	if err != nil {
		return fmt.Errorf("%w: %w", errNotSent, err)
	}
	ctx, cancel := boundDocker(ctx, caddyAdminTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(c.AdminURL, "/")+"/load", bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("%w: %w", errNotSent, err)
	}
	req.Header.Set("Content-Type", "application/json")
	client := c.client()
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	msg, err := readLimited(ctx, res.Body, 2048)
	if err != nil {
		return err
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return fmt.Errorf("%w: %s %s", errLoadRejected, res.Status, strings.TrimSpace(string(msg)))
	}
	return nil
}

func (c *CaddyProxy) activeConfig(ctx context.Context) (any, error) {
	ctx, cancel := boundDocker(ctx, caddyAdminTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(c.AdminURL, "/")+"/config/", nil)
	if err != nil {
		return nil, err
	}
	res, err := c.client().Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	raw, err := readLimited(ctx, res.Body, 1<<20)
	if err != nil {
		return nil, err
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return nil, fmt.Errorf("caddy config %s", res.Status)
	}
	var cfg any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&cfg); err != nil {
		return nil, err
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return nil, errors.New("invalid caddy config")
	}
	return cfg, nil
}

func (c *CaddyProxy) activeDials(ctx context.Context) ([]string, error) {
	cfg, err := c.activeConfig(ctx)
	if err != nil {
		return nil, err
	}
	var dials []string
	collectDials(cfg, &dials)
	return dials, nil
}

func collectProxyUpstreams(v any, out *[]map[string]any) {
	switch val := v.(type) {
	case map[string]any:
		if val["handler"] == "reverse_proxy" {
			upstreams, _ := val["upstreams"].([]any)
			if len(upstreams) == 1 {
				if target, ok := upstreams[0].(map[string]any); ok {
					if dial, ok := target["dial"].(string); ok && validUpstream(dial) == nil {
						*out = append(*out, target)
						return
					}
				}
			}
			// Unknown/dynamic/load-balanced proxies must not be silently
			// ignored when deciding whether this is one managed upstream.
			*out = append(*out, nil)
			return
		}
		for _, child := range val {
			collectProxyUpstreams(child, out)
		}
	case []any:
		for _, child := range val {
			collectProxyUpstreams(child, out)
		}
	}
}

// readLimited waits for the body only until ctx ends, then closes it and
// waits for that read to return. The caller does not keep a goroutine.
func readLimited(ctx context.Context, rc io.ReadCloser, limit int64) ([]byte, error) {
	done := make(chan struct{})
	var buf bytes.Buffer
	var err error
	go func() {
		_, err = io.Copy(&buf, io.LimitReader(rc, limit))
		close(done)
	}()
	select {
	case <-done:
		if err != nil {
			return nil, err
		}
		return buf.Bytes(), nil
	case <-ctx.Done():
		_ = rc.Close()
		<-done
		return nil, ctx.Err()
	}
}

func (c *CaddyProxy) client() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	transport := &http.Transport{ResponseHeaderTimeout: caddyAdminTimeout}
	if sock := c.socketPath(); sock != "" {
		transport.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", sock)
		}
	}
	return &http.Client{Timeout: caddyAdminTimeout, Transport: transport}
}

func (c *CaddyProxy) ActiveUpstream(ctx context.Context) (string, error) {
	dials, err := c.activeDials(ctx)
	if err != nil {
		return "", err
	}
	seen := map[string]struct{}{}
	var uniq []string
	for _, dial := range dials {
		if _, ok := seen[dial]; ok {
			continue
		}
		seen[dial] = struct{}{}
		uniq = append(uniq, dial)
	}
	if len(uniq) != 1 {
		return "", ErrProxyUnknown
	}
	return uniq[0], nil
}

func (c *CaddyProxy) socketPath() string {
	if c != nil && c.AdminSocket != "" {
		return c.AdminSocket
	}
	listen := ""
	if c != nil {
		listen = c.AdminListen
	}
	if strings.HasPrefix(listen, "unix//") {
		return strings.TrimPrefix(listen, "unix/")
	}
	return ""
}

func collectDials(v any, out *[]string) {
	switch val := v.(type) {
	case map[string]any:
		for key, child := range val {
			if key == "dial" {
				if s, ok := child.(string); ok {
					*out = append(*out, s)
				}
			}
			collectDials(child, out)
		}
	case []any:
		for _, child := range val {
			collectDials(child, out)
		}
	}
}

func containsDial(dials []string, upstream string) bool {
	for _, dial := range dials {
		if dial == upstream {
			return true
		}
	}
	return false
}

func (c *CaddyProxy) restoreFile(prev []byte) {
	if len(prev) == 0 {
		_ = os.Remove(c.UpstreamFile)
		return
	}
	_ = os.WriteFile(c.UpstreamFile, prev, 0o644)
}

func validUpstream(upstream string) error {
	host, port, err := net.SplitHostPort(upstream)
	if err != nil || host == "" || port == "" {
		return fmt.Errorf("upstream: %w", ErrBadRequest)
	}
	if strings.ContainsAny(host, " \t/\\") {
		return fmt.Errorf("upstream: %w", ErrBadRequest)
	}
	return nil
}
