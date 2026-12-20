package core

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql/driver"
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
	// The dataset's advisory lock spans both phases of the import: the matter
	// transaction below and the document-filing loop further down. A concurrent
	// upload of the same dataset waits for this import to finish filing before
	// its own matter phase can read the mapping, so a conflict another upload
	// persists can never land between this import's two phases.
	releaseDatasetLock, err := app.lockMyCaseDataset(ctx, dataset)
	if err != nil {
		return result, err
	}
	defer releaseDatasetLock()
	mappings, unresolved, err := app.importMyCaseMatters(ctx, p, dataset, bundle.Cases, &result)
	if err != nil {
		return result, err
	}
	result.FilesSkipped = bundle.Unmatched
	if myCaseBetweenPhases != nil {
		myCaseBetweenPhases(ctx, dataset)
	}
	// The filing decision re-reads the persisted conflict flag after the matter
	// transaction and before any document is filed. The dataset lock is still
	// held, so no other import can change the flag here; the re-read keeps the
	// decision honest against any writer outside this import path.
	if err := app.myCaseConflictRefresh(ctx, dataset, mappings, unresolved); err != nil {
		return result, err
	}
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
			// A case left unresolved by a persisted conflict keeps its
			// documents out of the linked matter on every later upload,
			// including a documents-only ZIP that carries no case row.
			reason := "No matter is linked to this MyCase ID."
			if unresolved[document.CaseID] {
				reason = myCaseUnresolvedReason
			}
			result.Issues = append(result.Issues, dashboard.MyCaseIssue{CaseID: document.CaseID, File: document.RelativePath, Reason: reason})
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
			// first warning is the issue for the operator. The file service
			// returns every visible existing match, so N originals of one
			// content would otherwise add N(N-1)/2 issues; one issue per
			// file bounds the result while the filing counts stay exact.
			if len(saved.File.Warnings) > 0 {
				result.Issues = append(result.Issues, dashboard.MyCaseIssue{CaseID: document.CaseID, File: document.RelativePath, Reason: myCaseWarningReason(saved.File.Warnings[0])})
			}
		}
	}
	return result, nil
}

