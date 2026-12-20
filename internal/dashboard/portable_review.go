package dashboard

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/url"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/help"
	"github.com/CharitonMedia/togavsu/internal/practice"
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

// PortableApprovalFormBytes caps the contact-approval form. Approve-all sends
// no contact ids. A subset sends a mask of the ordered offer, not each id.
const PortableApprovalFormBytes = 64 << 10

// PortableApprovalStale means the posted revision is not the revision derived now.
const PortableApprovalStale = "The contact approval revision is no longer current."

// PortableApprovalDenied means the selection is not eligible new contacts.
// The text does not name a contact.
const PortableApprovalDenied = "This contact approval was denied."

// PortableApprovalConflict means a different approval is already stored.
const PortableApprovalConflict = "This contact approval conflicts with the stored approval."

const PortableApprovalRequiredCustomFields = "Contacts cannot be approved because the destination requires custom fields this importer cannot fill."

// PortableApprovalRejected means the form was refused before a seal was stored.
const PortableApprovalRejected = "This contact approval could not be saved."

// PortableApprovalStoredNotice is the redirect after a seal is published.
const PortableApprovalStoredNotice = "Contact approval stored."

// PortableContactCommitNotice is the redirect after the stored approval is written.
const PortableContactCommitNotice = "Approved new contacts were committed."

// PortableContactCommitRepeatedNotice is the redirect when that write was already stored.
const PortableContactCommitRepeatedNotice = "Those approved contacts were already committed."

// PortableContactCommitMissing means this upload has no published contact approval.
const PortableContactCommitMissing = "No stored contact approval can be committed."

// PortableContactCommitStale means the posted revision is not the stored approval.
const PortableContactCommitStale = "The stored contact approval is no longer current."

// PortableContactCommitRejected means the commit form or the writer refused the call.
// The text does not include a storage error.
const PortableContactCommitRejected = "This contact commit was refused."

// PortableContactCommitConflict means the source identity or destination contact
// does not match the approved facts.
const PortableContactCommitConflict = "This contact commit conflicts with a stored contact."

// PortableContactCommitDuplicateDecision asks the operator to review a repeat import.
const PortableContactCommitDuplicateDecision = "Some approved contacts were already imported. Review the warning before continuing."

// PortableFilesRejected means the file-import form or the archive was refused.
// The text does not include a storage error.
const PortableFilesRejected = "The migration file import was refused."

// PortableFilesUnconfirmed means the upload's source evidence is not confirmed
// for the staged archive, so its files cannot be imported.
const PortableFilesUnconfirmed = "Confirm the source evidence for this upload before importing its files."

// PortableApprovalNone means this upload has no contact-approval seal.
const PortableApprovalNone = "No contact approval is stored for this upload."

// PortableApprovalPending means a seal was started and has not been published.
const PortableApprovalPending = "A contact approval is stored and has not finished publishing."

// PortableApprovalPublished means the contact-approval seal is durable.
const PortableApprovalPublished = "A contact approval is stored."

const (
	// PortableApprovalStateUnavailable hides every contact id and revision.
	PortableApprovalStateUnavailable          = "unavailable"
	PortableApprovalStateRequiredCustomFields = "required_custom_fields"
	// PortableApprovalStateStale means evidence or the preview moved.
	PortableApprovalStateStale = "stale"
	// PortableApprovalStateEmpty means the caller is authorized and nothing is eligible.
	PortableApprovalStateEmpty = "empty"
	// PortableApprovalStateOpen means the revision and the checkboxes match.
	PortableApprovalStateOpen = "open"
)

// PortableApprovalContact is one eligible new contact. Name and Kind are the
// permitted identity. Disposition is the staged fact. SensitiveOnFile means
// an identifier is present and this caller may know that; the value is not
// included. Selected marks a smaller set covered by ApprovalRevision.
type PortableApprovalContact struct {
	SourceID        string
	Name            string
	Kind            string
	Disposition     string
	SensitiveOnFile bool
	Selected        bool
}

