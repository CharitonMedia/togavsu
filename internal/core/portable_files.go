package core

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/url"
	"sort"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/dashboard"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/files"
	"github.com/CharitonMedia/togavsu/internal/portabledocuments"
	"github.com/CharitonMedia/togavsu/internal/portableimport"
	"github.com/CharitonMedia/togavsu/internal/portablematters"
)

// ImportMatterFiles runs the migration's matter and file step for one
// confirmed upload.
//
// The administrator's post is the authorization for the whole step; no matter
// or file is approved one at a time. The upload must belong to this administrator and
// installation, and its source evidence must be confirmed for the exact
// staged digest. Each document is then filed in the Togavsu matter its source
// matter id maps to in portable_matter_mapping, through the same file-service
// write the single-document import uses. A file with no mapped matter is
// reported and the rest continue. Running the step again replays files
// already placed and retries the others.
//
// The same post may link source matters to Togavsu matters first. Each
// link.<source matter id> field names the Togavsu matter the administrator
// chose for a source matter this upload's documents name, such as a MyCase
// "matters:<MyCase ID>". The link is stored in portable_matter_mapping for the
// upload's source dataset before any file is placed, so a later upload of the
// same dataset files into the same matter. A blank field links nothing. A
// link that conflicts with a stored one, or to a matter this administrator
// cannot add files to, is reported and that source matter's files stay
// unplaced. No matter is matched by name or title.
//
// Then each matter the upload stages, such as a MyCase case with its
// Case/Matter Name and Practice Area, is created through the practice service
// and linked to its source matter id in one transaction, unless that source
// matter already has a stored link, which is kept unchanged. A staged matter
// with no title, or a practice area no Togavsu practice area is named exactly,
// is reported and not created. Files are placed after that, so a matter this
// step creates receives its files in the same run, and a later upload of the
// same dataset files into it.
func (a *portableReviewAdmin) ImportMatterFiles(r *http.Request, p domain.Principal, job string) (dashboard.PortableFilesResult, error) {
	if err := reviewAdmin(p); err != nil {
		return dashboard.PortableFilesResult{}, err
	}
	documents := a.files()
	if documents == nil {
		return dashboard.PortableFilesResult{}, reviewUnavailable()
	}
	scope, ok := a.ownedScope(r.Context(), p, job)
	if !ok || !a.installOwned(scope) {
		return dashboard.PortableFilesResult{}, reviewUnavailable()
	}
	if err := r.ParseForm(); err != nil || !acceptedFilesForm(r) {
		return dashboard.PortableFilesResult{}, filesRejected()
	}
	release, err := a.lockUpload(r.Context(), scope)
	if err != nil {
		return dashboard.PortableFilesResult{}, err
	}
	defer release()
	page, err := a.Review(r, p, job)
	if err != nil {
		return dashboard.PortableFilesResult{}, err
	}
	if page.Unavailable || page.Cancelled || !page.Staged || page.EvidenceState != dashboard.PortableEvidenceConfirmed {
		return dashboard.PortableFilesResult{}, filesUnconfirmed()
	}
	binding, bound, err := a.recallClosed(r.Context(), p, scope.Owner, scope.Job)
	if err != nil || !bound {
		return dashboard.PortableFilesResult{}, filesUnconfirmed()
	}
	snapshot, digest, err := a.repo().OpenSnapshot(r.Context(), scope)
	if err != nil {
		return dashboard.PortableFilesResult{}, reviewFailure(err)
	}
	assoc, found, err := a.repo().AssociationForDigest(r.Context(), scope, digest)
	if err != nil || !found || assoc.ArchiveDigest != digest || binding.ArchiveDigest != digest ||
		assoc.SourceSystem != binding.SourceSystem || assoc.DatasetID != binding.DatasetID || assoc.FirmID != scope.Owner {
		return dashboard.PortableFilesResult{}, filesUnconfirmed()
	}
	source := files.PortableSource{InstallationID: scope.Owner, SourceSystem: assoc.SourceSystem, DatasetID: assoc.DatasetID}
	if err := a.recordTransition(r.Context(), p, job, "files_import_requested"); err != nil {
		return dashboard.PortableFilesResult{}, err
	}
	linked, linkProblems, err := recordMatterLinks(r.Context(), documents, p, source, snapshot, r.PostForm)
	if err != nil {
		return dashboard.PortableFilesResult{}, err
	}
	created, err := a.createStagedMatters(r.Context(), p, source, snapshot)
	if err != nil {
		return dashboard.PortableFilesResult{}, err
	}
	if !archiveHasFiles(snapshot) {
		if err := a.recordTransition(r.Context(), p, job, "files_imported"); err != nil {
			return dashboard.PortableFilesResult{}, err
		}
		out := withMatters(dashboard.PortableFilesResult{}, created)
		out.MattersLinked, out.LinkProblems = linked, linkProblems
		return out, nil
	}
	stored, err := documents.PortableMatterMappings(r.Context(), source)
	if err != nil {
		return dashboard.PortableFilesResult{}, filesRejected()
	}
	mappings := make([]portabledocuments.Mapping, len(stored))
	for i, row := range stored {
		mappings[i] = portabledocuments.Mapping{SourceID: row.SourceMatterID, DestinationID: string(row.MatterID)}
	}
	placed, err := portabledocuments.PlaceMatterFiles(r.Context(), documents, p, portabledocuments.MatterFilesRequest{
		Archive:  bytes.NewReader(snapshot),
		Size:     int64(len(snapshot)),
		Identity: portabledocuments.Identity{InstallationID: source.InstallationID, SourceSystem: source.SourceSystem, DatasetID: source.DatasetID},
		Matters:  mappings,
	})
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return dashboard.PortableFilesResult{}, err
		}
		return dashboard.PortableFilesResult{}, filesRejected()
	}
	if err := a.recordTransition(r.Context(), p, job, "files_imported"); err != nil {
		return dashboard.PortableFilesResult{}, err
	}
	out := withMatters(filesResult(placed), created)
	out.MattersLinked, out.LinkProblems = linked, linkProblems
	return out, nil
}

