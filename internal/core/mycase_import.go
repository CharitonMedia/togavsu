package core

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"io"
	"maps"
	"mime"
	"net/http"
	"os"
	"path"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/dashboard"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/files"
	"github.com/CharitonMedia/togavsu/internal/portablemycase"
	"github.com/CharitonMedia/togavsu/internal/practice"
)

// importMyCase handles one administrator-authorized upload. It parses the
// native files and uses the regular matter and file write services.
func (app *App) importMyCase(r *http.Request, p domain.Principal) (dashboard.MyCaseResult, error) {
	var result dashboard.MyCaseResult
	if err := reviewAdmin(p); err != nil {
		return result, err
	}
	if app.Pool == nil || app.Store == nil || app.Identity == nil || app.Practice == nil || app.Audit == nil || app.docs == nil || app.docs.Files == nil {
		return result, reviewUnavailable()
	}
	ctx := r.Context()
	// The matter link and the file provenance keep this installation identity.
	// A provisional identity can still be replaced, and a registration recovery
	// still pending has not confirmed the namespace, so the import refuses at
	// entry, with the same unavailable result the runtime readiness checks use,
	// until the identity row is settled.
	var install string
	var provisional, recovery bool
	if err := app.Pool.QueryRowContext(ctx, `SELECT installation_id, provisional, registration_recovery
		FROM core.portable_installation_identity WHERE singleton`).Scan(&install, &provisional, &recovery); err != nil {
		return result, err
	}
	if provisional || recovery {
		return result, reviewUnavailable()
	}
	archive, err := os.CreateTemp("", "togavsu-mycase-*.zip")
	if err != nil {
		return result, err
	}
	defer os.Remove(archive.Name())
	defer archive.Close()
	digest := sha256.New()
	upload, size, err := readPortableForm(r, dashboard.MyCaseArchiveBytes, io.MultiWriter(archive, digest))
	if err != nil {
		return result, err
	}
	if !sourceLabel(upload.datasetID) || !utf8.ValidString(upload.datasetID) || strings.ContainsFunc(upload.datasetID, unicode.IsControl) {
		return result, domain.Invalid("source_dataset_id", "Enter the MyCase dataset ID for this import.")
	}
	bundle, err := portablemycase.ReadCaseBundle(ctx, archive, size, dashboard.MyCaseArchiveBytes)
	if err != nil {
		return result, domain.Invalid("archive", "The MyCase ZIP could not be read. Check cases.csv, the folder paths, and the upload size.")
	}
	if len(bundle.Cases) == 0 && len(bundle.Documents) == 0 && len(bundle.UnassignedDocuments) == 0 && len(bundle.ClientLinks) == 0 && !bundle.InvalidClientLinks {
		return result, domain.Invalid("archive", "The MyCase ZIP has no cases or documents.")
	}
	dataset := upload.datasetID
	mappings, err := app.importMyCaseMatters(ctx, p, dataset, bundle.Cases, &result)
	if err != nil {
		return result, err
	}
	archiveDigest := hex.EncodeToString(digest.Sum(nil))
	// Existing file provenance uses a source token. The digest makes the
	// operator's dataset label a stable token even if it contains spaces.
	fileDataset := myCaseDigest([]byte(dataset))
	var holdingMatter domain.ID
	for _, document := range slices.Concat(bundle.Documents, bundle.UnassignedDocuments) {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		if document.TitleFolder != "" && !mappings[document.TitleFolder].IsZero() {
			document.CaseID = document.TitleFolder
		}
		matter := mappings[document.CaseID]
		held := matter.IsZero()
		if held {
			if holdingMatter.IsZero() {
				area, err := app.myCaseReviewArea(ctx, p)
				if err != nil {
					return result, err
				}
				// The reserved key exceeds the maximum length of a native case ID.
				key := "firm-documents-" + strings.Repeat("-", 256)
				holdingMatter, _, err = app.saveMyCaseMatter(ctx, p, dataset, portablemycase.CaseRow{ID: key, Title: "MyCase Firm Documents"}, area, "", []myCaseReview{{"documents", "", "Review firm documents and any unassigned original files."}})
				if err != nil {
					return result, err
				}
			}
			matter = holdingMatter
		}
		name := path.Base(document.RelativePath)
		media := mime.TypeByExtension(path.Ext(name))
		if media == "" {
			media = "application/octet-stream"
		}
		sourcePath := document.CaseID + "\x00" + document.RelativePath
		if document.AlternatePath != "" {
			sourcePath += "\x00" + document.AlternatePath
		}
		id := myCaseDigest([]byte(sourcePath))
		if err := app.Identity.StillHolds(ctx, p, domain.RoleAdmin); err != nil {
			return result, err
		}
		var folderID domain.ID
		if parent := path.Dir(document.RelativePath); parent != "." {
			// Togavsu folders have one level. Retain the source hierarchy in the folder label.
			folderName := strings.NewReplacer("%", "%25", " › ", "%E2%80%BA", "/", " › ").Replace(parent)
			folder, err := app.docs.Files.FolderByName(ctx, p, matter, folderName)
			if err != nil {
				result.Issues = append(result.Issues, dashboard.MyCaseIssue{CaseID: document.CaseID, File: document.RelativePath, Reason: "The source folder could not be created. Check the document at the matter root."})
			} else {
				folderID = folder.ID
			}
		}
		var authorizationErr error
		original := files.PortableOriginal{
			Name: name, MatterID: matter, FolderID: folderID, MediaType: media, Size: int64(len(document.Body)), SHA256: myCaseDigest(document.Body),
			InstallationID: install, SourceSystem: "mycase", DatasetID: fileDataset,
			SourceFileID: "doc-" + id, SourceVersionID: "ver-" + id, ArchiveSHA256: archiveDigest, MyCaseBundle: true,
			AuthorizeCommit: func(ctx context.Context) error {
				authorizationErr = app.lockImportAdministrator(ctx, p)
				return authorizationErr
			},
		}
		saved, err := app.docs.Files.ImportPortableOriginal(ctx, p, original, bytes.NewReader(document.Body))
		changedSource := errors.Is(err, files.ErrPortableSourceBytesChanged)
		if authorizationErr == nil && changedSource {
			// A later export can contain different bytes at the same path.
			// Save that original separately and leave the first file intact.
			copyID := myCaseDigest([]byte(id + "\x00" + original.SHA256 + "\x00" + string(matter)))
			original.SourceFileID, original.SourceVersionID = "doc-"+copyID, "ver-"+copyID
			saved, err = app.docs.Files.ImportPortableOriginal(ctx, p, original, bytes.NewReader(document.Body))
		}
		if authorizationErr != nil {
			return result, authorizationErr
		}
		switch {
		case audit.CommitOutcomeUnknown(err):
			result.FilesUnconfirmed++
			result.Issues = append(result.Issues, dashboard.MyCaseIssue{CaseID: document.CaseID, File: document.RelativePath, Reason: "The filing outcome could not be confirmed. Check the linked matter before adding this document manually."})
		case errors.Is(err, files.ErrPortableConflict):
			result.FilesSkipped++
			result.Issues = append(result.Issues, dashboard.MyCaseIssue{CaseID: document.CaseID, File: document.RelativePath, Reason: "This MyCase file conflicts with a previously filed version or destination. Compare them before filing another copy."})
		case err != nil:
			result.FilesSkipped++
			result.Issues = append(result.Issues, dashboard.MyCaseIssue{CaseID: document.CaseID, File: document.RelativePath, Reason: "Could not file this original."})
		case saved.Repeated:
			result.FilesAlreadyFiled++
		default:
			result.FilesFiled++
			if held {
				result.Issues = append(result.Issues, dashboard.MyCaseIssue{CaseID: document.CaseID, File: document.RelativePath, Reason: "Saved in MyCase Firm Documents. Review the file's placement."})
			}
			if changedSource || document.AlternatePath != "" {
				result.Issues = append(result.Issues, dashboard.MyCaseIssue{CaseID: document.CaseID, File: document.RelativePath, Reason: "Another document used this source path. Both files were kept."})
			}
			// A filed original can still carry a warning: identical content
			// already filed on this matter. The file counts as filed; the
			// first warning is the issue for the operator. The file service
			// returns every visible existing match, so N originals of one
			// content would otherwise add N(N-1)/2 issues; one issue per
			// file bounds the result while the filing counts stay exact.
			if len(saved.File.Warnings) > 0 {
				result.Issues = append(result.Issues, dashboard.MyCaseIssue{CaseID: document.CaseID, File: document.RelativePath, Reason: myCaseWarningReason(saved.File.Warnings[0])})
			}
		}
	}
	if bundle.InvalidClientLinks {
		result.Issues = append(result.Issues, dashboard.MyCaseIssue{Reason: "Some MyCase client links could not be read. Check the people and company exports."})
	}
	for _, caseID := range slices.Sorted(maps.Keys(bundle.ClientLinks)) {
		matter := mappings[caseID]
		if matter.IsZero() {
			result.Issues = append(result.Issues, dashboard.MyCaseIssue{CaseID: caseID, Reason: "The client could not be linked because this case has no saved matter mapping."})
			continue
		}
		for _, client := range bundle.ClientLinks[caseID] {
			if err := app.linkMyCaseClient(ctx, p, dataset, matter, client); err != nil {
				result.Issues = append(result.Issues, dashboard.MyCaseIssue{CaseID: caseID, Reason: "A MyCase client could not be linked. Check the case's clients in the import result."})
			}
		}
	}
	return result, nil
}

