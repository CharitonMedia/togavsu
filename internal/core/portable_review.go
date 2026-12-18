package core

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"log"
	"mime"
	"mime/multipart"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/dashboard"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/portableimport"
)

// portableArchiveMax matches portableimport's default archive ceiling. The
// upload reader stops at this size in memory. ParseMultipartForm is not used,
// so the standard library cannot spill the plaintext archive to a temporary file.
const portableArchiveMax = 32 << 20

// portableReviewAdmin serves the administrator review screen from the encrypted
// staging repository. Source evidence review and confirmation use the
// association service. Approval and domain writes stay closed.
type portableReviewAdmin struct {
	app   *App
	jobMu sync.Mutex
	jobs  map[string]*sync.Mutex
}

// sourceJobWait runs when an upload operation finds the per-upload mutex busy.
// Tests use it to see that a competing call is waiting. It must not take the mutex.
var sourceJobWait = func() {}

// lockJob excludes intake publication, evidence review, and confirmation for
// one upload. Acquire it before any repository lock and release it before
// returning. Do not call lockJob again while holding it: the mutex is not
// reentrant. Repository methods then take their own root, evidence, and scope
// flocks and release them before they return. MutateUnbound and ConfirmBinding
// share the scope flock, which is the cross-process exclusion for publishing
// an intake marker and a source association. Those flocks are never held when
// lockJob is called.
func (a *portableReviewAdmin) lockJob(job string) func() {
	a.jobMu.Lock()
	if a.jobs == nil {
		a.jobs = map[string]*sync.Mutex{}
	}
	lock := a.jobs[job]
	if lock == nil {
		lock = &sync.Mutex{}
		a.jobs[job] = lock
	}
	a.jobMu.Unlock()
	if !lock.TryLock() {
		sourceJobWait()
		lock.Lock()
	}
	return lock.Unlock
}

func (a *portableReviewAdmin) Review(r *http.Request, p domain.Principal, job string) (dashboard.PortableReviewPage, error) {
	if err := reviewAdmin(p); err != nil {
		return dashboard.PortableReviewPage{}, err
	}
	page := closedReview()
	if job == "" {
		return page, nil
	}
	scope, ok := a.ownedScope(r.Context(), p, job)
	if !ok {
		page.Unavailable = true
		return page, nil
	}
	repo := a.repo()
	if repo == nil {
		page.Unavailable = true
		return page, nil
	}
	preview, err := repo.Resume(r.Context(), scope)
	if errors.Is(err, portableimport.ErrCancelled) {
		page.Job = job
		page.Cancelled = true
		return page, nil
	}
	if err != nil {
		page.Unavailable = true
		return page, nil
	}
	if !reviewStillClosed(preview) {
		page.Unavailable = true
		return page, nil
	}
	page = publicReview(job, preview)
	if !a.installOwned(scope) {
		page.EvidenceState = dashboard.PortableEvidenceEarlier
		return page, nil
	}
	return a.decorateSource(r.Context(), p, scope, page), nil
}

func (a *portableReviewAdmin) Stage(r *http.Request, p domain.Principal) (string, error) {
	if err := reviewAdmin(p); err != nil {
		return "", err
	}
	repo := a.repo()
	if repo == nil {
		return "", reviewUnavailable()
	}
	archive, err := readBoundedArchive(r, portableArchiveMax)
	if err != nil {
		return "", err
	}
	job, err := newOpaqueJob()
	if err != nil {
		return "", reviewRejected()
	}
	scope, ok := a.installScope(job)
	if !ok {
		return "", reviewRejected()
	}
	if err := a.recordTransition(r.Context(), p, job, "stage_requested"); err != nil {
		return "", err
	}
	preview, err := repo.Stage(r.Context(), scope, bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		cancelFailedPortableUpload(r.Context(), repo, scope)
		return "", stageFailure(err)
	}
	if !reviewStillClosed(preview) {
		cancelFailedPortableUpload(r.Context(), repo, scope)
		return "", reviewRejected()
	}
	if err := a.recordTransition(r.Context(), p, job, "staged"); err != nil {
		cancelFailedPortableUpload(r.Context(), repo, scope)
		return "", err
	}
	return job, nil
}

func cancelFailedPortableUpload(ctx context.Context, repo *portableimport.Repository, scope portableimport.Scope) {
	if err := repo.CancelIfPresent(context.WithoutCancel(ctx), scope); err != nil {
		log.Printf("core: portable staging could not clean up a failed upload: %v", err)
	}
}

func (a *App) sweepPortableStaging(ctx context.Context, now time.Time) error {
	hours, err := a.intSetting(ctx, "migration.portable_staging_retention_hours")
	if err != nil {
		return err
	}
	keep, err := time.ParseDuration(strconv.Itoa(hours) + "h")
	if err != nil {
		return err
	}
	_, err = a.portableStaging.Cleanup(ctx, now.Add(-keep))
	return err
}