func (app *App) importMyCaseMatters(ctx context.Context, p domain.Principal, dataset string, cases []portablemycase.CaseRow, result *dashboard.MyCaseResult) (map[string]domain.ID, map[string]bool, error) {
	mappings := make(map[string]domain.ID)
	// unresolved holds the case IDs whose mapping carries the persisted
	// case_conflict flag. Their documents are skipped on every upload of
	// this dataset, including a documents-only ZIP that carries no case
	// row, until a matching source row confirms the case.
	unresolved := make(map[string]bool)
	err := app.Store.Transact(ctx, app.Practice, func(ctx context.Context, service *practice.Service) error {
		db := audit.Conn(ctx, app.Pool)
		// The comparison uses the source facts frozen with the mapping when it
		// was created, not the matter's mutable attributes: a matter renamed in
		// Togavsu still matches the case that created it. An empty frozen fact
		// (a mapping created before the freeze, or a carry-over row that does
		// not carry the columns) is not compared.
		linkedCases := make(map[string]portablemycase.CaseRow)
		linkedMatters := make(map[string]domain.ID)
		rows, err := db.QueryContext(ctx, `SELECT link.case_id, link.matter_id, link.source_title, link.source_practice_area, link.source_opened_on, link.source_closed, link.source_closed_on, link.case_conflict
			FROM core.mycase_matter_mapping link
			WHERE link.dataset_id = $1`, dataset)
		if err != nil {
			return err
		}
		for rows.Next() {
			var linked portablemycase.CaseRow
			var matter domain.ID
			var conflict bool
			var closed *bool
			var closedOn string
			if err := rows.Scan(&linked.ID, &matter, &linked.Title, &linked.PracticeArea, &linked.OpenDate, &closed, &closedOn, &conflict); err != nil {
				_ = rows.Close()
				return err
			}
			// A NULL frozen closure state states nothing and is not compared:
			// a mapping created before the closure freeze, a carry-over row
			// that does not carry the column, or a source row that stated no
			// verified lifecycle. An explicitly supplied FALSE cell froze
			// FALSE and states the lifecycle.
			if closed != nil {
				linked.Closed = *closed
				linked.ClosedStated = true
			}
			linked.ClosedDate = closedOn
			linkedCases[linked.ID] = linked
			linkedMatters[linked.ID] = matter
			if conflict {
				unresolved[linked.ID] = true
				continue
			}
			mappings[linked.ID] = matter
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
			// A nonempty Open Date the reader could not verify is reported
			// per case. It is never silently dropped: no matter is created
			// from the row with the import date standing in for it.
			if c.OpenDateRejected != "" {
				result.Issues = append(result.Issues, dashboard.MyCaseIssue{CaseID: c.ID, Reason: myCaseOpenDateReason})
			}
			closedReason := myCaseClosedReason(c)
			linked, exists := linkedCases[c.ID]
			if !exists {
				// A closed row also needs the source's own timeline: the
				// matter input would stand the import date in for a missing
				// Open Date, and the practice service refuses a close that
				// runs before the opening. The import reports the row per
				// case instead of asking it to break that invariant.
				reason := closedReason
				if reason == "" {
					reason = myCaseClosedHistoryReason(c)
				}
				if reason != "" {
					result.Issues = append(result.Issues, dashboard.MyCaseIssue{CaseID: c.ID, Reason: reason})
					continue
				}
				if c.OpenDateRejected != "" {
					// The issue for the rejected cell was reported above.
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
				if c.Closed {
					if _, _, err := service.CloseImportedMatter(ctx, p, matter.ID, c.ClosedDate); err != nil {
						return err
					}
				}
				// The source's explicitly stated closure state freezes with
				// the mapping: a verified TRUE or FALSE cell freezes that
				// state, and an omitted or rejected cell freezes nothing
				// (NULL). The verified Closed Date freezes beside it.
				var closedState *bool
				if c.ClosedStated {
					state := c.Closed
					closedState = &state
				}
				if _, err := db.ExecContext(ctx, `INSERT INTO core.mycase_matter_mapping (dataset_id, case_id, matter_id, source_title, source_practice_area, source_opened_on, source_closed, source_closed_on)
					VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`, dataset, c.ID, matter.ID, c.Title, c.PracticeArea, c.OpenDate, closedState, c.ClosedDate); err != nil {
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
				continue
			}
			var conflictReason string
			if closedReason != "" {
				if c.ClosedRejected != "" {
					conflictReason = closedReason
				} else {
					// A date warning does not change a matched matter or prevent filing.
					result.Issues = append(result.Issues, dashboard.MyCaseIssue{CaseID: c.ID, Reason: closedReason})
				}
			}
			if c.Closed && conflictReason == "" {
				view, err := service.GetMatter(ctx, p, linkedMatters[c.ID])
				if err != nil {
					return err
				}
				if view.Matter.Status != practice.StatusClosed {
					conflictReason = "The MyCase case is closed but the linked Togavsu matter is open. Review the linked matter before importing its documents."
				}
			}
			if conflictReason == "" && myCaseFactsDiffer(c, linked) {
				conflictReason = "The case details differ from the linked matter. Check the dataset and case ID before importing its documents."
			}
			if conflictReason != "" {
				// The conflict persists for this exact dataset and case: later
				// uploads keep skipping the case until a matching source row
				// confirms it. The differing row's facts are never adopted.
				if !unresolved[c.ID] {
					// The UPDATE is plain and the flag was read in this
					// transaction's own scan above, so the audit row records a
					// transition this transaction actually made. A conditional
					// UPDATE that could match zero rows would commit an audit
					// row for a transition that never happened, and the
					// dataset lock excludes another import from writing the
					// flag between the scan and this statement. The audit row
					// joins this transaction, so the flag and its history
					// commit or roll back together.
					if _, err := db.ExecContext(ctx, `UPDATE core.mycase_matter_mapping
						SET case_conflict = TRUE WHERE dataset_id = $1 AND case_id = $2`, dataset, c.ID); err != nil {
						return err
					}
					if _, err := app.Audit.Record(ctx, p, audit.Change{
						Entity: "mycase_matter_mapping", EntityID: linkedMatters[c.ID], Field: "case_conflict",
						Old: "false", New: "true",
						Reason: conflictReason,
					}); err != nil {
						return err
					}
					unresolved[c.ID] = true
					delete(mappings, c.ID)
				}
				result.Issues = append(result.Issues, dashboard.MyCaseIssue{CaseID: c.ID, Reason: conflictReason})
				continue
			}
			if unresolved[c.ID] {
				if (linked.Title != "" && c.Title != linked.Title) ||
					(linked.PracticeArea != "" && c.PracticeArea != linked.PracticeArea) ||
					(linked.OpenDate != "" && c.OpenDate != linked.OpenDate) ||
					(linked.ClosedStated && !c.ClosedStated) ||
					(linked.ClosedDate != "" && c.ClosedDate != linked.ClosedDate) {
					continue
				}
				// A matching source row confirms the case and clears the
				// persisted conflict. The frozen facts stay as they are. The
				// plain UPDATE and this transaction's scan make the audit row
				// record the clear the transaction actually made, in the same
				// transaction as the flag.
				if _, err := db.ExecContext(ctx, `UPDATE core.mycase_matter_mapping
					SET case_conflict = FALSE WHERE dataset_id = $1 AND case_id = $2`, dataset, c.ID); err != nil {
					return err
				}
				if _, err := app.Audit.Record(ctx, p, audit.Change{
					Entity: "mycase_matter_mapping", EntityID: linkedMatters[c.ID], Field: "case_conflict",
					Old: "true", New: "false",
					Reason: "MyCase import: a case row for " + c.ID + " in dataset " + dataset + " matches the linked matter's source facts",
				}); err != nil {
					return err
				}
				delete(unresolved, c.ID)
			}
			mappings[c.ID] = linkedMatters[c.ID]
			result.MattersReused++
		}
		return nil
	})
	return mappings, unresolved, err
}

// myCaseBetweenPhases, when a test sets it, runs after the matter transaction
// commits and before documents are filed, while the dataset's advisory lock is
// still held. Production leaves it nil.
var myCaseBetweenPhases func(ctx context.Context, dataset string)

// lockMyCaseDataset takes a session advisory lock on one dataset's MyCase
// import on a connection held for the whole import, spanning the matter
// transaction and the document-filing loop. A concurrent upload of the same
// dataset waits for the lock before its own matter phase begins, so a
// conflict another upload persists can never land between one import's two
// phases.
//
// The deadlock discipline follows keyedPublish: the wait for the lock happens
// before any transaction begins, and no transaction ever waits on this lock,
// so a lock wait and another session's transactions cannot form a cycle. The
// connection runs no other statement while it holds the lock; the import's
// transactions and queries take their own short-lived pool connections, and
// the production pool is uncapped. A lock that cannot be released leaves with
// its connection: closing it ends the session and releases the lock.
func (app *App) lockMyCaseDataset(ctx context.Context, dataset string) (func(), error) {
	conn, err := app.Pool.Conn(ctx)
	if err != nil {
		return nil, err
	}
	lock := "togavsu.mycase_import/" + dataset
	if _, err := conn.ExecContext(ctx, `SELECT pg_advisory_lock(hashtextextended($1::text, 0))`, lock); err != nil {
		_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		_ = conn.Close()
		return nil, err
	}
	return func() {
		if _, err := conn.ExecContext(ctx, `SELECT pg_advisory_unlock(hashtextextended($1::text, 0))`, lock); err != nil {
			// A lock that can't be released leaves with its connection.
			_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		}
		_ = conn.Close()
	}, nil
}

// myCaseConflictRefresh re-reads the persisted conflict flag for a dataset
// after the matter transaction and before documents are filed. A case whose
// flag reads TRUE drops out of the mappings and joins the unresolved set, so
// its documents skip with the unresolved reason like any other conflicted
// case. The dataset lock is held across both phases, so today no writer can
// change the flag between the two reads; the re-read keeps the filing
// decision honest against any writer outside the import path.
func (app *App) myCaseConflictRefresh(ctx context.Context, dataset string, mappings map[string]domain.ID, unresolved map[string]bool) error {
	if len(mappings) == 0 {
		return nil
	}
	rows, err := app.Pool.QueryContext(ctx, `SELECT case_id, case_conflict
		FROM core.mycase_matter_mapping WHERE dataset_id = $1`, dataset)
	if err != nil {
		return err
	}
	for rows.Next() {
		var caseID string
		var conflict bool
		if err := rows.Scan(&caseID, &conflict); err != nil {
			_ = rows.Close()
			return err
		}
		if conflict {
			if _, ok := mappings[caseID]; ok {
				delete(mappings, caseID)
				unresolved[caseID] = true
			}
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	return rows.Close()
}

// myCaseClosedReason reports a lifecycle the import cannot represent safely.
func myCaseClosedReason(c portablemycase.CaseRow) string {
	switch {
	case c.ClosedRejected != "":
		return myCaseClosedFlagReason
	case c.ClosedDateRejected != "":
		return myCaseClosedDateReason
	case c.Closed && c.ClosedDate == "":
		return myCaseClosedCaseReason
	case !c.Closed && c.ClosedDate != "":
		return myCaseClosedDateConflictReason
	}
	return ""
}

// myCaseFactsDiffer reports whether a bundle case row states a fact that
// contradicts the mapping's frozen source fact. A fact only conflicts when
// the bundle supplies one and the mapping froze one; an empty side is not a
// comparison.
func myCaseFactsDiffer(c, linked portablemycase.CaseRow) bool {
	return (c.Title != "" && linked.Title != "" && c.Title != linked.Title) ||
		(c.PracticeArea != "" && linked.PracticeArea != "" && c.PracticeArea != linked.PracticeArea) ||
		(c.OpenDate != "" && linked.OpenDate != "" && c.OpenDate != linked.OpenDate) ||
		myCaseClosureFactsDiffer(c, linked)
}

// myCaseClosureFactsDiffer reports whether a bundle case row states a
// lifecycle that contradicts the mapping's frozen closure state or date.
// The frozen state is three-valued: NULL (a mapping created before the
// closure freeze, a carry-over row that does not carry the column, or a
// source row that stated no verified lifecycle) states nothing and is not
// compared. An explicitly supplied FALSE cell freezes FALSE like TRUE, so a
// later row stating the opposite lifecycle differs. A row that omits the
// cell states nothing and is not a comparison, the same rule the other
// source facts follow. Confirming a persisted conflict requires that the row state every frozen fact.
func myCaseClosureFactsDiffer(c, linked portablemycase.CaseRow) bool {
	if linked.ClosedStated && c.ClosedStated && c.Closed != linked.Closed {
		return true
	}
	return linked.ClosedDate != "" && c.ClosedDate != "" && linked.ClosedDate != c.ClosedDate
}

// myCaseClosedHistoryReason reports a closed row the import cannot turn
// into a closed historical matter: the matter input would stand the import
// date in for a missing Open Date, or the source's close would run before
// its opening. The practice service enforces the same invariant at its own
// entry point; this keeps the import from ever asking it to.
func myCaseClosedHistoryReason(c portablemycase.CaseRow) string {
	if !c.Closed {
		return ""
	}
	if c.OpenDate == "" {
		return myCaseClosedOpenDateReason
	}
	if c.ClosedDate != "" && c.ClosedDate < c.OpenDate {
		return myCaseClosedBeforeOpenReason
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

const (
	// myCaseOpenDateReason reports a nonempty Open Date cell the bundle
	// reader could not verify as the YYYY-MM-DD date the matter input
	// accepts. The import never stands the import date in for the cell.
	myCaseOpenDateReason = "The case's Open Date is not a YYYY-MM-DD date, so the import did not use it. If the case is new, no matter was created from this row. Correct the date in cases.csv and import the case again."
	// myCaseUnresolvedReason accounts for the skipped documents of a case
	// whose mapping carries the persisted conflict flag.
	myCaseUnresolvedReason = "This case stays unresolved because its details differ from the linked matter. A case row matching the matter's source facts confirms it and files its documents."
	// myCaseClosedFlagReason reports a nonempty Case Closed cell the bundle
	// reader could not verify as TRUE or FALSE. The import never guesses a
	// case's lifecycle from it.
	myCaseClosedFlagReason = "The case's Case Closed cell is not TRUE or FALSE, so the import did not read the case's lifecycle. If the case is new, no matter was created from this row. Correct the cell in cases.csv and import the case again."
	// myCaseClosedCaseReason reports a case the export states is closed. The
	// import creates no matter for it: the practice service closes a matter
	// with its own close record and the close date it stamps at the close, so
	// the source's Closed Date has nowhere to go.
	myCaseClosedCaseReason = "The case is closed in the MyCase export but has no closing date. Supply the source Closed Date to import the case and its documents."
	// myCaseClosedDateReason reports a nonempty Closed Date cell the bundle
	// reader could not verify as the YYYY-MM-DD date the import accepts. The
	// import never stands another date in for the cell.
	myCaseClosedDateReason = "The case's Closed Date is not a YYYY-MM-DD date, so the import did not use it. If the case is new, no matter was created from this row. Correct the date in cases.csv and import the case again."
	// myCaseClosedDateConflictReason reports a row whose Closed Date cell
	// states a closed date while Case Closed does not say TRUE. The import
	// never picks a side of a contradictory lifecycle row.
	myCaseClosedDateConflictReason = "The case row states a Closed Date while its Case Closed cell does not say TRUE, so the import did not read the case's lifecycle. If the case is new, no matter was created from this row. Correct the row in cases.csv and import the case again."
	// myCaseClosedOpenDateReason reports a case the export states is closed
	// but carries no Open Date. The import never opens a closed historical
	// matter on the import date: the matter input's own default would stand
	// an invented date in for the source's, and the source's close may run
	// before it.
	myCaseClosedOpenDateReason = "The case is closed in the MyCase export but has no Open Date. The import never opens a closed historical matter on the import date. Supply the source Open Date to import the case and its documents."
	// myCaseClosedBeforeOpenReason reports a closed case whose Closed Date
	// precedes its Open Date. The import never records a close before the
	// opening: the matter's timeline must run forward.
	myCaseClosedBeforeOpenReason = "The case is closed in the MyCase export on a date before its Open Date, so the import did not create the matter. Correct the row in cases.csv and import the case again."
)
