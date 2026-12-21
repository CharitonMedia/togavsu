package doctender

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

type categoryAttemptSettings struct {
	values  map[string]string
	failKey string
}

func (s categoryAttemptSettings) Get(_ context.Context, key string) (string, error) {
	if key == s.failKey {
		return "", errors.New("synthetic settings failure")
	}
	return s.values[key], nil
}

func TestCategorizingAuditAttemptMatrix(t *testing.T) {
	const approved = "accepted synthetic category"
	for _, tc := range []struct {
		name                             string
		preflight, text                  string
		primaryHTTP, secondaryHTTP, sent int
		provider                         string
		failed, fellBack, wantErr        bool
		validatorOff, canceled           bool
		noPrimaryAttempt                 bool
	}{
		{name: "primary setup error", preflight: "ai.timeout", primaryHTTP: 200, wantErr: true},
		{name: "already canceled before transport", primaryHTTP: 200, canceled: true, wantErr: true},
		{name: "valid answer", primaryHTTP: 200, text: approved, sent: 1, provider: ProviderOpenAI},
		{name: "rejected answer", primaryHTTP: 200, text: "invalid", sent: 1, provider: ProviderOpenAI, failed: true},
		{name: "terminal HTTP failure", primaryHTTP: 503, sent: 1, provider: ProviderOpenAI, failed: true, wantErr: true},
		{name: "secondary succeeds", primaryHTTP: 503, secondaryHTTP: 200, text: approved, sent: 2, provider: ProviderCompatible, fellBack: true},
		{name: "both providers fail", primaryHTTP: 503, secondaryHTTP: 502, sent: 2, provider: ProviderCompatible, failed: true, fellBack: true, wantErr: true},
		{name: "secondary setup error", preflight: "ai.compatible_api_key", primaryHTTP: 503, secondaryHTTP: 200, sent: 1, provider: ProviderOpenAI, failed: true, wantErr: true},
		{name: "primary setup fails before a real fallback", preflight: "ai.compatible_api_key", secondaryHTTP: 200, text: approved, sent: 1, provider: ProviderOpenAI, fellBack: true, noPrimaryAttempt: true},
		{name: "other requests retain behavior", primaryHTTP: 503, sent: 1, wantErr: true, validatorOff: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var sent atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				sent.Add(1)
				status := tc.primaryHTTP
				if strings.HasPrefix(r.URL.Path, "/secondary/") {
					status = tc.secondaryHTTP
				}
				if status != http.StatusOK {
					w.WriteHeader(status)
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"choices": []any{map[string]any{"message": map[string]any{"content": tc.text}}},
					"usage":   map[string]int{"prompt_tokens": 8, "completion_tokens": 5},
				})
			}))
			defer server.Close()
			settings := categoryAttemptSettings{failKey: tc.preflight, values: map[string]string{
				"ai.task_overrides": "{}", "ai.timeout": "3s",
				"ai.primary_provider": ProviderOpenAI, "ai.openai_api_key": "synthetic-key",
				"ai.categorizing_model": "synthetic-primary", "ai.labeling_model": "synthetic-primary",
				"ai.primary_strong_model": "synthetic-primary",
			}}
			if tc.secondaryHTTP != 0 {
				settings.values["ai.secondary_provider"] = ProviderCompatible
				settings.values["ai.secondary_strong_model"] = "synthetic-secondary"
			}
			if tc.noPrimaryAttempt {
				settings.values["ai.primary_provider"] = ProviderCompatible
				settings.values["ai.secondary_provider"] = ProviderOpenAI
			}
			var logs []Response
			var previous []Route
			primaryURL, secondaryURL := server.URL+"/primary", server.URL+"/secondary"
			if tc.noPrimaryAttempt {
				primaryURL, secondaryURL = secondaryURL, primaryURL
			}
			router := &Router{
				Settings: settings, BaseURLs: map[string]string{
					ProviderOpenAI: primaryURL, ProviderCompatible: secondaryURL,
				},
				Log: func(_ context.Context, _ string, resp Response, fallback Route, _, _ domain.ID) error {
					logs = append(logs, resp)
					previous = append(previous, fallback)
					return nil
				},
			}
			req := Request{Task: TaskCategorizing, System: "synthetic categorization", JSON: true}
			if !tc.validatorOff {
				req.validAnswer = func(s string) bool { return s == approved }
			} else {
				req.Task = TaskLabeling
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tc.canceled {
				cancel()
			}
			_, err := router.Call(ctx, req)
			if (err != nil) != tc.wantErr || int(sent.Load()) != tc.sent {
				t.Fatalf("requests=%d error=%v, wanted requests=%d error=%t", sent.Load(), err, tc.sent, tc.wantErr)
			}
			if tc.provider == "" {
				if len(logs) != 0 {
					t.Fatalf("unexpected call log: %v", logs)
				}
				return
			}
			if len(logs) != 1 {
				t.Fatalf("expected one log row grouping the provider attempts, got %v", logs)
			}
			row := logs[0]
			if row.Provider != tc.provider || row.Failed != tc.failed || row.FellBack != tc.fellBack {
				t.Fatalf("unexpected attempt result: %+v", row)
			}
			if (tc.fellBack && !tc.noPrimaryAttempt) != (previous[0].Provider == ProviderOpenAI) {
				t.Fatalf("unexpected earlier attempt: %+v", previous[0])
			}
			if tc.text != "" && (row.PromptTokens != 8 || row.CompletionTokens != 5) {
				t.Fatalf("the recorded answer lost token accounting: %+v", row)
			}
		})
	}
}