func (app *App) linkMyCaseClient(ctx context.Context, p domain.Principal, dataset string, matter domain.ID, client portablemycase.CaseClient) error {
	return app.Store.Transact(ctx, app.Practice, func(ctx context.Context, service *practice.Service) error {
		db := audit.Conn(ctx, app.Pool)
		if _, err := db.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1::text, 0))`, "togavsu.mycase_import/"+dataset); err != nil {
			return err
		}
		if err := app.lockImportAdministrator(ctx, p); err != nil {
			return err
		}
		var contact domain.ID
		err := db.QueryRowContext(ctx, `SELECT contact_id FROM core.mycase_contact_mapping WHERE dataset_id = $1 AND source_id = $2`, dataset, client.SourceID).Scan(&contact)
		if errors.Is(err, sql.ErrNoRows) {
			err = db.QueryRowContext(ctx, `SELECT contact_id FROM core.portable_contact_provenance
				WHERE source_system = 'mycase' AND dataset_id = $1 AND entity = 'contacts' AND source_id = $2 AND contact_id <> ''`, dataset, client.SourceID).Scan(&contact)
			if errors.Is(err, sql.ErrNoRows) {
				input := practice.ContactInput{Kind: practice.KindPerson, GivenName: client.First, MiddleName: client.Middle, FamilyName: client.Last, Source: "mycase"}
				if strings.HasPrefix(client.SourceID, "companies:") {
					input.Kind, input.FullName = practice.KindOrganization, client.Company
				}
				created, createErr := service.CreateContact(ctx, p, input)
				if createErr != nil {
					return createErr
				}
				contact, err = created.ID, nil
			}
			if err != nil {
				return err
			}
			_, err = db.ExecContext(ctx, `INSERT INTO core.mycase_contact_mapping (dataset_id, source_id, contact_id)
				VALUES ($1, $2, $3)`, dataset, client.SourceID, contact)
		}
		if err != nil {
			return err
		}
		parties, err := service.ListParties(ctx, p, matter)
		if err != nil {
			return err
		}
		for _, party := range parties {
			if party.Role == "client" && party.ContactID == contact {
				return nil
			}
		}
		_, err = service.AddParty(ctx, p, matter, practice.PartyInput{ContactID: contact, Role: "client"})
		return err
	})
}

func (app *App) importMyCaseMatters(ctx context.Context, p domain.Principal, dataset string, cases []portablemycase.CaseRow, result *dashboard.MyCaseResult) (map[string]domain.ID, error) {
	mappings := make(map[string]domain.ID)
	if err := app.Identity.StillHolds(ctx, p, domain.RoleAdmin); err != nil {
		return nil, err
	}
	rows, err := app.Pool.QueryContext(ctx, `SELECT case_id, matter_id FROM core.mycase_matter_mapping WHERE dataset_id = $1`, dataset)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var caseID string
		var matter domain.ID
		if err := rows.Scan(&caseID, &matter); err != nil {
			_ = rows.Close()
			return nil, err
		}
		mappings[caseID] = matter
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	areas, err := app.Practice.ListAreas(ctx, p)
	if err != nil {
		return nil, err
	}
	byName := make(map[string]domain.ID)
	ambiguous := make(map[string]bool)
	for _, area := range areas {
		if area.Active {
			ambiguous[area.Name] = !byName[area.Name].IsZero()
			byName[area.Name] = area.ID
		}
	}
	var reviewArea domain.ID
	for _, c := range cases {
		if !mappings[c.ID].IsZero() {
			result.MattersReused++
			continue
		}
		var review []myCaseReview
		area := byName[c.PracticeArea]
		if area.IsZero() || ambiguous[c.PracticeArea] {
			if reviewArea.IsZero() {
				reviewArea, err = app.myCaseReviewArea(ctx, p)
				if err != nil {
					return nil, err
				}
			}
			area = reviewArea
			review = append(review, myCaseReview{"practice_area", c.PracticeArea, "Select a practice area."})
		}
		if c.Title == "" {
			c.Title = "MyCase " + c.ID
			review = append(review, myCaseReview{"name", "", "The MyCase matter name was missing."})
		}
		if c.ClosedRejected != "" {
			review = append(review, myCaseReview{"status", c.ClosedRejected, "Review the MyCase closed status."})
		}
		billing, supported := myCaseBillingType(c.BillingType)
		if !supported {
			review = append(review, myCaseReview{"billing_type", *c.BillingType, "Review the blank or unsupported Billing Type."})
		}
		if c.BillingType == nil {
			review = append(review, myCaseReview{"billing_type", "", "The export has no Billing Type column."})
		}
		if c.OpenDateRejected != "" {
			review = append(review, myCaseReview{"opened_on", c.OpenDateRejected, myCaseOpenDateReason})
		}
		if warning := myCaseClosingDateWarning(c); warning != "" {
			review = append(review, myCaseReview{"closed_on", c.ClosedDateRejected + c.ClosedDate, warning})
		}
		matter, reused, err := app.saveMyCaseMatter(ctx, p, dataset, c, area, billing, review)
		var problem *domain.APIError
		if errors.As(err, &problem) && problem.Code == domain.CodeValidation && area != reviewArea {
			if reviewArea.IsZero() {
				reviewArea, err = app.myCaseReviewArea(ctx, p)
				if err != nil {
					return nil, err
				}
			}
			review = append(review, myCaseReview{"practice_area", c.PracticeArea, problem.Message})
			matter, reused, err = app.saveMyCaseMatter(ctx, p, dataset, c, reviewArea, billing, review)
		}
		if errors.As(err, &problem) && problem.Code == domain.CodeValidation {
			result.Issues = append(result.Issues, dashboard.MyCaseIssue{CaseID: c.ID, Reason: problem.Message})
			continue
		}
		for _, entry := range review {
			result.Issues = append(result.Issues, dashboard.MyCaseIssue{CaseID: c.ID, Reason: entry.reason})
		}
		if err != nil {
			return nil, err
		}
		mappings[c.ID] = matter
		if reused {
			result.MattersReused++
		} else {
			result.MattersCreated++
		}
	}
	return mappings, nil
}

type myCaseReview struct {
	field, sourceValue, reason string
}

func (app *App) listMyCaseReview(ctx context.Context, p domain.Principal) ([]dashboard.MyCaseReview, error) {
	if err := reviewAdmin(p); err != nil {
		return nil, err
	}
	if app.Pool == nil {
		return nil, reviewUnavailable()
	}
	rows, err := app.Pool.QueryContext(ctx, `SELECT review.matter_id, link.dataset_id, matter.name, review.field, review.source_value, review.reason
		FROM core.mycase_needs_review review
		JOIN core.mycase_matter_mapping link ON link.matter_id = review.matter_id
		JOIN core.matters matter ON matter.id = review.matter_id
		WHERE review.resolved_at IS NULL
		ORDER BY link.dataset_id, matter.name, review.matter_id, review.field`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []dashboard.MyCaseReview
	for rows.Next() {
		var entry dashboard.MyCaseReview
		if err := rows.Scan(&entry.MatterID, &entry.DatasetID, &entry.MatterName, &entry.Field, &entry.SourceValue, &entry.Reason); err != nil {
			return nil, err
		}
		result = append(result, entry)
	}
	return result, rows.Err()
}

// myCaseReviewArea provides an editable category for matters missing a mapping.
func (app *App) myCaseReviewArea(ctx context.Context, p domain.Principal) (domain.ID, error) {
	const name = "MyCase Needs Review"
	var id domain.ID
	err := app.Store.Transact(ctx, app.Practice, func(ctx context.Context, service *practice.Service) error {
		db := audit.Conn(ctx, app.Pool)
		if _, err := db.ExecContext(ctx, "SELECT pg_advisory_xact_lock(hashtextextended('togavsu.mycase_review_area', 0))"); err != nil {
			return err
		}
		areas, err := service.ListAreas(ctx, p)
		if err != nil {
			return err
		}
		for _, area := range areas {
			if area.Active && area.Name == name {
				id = area.ID
				return nil
			}
		}
		area, err := service.CreateArea(ctx, p, name, "", nil)
		id = area.ID
		return err
	})
	return id, err
}

// Each source case commits independently. Recheck its mapping under the
// dataset lock so overlapping imports cannot create a second destination.
func (app *App) saveMyCaseMatter(ctx context.Context, p domain.Principal, dataset string, c portablemycase.CaseRow, area domain.ID, billing string, review []myCaseReview) (domain.ID, bool, error) {
	var saved domain.ID
	var reused bool
	err := app.Store.Transact(ctx, app.Practice, func(ctx context.Context, service *practice.Service) error {
		db := audit.Conn(ctx, app.Pool)
		if _, err := db.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1::text, 0))`, "togavsu.mycase_import/"+dataset); err != nil {
			return err
		}
		if err := app.lockImportAdministrator(ctx, p); err != nil {
			return err
		}
		err := db.QueryRowContext(ctx, `SELECT matter_id FROM core.mycase_matter_mapping WHERE dataset_id = $1 AND case_id = $2`, dataset, c.ID).Scan(&saved)
		if err == nil {
			reused = true
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		input := practice.MatterInput{Name: c.Title, PracticeAreaID: area, OpenedOn: c.OpenDate, BillingType: billing}
		if c.ClosedRejected != "" {
			input.Status = practice.StatusOnHold
		}
		matter, err := service.CreateImportedMatter(ctx, p, input)
		if err != nil {
			return err
		}
		if c.Closed {
			closedOn := c.ClosedDate
			if c.OpenDate != "" && closedOn < c.OpenDate {
				closedOn = ""
			}
			if _, _, err := service.CloseImportedMatter(ctx, p, matter.ID, closedOn); err != nil {
				return err
			}
		}
		if _, err := db.ExecContext(ctx, `INSERT INTO core.mycase_matter_mapping (dataset_id, case_id, matter_id)
				VALUES ($1, $2, $3)`, dataset, c.ID, matter.ID); err != nil {
			return err
		}
		for _, entry := range review {
			if _, err := db.ExecContext(ctx, `INSERT INTO core.mycase_needs_review (matter_id, field, source_value, reason)
				VALUES ($1, $2, $3, $4)`, matter.ID, entry.field, entry.sourceValue, entry.reason); err != nil {
				return err
			}
		}
		if _, err := app.Audit.Record(ctx, p, audit.Change{
			Entity: "mycase_matter_mapping", EntityID: matter.ID, Field: "source_mapping",
			New: myCaseDigest([]byte(dataset + "\x00" + c.ID)),
		}); err != nil {
			return err
		}
		saved = matter.ID
		return nil
	})
	return saved, reused, err
}

