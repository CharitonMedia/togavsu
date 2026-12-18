package core

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"sort"
	"strings"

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
	preview, err := repo.Stage(r.Context(), scope, bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		return "", stageFailure(err)
	}
	if !reviewStillClosed(preview) {
		_ = repo.Cancel(r.Context(), scope)
		return "", reviewRejected()
	}
	return job, nil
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
	if errors.Is(err, portableimport.ErrCancelled) {
		return nil
	}
	if err != nil {
		return reviewFailure(err)
	}
	if err := repo.Cancel(r.Context(), scope); err != nil {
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
		SourceBinding:         allow(preview.SourceBinding, "unverified"),
		Completeness:          allow(preview.Completeness, "complete", "partial"),
		DeclarationCheck:      allow(preview.DeclarationCheck, "passed"),
		RecordShapeCheck:      allow(preview.RecordShapeCheck, "passed", "findings"),
		SchemaKeywords:        allow(preview.SchemaKeywords, "not_applied"),
		Authorization:         allow(preview.Authorization, "not_evaluated"),
		ReviewBlocked:         preview.ReviewBlocked,
		ExcludedModuleMembers: preview.ExcludedModuleMembers,
		IgnoredTabularViews:   preview.IgnoredTabularViews,
		Exceptions:            safeExceptions(preview.Findings),
	}
	if page.Authorization == "" {
		page.Authorization = "not_evaluated"
	}
	if page.Exceptions == nil {
		page.Exceptions = []dashboard.PortableException{}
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

// fixedFinding is the importer's fixed exception text. Anything else is folded
// into the generic line so a stored preview cannot surface source text.
var fixedFinding = map[string]string{
	"malformed_record":                "record does not match the staged shape",
	"unsupported_field":               "record has a field that is not staged",
	"unsupported_entity":              "core entity is not staged",
	"missing_dependency":              "a required dependency is missing",
	"withheld_required_reference":     "a required reference is withheld",
	"checksum_mismatch":               "file version checksum does not match",
	"size_mismatch":                   "file version size does not match",
	"reconciliation_mismatch":         "financial records do not reconcile",
	"unsupported_posting":             "record cannot be posted by the current destination path",
	"partial_payment_discloses_total": "partial payment included an amount that was not staged",
	"module_data_excluded":            "module members were excluded from core staging",
	"unreferenced_document":           "a document member is not referenced by a staged file version",
}

const withheldFinding = "record was not staged"

func safeExceptions(findings []portableimport.Finding) []dashboard.PortableException {
	counts := map[string]int{}
	var order []string
	add := func(code, message string) {
		key := code + "\x00" + message
		if _, seen := counts[key]; !seen {
			order = append(order, key)
		}
		counts[key]++
	}
	for _, finding := range findings {
		message, ok := fixedFinding[finding.Code]
		if !ok || finding.Message != message || strings.Contains(finding.Code, "\x00") {
			add("other", withheldFinding)
			continue
		}
		add(finding.Code, message)
	}
	sort.Strings(order)
	out := make([]dashboard.PortableException, 0, len(order))
	for _, key := range order {
		code, message, _ := strings.Cut(key, "\x00")
		out = append(out, dashboard.PortableException{Code: code, Message: message, Count: counts[key]})
	}
	return out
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
