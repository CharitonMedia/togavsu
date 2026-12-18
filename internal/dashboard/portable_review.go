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

// PortableException is one safe exception group. It has no source identifier.
type PortableException struct {
	Code    string
	Message string
	Count   int
}

// PortableReviewPage is the review screen. It carries aggregate status and safe
// exceptions. It has no record projections, source identifiers, or protected
// counts while authorization is unevaluated.
type PortableReviewPage struct {
	Job                   string
	Unavailable           bool
	Cancelled             bool
	Staged                bool
	SourceBinding         string
	Completeness          string
	DeclarationCheck      string
	RecordShapeCheck      string
	SchemaKeywords        string
	ReviewBlocked         bool
	CommitAllowed         bool
	DomainWrites          int
	Authorization         string
	ExcludedModuleMembers int
	IgnoredTabularViews   int
	Exceptions            []PortableException
	ProtectedWithheld     bool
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
