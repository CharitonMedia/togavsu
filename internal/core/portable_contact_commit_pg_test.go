package core

import (
	"bytes"
	"context"
	"errors"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/dashboard"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/portableapproval"
	"github.com/CharitonMedia/togavsu/internal/portableimport"
	"github.com/CharitonMedia/togavsu/internal/practice"
)

const commitContactName = "Synthetic Commit Person"
const commitContactID = "cnt-commit-1"

func TestRequiredContactFieldsStillRecoverPublishedApprovalAudit(t *testing.T) {
	f := newFin(t, func(c *Config) { c.NoBackground = true })
	ctx := context.Background()
	actor := roundTripAdmin(f.adminID)
	job := stageCommitArchive(t, f.admin)
	confirmCommitEvidence(t, f.admin, job)
	path := dashboard.PortableReviewPath + "/" + job
	page := f.admin.must(http.StatusOK, "GET", path, nil)
	super := f.superuser()
	exec := func(query string) {
		t.Helper()
		if _, err := super.ExecContext(ctx, query); err != nil {
			t.Fatal(err)
		}
	}
	exec(`CREATE FUNCTION core.test_refuse_contact_approval() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION 'interrupted contact approval outcome'; END $$`)
	exec(`CREATE TRIGGER test_refuse_contact_approval BEFORE INSERT ON core.audit_log FOR EACH ROW
		WHEN (NEW.entity = 'portable_contact_approval' AND NEW.field = 'approval_published')
		EXECUTE FUNCTION core.test_refuse_contact_approval()`)
	f.admin.do("POST", path+"/contacts", url.Values{
		"csrf": {f.admin.csrf}, "revision": {hiddenInput(t, page.body, "revision")}, "selection": {"all"}, "intent": {"approve"},
	}, "X-CSRF-Token", "")
	exec(`DROP TRIGGER test_refuse_contact_approval ON core.audit_log`)
	repo := f.app.PortableStaging()
	scope := portableimport.Scope{Owner: repo.InstallationID(), Job: job}
	sealed, found, err := repo.ContactApproval(ctx, scope)
	if err != nil || !found || sealed.OutcomeAuditID == "" {
		t.Fatalf("fixture did not retain a published approval seal: %v", err)
	}
	const outcomes = `SELECT count(*) FROM audit_log WHERE entity = 'portable_contact_approval' AND field = 'approval_published'`
	if f.count(outcomes) != 0 {
		t.Fatal("fixture recorded the outcome before recovery")
	}
	if _, err := f.app.Practice.CreateField(ctx, actor, practice.FieldDef{
		RecordType: practice.RecordContact, Key: "required_after_approval", Label: "Required after approval", FieldType: practice.FieldText, Required: true,
	}); err != nil {
		t.Fatal(err)
	}
	blocked := f.admin.must(http.StatusOK, "GET", path, nil)
	if !strings.Contains(blocked.body, dashboard.PortableApprovalRequiredCustomFields) || strings.Contains(blocked.body, `id="commit-approved-contacts"`) {
		t.Fatal("review did not preserve the required-field block")
	}
	if _, err := f.app.Audit.Get(ctx, domain.ID(sealed.OutcomeAuditID)); err != nil {
		t.Fatalf("review did not recover the published outcome: %v", err)
	}
}

