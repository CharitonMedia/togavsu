package doctender

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"unicode"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/settings"
)

// The category model (Laya, an optional decision model available as the laya
// service) picks a document's category from the text Doc Tender already read. When it
// is at least doctender.review_confidence sure, its pick is applied; otherwise, or
// when it cannot be reached, the language model picks (PRD 8.21 step 4).

// layaAnswer is the category model's answer.
type layaAnswer struct {
	Category   string  `json:"category"`
	Confidence float64 `json:"confidence"`
	Model      string  `json:"model"`
	Device     string  `json:"device"`
}

// layaTextChars is how much of the document the model reads.
const layaTextChars = domain.DocTenderLayaTextChars

// askLaya asks the category model. An empty doctender.laya_url means the firm turned it
// off, and the answer is errLayaOff.
func (s *Service) askLaya(ctx context.Context, name, text string) (layaAnswer, error) {
	base, err := s.setting(ctx, "doctender.laya_url")
	if err != nil {
		return layaAnswer{}, err
	}
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	if base == "" {
		return layaAnswer{}, errLayaOff
	}
	if !settings.InternalAddress(base) {
		return layaAnswer{}, fmt.Errorf("doctender.laya_url is not a service inside this install")
	}
	// The category model gets the AI tab's wait before fallback (ai.timeout), covering
	// the answer's body too, so a stalled service sends the file to the language model
	// and never holds the worker.
	wait, err := s.duration(ctx, "ai.timeout")
	if err != nil {
		return layaAnswer{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	if r := []rune(text); len(r) > layaTextChars {
		text = string(r[:layaTextChars])
	}
	body, _ := json.Marshal(map[string]string{"name": name, "text": text})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/v1/categorize", bytes.NewReader(body))
	if err != nil {
		return layaAnswer{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	client := categoryHTTPClient(s.d.Laya)
	resp, err := client.Do(req)
	if err != nil {
		return layaAnswer{}, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	if err != nil {
		return layaAnswer{}, err
	}
	if resp.StatusCode != http.StatusOK {
		return layaAnswer{}, fmt.Errorf("category model answered %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	a := layaAnswer{Confidence: -1}
	if err := json.Unmarshal(raw, &a); err != nil {
		return layaAnswer{}, fmt.Errorf("unreadable category model answer: %w", err)
	}
	if a.Confidence < float64(zero) || a.Confidence > float64(one) {
		return layaAnswer{}, fmt.Errorf("category model confidence must be between 0 and 1")
	}
	return a, nil
}

// Only send document text to the address already checked by InternalAddress.
func categoryHTTPClient(client *http.Client) http.Client {
	if client == nil {
		client = http.DefaultClient
	}
	noRedirects := *client
	noRedirects.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return noRedirects
}

var errLayaOff = fmt.Errorf("the category model is turned off")

// courtDomains reads doctender.court_email_domains: the court email domains the firm
// lists, such as courts.mo.gov, separated by commas, spaces or new lines. Empty by
// default, so no state's courts are built in.
func courtDomains(raw string) []string {
	var out []string
	for _, d := range strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || r == ';' || unicode.IsSpace(r) }) {
		d = strings.ToLower(strings.Trim(d, "@."))
		if d != "" {
			out = append(out, d)
		}
	}
	return out
}

// fromCourt is mail sent from one of the domains, or a subdomain of one: the address
// ends in the domain and closes with > or a quote, as a sender's address does.
func fromCourt(head string, domains []string) bool {
	low := strings.ToLower(head)
	for _, d := range domains {
		if regexp.MustCompile(`[@.]` + regexp.QuoteMeta(d) + `[>"]`).MatchString(low) {
			return true
		}
	}
	return false
}

// ruleCategory is a category decided without a model: a Zoom
// recording is a call or meeting, and mail from one of the firm's court email domains
// is a court notice. Empty when no rule applies.
func ruleCategory(source, head string, domains []string) string {
	switch {
	case strings.EqualFold(source, "zoom"):
		return "call_meeting"
	case strings.EqualFold(source, "email") && fromCourt(head, domains):
		return "court_notice"
	}
	return ""
}

// layaModel names the category model's answer for logs: its own model name, or "laya".
func layaModel(a layaAnswer) string {
	if m := strings.TrimSpace(a.Model); m != "" {
		return m
	}
	return "laya"
}
