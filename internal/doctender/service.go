package doctender

import (
	"bytes"
	"compress/zlib"
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/db"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/files"
	"github.com/CharitonMedia/togavsu/internal/practice"
)

//go:embed migrations/*.sql
var migrationFS embed.FS

// Migrations returns the Doc Tender migrations (range 800-899). They run after the
// core migrations in internal/db and the files migrations (600-699).
func Migrations() ([]db.Migration, error) { return db.LoadFS(migrationFS) }

// Migrate applies the Doc Tender migrations to plain, a connection without a
// search_path, under the core owner.
func Migrate(ctx context.Context, plain *sql.DB) error {
	ms, err := Migrations()
	if err != nil {
		return err
	}
	if err := db.ValidateMigrationVersions(ms); err != nil {
		return err
	}
	return db.Apply(ctx, plain, db.ApplySpec{Owner: db.CoreOwner, Schema: "core", Dialect: "postgres", Migrations: ms})
}

// Settings is the registry read Doc Tender needs. *settings.Registry implements it.
type Settings interface {
	Get(ctx context.Context, key string) (string, error)
}

// Mailer sends system mail.
type Mailer interface {
	MailAdmins(ctx context.Context, subject, body string) error
	Send(ctx context.Context, to, subject, body string) error
}

// Notifier raises an in-app notification for the review queue's readers (admins and
// attorneys). Nil leaves mail only.
type Notifier interface {
	NotifyReviewers(ctx context.Context, kind, title, link string, matter domain.ID) error
}

// MatterInfo is what Doc Tender reads about a matter: status (closed spends nothing),
// the naming tokens, and what matter matching compares.
type MatterInfo struct {
	ID          domain.ID
	Number      string
	Name        string
	Status      string
	CaseNumber  string
	ClientFirst string
	ClientLast  string
	// ClientOrg is the primary client's organization name, when the client is one.
	ClientOrg string
	// Parties are the full names of the matter's parties.
	Parties []string
}

// Matters reads matters without access checks; access is applied through files.
type Matters interface {
	Matter(ctx context.Context, id domain.ID) (MatterInfo, error)
	All(ctx context.Context) ([]MatterInfo, error)
}

// MatterLister lists the matters p can pick. When Deps.Matters also implements it, the
// Assign matter form offers a picker by name.
type MatterLister interface {
	MatterLists(ctx context.Context, p domain.Principal) (practice.MatterLists, error)
}

// Deps wires the service.
type Deps struct {
	Pool    *sql.DB
	Dialect string
	Files   *files.Service
	// Settings is the live registry; every tunable is read from it per use.
	Settings Settings
	Models   Models
	Matters  Matters
	// MatterViews resolves the caller's view of a matter that is not the file's own (a
	// matter-matching suggestion, a grouping call's spend row) for the role and client
	// rules. It is the same reader files uses (practice.Service.Policy.Matters in the
	// running core).
	MatterViews domain.MatterReader
	Mail        Mailer
	// Audit records category edits; the settings registry audits its own writes.
	Audit  *audit.Service
	Notify Notifier
	// Second is the independent OCR read of scanned pages and photos (Tesseract).
	Second SecondReader
	// Media reads audio and video the native readers can't (ffmpeg).
	Media MediaTool
	// Docs converts Word-family documents (wordcraft-cli).
	Docs DocConverter
	// Laya can supply a category-service test client. Nil uses direct connections
	// to validated internal addresses. Requests use the job context with no redirects.
	Laya *http.Client
	// System is Doc Tender's principal: Source system with the user id written to
	// saved_by and made_by.
	System domain.Principal
	// Worker names this process's leases.
	Worker string
	Now    func() time.Time
	// OnPublished runs inside the publish transaction after the result row is written.
	// VersionID and RenditionID are the version and Markdown copy this publication
	// committed, not a later current version. A nil hook changes nothing. The hook
	// enqueues work; it does not extract, so an extraction failure cannot roll back
	// publication. An enqueue error does, and Doc Tender retries the job.
	OnPublished func(ctx context.Context, pub Published) error
}

// Published is one committed Doc Tender result.
type Published struct {
	FileID      domain.ID
	VersionID   domain.ID
	RenditionID domain.ID
	MatterID    domain.ID
	// Category is Doc Tender's classification for this publication, such as court_notice.
	Category string
}

// Service is Doc Tender.
type Service struct {
	d     Deps
	now   func() time.Time
	wake  chan struct{}
	mu    sync.Mutex
	newID func() (domain.ID, error)
	// health caches provider checks for one worker pass.
	health map[string]error
}