// PortableReviewPage carries archive-level status. Record findings, counts,
// and source identifiers stay in encrypted staging until an authorized contact
// approval lists eligible source ids. EvidencePayload is the independent
// evidence text for the administrator who owns the upload. Approval fields
// are empty unless that administrator can see a contact approval.
type PortableReviewPage struct {
	Job                    string
	Unavailable            bool
	Cancelled              bool
	Staged                 bool
	SourceBinding          string
	Completeness           string
	DeclarationCheck       string
	SchemaKeywords         string
	CommitAllowed          bool
	DomainWrites           int
	Authorization          string
	ProtectedWithheld      bool
	ModuleDataExcluded     bool
	UnsupportedTypes       bool
	EvidenceState          string
	EvidencePayload        string
	EvidenceRevision       string
	ApprovalState          string
	ApprovalRevision       string
	ApprovalOfferRevision  string
	ApprovalAll            bool
	ApprovalContacts       []PortableApprovalContact
	ApprovalUnmappedCount  int
	ApprovalStored         string
	ApprovalStoredRevision string
	ApprovalStoredIDs      []string
	// ContactCommit is true when a separate action may write the stored
	// new-contact approval. CommitAllowed stays false: the preview itself
	// still cannot commit.
	ContactCommit            bool
	ContactDuplicateCount    int
	ContactDuplicateSnapshot string
	ContactHasNew            bool
	ContactLastImportDate    string
	// FilesImport is true when the confirmed upload's files may be imported
	// into their mapped matters. The post is the only authorization; there is
	// no per-file approval.
	FilesImport bool
	// MatterLinks lists source matters in the upload or named by documents, such
	// as a MyCase "matters:<MyCase ID>", with the Togavsu matter it is linked
	// to, if any. The file-import post may link the unlinked ones.
	MatterLinks []PortableMatterLink
	// MatterChoices supplies on-demand search for a source matter's destination.
	MatterChoices practice.MatterList
	// FilesResult is the outcome of the file import just run, if any.
	FilesResult *PortableFilesResult
}

// PortableMatterLink is one source matter and its stored Togavsu matter.
// MatterID is empty when it is not linked. Field is the form field that
// links it.
type PortableMatterLink struct {
	SourceMatterID string
	MatterID       string
	Field          string
}

// PortableLinkProblem is one requested matter link that was not stored.
type PortableLinkProblem struct {
	SourceMatterID string
	Reason         string
}

// PortableMatterProblem is one staged source matter that was not created.
type PortableMatterProblem struct {
	SourceMatterID string
	Reason         string
}

// PortableFilesResult reports one migration file-import run. It holds counts
// and source ids with fixed reason codes. It does not hold file names.
// UnmappedPracticeAreas are the source practice area labels no Togavsu
// practice area is named exactly; they are shown to the administrator who ran
// the step and are not stored.
type PortableFilesResult struct {
	MattersCreated        int
	MattersAlreadyLinked  int
	MattersNotCreated     []PortableMatterProblem
	UnmappedPracticeAreas []string
	MattersLinked         int
	LinkProblems          []PortableLinkProblem
	Placed                int
	AlreadyPlaced         int
	NotPlaced             []PortableUnplacedFile
	CommitUnconfirmed     []string
	DuplicateContent      []string
	LinksNotWritten       int
	RenditionsClosed      int
}

// PortableUnplacedFile is one source file that was not placed and why.
type PortableUnplacedFile struct {
	SourceFileID   string
	SourceMatterID string
	Reason         string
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
	// PreviewContacts renders the revision for the posted eligible selection.
	// It does not store an approval.
	PreviewContacts(r *http.Request, p domain.Principal, job string) (PortableReviewPage, error)
	// ApproveContacts stores the approval for the posted revision and selection.
	ApproveContacts(r *http.Request, p domain.Principal, job string) error
	// CommitContacts writes the stored approval. repeated is true when the
	// call found that approval already committed and wrote nothing.
	CommitContacts(r *http.Request, p domain.Principal, job string) (repeated bool, err error)
	// ImportMatterFiles files every eligible document of the confirmed upload
	// in the matter its source matter maps to, and reports each file it could
	// not place. Running it again replays files already placed.
	ImportMatterFiles(r *http.Request, p domain.Principal, job string) (PortableFilesResult, error)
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
	m.HandleFunc("POST "+PortableReviewPath+"/{job}/contacts", func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, PortableApprovalFormBytes)
		h.portableContactsPost(w, r)
	})
	m.HandleFunc("POST "+PortableReviewPath+"/{job}/contacts/commit", func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, PortableApprovalFormBytes)
		h.form(func(r *http.Request, p domain.Principal) (string, string, error) {
			job := r.PathValue("job")
			back := portableJobPath(job)
			if err := admin(p); err != nil {
				return back, "", err
			}
			if h.Portable == nil {
				return back, "", portableReviewError(domain.CodeNotFound, PortableReviewUnavailable)
			}
			repeated, err := h.Portable.CommitContacts(r, p, job)
			if err != nil {
				return back, "", err
			}
			notice := PortableContactCommitNotice
			if repeated {
				notice = PortableContactCommitRepeatedNotice
			}
			return back, notice, nil
		})(w, r)
	})
	m.HandleFunc("POST "+PortableReviewPath+"/{job}/files", func(w http.ResponseWriter, r *http.Request) {
		// Explicit links carry source and destination IDs rather than a mask.
		r.Body = http.MaxBytesReader(w, r.Body, PortableReviewUploadBytes)
		h.portableFilesPost(w, r)
	})
}

