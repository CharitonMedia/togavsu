//go:build demo

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/CharitonMedia/togavsu/internal/core"
	"github.com/CharitonMedia/togavsu/internal/identity"
)

// The serving process owns practice's cache. Shell commands call its local,
// host-authenticated handlers so the site sees service writes immediately.
const localTestInstallURL = "http://127.0.0.1:8080"

type localTestClient struct {
	base, secret string
	client       http.Client
}

func newLocalTestClient(base, secret string) *localTestClient {
	return &localTestClient{base: base, secret: secret, client: http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

func (c *localTestClient) call(ctx context.Context, path string, input, output any) error {
	body, err := json.Marshal(input)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.secret)
	res, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("local core: %w", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		var problem struct {
			Message string `json:"message"`
		}
		if err := json.NewDecoder(res.Body).Decode(&problem); err == nil && problem.Message != "" {
			return errors.New(problem.Message)
		}
		return fmt.Errorf("local core: %s", res.Status)
	}
	if output == nil {
		_, err = io.Copy(io.Discard, res.Body)
		return err
	}
	return json.NewDecoder(res.Body).Decode(output)
}
func (c *localTestClient) SetupTestInstall(ctx context.Context, in identity.TestInstallInput) error {
	return c.call(ctx, core.LocalTestSetupPath, in, nil)
}
func (c *localTestClient) LoadSampleFirm(ctx context.Context) (core.SampleSummary, error) {
	var summary core.SampleSummary
	err := c.call(ctx, core.LocalSampleFirmPath, struct{}{}, &summary)
	return summary, err
}
func (c *localTestClient) LoadDemoModule(ctx context.Context, file []byte) (core.DemoModuleResult, error) {
	var out core.DemoModuleResult
	if !json.Valid(file) {
		return out, errors.New("load-demo-module: the package file isn't JSON; use the signed package file (.signed.json)")
	}
	err := c.call(ctx, core.LocalDemoModulePath, core.DemoModuleInput{Package: json.RawMessage(file)}, &out)
	return out, err
}
func (c *localTestClient) Close() error { c.client.CloseIdleConnections(); return nil }
