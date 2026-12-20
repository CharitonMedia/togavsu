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
	"github.com/CharitonMedia/togavsu/internal/portablesource"
	"github.com/CharitonMedia/togavsu/internal/practice"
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
// reported and the rest continue. Running the step again, or uploading the
// same source again, replays files already placed and retries the others.
//
// The step follows the contact commit's discipline. After the review page and
// the confirmed binding are read, it holds the repository's evidence and scope
// exclusion until its last write, so evidence supersession, cancellation, and
// cleanup wait for it. Under that hold it reads the staged archive again and
// requires the scope to be uncancelled, the association to name the evidence
// reference's current revision, and that evidence record to authenticate,
// match its acknowledgment, and name the association's source. The archive
// it writes from is the one read under the hold.
//
// Nothing is written until the whole upload passes the same integrity checks
// file placement makes (portabledocuments.CheckMatterFiles), its matters
// stream parses, and every requested link names a source matter the upload's
// documents name. An archive that fails leaves no matter, link, or file.
//
// The same post may link source matters to Togavsu matters first. Each
// link.<source matter id> field names the Togavsu matter the administrator
// chose for a source matter this upload's documents name, such as a MyCase
// "matters:<MyCase ID>". The link is stored in portable_matter_mapping for the
// upload's source dataset before any file is placed, so a later upload of the
// same dataset files into the same matter. A blank field links nothing. A
// link that conflicts with a stored one, or to a matter this administrator
// cannot add files to, is reported, and in this run that source matter is
// neither created nor filed into: not into a stored link the administrator
// asked to change, and not into a new matter. The other source matters
// continue. No matter is matched by name or title.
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
	a = a.forJob(r.Context(), p, job)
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
	requested, err := requestedMatterLinks(r.PostForm)
	if err != nil {
		return dashboard.PortableFilesResult{}, err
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
	releaseEvidence, err := a.lockOverlapEvidence(r.Context())
	if err != nil {
		return dashboard.PortableFilesResult{}, err
	}
	defer releaseEvidence()
	if cancelled, err := a.stagingCancelled(r.Context(), job); err != nil || cancelled {
		return dashboard.PortableFilesResult{}, reviewUnavailable()
	}
	binding, bound, err := a.recallClosed(r.Context(), p, scope.Owner, scope.Job)
	if err != nil || !bound {
		return dashboard.PortableFilesResult{}, filesUnconfirmed()
	}
	if err := a.checkSourceEvidence(r.Context(), binding.ProfileID, binding.EvidenceReference, binding.EvidenceRevision); err != nil {
		return dashboard.PortableFilesResult{}, filesUnconfirmed()
	}
	// Review and Recall take the repository's locks, so they run before the
	// hold. Nothing after this point takes those locks again until unhold.
	unhold, err := a.repo().HoldOverlapEvidenceAndScope(scope, binding.EvidenceReference, a.overlapPeer())
	if err != nil {
		if errors.Is(err, portableimport.ErrNotPublished) {
			return dashboard.PortableFilesResult{}, reviewUnavailable()
		}
		return dashboard.PortableFilesResult{}, filesUnconfirmed()
	}
	defer unhold()
	held, err := a.repo().ReadHeldImport(scope, binding.EvidenceReference)
	if err != nil {
		return dashboard.PortableFilesResult{}, filesUnconfirmed()
	}
	if held.Cancelled {
		return dashboard.PortableFilesResult{}, reviewFailure(portableimport.ErrCancelled)
	}
	if !heldImportCurrent(held, binding, scope) ||
		a.checkHeldCommitEvidence(r.Context(), binding.ProfileID, binding.EvidenceReference, binding.EvidenceRevision) != nil {
		return dashboard.PortableFilesResult{}, filesUnconfirmed()
	}
	snapshot := held.Snapshot
	assoc := held.Association
	source := files.PortableSource{InstallationID: scope.Owner, SourceSystem: assoc.SourceSystem, DatasetID: assoc.DatasetID}
	if err := a.recordTransition(r.Context(), p, job, "files_import_requested"); err != nil {
		return dashboard.PortableFilesResult{}, err
	}
	staged, hasFiles, err := preflightMatterFiles(r.Context(), snapshot)
	if err != nil {
		return dashboard.PortableFilesResult{}, err
	}
	myCaseClientHolds := applyMatterStaging(staged, held.Preview, source.SourceSystem)
	if len(requested) > 0 {
		eligible := matterLinkSources(staged, myCaseClientHolds)
		for _, link := range requested {
			if _, ok := eligible[link.sourceID]; !ok {
				return dashboard.PortableFilesResult{}, filesRejected()
			}
		}
	}
	linked, linkProblems, err := recordMatterLinks(r.Context(), documents, p, source, requested)
	if err != nil {
		return dashboard.PortableFilesResult{}, err
	}
	refused := make([]string, len(linkProblems))
	for i, problem := range linkProblems {
		refused[i] = problem.SourceMatterID
	}
	created, err := a.createStagedMatters(r.Context(), p, source, staged, refused)
	if err != nil {
		return dashboard.PortableFilesResult{}, err
	}
	if !hasFiles {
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
		Archive:           bytes.NewReader(snapshot),
		Size:              int64(len(snapshot)),
		Identity:          portabledocuments.Identity{InstallationID: source.InstallationID, SourceSystem: source.SourceSystem, DatasetID: source.DatasetID},
		Matters:           mappings,
		Refused:           refused,
		Staging:           &held.Preview,
		MyCaseClientHolds: myCaseClientHolds,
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

// heldImportCurrent reports whether the view read under the hold is the
// confirmed binding's, still current: the association is published with its
// outcome audit for the staged digest, its evidence revision is the
// reference's current revision, and the evidence record at that revision is
// intact and names the association's namespace, source system, and dataset.
func heldImportCurrent(held portableimport.HeldImport, binding portablesource.Binding, scope portableimport.Scope) bool {
	assoc := held.Association
	if !held.AssociationOK || !held.CurrentOK || !held.EvidenceOK || len(held.Snapshot) == 0 {
		return false
	}
	if assoc.ArchiveDigest != held.SnapshotDigest || binding.ArchiveDigest != held.SnapshotDigest || assoc.OutcomeAuditID == "" ||
		assoc.FirmID != scope.Owner || assoc.JobID != scope.Job || binding.FirmID != scope.Owner || binding.JobID != scope.Job {
		return false
	}
	if held.CurrentRevision != assoc.EvidenceRevision || binding.EvidenceRevision != assoc.EvidenceRevision ||
		binding.EvidenceReference != assoc.EvidenceReference || binding.ProfileID != assoc.ProfileID {
		return false
	}
	if binding.SourceSystem != assoc.SourceSystem || binding.DatasetID != assoc.DatasetID || binding.Namespace != assoc.Namespace {
		return false
	}
	evidence := held.Evidence
	return evidence.FirmID == scope.Owner && evidence.Reference == assoc.EvidenceReference && evidence.Revision == assoc.EvidenceRevision &&
		evidence.Namespace == assoc.Namespace && evidence.SourceSystem == assoc.SourceSystem && evidence.DatasetID == assoc.DatasetID &&
		domain.PortableSourceLabel(assoc.SourceSystem) && domain.PortableSourceLabel(assoc.DatasetID)
}

// preflightMatterFiles checks the staging archive before any matter or
// mapping write, including document data without a files stream.
func preflightMatterFiles(ctx context.Context, snapshot []byte) ([]portabledocuments.StagedMatter, bool, error) {
	input, size := bytes.NewReader(snapshot), int64(len(snapshot))
	hasFiles, hasDocuments, err := archiveDocumentContents(input, size)
	if err != nil {
		return nil, false, stepError(err)
	}
	if hasDocuments {
		if err := portabledocuments.CheckMatterFiles(ctx, input, size); err != nil {
			return nil, false, stepError(err)
		}
	}
	staged, err := portabledocuments.StagedMatters(ctx, input, size)
	if err != nil {
		return nil, false, stepError(err)
	}
	return staged, hasFiles, nil
}

// matterLinkSources is shared by the offer and POST validation. A held
// source case may use an existing destination only for the supported
// MyCase missing-title or unavailable-client exception.
func matterLinkSources(staged []portabledocuments.StagedMatter, myCaseClientHolds map[string]bool) map[string]struct{} {
	ids := make(map[string]struct{}, len(staged))
	for _, row := range staged {
		if files.ValidPortableSourceMatterID(row.SourceID) && (!row.Rejected || myCaseClientHolds[row.SourceID]) {
			ids[row.SourceID] = struct{}{}
		}
	}
	return ids
}

// applyMatterStaging uses the published verdict for the bytes read under the
// hold. Only MyCase's explicit unavailable-client marker can excuse a hold.
func applyMatterStaging(matters []portabledocuments.StagedMatter, preview portableimport.Preview, system string) map[string]bool {
	dispositions := make(map[string]string)
	for _, record := range preview.Records {
		if record.Identity.Entity == "matters" {
			dispositions[record.Identity.SourceID] = record.Disposition
		}
	}
	withheldClients := make(map[string]bool)
	malformed := make(map[string]bool)
	otherFindings := make(map[string]bool)
	for _, finding := range preview.Findings {
		if finding.Entity != "matters" {
			continue
		}
		switch finding.Code {
		case "withheld_required_reference":
			withheldClients[finding.SourceID] = true
		case "malformed_record":
			malformed[finding.SourceID] = true
		default:
			otherFindings[finding.SourceID] = true
		}
	}
	clientHolds := make(map[string]bool)
	for i := range matters {
		row := &matters[i]
		disposition := dispositions[row.SourceID]
		accepted := disposition == "inserted" || disposition == "unchanged"
		myCase := disposition == "held" && system == "mycase" && preview.ClaimedSourceSystem == "mycase"
		myCaseClient := myCase && row.ClientUnavailable && withheldClients[row.SourceID] && !malformed[row.SourceID]
		row.Rejected = otherFindings[row.SourceID] || malformed[row.SourceID] || !(accepted || myCaseClient)
		// The converter omits a missing title, with or without an area.
		// Its documents can use an existing matter link, but this record
		// cannot create a new matter.
		missingTitle := myCase && row.MyCaseTitleMissing && malformed[row.SourceID]
		if !otherFindings[row.SourceID] && (myCaseClient || missingTitle) {
			clientHolds[row.SourceID] = true
		}
	}
	return clientHolds
}

// stepError keeps cancellation and turns any other archive failure into the
// step's fixed refusal.
func stepError(err error) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return filesRejected()
}

// createStagedMatters creates and links the matters the upload stages,
// leaving out excluded source matters. An upload with no matters stream
// creates none.
func (a *portableReviewAdmin) createStagedMatters(ctx context.Context, p domain.Principal, source files.PortableSource, staged []portabledocuments.StagedMatter, excluded []string) (portablematters.Outcome, error) {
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
	out, err := writer.Create(ctx, p, portablematters.Request{Source: source, Matters: staged, Excluded: excluded})
	if err != nil {
		return portablematters.Outcome{}, stepError(err)
	}
	return out, nil
}

// archiveDocumentContents distinguishes a file stream from other document
// data that still needs validation, including originals without any stream.
func archiveDocumentContents(input *bytes.Reader, size int64) (hasFiles, hasDocuments bool, err error) {
	reader, err := zip.NewReader(input, size)
	if err != nil {
		return false, false, err
	}
	for _, member := range reader.File {
		switch member.Name {
		case "data/files.jsonl":
			hasFiles, hasDocuments = true, true
		case "data/file_versions.jsonl", "data/file_renditions.jsonl", "data/file_links.jsonl":
			hasDocuments = true
		default:
			if strings.HasPrefix(member.Name, "documents/") {
				hasDocuments = true
			}
		}
	}
	return hasFiles, hasDocuments, nil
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

// requestedLink is one non-blank link.<source matter id> field.
type requestedLink struct {
	sourceID string
	matter   domain.ID
}

// requestedMatterLinks reads the posted links, ordered by source matter id.
// Each link field carries exactly one value; a blank one links nothing.
func requestedMatterLinks(form url.Values) ([]requestedLink, error) {
	out := []requestedLink{}
	for key, values := range form {
		if !strings.HasPrefix(key, matterLinkField) {
			continue
		}
		if len(values) != linkValues {
			return nil, filesRejected()
		}
		if value := strings.TrimSpace(values[0]); value != "" {
			sourceID := strings.TrimPrefix(key, matterLinkField)
			matter, err := domain.ParseID(value)
			if err != nil || !files.ValidPortableSourceMatterID(sourceID) {
				return nil, filesRejected()
			}
			out = append(out, requestedLink{sourceID: sourceID, matter: matter})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].sourceID < out[j].sourceID })
	return out, nil
}

// recordMatterLinks stores the source-matter links posted with the file step.
// The caller has already checked that each names an eligible source matter.
// Linking the same pair again is a no-op. A
// refused link is reported, and the caller leaves that source matter out of
// matter creation and file placement for this run.
func recordMatterLinks(ctx context.Context, documents *files.Service, p domain.Principal, source files.PortableSource, requested []requestedLink) (int, []dashboard.PortableLinkProblem, error) {
	if len(requested) == 0 {
		return 0, nil, nil
	}
	var linked int
	problems := []dashboard.PortableLinkProblem{}
	for _, link := range requested {
		err := documents.RecordPortableMatterMapping(ctx, p, source, link.sourceID, link.matter)
		var api *domain.APIError
		switch {
		case err == nil:
			linked++
		case errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded):
			return 0, nil, err
		case errors.Is(err, files.ErrPortableConflict):
			problems = append(problems, dashboard.PortableLinkProblem{SourceMatterID: link.sourceID, Reason: linkConflict})
		case errors.As(err, &api) && (api.Code == domain.CodeForbidden || api.Code == domain.CodeNotFound):
			problems = append(problems, dashboard.PortableLinkProblem{SourceMatterID: link.sourceID, Reason: linkForbidden})
		default:
			return 0, nil, filesRejected()
		}
	}
	return linked, problems, nil
}