// New validates the dependencies.
func New(d Deps) (*Service, error) {
	switch {
	case d.Pool == nil, d.Files == nil, d.Settings == nil, d.Models == nil, d.Matters == nil, d.MatterViews == nil:
		return nil, errors.New("doctender: pool, files, settings, models, matters and matter views are required")
	case d.System.Source != domain.SourceSystem || d.System.UserID.IsZero():
		return nil, errors.New("doctender: a system principal with a user id is required")
	}
	if d.Dialect == "" {
		d.Dialect = "postgres"
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Worker == "" {
		d.Worker = "core"
	}
	return &Service{d: d, now: func() time.Time { return d.Now().UTC() }, wake: make(chan struct{}, one), newID: domain.NewID}, nil
}

// Wake is signalled when a job is queued; the worker loop waits on it.
func (s *Service) Wake() <-chan struct{} { return s.wake }

func (s *Service) signal() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// matterReadable reports whether p may read the matter itself (its number, name and
// parties): the role and client rules, as files and practice decide them. Any error is a no.
func (s *Service) matterReadable(ctx context.Context, p domain.Principal, matter domain.ID) bool {
	if matter == "" {
		return false
	}
	if p.Source == domain.SourceSystem {
		return true
	}
	view, err := s.d.MatterViews.View(ctx, p, matter)
	if err != nil {
		return false
	}
	return domain.Decide(p, domain.AccessInput{Resource: domain.ResMatter, Action: domain.ActionRead, MatterID: matter,
		ClientMatter: view.ClientMatter, SharedWithClient: view.ClientMatter}).Allow
}

// PickableMatters lists the matters p may assign a file to, for the Assign matter picker:
// every matter p can read, as practice decides. Closed matters stay in, since a
// reviewed document can belong to one. ok is false when Deps.Matters can't list them,
// and the form takes a typed matter id.
func (s *Service) PickableMatters(ctx context.Context, p domain.Principal) (practice.MatterList, bool) {
	lister, ok := s.d.Matters.(MatterLister)
	if !ok {
		return practice.MatterList{}, false
	}
	lists, err := lister.MatterLists(ctx, p)
	if err != nil {
		return practice.MatterList{}, false
	}
	return lists.Readable, true
}

// ---- small helpers ----

func us(t time.Time) int64 { return domain.UnixMicroUTC(t) }

func fromUS(v int64) time.Time { return domain.FromUnixMicro(v) }

func nullID(id domain.ID) any {
	if id == "" {
		return nil
	}
	return string(id)
}

func jsonUnmarshal(b []byte, v any) error { return json.Unmarshal(b, v) }

func jsonText(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return "{}"
	}
	return string(b)
}

func zlibBytes(raw []byte) []byte {
	var buf bytes.Buffer
	zw := zlib.NewWriter(&buf)
	_, _ = zw.Write(raw)
	_ = zw.Close()
	return buf.Bytes()
}

func (s *Service) q(ctx context.Context) audit.Querier { return audit.Conn(ctx, s.d.Pool) }

func (s *Service) exec(ctx context.Context, query string, args ...any) (sql.Result, error) {
	return s.q(ctx).ExecContext(ctx, db.Rebind(query, s.d.Dialect), args...)
}

func (s *Service) query(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	return s.q(ctx).QueryContext(ctx, db.Rebind(query, s.d.Dialect), args...)
}

func (s *Service) row(ctx context.Context, query string, args ...any) *sql.Row {
	return s.q(ctx).QueryRowContext(ctx, db.Rebind(query, s.d.Dialect), args...)
}

func (s *Service) tx(ctx context.Context, fn func(ctx context.Context) error) error {
	return audit.WithTx(ctx, s.d.Pool, fn)
}

func (s *Service) id() (domain.ID, error) { return s.newID() }

// setting reads one registry value.
func (s *Service) setting(ctx context.Context, key string) (string, error) {
	return s.d.Settings.Get(ctx, key)
}

func (s *Service) duration(ctx context.Context, key string) (time.Duration, error) {
	raw, err := s.setting(ctx, key)
	if err != nil {
		return zeroDuration, err
	}
	return time.ParseDuration(raw)
}

func (s *Service) intSetting(ctx context.Context, key string) (int, error) {
	raw, err := s.setting(ctx, key)
	if err != nil {
		return zero, err
	}
	return strconv.Atoi(strings.TrimSpace(raw))
}

func (s *Service) boolSetting(ctx context.Context, key string) (bool, error) {
	raw, err := s.setting(ctx, key)
	if err != nil {
		return false, err
	}
	return strconv.ParseBool(raw)
}

// threshold is doctender.review_confidence: the category model's pick is applied only
// when it is at least this sure; below it the language model decides.
func (s *Service) threshold(ctx context.Context) (float64, error) {
	raw, err := s.setting(ctx, "doctender.review_confidence")
	if err != nil {
		return float64(zero), err
	}
	return strconv.ParseFloat(strings.TrimSpace(raw), 64)
}

func (s *Service) retrySchedule(ctx context.Context) ([]time.Duration, error) {
	raw, err := s.setting(ctx, "doctender.retry_schedule")
	if err != nil {
		return nil, err
	}
	var parts []string
	if err := json.Unmarshal([]byte(raw), &parts); err != nil {
		return nil, fmt.Errorf("doctender.retry_schedule: %w", err)
	}
	out := make([]time.Duration, zero, len(parts))
	for _, p := range parts {
		d, err := time.ParseDuration(p)
		if err != nil {
			return nil, fmt.Errorf("doctender.retry_schedule: %w", err)
		}
		out = append(out, d)
	}
	return out, nil
}