func TestPGCategoryTransportDiagnosticsStayOutOfReviewTimelineAndMail(t *testing.T) {
	e := newEnvWithLaya(t, false)
	const diagnostic = "synthetic-provider-private-diagnostic"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		if bytes.Contains(body, []byte("Choose exactly one category for the document")) {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, diagnostic)
			return
		}
		e.ai.srv.Config.Handler.ServeHTTP(w, r)
	}))
	defer srv.Close()
	e.router.BaseURLs[ProviderOpenAI] = srv.URL
	file := e.upload(e.staff, e.open, "synthetic-private-reply.txt", "text/plain", []byte(motion))
	e.drain()
	for _, wait := range []time.Duration{minuteUnit, 10 * minuteUnit, hourUnit} {
		e.clock.advance(wait + secondUnit)
		e.drain()
	}
	ex := e.openExceptions(file.ID)
	if len(ex) != 1 || ex[0].Kind != "category_failed" ||
		!strings.Contains(ex[0].Detail, "answered HTTP 503") || strings.Contains(ex[0].Detail, diagnostic) {
		t.Fatal("category review detail did not preserve only the safe HTTP diagnostic")
	}
	var summary string
	if err := e.pool.QueryRowContext(e.ctx, `SELECT summary FROM events WHERE record_id = $1 AND action = 'doc_tender.exception_opened'`, file.ID).Scan(&summary); err != nil ||
		!strings.Contains(summary, "answered HTTP 503") || strings.Contains(summary, diagnostic) {
		t.Fatalf("timeline did not keep the diagnostic private: %v", err)
	}
	subject, body, err := e.svc.DailyNotice(e.ctx, "")
	if err != nil || subject == "" || !strings.Contains(body, "Category not decided") {
		t.Fatalf("expected the daily notice to include the open category review: %v", err)
	}
	e.set("doctender.review_recipients", "admins")
	before := len(e.mail.all())
	if err := e.svc.mailReviewers(e.ctx, subject, body); err != nil {
		t.Fatal(err)
	}
	mail := e.mail.all()[before:]
	if len(mail) != 1 || !strings.Contains(mail[0], "Category not decided") || strings.Contains(mail[0], diagnostic) {
		t.Fatal("the delivered review email did not keep the diagnostic private")
	}
	var leaks int
	if err := e.pool.QueryRowContext(e.ctx, `SELECT COUNT(*) FROM audit_log WHERE entity = 'ai_call' AND (new_value LIKE $1 OR reason LIKE $1)`, "%"+diagnostic+"%").Scan(&leaks); err != nil || leaks != 0 {
		t.Fatalf("provider diagnostic reached the audit log: %v", err)
	}
}

func TestPGCategoryAuditSurvivesWorkerCancellationAfterReceipt(t *testing.T) {
	e := newEnvWithLaya(t, false)
	file := e.upload(e.staff, e.open, "synthetic-canceled.txt", "text/plain", []byte(motion))
	ctx, cancel := context.WithTimeout(e.ctx, 5*time.Second)
	defer cancel()
	received := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n, err := io.Copy(io.Discard, r.Body); err == nil && n > 0 {
			received <- struct{}{}
			cancel()
		}
		<-r.Context().Done()
	}))
	defer srv.Close()
	e.router.BaseURLs[ProviderOpenAI] = srv.URL
	_, err := e.router.Call(ctx, Request{Task: TaskCategorizing, Parts: []Part{{Text: "synthetic"}}, FileID: file.ID, MatterID: e.open,
		validAnswer: func(string) bool { return true }})
	if !errors.Is(err, context.Canceled) || len(received) != 1 {
		t.Fatalf("expected a canceled call after the synthetic provider got the body, got %v", err)
	}
	if n := e.aiCalls("provider = ? AND task = ? AND file_id = ?"+failedDecisionOutcome, ProviderOpenAI, TaskCategorizing, string(file.ID)); n != 1 {
		t.Fatalf("expected one failed audit attempt after worker cancellation, got %d", n)
	}
}

