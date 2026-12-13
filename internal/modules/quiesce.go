package modules

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// Quiesce actions: the body's action field on a module's container.quiesce path.
const (
	// QuiesceActionQuiesce asks a module to finish the writes under way and hold new
	// ones until it is told to resume.
	QuiesceActionQuiesce = "quiesce"
	// QuiesceActionResume lets a quiet module write again.
	QuiesceActionResume = "resume"
)

// Quiesce result states.
const (
	QuiesceQuiet   = "quiet"
	QuiesceResumed = "resumed"
	QuiesceSkipped = "skipped"
	QuiesceFailed  = "failed"
)

// quiesceBackupRe is a backup id: letters, digits, - _ and :, at most 128.
var quiesceBackupRe = regexp.MustCompile(`^[A-Za-z0-9_:-]{1,128}$`)

// QuiesceResult is one module's answer to a quiesce or resume call.
type QuiesceResult struct {
	Module string `json:"module"`
	// State is quiet, resumed, skipped or failed.
	State string `json:"state"`
	Error string `json:"error,omitempty"`
}

// quiesceBody is what the core posts to a module's quiesce path.
type quiesceBody struct {
	Action string `json:"action"`
	Backup string `json:"backup"`
}

// ValidateQuiesce checks a quiesce or resume request: the action is quiesce or
// resume, the backup id is plain and short (it may be empty only for resume), and
// each module id is a module id.
func ValidateQuiesce(action, backup string, modules []string) error {
	switch action {
	case QuiesceActionQuiesce, QuiesceActionResume:
	default:
		return domain.Invalid("action", "action is quiesce or resume")
	}
	if backup == "" && action == QuiesceActionQuiesce {
		return domain.Invalid("backup", "a quiesce call names the backup")
	}
	if backup != "" && !quiesceBackupRe.MatchString(backup) {
		return domain.Invalid("backup", "the backup id is letters, digits, -, _ and :, at most 128 characters")
	}
	for i, id := range modules {
		if !domain.ValidModuleID(id) {
			return domain.Invalid(fmt.Sprintf("modules[%d]", i), "module ids are lower-case slugs")
		}
	}
	return nil
}

// quiesceTarget is one module to call, or the reason it is not called.
type quiesceTarget struct {
	module, url, secret string
	skip                bool
	err                 error
}

// Quiesce asks each listed module to finish its writes and report quiet (action
// quiesce), or tells it to write again (action resume), by a signed POST to the
// module's container.quiesce path. A backup calls quiesce before it pauses the
// modules and copies their data folders, and resume after, so a module's rows and
// files match in the archive. Every module is asked at the same time; Quiesce returns
// when each has answered. A module that is not installed, not enabled, or names no
// quiesce path is skipped. Resume with no modules listed resumes every installed
// module that names a quiesce path. The call has no time limit: a module answers
// once its writes are done.
func (s *Service) Quiesce(ctx context.Context, action, backup string, modules []string) ([]QuiesceResult, error) {
	if err := ValidateQuiesce(action, backup, modules); err != nil {
		return nil, err
	}
	ids := modules
	if action == QuiesceActionResume && len(ids) == 0 {
		var err error
		if ids, err = s.quiesceModules(ctx); err != nil {
			return nil, err
		}
	}
	seen := map[string]bool{}
	var targets []quiesceTarget
	for _, id := range ids {
		if seen[id] {
			continue
		}
		seen[id] = true
		targets = append(targets, s.quiesceTarget(ctx, id))
	}
	out := sendQuiesce(ctx, s.d.HTTP, s.now, action, backup, targets)
	if action == QuiesceActionResume {
		s.notePauses(out)
	}
	return out, nil
}

// BackupPause is a module whose latest resume after a backup failed: it still holds
// its writes. The supervisor keeps asking, and mails the admins after a few tries.
// A pause the module didn't answer in time puts no line on its card; the supervisor
// mails the admins about that copy instead.
type BackupPause struct {
	// Since is when its first failed resume came; Error is the latest one's reason.
	Since time.Time
	Error string
}

// notePauses records each resume that failed, and clears each module that resumed or
// that the core skipped (not running, so not holding its writes).
func (s *Service) notePauses(results []QuiesceResult) {
	s.pausedMu.Lock()
	defer s.pausedMu.Unlock()
	for _, r := range results {
		if r.State != QuiesceFailed {
			delete(s.paused, r.Module)
			continue
		}
		if s.paused == nil {
			s.paused = map[string]BackupPause{}
		}
		p, had := s.paused[r.Module]
		if !had {
			p.Since = s.now()
		}
		p.Error = r.Error
		s.paused[r.Module] = p
	}
}

// backupPause returns the module's pause, or nil while it writes.
func (s *Service) backupPause(id string) *BackupPause {
	s.pausedMu.Lock()
	defer s.pausedMu.Unlock()
	p, ok := s.paused[id]
	if !ok {
		return nil
	}
	return &p
}