// appendEvent adds a timeline row in the caller's transaction.
func (s *Service) appendEvent(ctx context.Context, action, recordType string, record, matter domain.ID, summary string) error {
	id, err := s.id()
	if err != nil {
		return err
	}
	at := us(s.now())
	_, err = s.exec(ctx, `INSERT INTO events (id, created_at, updated_at, created_by, actor_kind, actor_id, action, record_type, record_id, matter_id, summary, client_visible)
VALUES (?,?,?,?,'system',?,?,?,?,?,?,0)`, id, at, at, string(s.d.System.UserID), string(s.d.System.UserID), action, recordType, string(record), nullID(matter), summary)
	return err
}

// CallAccounting is numeric metadata for categorization attempts. It lives on
// the append-only audit ledger without changing the sealed AI call table.
type CallAccounting struct {
	Reported bool          `json:"reported"`
	Previous *AttemptUsage `json:"previous,omitempty"`
}

type AttemptUsage struct {
	Reported  bool  `json:"reported"`
	TokensIn  int   `json:"tokens_in"`
	TokensOut int   `json:"tokens_out"`
	CostCents int64 `json:"cost_cents"`
}

// logCall is the Router's CallLog: every model call goes to the AI call log.
func (s *Service) logCall(ctx context.Context, task string, resp Response, fallback Route, fileID, matterID domain.ID) error {
	if task == TaskCategorizing {
		// The provider call still stops on cancellation. Finish recording an
		// already attempted request on a short, independent audit deadline.
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.WithoutCancel(ctx), domain.CategoryAuditShutdownLimit)
		defer cancel()
	}
	id, err := s.id()
	if err != nil {
		return err
	}
	at := us(s.now())
	fell := zero
	if resp.FellBack {
		fell = one
	}
	// Cost comes from the AI tab's model prices, read on every call so a price change
	// applies to the next call, and is added to the step that made the call.
	prices, err := s.prices(ctx)
	if err != nil {
		return err
	}
	cost := prices.costCents(resp.Model, resp.PromptTokens, resp.CompletionTokens)
	input, output := resp.PromptTokens, resp.CompletionTokens
	accounting := CallAccounting{Reported: resp.usageReported}
	if prior := resp.previousUsage; resp.auditUsage && prior != nil {
		u := &AttemptUsage{Reported: prior.usageReported, TokensIn: prior.PromptTokens, TokensOut: prior.CompletionTokens}
		// Preserve the final answer's counters. An earlier counter that
		// cannot be safely included is unreported, not a measured zero.
		if u.TokensIn > maxCategoryTokens-input {
			u.TokensIn, u.Reported = zero, false
		}
		if u.TokensOut > maxCategoryTokens-output {
			u.TokensOut, u.Reported = zero, false
		}
		u.CostCents = prices.costCents(prior.Model, u.TokensIn, u.TokensOut)
		accounting.Previous = u
		input += u.TokensIn
		output += u.TokensOut
		cost += u.CostCents
	}
	userID, moduleID := aiLogActor(ctx)
	write := func(ctx context.Context, q audit.Querier) error {
		_, err := q.ExecContext(ctx, db.Rebind(`INSERT INTO ai_call_log (id, created_at, updated_at, created_by, task, provider, model, prompt_tokens, completion_tokens,
cost_cents, fell_back, fallback_provider, fallback_model, user_id, module_id, matter_id, file_id) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, s.d.Dialect),
			id, at, at, string(s.d.System.UserID), task, resp.Provider, resp.Model, input, output,
			cost, fell, fallback.Provider, fallback.Model, userID, moduleID, nullID(matterID), nullID(fileID))
		return err
	}
	if resp.Failed || resp.auditUsage {
		// Commit the call, outcome, and its spend attribution together.
		// A lock or timeout rolls the entire attempt back instead of leaving
		// posted ledger cost without the corresponding job or unit cost.
		return s.tx(ctx, func(ctx context.Context) error {
			if err := write(ctx, s.q(ctx)); err != nil {
				return err
			}
			if resp.Failed {
				if _, err := s.d.Audit.Record(ctx, s.d.System, audit.Change{
					Entity: "ai_call", EntityID: id, Field: "outcome", New: "failed",
				}); err != nil {
					return err
				}
			}
			if resp.auditUsage {
				if _, err := s.d.Audit.Record(ctx, s.d.System, audit.Change{
					Entity: "ai_call", EntityID: id, Field: "accounting", New: jsonText(accounting),
				}); err != nil {
					return err
				}
			}
			return s.addCost(ctx, cost)
		})
	}
	if err := write(ctx, s.d.Pool); err != nil {
		return err
	}
	return s.addCost(ctx, cost)
}

// CallLog returns the function a Router logs through.
func (s *Service) CallLog() CallLog { return s.logCall }

// aiLogActor is the user and module on this request, for the AI call log.
// A call with no actor keeps the previous empty values.
func aiLogActor(ctx context.Context) (any, string) {
	p, ok := domain.AIActor(ctx)
	if !ok {
		return nil, ""
	}
	var user any
	if !p.UserID.IsZero() {
		user = string(p.UserID)
	}
	return user, p.ModuleID
}