func (a *portableReviewAdmin) Reload(r *http.Request, p domain.Principal, job string) error {
	scope, ok := a.ownedScope(r.Context(), p, job)
	if !ok {
		return reviewUnavailable()
	}
	repo := a.repo()
	if repo == nil {
		return reviewUnavailable()
	}
	preview, err := repo.Resume(r.Context(), scope)
	if err != nil {
		return reviewFailure(err)
	}
	if !reviewStillClosed(preview) {
		return reviewUnavailable()
	}
	return nil
}

func (a *portableReviewAdmin) Cancel(r *http.Request, p domain.Principal, job string) error {
	scope, ok := a.ownedScope(r.Context(), p, job)
	if !ok {
		return reviewUnavailable()
	}
	repo := a.repo()
	if repo == nil {
		return reviewUnavailable()
	}
	_, err := repo.Resume(r.Context(), scope)
	if err != nil && !errors.Is(err, portableimport.ErrCancelled) {
		return reviewFailure(err)
	}
	if err := a.recordTransition(r.Context(), p, job, "cancel_requested"); err != nil {
		return err
	}
	if err := repo.Cancel(r.Context(), scope); err != nil {
		return reviewUnavailable()
	}
	return a.recordTransition(r.Context(), p, job, "cancelled")
}

// Record the intent before touching the encrypted store and the outcome before
// acknowledging the operation. Only the opaque job ID and fixed states enter the log.
func (a *portableReviewAdmin) recordTransition(ctx context.Context, p domain.Principal, job, state string) error {
	if a.app.Audit == nil {
		return reviewUnavailable()
	}
	_, err := a.app.Audit.Record(ctx, p, audit.Change{
		Entity: "portable_import_stage", EntityID: domain.ID(job), Field: "state", New: state,
	})
	if err != nil {
		return reviewUnavailable()
	}
	return nil
}

func (a *portableReviewAdmin) repo() *portableimport.Repository {
	if a == nil || a.app == nil {
		return nil
	}
	return a.app.PortableStaging()
}

// ownedScope checks the administrator and the staged-upload actor before it
// looks at a repository scope. The installation scope is used when that upload
// is present. Otherwise the uploader's earlier user-id scope is used. A missing
// upload and another administrator's upload fail before either lookup.
func (a *portableReviewAdmin) ownedScope(ctx context.Context, p domain.Principal, job string) (portableimport.Scope, bool) {
	if reviewAdmin(p) != nil || a.app == nil || a.app.Audit == nil || !validReviewJob(job) || a.repo() == nil {
		return portableimport.Scope{}, false
	}
	actor, ok := a.stagedActor(ctx, job)
	if !ok || actor != p.UserID {
		return portableimport.Scope{}, false
	}
	if scope, ok := a.installScope(job); ok {
		present, err := a.scopePresent(ctx, scope)
		if present {
			return scope, true
		}
		if err != nil {
			return portableimport.Scope{}, false
		}
	}
	legacy, ok := a.legacyScope(p, job)
	if !ok {
		return portableimport.Scope{}, false
	}
	present, err := a.scopePresent(ctx, legacy)
	if err != nil || !present {
		return portableimport.Scope{}, false
	}
	return legacy, true
}

func (a *portableReviewAdmin) legacyScope(p domain.Principal, job string) (portableimport.Scope, bool) {
	owner := string(p.UserID)
	repo := a.repo()
	if repo == nil || owner == "" || strings.Contains(owner, "\x00") || owner == repo.InstallationID() {
		return portableimport.Scope{}, false
	}
	return portableimport.Scope{Owner: owner, Job: job}, true
}

func (a *portableReviewAdmin) installOwned(scope portableimport.Scope) bool {
	repo := a.repo()
	return repo != nil && validInstallID(scope.Owner) && scope.Owner == repo.InstallationID()
}

func (a *portableReviewAdmin) scopePresent(ctx context.Context, scope portableimport.Scope) (bool, error) {
	repo := a.repo()
	if repo == nil {
		return false, reviewUnavailable()
	}
	_, err := repo.Resume(ctx, scope)
	if err == nil || errors.Is(err, portableimport.ErrCancelled) {
		return true, nil
	}
	if errors.Is(err, portableimport.ErrNotPublished) {
		return false, nil
	}
	return false, err
}

// installScope is the destination installation and the opaque job. The
// association service addresses the staged archive by that installation.
func (a *portableReviewAdmin) installScope(job string) (portableimport.Scope, bool) {
	repo := a.repo()
	if repo == nil || !validReviewJob(job) {
		return portableimport.Scope{}, false
	}
	install := repo.InstallationID()
	if !validInstallID(install) {
		return portableimport.Scope{}, false
	}
	return portableimport.Scope{Owner: install, Job: job}, true
}