// createStagedMatters creates and links the matters the upload stages. An
// upload with no matters stream creates none.
func (a *portableReviewAdmin) createStagedMatters(ctx context.Context, p domain.Principal, source files.PortableSource, snapshot []byte) (portablematters.Outcome, error) {
	staged, err := portabledocuments.StagedMatters(ctx, bytes.NewReader(snapshot), int64(len(snapshot)))
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return portablematters.Outcome{}, err
		}
		return portablematters.Outcome{}, filesRejected()
	}
	if len(staged) == 0 {
		return portablematters.Outcome{}, nil
	}
	if a.app == nil || a.app.Store == nil || a.app.Practice == nil {
		return portablematters.Outcome{}, reviewUnavailable()
	}
	writer, err := portablematters.New(a.app.Store, a.app.Practice, a.files())
	if err != nil {
		return portablematters.Outcome{}, reviewUnavailable()
	}
	out, err := writer.Create(ctx, p, portablematters.Request{Source: source, Matters: staged})
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return portablematters.Outcome{}, err
		}
		return portablematters.Outcome{}, filesRejected()
	}
	return out, nil
}

// archiveHasFiles reports whether the staged archive carries a files stream.
// A cases or contacts upload has none, and its step only creates matters.
func archiveHasFiles(snapshot []byte) bool {
	reader, err := zip.NewReader(bytes.NewReader(snapshot), int64(len(snapshot)))
	if err != nil {
		return true
	}
	for _, member := range reader.File {
		if member.Name == "data/files.jsonl" {
			return true
		}
	}
	return false
}

// withMatters adds the matter step's counts and fixed reasons to out.
func withMatters(out dashboard.PortableFilesResult, created portablematters.Outcome) dashboard.PortableFilesResult {
	out.MattersCreated = len(created.Created)
	out.MattersAlreadyLinked = created.AlreadyLinked
	for _, problem := range created.NotCreated {
		out.MattersNotCreated = append(out.MattersNotCreated, dashboard.PortableMatterProblem{SourceMatterID: problem.SourceMatterID, Reason: problem.Reason})
	}
	out.UnmappedPracticeAreas = append([]string(nil), created.UnmappedAreas...)
	return out
}

// matterLinkField prefixes the form field that links one source matter.
const matterLinkField = "link."

// linkValues is the number of values one link field carries: exactly one.
// It is a form rule, not a firm setting.
const linkValues = len([1]struct{}{})

// Reasons a requested matter link was not stored.
const (
	linkConflict  = "link_conflict"
	linkForbidden = "link_forbidden"
)

