package dashboard

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/url"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// PortableReviewPath is the administrator review screen for one staged portable archive.
const PortableReviewPath = "/admin/portable-import"

// PortableReviewUploadBytes caps the staging upload: the archive ceiling plus the
// multipart framing around the csrf field. The handler reads that body in memory.
const PortableReviewUploadBytes = 32<<20 + 64<<10

// PortableReviewUnavailable is the only lookup failure shown to an administrator.
// A missing job and another administrator's job use the same text.
const PortableReviewUnavailable = "This review is unavailable."

// PortableReviewCancelled is the status after this administrator cancels the job.
const PortableReviewCancelled = "This review was cancelled."

// PortableReviewRejected is the staging failure that carries no archive text.
const PortableReviewRejected = "The archive could not be staged."

// PortableReviewTooLarge is the bounded-upload failure.
const PortableReviewTooLarge = "The archive is larger than this review can accept."

// PortableSourceIntakeBytes caps the evidence form: one evidence payload at the
// encrypted-store ceiling, with room for percent-encoding and the other fields.
const PortableSourceIntakeBytes = 3<<20 + 64<<10

// PortableSourceUnavailable is the lookup failure for evidence, profile, and review.
// A missing record and another administrator's job use the same text.
const PortableSourceUnavailable = "This source evidence is unavailable."

// PortableSourceRejected is a bounded intake failure that carries no submitted text.
const PortableSourceRejected = "The source evidence could not be saved."

// PortableSourceTooLarge is the evidence-payload ceiling.
const PortableSourceTooLarge = "The source evidence is larger than this review can accept."

// PortableSourceMismatch means the stored evidence, profile, and archive do not agree.
const PortableSourceMismatch = "The source evidence does not match this upload."

// PortableSourceStale means the stored revision is no longer the current one.
const PortableSourceStale = "The stored evidence revision is no longer current."

// PortableSourceConflict means a stored profile, revision, or association differs.
const PortableSourceConflict = "This source evidence conflicts with the stored association."

// PortableSourceAudit means publication or its audit row did not finish.
const PortableSourceAudit = "The source evidence record could not be completed."

const (
	// PortableEvidenceMissing means this upload has no independent intake yet.
	PortableEvidenceMissing = "missing"
	// PortableEvidenceStored means intake is stored and has not been reviewed.
	PortableEvidenceStored = "stored"
	// PortableEvidenceReviewed means an administrator recorded a review of that intake.
	PortableEvidenceReviewed = "reviewed"
	// PortableEvidenceConfirmed means the reviewed intake is associated with this upload.
	PortableEvidenceConfirmed = "confirmed"
	// PortableEvidenceStale means the intake revision is no longer current.
	PortableEvidenceStale = "stale"
	// PortableEvidenceEarlier means the upload was staged under the previous
	// owner scope and cannot record source evidence.
	PortableEvidenceEarlier = "earlier"
)

// PortableSourceEarlier tells the owner to stage the archive again. Reload and
// cancel still apply. The text carries no job, owner, or evidence fields.
const PortableSourceEarlier = "Stage this archive again to record independent evidence. Reload and cancel still work for this upload."

// PortableReviewPage carries archive-level status. Record findings, counts,
// and source identifiers stay in encrypted staging. EvidencePayload is the
// independent evidence text for the administrator who owns the upload.
type PortableReviewPage struct {
	Job                string
	Unavailable        bool
	Cancelled          bool
	Staged             bool
	SourceBinding      string
	Completeness       string
	DeclarationCheck   string
	SchemaKeywords     string
	CommitAllowed      bool
	DomainWrites       int
	Authorization      string
	ProtectedWithheld  bool
	ModuleDataExcluded bool
	UnsupportedTypes   bool
	EvidenceState      string
	EvidencePayload    string
}

// PortableReviewAdmin is the core staging service behind the review screen.
// The owner comes from the authenticated principal. The job id is generated
// by the service, not accepted from the archive.
type PortableReviewAdmin interface {
	// Review is the page for job. An empty job is the upload screen.
	Review(r *http.Request, p domain.Principal, job string) (PortableReviewPage, error)
	// Stage reads one bounded archive and returns the opaque job id.
	Stage(r *http.Request, p domain.Principal) (string, error)
	// Reload authorizes the owner and job, then loads the published review.
	Reload(r *http.Request, p domain.Principal, job string) error
	// Cancel authorizes the owner and job, then cancels a published review.
	Cancel(r *http.Request, p domain.Principal, job string) error
	// SaveSourceEvidence stores independent evidence and its profile for this upload.
	SaveSourceEvidence(r *http.Request, p domain.Principal, job string) error
	// ReviewSourceEvidence records an explicit review of that stored evidence.
	ReviewSourceEvidence(r *http.Request, p domain.Principal, job string) error
	// ConfirmSourceEvidence associates the reviewed evidence with this upload.
	ConfirmSourceEvidence(r *http.Request, p domain.Principal, job string) error
}

