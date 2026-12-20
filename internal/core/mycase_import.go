package core

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"mime"
	"net/http"
	"path"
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
// native files in memory and uses the regular matter and file write services.
func (app *App) importMyCase(r *http.Request, p domain.Principal) (dashboard.MyCaseResult, error) {
	var result dashboard.MyCaseResult
	if err := reviewAdmin(p); err != nil {
		return result, err
	}
	if app.Pool == nil || app.Store == nil || app.Practice == nil || app.Audit == nil || app.docs == nil || app.docs.Files == nil {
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
	upload, err := readPortableUpload(r, portableArchiveMax)
	if err != nil {
		return result, err
	}
	if !sourceLabel(upload.datasetID) || !utf8.ValidString(upload.datasetID) || strings.ContainsFunc(upload.datasetID, unicode.IsControl) {
		return result, domain.Invalid("source_dataset_id", "Enter the MyCase dataset ID for this import.")
	}
	bundle, err := portablemycase.ReadCaseBundle(ctx, bytes.NewReader(upload.body), int64(len(upload.body)), portableArchiveMax)
	if err != nil {
		return result, domain.Invalid("archive", "The MyCase ZIP could not be read. Check cases.csv, the folder paths, and the upload size.")
	}
	if len(bundle.Cases) == 0 && len(bundle.Documents) == 0 && bundle.Unmatched == int(0) {
		return result, domain.Invalid("archive", "The MyCase ZIP has no cases or documents.")
	}
	dataset := upload.datasetID
	mappings, err := app.importMyCaseMatters(ctx, p, dataset, bundle.Cases, &result)
	if err != nil {
		return result, err
	}
	result.FilesSkipped = bundle.Unmatched
	archiveDigest := myCaseDigest(upload.body)
	// Existing file provenance uses a source token. The digest makes the
	// operator's dataset label a stable token even if it contains spaces.
	fileDataset := myCaseDigest([]byte(dataset))
	for _, document := range bundle.Documents {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		matter := mappings[document.CaseID]
		if matter.IsZero() {
			result.FilesSkipped++
			result.Issues = append(result.Issues, dashboard.MyCaseIssue{CaseID: document.CaseID, File: document.RelativePath, Reason: "No matter is linked to this MyCase ID."})
			continue
		}
		name := path.Base(document.RelativePath)
		media := mime.TypeByExtension(path.Ext(name))
		if media == "" {
			media = "application/octet-stream"
		}
		id := myCaseDigest([]byte(document.CaseID + "\x00" + document.RelativePath))
		saved, err := app.docs.Files.ImportPortableOriginal(ctx, p, files.PortableOriginal{
			Name: name, MatterID: matter, MediaType: media, Size: int64(len(document.Body)), SHA256: myCaseDigest(document.Body),
			InstallationID: install, SourceSystem: "mycase", DatasetID: fileDataset,
			SourceFileID: "doc-" + id, SourceVersionID: "ver-" + id, ArchiveSHA256: archiveDigest, MyCaseBundle: true,
		}, bytes.NewReader(document.Body))
		switch {
		case err != nil:
			result.FilesSkipped++
			result.Issues = append(result.Issues, dashboard.MyCaseIssue{CaseID: document.CaseID, File: document.RelativePath, Reason: "Could not file this original."})
		case saved.Repeated:
			result.FilesAlreadyFiled++
		default:
			result.FilesFiled++
			// A filed original can still carry a warning: identical content
			// already filed on this matter. The file counts as filed; the
			// warning is an issue for the operator, not a failure.
			for _, warning := range saved.File.Warnings {
				result.Issues = append(result.Issues, dashboard.MyCaseIssue{CaseID: document.CaseID, File: document.RelativePath, Reason: myCaseWarningReason(warning)})
			}
		}
	}
	return result, nil
}

func (app *App) importMyCaseMatters(ctx context.Context, p domain.Principal, dataset string, cases []portablemycase.CaseRow, result *dashboard.MyCaseResult) (map[string]domain.ID, error) {
	mappings := make(map[string]domain.ID)
	err := app.Store.Transact(ctx, app.Practice, func(ctx context.Context, service *practice.Service) error {
		db := audit.Conn(ctx, app.Pool)
		// The comparison uses the source facts frozen with the mapping when it
		// was created, not the matter's mutable attributes: a matter renamed in
		// Togavsu still matches the case that created it. An empty frozen fact
		// (a mapping created before the freeze, or a carry-over row that does
		// not carry the columns) is not compared.
		rows, err := db.QueryContext(ctx, `SELECT link.case_id, link.matter_id, link.source_title, link.source_practice_area, link.source_opened_on
			FROM core.mycase_matter_mapping link
			WHERE link.dataset_id = $1`, dataset)
		if err != nil {
			return err
		}
		linkedCases := make(map[string]portablemycase.CaseRow)
		for rows.Next() {
			var linked portablemycase.CaseRow
			var matter domain.ID
			if err := rows.Scan(&linked.ID, &matter, &linked.Title, &linked.PracticeArea, &linked.OpenDate); err != nil {
				_ = rows.Close()
				return err
			}
			mappings[linked.ID] = matter
			linkedCases[linked.ID] = linked
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return err
		}
		if err := rows.Close(); err != nil {
			return err
		}
		areas, err := service.ListAreas(ctx, p)
		if err != nil {
			return err
		}
		byName := make(map[string]domain.ID)
		ambiguous := make(map[string]bool)
		for _, area := range areas {
			if area.Active {
				ambiguous[area.Name] = !byName[area.Name].IsZero()
				byName[area.Name] = area.ID
			}
		}
		for _, c := range cases {
			if linked, exists := linkedCases[c.ID]; exists {
				// A fact only conflicts when the bundle supplies one and the
				// mapping froze one; an empty side is not a comparison.
				if (c.Title != "" && linked.Title != "" && c.Title != linked.Title) ||
					(c.PracticeArea != "" && linked.PracticeArea != "" && c.PracticeArea != linked.PracticeArea) ||
					(c.OpenDate != "" && linked.OpenDate != "" && c.OpenDate != linked.OpenDate) {
					delete(mappings, c.ID)
					result.Issues = append(result.Issues, dashboard.MyCaseIssue{CaseID: c.ID, Reason: "The case details differ from the linked matter. Check the dataset and case ID before importing its documents."})
					continue
				}
				result.MattersReused++
				continue
			}
			area := byName[c.PracticeArea]
			if c.Title == "" || area.IsZero() || ambiguous[c.PracticeArea] {
				result.Issues = append(result.Issues, dashboard.MyCaseIssue{CaseID: c.ID, Reason: "The case needs a name and one matching active Togavsu practice area."})
				continue
			}
			// An Open Date cell the bundle reader kept is already the YYYY-MM-DD
			// date the normal matter input accepts. An empty value keeps the
			// service's own opened-date default; the import invents none.
			matter, err := service.CreateMatter(ctx, p, practice.MatterInput{Name: c.Title, PracticeAreaID: area, OpenedOn: c.OpenDate})
			if err != nil {
				return err
			}
			if _, err := db.ExecContext(ctx, `INSERT INTO core.mycase_matter_mapping (dataset_id, case_id, matter_id, source_title, source_practice_area, source_opened_on)
				VALUES ($1, $2, $3, $4, $5, $6)`, dataset, c.ID, matter.ID, c.Title, c.PracticeArea, c.OpenDate); err != nil {
				return err
			}
			if _, err := app.Audit.Record(ctx, p, audit.Change{
				Entity: "mycase_matter_mapping", EntityID: matter.ID, Field: "source_mapping",
				New: myCaseDigest([]byte(dataset + "\x00" + c.ID)),
			}); err != nil {
				return err
			}
			mappings[c.ID] = matter.ID
			result.MattersCreated++
		}
		return nil
	})
	return mappings, err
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
