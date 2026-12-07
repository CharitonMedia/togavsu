package marketplace

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/CharitonMedia/togavsu/internal/demo"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

// Report forwards a firm's report and returns the marketplace's JSON answer.
func (c *Client) Report(ctx context.Context, module, version, reason string) (map[string]any, error) {
	if demo.Enabled {
		return nil, domain.Forbidden(demo.Unavailable)
	}
	if c == nil || c.Address == nil {
		return nil, ErrNotConfigured
	}
	base, err := BaseURL(c.Address(ctx))
	if err != nil {
		return nil, err
	}
	base.Path += "/v1/reports"
	body, err := json.Marshal(map[string]string{"module_id": module, "version": version, "reason": reason, "source": "firm"})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base.String(), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	hc := c.HTTP
	if hc == nil {
		hc = http.DefaultClient
	}
	client := *hc
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	res, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, fixed.MaxResponseBytes+1))
	if err != nil || int64(len(raw)) > fixed.MaxResponseBytes {
		return nil, ErrUnavailable
	}
	if res.StatusCode < http.StatusOK || res.StatusCode >= http.StatusMultipleChoices {
		var problem Problem
		if json.Unmarshal(raw, &problem) == nil && problem.Detail != "" {
			return nil, &Error{Code: problem.Code, Message: clip(problem.Detail), Status: res.StatusCode}
		}
		return nil, fmt.Errorf("%w: marketplace answered %d", ErrUnavailable, res.StatusCode)
	}
	var answer map[string]any
	if json.Unmarshal(raw, &answer) != nil || answer == nil {
		return nil, ErrUnavailable
	}
	// Older marketplaces used under_review without an explicit hidden field.
	if _, explicit := answer["hidden"].(bool); !explicit {
		switch answer["status"] {
		case "under_review", "rescan_queued":
			answer["hidden"] = true
		case "received_protected":
			answer["hidden"] = false
		}
	}
	return answer, nil
}

// ReportModule is the admin-only client operation used by the core module runtime.
func (s *Service) ReportModule(ctx context.Context, p domain.Principal, module, version, reason string) (map[string]any, error) {
	if err := admin(p); err != nil {
		return nil, err
	}
	reason = strings.TrimSpace(reason)
	if reason == "" || utf8.RuneCountInString(reason) > MaxNoteRunes() {
		return nil, domain.Invalid("reason", "Enter a short reason for the report.")
	}
	answer, err := s.d.Client.Report(ctx, module, version, reason)
	if err != nil {
		return nil, apiError(err)
	}
	return answer, nil
}