func TestSupersededPendingSourceConfirmationCanRefresh(t *testing.T) {
	f := newFin(t, func(c *Config) { c.NoBackground = true })
	ctx := context.Background()
	job := stageCommitArchive(t, f.admin)
	intake := sourceIntakeForm()
	intake.Set("csrf", f.admin.csrf)
	post := func(path string, form url.Values) resp {
		return f.admin.do("POST", path, form, "X-CSRF-Token", "")
	}
	requireNotice := func(rec resp, notice string) {
		t.Helper()
		if rec.code != http.StatusSeeOther || !strings.Contains(rec.loc, url.QueryEscape(notice)) {
			t.Fatalf("want %q, got %d %s", notice, rec.code, rec.loc)
		}
	}
	old := sourceRevisionForm(f.admin.csrf, reviewRevision)
	requireNotice(post(sourcePath(job), intake), "Independent evidence saved.")
	requireNotice(post(reviewPath(job), old), "Evidence review recorded.")
	interrupted := errors.New("interrupted source confirmation")
	portableimport.SetRecoveryBarriers(func() error { return interrupted }, nil)
	t.Cleanup(func() { portableimport.SetRecoveryBarriers(nil, nil) })
	post(confirmPath(job), old)
	portableimport.SetRecoveryBarriers(nil, nil)
	if got := f.count(`SELECT count(*) FROM audit_log WHERE entity = 'portable_import_binding' AND field = 'source_association_intent'`); got != 1 {
		t.Fatalf("interrupted confirmation recorded %d intents", got)
	}
	evidence := portableimport.Evidence{
		FirmID: f.app.PortableStaging().InstallationID(), Reference: reviewEvidenceRef, Revision: reviewRevisionNext,
		Namespace: reviewNamespace, SourceSystem: reviewSystem, DatasetID: reviewDataset, Payload: []byte(reviewNewerEvidence),
	}
	if err := f.app.PortableSource().RegisterEvidence(ctx, roundTripAdmin(f.adminID), evidence); err != nil {
		t.Fatal(err)
	}
	retainedVolume := t.TempDir()
	if err := os.CopyFS(retainedVolume, os.DirFS(filepath.Join(f.cfg.DataDir, portableImportDir))); err != nil {
		t.Fatal(err)
	}
	requireNotice(post(confirmPath(job), old), dashboard.PortableSourceStale)
	if got := f.count(`SELECT count(*) FROM audit_log WHERE entity = 'portable_import_binding' AND field = 'source_association_abandoned'`); got != 1 {
		t.Fatalf("stale confirmation recorded %d abandonment outcomes", got)
	}
	if _, err := f.app.Pool.ExecContext(ctx, `INSERT INTO portable_recovered_audit (audit_id)
		SELECT id FROM audit_log WHERE entity = 'portable_import_binding' AND field = 'source_association_abandoned'`); err != nil {
		t.Fatal(err)
	}
	retainedRepo, err := portableimport.OpenRepositoryWithInstallationID(retainedVolume, f.cfg.Key, evidence.FirmID)
	if err != nil {
		t.Fatal(err)
	}
	restoredReview, err := openPortableReviewNamespace(f.app, f.app.Store, retainedRepo, nil)
	if err != nil {
		t.Fatal(err)
	}
	f.app.portableRuntime.Store(restoredReview.app)
	requireNotice(post(confirmPath(job), old), dashboard.PortableSourceStale)
	if got := f.count(`SELECT count(*) FROM audit_log JOIN portable_recovered_audit ON id = audit_id
		WHERE entity = 'portable_import_binding' AND field = 'source_association_abandoned'`); got != 1 {
		t.Fatalf("restored confirmation retained %d historical abandonment outcomes", got)
	}
	next := sourceRevisionForm(f.admin.csrf, reviewRevisionNext)
	next.Set("evidence_payload", reviewNewerEvidence)
	requireNotice(post(sourcePath(job), next), "Independent evidence saved.")
	requireNotice(post(reviewPath(job), next), "Evidence review recorded.")
	requireNotice(post(confirmPath(job), next), "Source evidence confirmed.")
	// A restored legacy backup can also contain an unresolved operation from
	// another installation. The published operation must not hide its namespace.
	other, err := portableimport.NewInstallationID()
	if err != nil {
		t.Fatal(err)
	}
	otherJob := stageCommitArchive(t, f.admin)
	if _, err := f.app.Audit.Record(ctx, roundTripAdmin(f.adminID), audit.Change{
		Entity: "portable_import_binding", EntityID: domain.ID(otherJob), Field: "source_association_intent",
		New: "outcome=intent operation=legacy-interrupted firm=" + other + " job=" + otherJob + " profile=" + reviewProfileID,
	}); err != nil {
		t.Fatal(err)
	}
	cancelledInstall, err := portableimport.NewInstallationID()
	if err != nil {
		t.Fatal(err)
	}
	cancelledJob := stageCommitArchive(t, f.admin)
	if _, err := f.app.Audit.Record(ctx, roundTripAdmin(f.adminID), audit.Change{
		Entity: "portable_import_binding", EntityID: domain.ID(cancelledJob), Field: "source_association_intent",
		New: "outcome=intent operation=legacy-cancelled firm=" + cancelledInstall + " job=" + cancelledJob + " profile=" + reviewProfileID,
	}); err != nil {
		t.Fatal(err)
	}
	requireNotice(post(dashboard.PortableReviewPath+"/"+cancelledJob+"/cancel", url.Values{"csrf": {f.admin.csrf}}), "Review cancelled.")
	if _, err := f.app.Pool.ExecContext(ctx, `DELETE FROM portable_installation_identity`); err != nil {
		t.Fatal(err)
	}
	reopened, err := openDatabasePortableStaging(ctx, f.app.Pool, t.TempDir(), f.cfg.Key)
	if err != nil || reopened.InstallationID() != evidence.FirmID {
		t.Fatalf("database-only restore did not recover the published installation: %v", err)
	}
	var retained bool
	if err := f.app.Pool.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM portable_installation_alias WHERE installation_id = $1)`, other).Scan(&retained); err != nil || !retained {
		t.Fatalf("database-only restore lost the unresolved installation: %v", err)
	}
}

// TestPortableContactCommitProductionPost drives the review screen through the
// running core: the session cookie, the form csrf field, and the production
// POST routes. Approval stores a seal and writes no contact. Commit is a
// separate action that uses that seal. A repeated commit writes nothing more.
// A missing approval, a stale revision, and an unauthorized caller write nothing.
func TestPortableContactCommitProductionPost(t *testing.T) {
	f := newFin(t, func(c *Config) { c.NoBackground = true })
	otherAdmin, _ := enrollUser(t, f.app, f.srv.URL, f.admin, "Other Admin", "other-admin@firm.example", domain.RoleAdmin)
	contacts := func() int { return f.count(`SELECT count(*) FROM contacts`) }
	provenance := func() int { return f.count(`SELECT count(*) FROM portable_contact_provenance`) }
	matters := func() int { return f.count(`SELECT count(*) FROM matters`) }
	users := func() int { return f.count(`SELECT count(*) FROM users`) }
	beforeContacts, beforeProvenance, beforeMatters, beforeUsers := contacts(), provenance(), matters(), users()
	unchanged := func() {
		t.Helper()
		if contacts() != beforeContacts || provenance() != beforeProvenance || matters() != beforeMatters || users() != beforeUsers {
			t.Fatalf("writes changed contacts=%d provenance=%d matters=%d users=%d", contacts(), provenance(), matters(), users())
		}
	}

	job := stageCommitArchive(t, f.admin)
	confirmCommitEvidence(t, f.admin, job)
	page := f.admin.must(http.StatusOK, "GET", dashboard.PortableReviewPath+"/"+job, nil)
	if strings.Contains(page.body, `id="commit-approved-contacts"`) {
		t.Fatal("commit action was offered before a contact approval was stored")
	}
	ctx := context.Background()
	actor := roundTripAdmin(f.adminID)
	def, err := f.app.Practice.CreateField(ctx, actor, practice.FieldDef{
		RecordType: practice.RecordContact, Key: "required_intake_code", Label: "Intake code", FieldType: practice.FieldText, Required: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	blocked := f.admin.must(http.StatusOK, "GET", dashboard.PortableReviewPath+"/"+job, nil)
	if !strings.Contains(blocked.body, dashboard.PortableApprovalRequiredCustomFields) || strings.Contains(blocked.body, `id="approve-all-contacts"`) {
		t.Fatal("review offered contact approval without the required destination field")
	}
	review := &portableReviewAdmin{app: f.app}
	scope, ok := review.ownedScope(ctx, actor, job)
	if !ok {
		t.Fatal("opening the staged upload failed")
	}
	selection, err := review.approvalSelection(ctx, actor, scope)
	if err != nil {
		t.Fatal(err)
	}
	selection.SourceIDs = []string{commitContactID}
	selection.Revision = hiddenInput(t, page.body, "revision")
	if _, err := f.app.PortableApproval().Approve(ctx, actor, selection); !errors.Is(err, portableapproval.ErrRequiredCustomFields) {
		t.Fatalf("direct approval without the required destination field: %v", err)
	}
	pending, finish := f.app.Store.Begin(ctx)
	_, retireErr := f.app.Practice.RetireField(pending, actor, def.ID)
	if retireErr != nil {
		_ = finish(retireErr)
		t.Fatal(retireErr)
	}
	_, approvalErr := f.app.PortableApproval().Approve(ctx, actor, selection)
	_ = finish(errors.New("roll back required field retirement"))
	if !errors.Is(approvalErr, portableapproval.ErrRequiredCustomFields) {
		t.Fatalf("approval during an uncommitted field retirement: %v", approvalErr)
	}
	if _, err := f.app.Practice.RetireField(ctx, actor, def.ID); err != nil {
		t.Fatal(err)
	}
	selection.Revision, err = f.app.PortableApproval().Revision(ctx, actor, selection)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { portableimport.SetContactApprovalBarrier(nil) })
	portableimport.SetContactApprovalBarrier(func() error {
		var createErr error
		def, createErr = f.app.Practice.CreateField(ctx, actor, practice.FieldDef{
			RecordType: practice.RecordContact, Key: "new_required_code", Label: "New intake code", FieldType: practice.FieldText, Required: true,
		})
		return createErr
	})
	_, err = f.app.PortableApproval().Approve(ctx, actor, selection)
	portableimport.SetContactApprovalBarrier(nil)
	if !errors.Is(err, portableapproval.ErrRequiredCustomFields) {
		t.Fatalf("approval with a field required during publication: %v", err)
	}
	if _, published, err := f.app.PortableStaging().ContactApproval(ctx, scope); err != nil || published {
		t.Fatalf("approval published after the destination changed: %t, %v", published, err)
	}
	if _, err := f.app.Practice.RetireField(ctx, actor, def.ID); err != nil {
		t.Fatal(err)
	}
	page = f.admin.must(http.StatusOK, "GET", dashboard.PortableReviewPath+"/"+job, nil)
	revision := approveAllContacts(t, f.admin, job, page.body)
	unchanged()

	commitPath := dashboard.PortableReviewPath + "/" + job + "/contacts/commit"
	stored := f.admin.must(http.StatusOK, "GET", dashboard.PortableReviewPath+"/"+job, nil)
	formRevision := commitFormRevision(t, stored.body)
	if formRevision != revision {
		t.Fatalf("commit form revision %s stored %s", formRevision, revision)
	}
	if strings.Contains(commitFormHTML(t, stored.body), "source_id") || strings.Contains(commitFormHTML(t, stored.body), "pick") {
		t.Fatal("commit form carried a client selection")
	}

	stale := commitFields(f.admin.csrf, strings.Repeat("ab", 32))
	refused := f.admin.do("POST", commitPath, stale, "X-CSRF-Token", "")
	if refused.code != http.StatusSeeOther || !strings.Contains(refused.loc, url.QueryEscape("The stored contact approval is no longer current.")) {
		t.Fatalf("stale commit: %d %s", refused.code, refused.loc)
	}
	if strings.Contains(refused.loc, "SQLSTATE") || strings.Contains(refused.loc, "pq:") {
		t.Fatalf("stale commit exposed storage: %s", refused.loc)
	}
	unchanged()

	otherJob := stageCommitArchive(t, f.admin)
	confirmCommitEvidence(t, f.admin, otherJob)
	missing := f.admin.do("POST", dashboard.PortableReviewPath+"/"+otherJob+"/contacts/commit", commitFields(f.admin.csrf, strings.Repeat("cd", 32)), "X-CSRF-Token", "")
	if missing.code != http.StatusSeeOther || !strings.Contains(missing.loc, url.QueryEscape("No stored contact approval can be committed.")) {
		t.Fatalf("missing approval: %d %s", missing.code, missing.loc)
	}
	unchanged()

	staffPost := f.staff.do("POST", commitPath, commitFields(f.staff.csrf, revision), "X-CSRF-Token", "")
	if staffPost.code != http.StatusSeeOther || !strings.Contains(staffPost.loc, url.QueryEscape(domain.ReasonRole)) {
		t.Fatalf("staff commit: %d %s", staffPost.code, staffPost.loc)
	}
	unchanged()

	otherPost := otherAdmin.do("POST", commitPath, commitFields(otherAdmin.csrf, revision), "X-CSRF-Token", "")
	if otherPost.code != http.StatusSeeOther || !strings.Contains(otherPost.loc, url.QueryEscape(dashboard.PortableReviewUnavailable)) {
		t.Fatalf("other administrator: %d %s", otherPost.code, otherPost.loc)
	}
	unchanged()

	signedOut := newClient(t, f.srv.URL)
	anonymous := signedOut.do("POST", commitPath, commitFields("not-a-session-token", revision), "X-CSRF-Token", "")
	if anonymous.code != http.StatusSeeOther || !strings.Contains(anonymous.loc, "/login") {
		t.Fatalf("signed out: %d %s", anonymous.code, anonymous.loc)
	}
	unchanged()

	bad := f.admin.do("POST", commitPath, commitFields("wrong-token", revision), "X-CSRF-Token", "")
	if bad.code != http.StatusForbidden || strings.Contains(bad.body, "SQLSTATE") || strings.Contains(bad.body, commitContactName) {
		t.Fatalf("bad csrf: %d %s", bad.code, bad.body)
	}
	unchanged()

	first := f.admin.do("POST", commitPath, commitFields(f.admin.csrf, revision), "X-CSRF-Token", "")
	if first.code != http.StatusSeeOther || !strings.Contains(first.loc, url.QueryEscape("Approved new contacts were committed.")) {
		t.Fatalf("commit: %d %s %s", first.code, first.loc, first.body)
	}
	if strings.Contains(first.loc, commitContactName) || strings.Contains(first.loc, "SQLSTATE") || strings.Contains(first.loc, "pq:") {
		t.Fatalf("commit notice: %s", first.loc)
	}
	if contacts() != beforeContacts+1 || provenance() != beforeProvenance+1 || matters() != beforeMatters || users() != beforeUsers {
		t.Fatalf("after commit contacts=%d provenance=%d matters=%d users=%d", contacts(), provenance(), matters(), users())
	}
	var storedName string
	if err := f.app.Pool.QueryRow(`SELECT full_name FROM contacts`).Scan(&storedName); err != nil {
		t.Fatal(err)
	}
	if storedName != commitContactName {
		t.Fatalf("stored contact %q", storedName)
	}

	again := f.admin.do("POST", commitPath, commitFields(f.admin.csrf, revision), "X-CSRF-Token", "")
	if again.code != http.StatusSeeOther || !strings.Contains(again.loc, url.QueryEscape("Those approved contacts were already committed.")) {
		t.Fatalf("retry: %d %s", again.code, again.loc)
	}
	if contacts() != beforeContacts+1 || provenance() != beforeProvenance+1 || matters() != beforeMatters || users() != beforeUsers {
		t.Fatalf("retry wrote contacts=%d provenance=%d matters=%d users=%d", contacts(), provenance(), matters(), users())
	}
}

func stageCommitArchive(t *testing.T, admin *client) string {
	t.Helper()
	body, contentType := commitArchiveBody(t, admin.csrf)
	rec := admin.raw("POST", dashboard.PortableReviewPath, body, "Content-Type", contentType, "X-CSRF-Token", "")
	if rec.code != http.StatusSeeOther {
		t.Fatalf("stage %d %s %s", rec.code, rec.loc, rec.body)
	}
	job := strings.Trim(strings.TrimPrefix(strings.Split(rec.loc, "?")[0], dashboard.PortableReviewPath), "/")
	if !validReviewJob(job) {
		t.Fatalf("job %q", job)
	}
	return job
}

func confirmCommitEvidence(t *testing.T, admin *client, job string) {
	t.Helper()
	confirmCommitEvidenceWithIntake(t, admin, job, sourceIntakeForm())
}

func confirmCommitEvidenceWithIntake(t *testing.T, admin *client, job string, intake url.Values) {
	t.Helper()
	intake.Set("csrf", admin.csrf)
	steps := []struct {
		path, notice string
		form         url.Values
	}{
		{sourcePath(job), "Independent evidence saved.", intake},
		{reviewPath(job), "Evidence review recorded.", sourceRevisionForm(admin.csrf, reviewRevision)},
		{confirmPath(job), "Source evidence confirmed.", sourceRevisionForm(admin.csrf, reviewRevision)},
	}
	for _, step := range steps {
		rec := admin.do("POST", step.path, step.form, "X-CSRF-Token", "")
		if rec.code != http.StatusSeeOther || !strings.Contains(rec.loc, url.QueryEscape(step.notice)) {
			t.Fatalf("%s: %d %s %s", step.path, rec.code, rec.loc, rec.body)
		}
	}
}

func approveAllContacts(t *testing.T, admin *client, job, body string) string {
	t.Helper()
	const marker = `<form id="approve-all-contacts"`
	i := strings.Index(body, marker)
	if i < 0 {
		t.Fatal("approve-all form missing")
	}
	form := body[i:]
	if j := strings.Index(form, "</form>"); j >= 0 {
		form = form[:j]
	}
	revision := hiddenInput(t, form, "revision")
	posted := url.Values{
		"csrf": {admin.csrf}, "revision": {revision}, "selection": {"all"}, "intent": {"approve"},
	}
	rec := admin.do("POST", dashboard.PortableReviewPath+"/"+job+"/contacts", posted, "X-CSRF-Token", "")
	if rec.code != http.StatusSeeOther || !strings.Contains(rec.loc, url.QueryEscape(dashboard.PortableApprovalStoredNotice)) {
		t.Fatalf("approve %d %s %s", rec.code, rec.loc, rec.body)
	}
	return revision
}

func commitFormHTML(t *testing.T, body string) string {
	t.Helper()
	const marker = `<form id="commit-approved-contacts"`
	i := strings.Index(body, marker)
	if i < 0 {
		t.Fatal("commit form missing")
	}
	form := body[i:]
	if j := strings.Index(form, "</form>"); j >= 0 {
		form = form[:j]
	}
	return form
}

func commitFormRevision(t *testing.T, body string) string {
	t.Helper()
	return hiddenInput(t, commitFormHTML(t, body), "revision")
}

func commitFields(csrf, revision string) url.Values {
	return url.Values{"csrf": {csrf}, "intent": {"commit"}, "revision": {revision}}
}

func commitArchiveBody(t *testing.T, csrf string) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)
	if err := writer.WriteField("csrf", csrf); err != nil {
		t.Fatal(err)
	}
	part, err := writer.CreateFormFile("archive", "synthetic.zip")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(commitArchive(t)); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes(), writer.FormDataContentType()
}

func commitArchive(t *testing.T) []byte {
	t.Helper()
	return approvalZip(t, []string{
		`{"id":"` + commitContactID + `","kind":"person","full_name":"` + commitContactName + `","archived":false,"created_by":"","created_module_id":"","created_workflow_id":"","custom_fields":[]}`,
	})
}