// quiesceModules lists the installed modules whose manifests name a quiesce path. A
// module whose record can't be read is listed, so its result says why.
func (s *Service) quiesceModules(ctx context.Context) ([]string, error) {
	rows, err := s.q(ctx).QueryContext(ctx, `SELECT id FROM core.modules WHERE status IN ('installed', 'disabled') ORDER BY id`)
	if err != nil {
		return nil, err
	}
	var all []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		all = append(all, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := []string{}
	for _, id := range all {
		in, err := s.Installed(ctx, id)
		switch {
		case isNotFound(err):
		case err != nil || in.Manifest.Container.Quiesce != "":
			out = append(out, id)
		}
	}
	return out, nil
}

// quiesceTarget finds where to call a module and the secret to sign with.
func (s *Service) quiesceTarget(ctx context.Context, id string) quiesceTarget {
	t := quiesceTarget{module: id}
	in, err := s.Installed(ctx, id)
	if isNotFound(err) {
		t.skip = true
		return t
	}
	if err != nil {
		t.err = err
		return t
	}
	path := in.Manifest.Container.Quiesce
	if in.Status != StatusInstalled || !in.Enabled || path == "" {
		t.skip = true
		return t
	}
	if s.d.Runtime == nil {
		t.err = errors.New("no module runtime")
		return t
	}
	row, err := s.row(ctx, id)
	if err != nil {
		t.err = err
		return t
	}
	if t.secret, err = s.open(row.WebhookSecret); err != nil {
		t.err = errors.New("the module's webhook secret could not be opened")
		return t
	}
	if t.secret == "" {
		t.err = errors.New("the module has no webhook secret")
		return t
	}
	t.url = strings.TrimRight(s.d.Runtime.BaseURL(id), "/") + path
	return t
}

// sendQuiesce calls every target at once and returns their results in order. The
// client is a copy of base with no time limit, and no deadline is added to ctx. It
// follows no redirect, so the signed body only ever reaches the module's address.
func sendQuiesce(ctx context.Context, base *http.Client, now func() time.Time, action, backup string, targets []quiesceTarget) []QuiesceResult {
	if base == nil {
		base = http.DefaultClient
	}
	c := *base
	c.Timeout = time.Duration(zero)
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	body, _ := json.Marshal(quiesceBody{Action: action, Backup: backup})
	done := QuiesceQuiet
	if action == QuiesceActionResume {
		done = QuiesceResumed
	}
	out := make([]QuiesceResult, len(targets))
	var wg sync.WaitGroup
	for i, t := range targets {
		out[i].Module = t.module
		switch {
		case t.skip:
			out[i].State = QuiesceSkipped
			continue
		case t.err != nil:
			out[i].State, out[i].Error = QuiesceFailed, scrubSecret(t.err.Error(), t.secret)
			continue
		}
		wg.Add(one)
		go func(i int, t quiesceTarget) {
			defer wg.Done()
			state, err := postQuiesce(ctx, &c, t, action, backup, body, now())
			if err != nil {
				out[i].State, out[i].Error = QuiesceFailed, scrubSecret(err.Error(), t.secret)
				return
			}
			if state == "" {
				state = done
			}
			out[i].State = state
		}(i, t)
	}
	wg.Wait()
	return out
}

// quiesceAnswer is the body a module answers a quiesce or resume call with:
// whether it holds its writes now, and the backup it holds them for.
type quiesceAnswer struct {
	Quiet  *bool  `json:"quiet"`
	Backup string `json:"backup"`
}

// postQuiesce sends one signed call and checks the module's answer against what was
// asked. A 2xx with no body is taken as done. A JSON body must explicitly say
// whether writes are held. A quiesce answered {"quiet":false} failed. A
// resume answered {"quiet":true} failed, since the module still holds them, unless it
// names a backup other than this one: that backup quieted it and will resume it, so
// this call is skipped. Any other answer is a failure.
func postQuiesce(ctx context.Context, c *http.Client, t quiesceTarget, action, backup string, body []byte, at time.Time) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.url, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	headers := SignCoreWebhookHeaders(t.secret, at, body)
	if headers == nil {
		return "", errors.New("the call could not be signed")
	}
	for key, values := range headers {
		req.Header[key] = values
	}
	resp, err := c.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, limits().ProxyBodyBytes))
		if text := strings.TrimSpace(strings.ToValidUTF8(string(msg), "")); text != "" {
			return "", fmt.Errorf("module answered %s: %s", resp.Status, text)
		}
		return "", fmt.Errorf("module answered %s", resp.Status)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, limits().WebhookBodyBytes+1))
	if err != nil {
		return "", fmt.Errorf("reading the module's answer: %w", err)
	}
	if int64(len(raw)) > limits().WebhookBodyBytes {
		return "", errors.New("the module's answer exceeds the webhook body limit")
	}
	if len(raw) == zero {
		return "", nil
	}
	var a quiesceAnswer
	if err := json.Unmarshal(raw, &a); err != nil {
		return "", errors.New("the module's answer isn't the JSON the quiesce contract asks for")
	}
	if a.Quiet == nil {
		return "", errors.New("the module's answer must include a boolean quiet field")
	}
	switch {
	case action == QuiesceActionQuiesce && !*a.Quiet:
		return "", errors.New("the module answered that it isn't holding its writes")
	case action == QuiesceActionQuiesce && a.Backup != "" && a.Backup != backup:
		return "", errors.New("the module answered that a different backup holds its writes")
	case action == QuiesceActionResume && *a.Quiet:
		if a.Backup != "" && backup != "" && a.Backup != backup {
			return QuiesceSkipped, nil
		}
		return "", errors.New("the module answered that it still holds its writes")
	}
	return "", nil
}

// scrubSecret keeps the signing secret out of an error the supervisor logs.
func scrubSecret(msg, secret string) string {
	if secret != "" {
		msg = strings.ReplaceAll(msg, secret, "[redacted]")
	}
	return msg
}