// decorateMatterLinks lists this upload's source matters, each with its
// stored link, and the matters the administrator can pick. A failure leaves the list empty; the file step
// still reports every unmapped file.
func (a *portableReviewAdmin) decorateMatterLinks(ctx context.Context, scope portableimport.Scope, page dashboard.PortableReviewPage, preview portableimport.Preview) dashboard.PortableReviewPage {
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
	input, size := bytes.NewReader(snapshot), int64(len(snapshot))
	staged, err := portabledocuments.StagedMatters(ctx, input, size)
	if err != nil {
		return page
	}
	myCaseClientHolds := applyMatterStaging(staged, preview, source.SourceSystem)
	sources := matterLinkSources(staged, myCaseClientHolds)
	if len(sources) == 0 {
		return page
	}
	stored, err := documents.PortableMatterMappings(ctx, source)
	if err != nil {
		return page
	}
	current := make(map[string]string, len(stored))
	for _, row := range stored {
		current[row.SourceMatterID] = string(row.MatterID)
	}
	ordered := make([]string, 0, len(sources))
	for id := range sources {
		ordered = append(ordered, id)
	}
	sort.Strings(ordered)
	page.MatterLinks = make([]dashboard.PortableMatterLink, 0, len(ordered))
	for _, id := range ordered {
		page.MatterLinks = append(page.MatterLinks, dashboard.PortableMatterLink{SourceMatterID: id, MatterID: current[id], Field: matterLinkField + id})
	}
	// All rows use the existing on-demand lookup. Loading the option list
	// in each row would multiply it by the number of unlinked cases.
	page.MatterChoices = practice.MatterList{Lookup: practice.LookupReadable}
	return page
}

func (a *portableReviewAdmin) files() *files.Service {
	if a == nil || a.app == nil {
		return nil
	}
	if a.app.docs != nil {
		return a.app.docs.Files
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
		if file.Duplicate {
			out.DuplicateContent = append(out.DuplicateContent, file.SourceFileID)
		}
	}
	for _, file := range placed.NotPlaced {
		if file.Reason == portabledocuments.PlaceCommitUnknown {
			out.CommitUnconfirmed = append(out.CommitUnconfirmed, file.SourceFileID)
			continue
		}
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