// Keep the current role and active-state decision valid through commit.
func (app *App) lockImportAdministrator(ctx context.Context, p domain.Principal) error {
	if app.Identity == nil {
		return reviewUnavailable()
	}
	tx := audit.Tx(ctx, app.Pool)
	if tx == nil {
		return reviewUnavailable()
	}
	var actor domain.ID
	err := tx.QueryRowContext(ctx, `SELECT id FROM core.users WHERE id = $1 FOR SHARE`, p.UserID).Scan(&actor)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Forbidden("an active administrator is required")
	}
	if err != nil {
		return err
	}
	return app.Identity.StillHolds(ctx, p, domain.RoleAdmin)
}

func myCaseBillingType(value *string) (string, bool) {
	if value == nil {
		return "", true
	}
	switch strings.ToLower(*value) {
	case "hourly":
		return practice.BillingHourly, true
	case "flat fee":
		return practice.BillingFlat, true
	case "mixed":
		return practice.BillingMixed, true
	case "contingency":
		return practice.BillingContingency, true
	case "pro bono":
		return practice.BillingProBono, true
	default:
		return "", false
	}
}

func myCaseClosingDateWarning(c portablemycase.CaseRow) string {
	switch {
	case c.ClosedDateRejected != "":
		return "The case's Closed Date is not a YYYY-MM-DD date, so the import did not use it."
	case c.Closed && c.ClosedDate == "":
		return "The case has no closing date in the MyCase export."
	case c.Closed && c.OpenDate != "" && c.ClosedDate < c.OpenDate:
		return "The case's Closed Date is before its Open Date, so the import did not use the closing date."
	case !c.Closed && c.ClosedDate != "":
		return "The case has a Closed Date without a closed status, so the import did not use the closing date."
	}
	return ""
}

func myCaseDigest(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

// myCaseWarningReason turns one file-service warning into the issue text the
// import screen shows. The duplicate-content warning names the file that
// already holds the same bytes; any other warning is shown as it arrives.
func myCaseWarningReason(warning string) string {
	if rest, ok := strings.CutPrefix(warning, "duplicate_sha256:"); ok {
		return "The same content is already filed on this matter as file " + rest + "."
	}
	return warning
}

const myCaseOpenDateReason = "The case's Open Date is not a YYYY-MM-DD date, so the import did not use it."