func TestPGSuccessfulLayaAuditSurvivesWorkerCancellation(t *testing.T) {
	e := newEnvWithLaya(t, false)
	file := e.upload(e.staff, e.open, "synthetic-laya-canceled.txt", "text/plain", []byte(motion))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		_, _ = io.WriteString(w, `{"category":"court_filing","confidence":0.8}`)
	}))
	defer srv.Close()
	e.set("doctender.laya_url", srv.URL)
	ctx, cancel := context.WithCancel(e.ctx)
	defer cancel()
	answer, err := e.svc.askLaya(ctx, file.Name, "synthetic")
	if err != nil || !answer.attempted || answer.Category != "court_filing" {
		t.Fatalf("expected a valid optional categorizer reply: %v", err)
	}
	cancel()
	if err := e.svc.logCall(ctx, TaskCategorizing, Response{Provider: "laya", Model: layaModel(answer)}, Route{}, file.ID, e.open); err != nil {
		t.Fatalf("successful Laya attempt was not recorded after cancellation: %v", err)
	}
	if n := e.aiCalls("provider = ? AND task = ? AND file_id = ?", "laya", TaskCategorizing, string(file.ID)); n != 1 {
		t.Fatalf("expected one successful Laya attempt after worker cancellation, got %d", n)
	}
}

func TestPGCategoryLedgerAndSpendAreAtomicOnAuditTimeout(t *testing.T) {
	e := newEnvWithLaya(t, false)
	file := e.upload(e.staff, e.open, "synthetic-billing-lock.txt", "text/plain", []byte(motion))
	e.drain()
	job := e.jobFor(file.ID)
	var unit domain.ID
	if err := e.pool.QueryRowContext(e.ctx, `SELECT id FROM doc_tender_units WHERE job_id = $1 AND name = 'categorize'`, job.ID).Scan(&unit); err != nil {
		t.Fatal(err)
	}
	const model = "synthetic-billing-lock"
	e.set("ai.model_prices", `{"synthetic-billing-lock":{"input":1000000,"output":1000000}}`)
	snapshot := func() (calls, unitCents, jobCents int) {
		t.Helper()
		if err := e.pool.QueryRowContext(e.ctx, `SELECT
			(SELECT COUNT(*) FROM ai_call_log WHERE model = $1 AND file_id = $2),
			(SELECT cost_cents FROM doc_tender_units WHERE id = $3),
			(SELECT cost_cents FROM doc_tender_jobs WHERE id = $4)`, model, file.ID, unit, job.ID).Scan(&calls, &unitCents, &jobCents); err != nil {
			t.Fatal(err)
		}
		return
	}
	beforeCalls, beforeUnit, beforeJob := snapshot()
	tx, err := e.pool.BeginTx(e.ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(e.ctx, `SELECT id FROM doc_tender_jobs WHERE id = $1 FOR UPDATE`, job.ID); err != nil {
		t.Fatal(err)
	}
	billed := Response{Provider: ProviderOpenAI, Model: model, PromptTokens: 3, CompletionTokens: 2, usageReported: true, auditUsage: true}
	ctx := withCost(e.ctx, job.ID, unit)
	if err := e.svc.logCall(ctx, TaskCategorizing, billed, Route{}, file.ID, e.open); err == nil {
		t.Fatal("expected the locked job update to exhaust the audit deadline")
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if calls, u, j := snapshot(); calls != beforeCalls || u != beforeUnit || j != beforeJob {
		t.Fatalf("timed-out audit persisted partial accounting: calls=%d unit=%d job=%d", calls, u, j)
	}
	if err := e.svc.logCall(ctx, TaskCategorizing, billed, Route{}, file.ID, e.open); err != nil {
		t.Fatal(err)
	}
	if calls, u, j := snapshot(); calls != beforeCalls+1 || u != beforeUnit+5 || j != beforeJob+5 {
		t.Fatalf("retry did not persist exactly one accounted call: calls=%d unit=%d job=%d", calls, u, j)
	}
}