// recordMatterLinks stores the source-matter links posted with the file step.
// Only source matters this upload's documents name may be linked. Linking the
// same pair again is a no-op.
func recordMatterLinks(ctx context.Context, documents *files.Service, p domain.Principal, source files.PortableSource, snapshot []byte, form url.Values) (int, []dashboard.PortableLinkProblem, error) {
	requested := make([]string, 0, len(form))
	for key, values := range form {
		if !strings.HasPrefix(key, matterLinkField) {
			continue
		}
		if len(values) != linkValues {
			return 0, nil, filesRejected()
		}
		if strings.TrimSpace(values[0]) != "" {
			requested = append(requested, key)
		}
	}
	if len(requested) == 0 {
		return 0, nil, nil
	}
	sort.Strings(requested)
	sources, err := portabledocuments.SourceMatters(ctx, bytes.NewReader(snapshot), int64(len(snapshot)))
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return 0, nil, err
		}
		return 0, nil, filesRejected()
	}
	named := make(map[string]struct{}, len(sources))
	for _, id := range sources {
		named[id] = struct{}{}
	}
	var linked int
	problems := []dashboard.PortableLinkProblem{}
	for _, key := range requested {
		sourceID := strings.TrimPrefix(key, matterLinkField)
		if _, ok := named[sourceID]; !ok {
			return 0, nil, filesRejected()
		}
		matter := domain.ID(strings.TrimSpace(form.Get(key)))
		err := documents.RecordPortableMatterMapping(ctx, p, source, sourceID, matter)
		var api *domain.APIError
		switch {
		case err == nil:
			linked++
		case errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded):
			return 0, nil, err
		case errors.Is(err, files.ErrPortableConflict):
			problems = append(problems, dashboard.PortableLinkProblem{SourceMatterID: sourceID, Reason: linkConflict})
		case errors.As(err, &api) && (api.Code == domain.CodeForbidden || api.Code == domain.CodeNotFound):
			problems = append(problems, dashboard.PortableLinkProblem{SourceMatterID: sourceID, Reason: linkForbidden})
		default:
			return 0, nil, filesRejected()
		}
	}
	return linked, problems, nil
}

// decorateMatterLinks lists the source matters this confirmed upload's
// documents name, each with its stored link, and the matters the
// administrator can pick. A failure leaves the list empty; the file step
// still reports every unmapped file.
func (a *portableReviewAdmin) decorateMatterLinks(ctx context.Context, p domain.Principal, scope portableimport.Scope, page dashboard.PortableReviewPage) dashboard.PortableReviewPage {
	documents := a.files()
	repo := a.repo()
	if documents == nil || repo == nil || a.app.Practice == nil {
		return page
	}
	snapshot, digest, err := repo.OpenSnapshot(ctx, scope)
	if err != nil {
		return page
	}
	assoc, found, err := repo.AssociationForDigest(ctx, scope, digest)
	if err != nil || !found || assoc.ArchiveDigest != digest || assoc.FirmID != scope.Owner {
		return page
	}
	source := files.PortableSource{InstallationID: scope.Owner, SourceSystem: assoc.SourceSystem, DatasetID: assoc.DatasetID}
	sources, err := portabledocuments.SourceMatters(ctx, bytes.NewReader(snapshot), int64(len(snapshot)))
	if err != nil || len(sources) == 0 {
		return page
	}
	stored, err := documents.PortableMatterMappings(ctx, source)
	if err != nil {
		return page
	}
	lists, err := a.app.Practice.PickerMatters(ctx, p)
	if err != nil {
		return page
	}
	current := make(map[string]string, len(stored))
	for _, row := range stored {
		current[row.SourceMatterID] = string(row.MatterID)
	}
	page.MatterLinks = make([]dashboard.PortableMatterLink, len(sources))
	for i, id := range sources {
		page.MatterLinks[i] = dashboard.PortableMatterLink{SourceMatterID: id, MatterID: current[id], Field: matterLinkField + id}
	}
	page.MatterChoices = lists.Readable
	return page
}

func (a *portableReviewAdmin) files() *files.Service {
	if a == nil || a.app == nil {
		return nil
	}
	return a.app.Files
}

// filesResult keeps counts and source ids with fixed reason codes. It does
// not carry file names, digests, or destination ids.
func filesResult(placed portabledocuments.MatterFiles) dashboard.PortableFilesResult {
	out := dashboard.PortableFilesResult{
		LinksNotWritten: placed.LinksNotWritten, RenditionsClosed: placed.RenditionsClosed,
	}
	for _, file := range placed.Placed {
		if file.Repeated {
			out.AlreadyPlaced++
			continue
		}
		out.Placed++
	}
	for _, file := range placed.NotPlaced {
		out.NotPlaced = append(out.NotPlaced, dashboard.PortableUnplacedFile{SourceFileID: file.SourceFileID, SourceMatterID: file.SourceMatterID, Reason: file.Reason})
	}
	return out
}

func acceptedFilesForm(r *http.Request) bool {
	if r.PostFormValue("intent") != "import_files" {
		return false
	}
	for key := range r.PostForm {
		switch {
		case key == "csrf", key == "intent":
		case strings.HasPrefix(key, matterLinkField) && len(key) > len(matterLinkField):
		default:
			return false
		}
	}
	return true
}

func filesRejected() error {
	return &domain.APIError{Code: domain.CodeValidation, Message: dashboard.PortableFilesRejected}
}

func filesUnconfirmed() error {
	return &domain.APIError{Code: domain.CodeConflict, Message: dashboard.PortableFilesUnconfirmed}
}
