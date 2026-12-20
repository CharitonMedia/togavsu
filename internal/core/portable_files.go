package core

import (
	"bytes"
	"context"
	"errors"
	"net/http"

	"github.com/CharitonMedia/togavsu/internal/dashboard"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/files"
	"github.com/CharitonMedia/togavsu/internal/portabledocuments"
)

// ImportMatterFiles runs the migration's file step for one confirmed upload.
//
// The administrator's post is the authorization for the whole step; no file
// is approved one at a time. The upload must belong to this administrator and
// installation, and its source evidence must be confirmed for the exact
// staged digest. Each document is then filed in the Togavsu matter its source
// matter id maps to in portable_matter_mapping, through the same file-service
// write the single-document import uses. A file with no mapped matter is
// reported and the rest continue. Running the step again replays files
// already placed and retries the others.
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
	stored, err := documents.PortableMatterMappings(r.Context(), source)
	if err != nil {
		return dashboard.PortableFilesResult{}, filesRejected()
	}
	mappings := make([]portabledocuments.Mapping, len(stored))
	for i, row := range stored {
		mappings[i] = portabledocuments.Mapping{SourceID: row.SourceMatterID, DestinationID: string(row.MatterID)}
	}
	if err := a.recordTransition(r.Context(), p, job, "files_import_requested"); err != nil {
		return dashboard.PortableFilesResult{}, err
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
	return filesResult(placed), nil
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
		out.NotPlaced = append(out.NotPlaced, dashboard.PortableUnplacedFile{SourceFileID: file.SourceFileID, Reason: file.Reason})
	}
	return out
}

func acceptedFilesForm(r *http.Request) bool {
	if r.PostFormValue("intent") != "import_files" {
		return false
	}
	for key := range r.PostForm {
		switch key {
		case "csrf", "intent":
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