func (a *portableReviewAdmin) stagedActor(ctx context.Context, job string) (domain.ID, bool) {
	rows, err := a.app.Audit.Rows(ctx, audit.RowQuery{
		Entity: "portable_import_stage", EntityID: domain.ID(job), Field: "state",
	})
	if err != nil {
		return "", false
	}
	var actor domain.ID
	found := false
	for _, row := range rows {
		if row.NewValue != "staged" {
			continue
		}
		if row.ActorID.IsZero() {
			return "", false
		}
		if !found {
			actor = row.ActorID
			found = true
			continue
		}
		if row.ActorID != actor {
			return "", false
		}
	}
	return actor, found
}

func reviewAdmin(p domain.Principal) error {
	if p.UserID.IsZero() {
		return domain.Unauthenticated("sign in is required")
	}
	if !p.HasRole(domain.RoleAdmin) {
		return domain.Forbidden("admin role is required")
	}
	return nil
}

func validInstallID(id string) bool {
	decoded, err := hex.DecodeString(id)
	return err == nil && len(decoded) == sha256.Size>>1 && hex.EncodeToString(decoded) == id
}

func validReviewJob(id string) bool {
	raw, err := hex.DecodeString(id)
	if err != nil || len(raw) != sha256.Size {
		return false
	}
	return hex.EncodeToString(raw) == id
}

func newOpaqueJob() (string, error) {
	raw := make([]byte, sha256.Size)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw), nil
}

func closedReview() dashboard.PortableReviewPage {
	return dashboard.PortableReviewPage{}
}

func reviewStillClosed(preview portableimport.Preview) bool {
	return !preview.CommitAllowed && noDomainWrites(preview.DomainWrites)
}

func noDomainWrites(n int) bool {
	return n&^n == n
}

func publicReview(job string, preview portableimport.Preview) dashboard.PortableReviewPage {
	page := dashboard.PortableReviewPage{
		Job: job, Staged: true, ProtectedWithheld: true,
		SourceBinding:    allow(preview.SourceBinding, "unverified"),
		Completeness:     allow(preview.Completeness, "complete", "partial"),
		DeclarationCheck: allow(preview.DeclarationCheck, "passed"),
		SchemaKeywords:   allow(preview.SchemaKeywords, "not_applied"),
		Authorization:    allow(preview.Authorization, "not_evaluated"),
	}
	// Only show exceptions derived from archive members or the manifest.
	// Even the presence of a record-derived finding is protected.
	for _, finding := range preview.Findings {
		switch finding.Code {
		case "module_data_excluded":
			page.ModuleDataExcluded = true
		case "unsupported_entity":
			page.UnsupportedTypes = true
		}
	}
	if page.Authorization == "" {
		page.Authorization = "not_evaluated"
	}
	return page
}

func allow(value string, ok ...string) string {
	for _, candidate := range ok {
		if value == candidate {
			return value
		}
	}
	return ""
}

func readBoundedArchive(r *http.Request, max int64) ([]byte, error) {
	mediaType, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "multipart/form-data" || params["boundary"] == "" || r.Body == nil {
		return nil, reviewRejected()
	}
	reader := multipart.NewReader(r.Body, params["boundary"])
	var archive []byte
	found := false
	for {
		part, err := reader.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, archiveReadError(err)
		}
		if part.FormName() != "archive" {
			if err := discardPart(part); err != nil {
				return nil, err
			}
			continue
		}
		if found {
			return nil, reviewRejected()
		}
		found = true
		buf, err := io.ReadAll(io.LimitReader(part, max+1))
		if err != nil {
			return nil, archiveReadError(err)
		}
		if int64(len(buf)) > max {
			return nil, reviewTooLarge()
		}
		archive = buf
	}
	if !found || len(archive) == 0 {
		return nil, reviewRejected()
	}
	return archive, nil
}

func discardPart(part *multipart.Part) error {
	_, err := io.Copy(io.Discard, io.LimitReader(part, 1<<16))
	if err != nil {
		return archiveReadError(err)
	}
	return nil
}

func archiveReadError(err error) error {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return reviewTooLarge()
	}
	return reviewRejected()
}

func stageFailure(err error) error {
	switch err.Error() {
	case "portable import archive limit exceeded",
		"portable import record limit exceeded",
		"portable import finding limit exceeded",
		"portable import projection limit exceeded",
		"portable import member limit exceeded":
		return reviewTooLarge()
	default:
		return reviewRejected()
	}
}

func reviewFailure(err error) error {
	if errors.Is(err, portableimport.ErrCancelled) {
		return &domain.APIError{Code: domain.CodeNotFound, Message: dashboard.PortableReviewCancelled}
	}
	return reviewUnavailable()
}

func reviewUnavailable() error {
	return &domain.APIError{Code: domain.CodeNotFound, Message: dashboard.PortableReviewUnavailable}
}

func reviewRejected() error {
	return &domain.APIError{Code: domain.CodeValidation, Message: dashboard.PortableReviewRejected}
}

func reviewTooLarge() error {
	return &domain.APIError{Code: "payload_too_large", Message: dashboard.PortableReviewTooLarge}
}
