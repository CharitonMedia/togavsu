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
// staging repository. Evidence confirmation, approval, and domain writes stay
// closed. #275 owns evidence confirmation.
type portableReviewAdmin struct {
	app *App
}

func (a *portableReviewAdmin) Review(r *http.Request, p domain.Principal, job string) (dashboard.PortableReviewPage, error) {
	if err := reviewAdmin(p); err != nil {
		return dashboard.PortableReviewPage{}, err
	}
	page := closedReview()
	if job == "" {
		return page, nil
	}
	scope, ok := a.scope(p, job)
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
	return publicReview(job, preview), nil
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
	scope := portableimport.Scope{Owner: reviewOwner(p), Job: job}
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
	scope, ok := a.scope(p, job)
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
	scope, ok := a.scope(p, job)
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

// scope authorizes the administrator and builds the owner from that principal
// before any staging lookup. An invalid job never reaches the repository.
func (a *portableReviewAdmin) scope(p domain.Principal, job string) (portableimport.Scope, bool) {
	if reviewAdmin(p) != nil || !validReviewJob(job) {
		return portableimport.Scope{}, false
	}
	owner := reviewOwner(p)
	if owner == "" || strings.Contains(owner, "\x00") {
		return portableimport.Scope{}, false
	}
	return portableimport.Scope{Owner: owner, Job: job}, true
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

func reviewOwner(p domain.Principal) string {
	return string(p.UserID)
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
		ReviewBlocked:    preview.ReviewBlocked,
		SourceBinding:    allow(preview.SourceBinding, "unverified"),
		Completeness:     allow(preview.Completeness, "complete", "partial"),
		DeclarationCheck: allow(preview.DeclarationCheck, "passed"),
		SchemaKeywords:   allow(preview.SchemaKeywords, "not_applied"),
		Authorization:    allow(preview.Authorization, "not_evaluated"),
	}
	// Only show exceptions derived from archive members or the manifest.
	// Record-derived findings can reveal protected data even without an ID.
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