// portableFilesPost runs the migration's file import and renders the review
// page with its outcome, so unplaced source ids stay out of the redirect URL.
func (h *Handler) portableFilesPost(w http.ResponseWriter, r *http.Request) {
	p, err := h.Principal(r)
	if err != nil {
		if isCode(err, domain.CodeUnauthenticated) {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		help.WriteErr(w, err)
		return
	}
	if err := staff(p); err != nil {
		http.NotFound(w, r)
		return
	}
	job := r.PathValue("job")
	back := portableJobPath(job)
	if err := admin(p); err != nil {
		h.redirectContact(w, r, back, err)
		return
	}
	if h.Portable == nil {
		h.redirectContact(w, r, back, portableReviewError(domain.CodeNotFound, PortableReviewUnavailable))
		return
	}
	result, err := h.Portable.ImportMatterFiles(r, p, job)
	if err != nil {
		h.redirectContact(w, r, back, err)
		return
	}
	page, err := h.Portable.Review(r, p, job)
	if err != nil {
		h.redirectContact(w, r, back, err)
		return
	}
	page.FilesResult = &result
	c, err := h.ChromeFor(r, p, "Portable archive review")
	if err != nil {
		help.WriteErr(w, err)
		return
	}
	h.render(w, r, http.StatusOK, "portable_import.html", view{Chrome: c, Page: page})
}

func (h *Handler) portableContactsPost(w http.ResponseWriter, r *http.Request) {
	p, err := h.Principal(r)
	if err != nil {
		if isCode(err, domain.CodeUnauthenticated) {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		help.WriteErr(w, err)
		return
	}
	if err := staff(p); err != nil {
		http.NotFound(w, r)
		return
	}
	job := r.PathValue("job")
	back := portableJobPath(job)
	if err := admin(p); err != nil {
		h.redirectContact(w, r, back, err)
		return
	}
	if h.Portable == nil {
		h.redirectContact(w, r, back, portableReviewError(domain.CodeNotFound, PortableReviewUnavailable))
		return
	}
	if err := r.ParseForm(); err != nil {
		h.redirectContact(w, r, back, portableReviewError(domain.CodeValidation, PortableApprovalRejected))
		return
	}
	switch r.PostFormValue("intent") {
	case "preview":
		page, err := h.Portable.PreviewContacts(r, p, job)
		if err != nil {
			h.redirectContact(w, r, back, err)
			return
		}
		c, err := h.ChromeFor(r, p, "Portable archive review")
		if err != nil {
			help.WriteErr(w, err)
			return
		}
		h.render(w, r, http.StatusOK, "portable_import.html", view{Chrome: c, Page: page})
	case "approve":
		if err := h.Portable.ApproveContacts(r, p, job); err != nil {
			h.redirectContact(w, r, back, err)
			return
		}
		http.Redirect(w, r, withParam(back, "notice", PortableApprovalStoredNotice), http.StatusSeeOther)
	default:
		h.redirectContact(w, r, back, portableReviewError(domain.CodeValidation, PortableApprovalRejected))
	}
}

func (h *Handler) redirectContact(w http.ResponseWriter, r *http.Request, back string, err error) {
	msg := "Togavsu hit an unexpected error. Try again. If it keeps happening, tell an admin. On a wider screen you can also send a report with Report a problem near the bottom of the sidebar; if the sidebar is collapsed, click the menu button first."
	var api *domain.APIError
	if errors.As(err, &api) {
		msg = api.Message
	}
	if back == "" {
		back = PortableReviewPath
	}
	http.Redirect(w, r, withParam(back, "error", msg), http.StatusSeeOther)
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