func (h *Handler) portableReviewRoutes(m *http.ServeMux) {
	m.HandleFunc("GET "+PortableReviewPath, h.screen(h.portableReviewPage))
	m.HandleFunc("GET "+PortableReviewPath+"/{job}", h.screen(h.portableReviewPage))
	m.HandleFunc("POST "+PortableReviewPath, func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, PortableReviewUploadBytes)
		h.form(func(r *http.Request, p domain.Principal) (string, string, error) {
			back := PortableReviewPath
			if err := admin(p); err != nil {
				return back, "", err
			}
			if h.Portable == nil {
				return back, "", portableReviewError(domain.CodeNotFound, PortableReviewUnavailable)
			}
			job, err := h.Portable.Stage(r, p)
			if err != nil {
				return back, "", err
			}
			if !validPortableJob(job) {
				return back, "", portableReviewError(domain.CodeNotFound, PortableReviewUnavailable)
			}
			return PortableReviewPath + "/" + url.PathEscape(job), "Archive staged for review.", nil
		})(w, r)
	})
	m.HandleFunc("POST "+PortableReviewPath+"/{job}/reload", h.form(func(r *http.Request, p domain.Principal) (string, string, error) {
		return h.portableReviewAct(r, p, "Review reloaded.", false)
	}))
	m.HandleFunc("POST "+PortableReviewPath+"/{job}/cancel", h.form(func(r *http.Request, p domain.Principal) (string, string, error) {
		return h.portableReviewAct(r, p, "Review cancelled.", true)
	}))
	m.HandleFunc("POST "+PortableReviewPath+"/{job}/source", func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, PortableSourceIntakeBytes)
		h.form(func(r *http.Request, p domain.Principal) (string, string, error) {
			return h.portableSourceAct(r, p, "Independent evidence saved.", func(r *http.Request, p domain.Principal, job string) error {
				return h.Portable.SaveSourceEvidence(r, p, job)
			})
		})(w, r)
	})
	m.HandleFunc("POST "+PortableReviewPath+"/{job}/source/review", h.form(func(r *http.Request, p domain.Principal) (string, string, error) {
		return h.portableSourceAct(r, p, "Evidence review recorded.", func(r *http.Request, p domain.Principal, job string) error {
			return h.Portable.ReviewSourceEvidence(r, p, job)
		})
	}))
	m.HandleFunc("POST "+PortableReviewPath+"/{job}/source/confirm", h.form(func(r *http.Request, p domain.Principal) (string, string, error) {
		return h.portableSourceAct(r, p, "Source evidence confirmed.", func(r *http.Request, p domain.Principal, job string) error {
			return h.Portable.ConfirmSourceEvidence(r, p, job)
		})
	}))
}

func (h *Handler) portableReviewPage(w http.ResponseWriter, r *http.Request, p domain.Principal) (string, string, any, error) {
	if err := admin(p); err != nil {
		return "", "", nil, err
	}
	page := PortableReviewPage{}
	if h.Portable == nil {
		if r.PathValue("job") != "" {
			page.Unavailable = true
		}
		return "portable_import.html", "Portable archive review", page, nil
	}
	view, err := h.Portable.Review(r, p, r.PathValue("job"))
	if err != nil {
		return "", "", nil, err
	}
	return "portable_import.html", "Portable archive review", view, nil
}

func (h *Handler) portableSourceAct(r *http.Request, p domain.Principal, notice string, act func(*http.Request, domain.Principal, string) error) (string, string, error) {
	job := r.PathValue("job")
	back := portableJobPath(job)
	if err := admin(p); err != nil {
		return back, "", err
	}
	if h.Portable == nil {
		return back, "", portableReviewError(domain.CodeNotFound, PortableReviewUnavailable)
	}
	if err := act(r, p, job); err != nil {
		return back, "", err
	}
	return back, notice, nil
}

func (h *Handler) portableReviewAct(r *http.Request, p domain.Principal, notice string, cancel bool) (string, string, error) {
	job := r.PathValue("job")
	back := portableJobPath(job)
	if err := admin(p); err != nil {
		return back, "", err
	}
	if h.Portable == nil {
		return back, "", portableReviewError(domain.CodeNotFound, PortableReviewUnavailable)
	}
	var err error
	if cancel {
		err = h.Portable.Cancel(r, p, job)
	} else {
		err = h.Portable.Reload(r, p, job)
	}
	if err != nil {
		return back, "", err
	}
	return back, notice, nil
}

func portableJobPath(job string) string {
	if !validPortableJob(job) {
		return PortableReviewPath
	}
	return PortableReviewPath + "/" + url.PathEscape(job)
}

func validPortableJob(id string) bool {
	raw, err := hex.DecodeString(id)
	if err != nil || len(raw) != sha256.Size {
		return false
	}
	return hex.EncodeToString(raw) == id
}

func portableReviewError(code, message string) error {
	return &domain.APIError{Code: code, Message: message}
}
