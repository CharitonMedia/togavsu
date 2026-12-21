package portablecommit

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/db"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/portableapproval"
	"github.com/CharitonMedia/togavsu/internal/portabledata"
	"github.com/CharitonMedia/togavsu/internal/portableexport"
	"github.com/CharitonMedia/togavsu/internal/portableimport"
	"github.com/CharitonMedia/togavsu/internal/portablesource"
	"github.com/CharitonMedia/togavsu/internal/practice"
	"github.com/CharitonMedia/togavsu/internal/repository"
)

const (
	profileID   = "profile-1"
	namespaceOK = "synthetic.namespace"
	evidenceRef = "evidence-1"
	revCurrent  = "rev-2"
	revNext     = "rev-3"
	verifiedSys = "verified-system-9f3c2a7b"
	verifiedSet = "verified-dataset-9f3c2a7b"
	secretName  = "Synthetic Person"
	secretSSN   = "ssn-secret-9f3c2a7b"
	secretRaw   = "raw-evidence-secret-9f3c2a7b"
	sourceID    = "c-ready"
)

func TestCommitCanonicalExport(t *testing.T) {
	when := time.Date(2026, 1, 2, 15, 4, 5, 0, time.UTC)
	contact := portableexport.Contact{
		ID: sourceID, Kind: "person", FullName: secretName, GivenName: "Synthetic", FamilyName: "Person",
		CreatedAt: when, UpdatedAt: when,
		Emails: []portableexport.Email{{
			ID: "e1", Label: "work", Primary: true, Email: "synthetic@example.test", EffectiveFrom: "2026-01-02",
		}},
	}
	t.Run("empty metadata", func(t *testing.T) {
		raw := canonicalArchive(t, contact)
		line := archiveContactLine(t, raw)
		for _, want := range []string{`"created_by":""`, `"created_module_id":""`, `"created_workflow_id":""`, `"custom_fields":[]`} {
			if !strings.Contains(line, want) {
				t.Fatalf("canonical export dropped %s from %s", want, line)
			}
		}
		w := openWorld(t)
		w.addArchive(t, "job-1", raw)
		staged, err := w.repo.Projection(context.Background(), portableimport.Scope{Owner: w.install, Job: "job-1"}, "contacts", sourceID)
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{`"created_by":""`, `"created_module_id":""`, `"created_workflow_id":""`, `"custom_fields":[]`} {
			if !strings.Contains(string(staged), want) {
				t.Fatalf("staged projection dropped %s from %s", want, staged)
			}
		}
		sel := w.approve(t, sourceID)
		first, err := w.commit.Commit(context.Background(), w.admin, sel)
		if err != nil {
			t.Fatal(err)
		}
		if first.Repeated || len(first.Contacts) != 1 || first.Contacts[0].SourceID != sourceID {
			t.Fatalf("commit %+v", first)
		}
		var module, workflow, full, createdBy string
		if err := w.pool.QueryRowContext(context.Background(), `SELECT created_module_id, created_workflow_id, full_name, created_by FROM contacts WHERE id = $1`, string(first.Contacts[0].ContactID)).Scan(&module, &workflow, &full, &createdBy); err != nil {
			t.Fatal(err)
		}
		if module != "" || workflow != "" || full != secretName || createdBy != string(w.admin.UserID) {
			t.Fatalf("destination module=%q workflow=%q name=%q by=%q", module, workflow, full, createdBy)
		}
		emails, err := w.contacts.ListEmails(context.Background(), w.admin, first.Contacts[0].ContactID)
		if err != nil || len(emails) != 1 || emails[0].Email != "synthetic@example.test" {
			t.Fatalf("emails %+v %v", emails, err)
		}
	})
	t.Run("populated created_by", func(t *testing.T) {
		mapped := contact
		mapped.ID = "c-mapped"
		mapped.CreatedBy = "user-1"
		w := openWorld(t)
		w.addArchive(t, "job-1", canonicalArchive(t, mapped))
		_, err := w.approval.Revision(context.Background(), w.admin, portableapproval.Selection{
			FirmID: w.install, JobID: "job-1", ProfileID: profileID, EvidenceReference: evidenceRef, EvidenceRevision: revCurrent, SourceIDs: []string{"c-mapped"},
		})
		denial, ok := err.(portableapproval.Denial)
		if !ok || denial.Reason != portableapproval.ReasonUnmapped {
			t.Fatalf("populated created_by: %v", err)
		}
	})
	t.Run("populated custom field", func(t *testing.T) {
		fielded := contact
		fielded.ID = "c-field"
		fielded.CustomFields = []portableexport.CustomField{{DefinitionID: "field-1", Key: "note", Label: "Note", Type: "text", Value: "x"}}
		w := openWorld(t)
		w.addArchive(t, "job-1", canonicalArchive(t, fielded))
		_, err := w.approval.Revision(context.Background(), w.admin, portableapproval.Selection{
			FirmID: w.install, JobID: "job-1", ProfileID: profileID, EvidenceReference: evidenceRef, EvidenceRevision: revCurrent, SourceIDs: []string{"c-field"},
		})
		denial, ok := err.(portableapproval.Denial)
		if !ok || denial.Reason != portableapproval.ReasonUnmapped {
			t.Fatalf("populated custom field: %v", err)
		}
	})
}

func canonicalArchive(t *testing.T, contact portableexport.Contact) []byte {
	t.Helper()
	var buf bytes.Buffer
	err := portableexport.WriteContacts(context.Background(), &buf, portableexport.ContactsRequest{
		ExportID: "job-1", ApplicationVersion: "dev",
		CreatedAt: time.Date(2026, 12, 16, 15, 30, 0, 0, time.UTC),
		Source:    portableexport.SourceIdentity{System: verifiedSys, DatasetID: verifiedSet},
		Contacts:  []portableexport.Contact{contact},
	})
	if err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func archiveContactLine(t *testing.T, raw []byte) string {
	t.Helper()
	reader, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatal(err)
	}
	var file *zip.File
	for _, member := range reader.File {
		if member.Name == "data/contacts.jsonl" {
			file = member
			break
		}
	}
	if file == nil {
		t.Fatal("canonical archive has no contacts stream")
	}
	body, err := file.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer body.Close()
	line, err := io.ReadAll(body)
	if err != nil {
		t.Fatal(err)
	}
	return string(line)
}

func TestCommitKeepsAnomaliesAndImportsValidContacts(t *testing.T) {
	ctx := context.Background()
	w := openWorld(t)
	const invalid = `{"id":"bad-contact","kind":"person","full_name":" "}`
	raw := archive(t, "job-1", richLine(sourceID, secretName, ""), invalid)
	w.addArchive(t, "job-1", raw)
	sel := w.approve(t, sourceID)
	offer, err := w.approval.Offer(ctx, w.admin, sel)
	if err != nil || len(offer.Eligible) != 1 || offer.Eligible[0] != sourceID {
		t.Fatalf("expected only the valid contact to be eligible: %+v, %v", offer, err)
	}
	result, err := w.commit.Commit(ctx, w.admin, sel)
	if err != nil || len(result.Contacts) != 1 || result.Contacts[0].SourceID != sourceID {
		t.Fatalf("valid contact commit failed: %+v, %v", result, err)
	}
	preview, err := w.repo.Resume(ctx, portableimport.Scope{Owner: w.install, Job: "job-1"})
	if err != nil {
		t.Fatal(err)
	}
	for _, finding := range preview.Findings {
		if finding.Entity == "contacts" && finding.SourceID == "bad-contact" && finding.SourceRow == 2 {
			return
		}
	}
	t.Fatalf("the committed import did not retain the source location of the anomaly: %+v", preview.Findings)
}

func TestCommitApprovedContact(t *testing.T) {
	ctx := context.Background()
	line := strings.TrimSuffix(richLine(sourceID, secretName, secretSSN), "}") +
		`,"created_module_id":"","created_workflow_id":"","custom_fields":[]}`
	w := newWorld(t, line)
	existing, err := w.contacts.CreateContact(ctx, w.admin, practice.ContactInput{Kind: "person", FullName: secretName})
	if err != nil {
		t.Fatal(err)
	}
	sel := w.approve(t, sourceID)
	grant, err := w.approval.Revalidate(ctx, w.admin, sel)
	if err != nil || grant.CommitAllowed || grant.DomainWrites != 0 {
		t.Fatalf("grant %+v %v", grant, err)
	}
	first, err := w.commit.Commit(ctx, w.admin, sel)
	if err != nil {
		t.Fatal(err)
	}
	if first.Repeated || first.Revision != sel.Revision || len(first.Contacts) != 1 || first.Contacts[0].Repeated || first.Contacts[0].ContactID == existing.ID || first.Contacts[0].SourceID != sourceID {
		t.Fatalf("commit %+v", first)
	}
	if count(t, w.pool, `SELECT count(*) FROM contacts`) != 2 || count(t, w.pool, `SELECT count(*) FROM portable_contact_provenance`) != 1 {
		t.Fatal("contact or provenance count")
	}
	if count(t, w.pool, `SELECT count(*) FROM matters`) != 0 || count(t, w.pool, `SELECT count(*) FROM matter_parties`) != 0 || count(t, w.pool, `SELECT count(*) FROM users`) != 0 {
		t.Fatal("commit wrote a matter, party, or user")
	}
	assertNoNotifications(t, w.pool)
	var module, workflow, full, createdBy string
	if err := w.pool.QueryRowContext(ctx, `SELECT created_module_id, created_workflow_id, full_name, created_by FROM contacts WHERE id = $1`, string(first.Contacts[0].ContactID)).Scan(&module, &workflow, &full, &createdBy); err != nil {
		t.Fatal(err)
	}
	if module != "" || workflow != "" || full != secretName || createdBy != string(w.admin.UserID) {
		t.Fatalf("destination module=%q workflow=%q name=%q by=%q", module, workflow, full, createdBy)
	}
	opened, err := w.contacts.GetContact(ctx, w.admin, first.Contacts[0].ContactID)
	if err != nil || opened.SSNEINCiphertext != secretSSN {
		t.Fatalf("identifier %+v %v", opened.SSNEINCiphertext, err)
	}
	emails, err := w.contacts.ListEmails(ctx, w.admin, first.Contacts[0].ContactID)
	if err != nil || len(emails) != 1 || emails[0].Email != "synthetic@example.test" || !emails[0].Primary || emails[0].EffectiveFrom != "2026-01-02" || emails[0].EffectiveTo != "" {
		t.Fatalf("emails %+v %v", emails, err)
	}
	phones, err := w.contacts.ListPhones(ctx, w.admin, first.Contacts[0].ContactID)
	if err != nil || len(phones) != 1 || phones[0].PhoneE164 != "+16605550100" || !phones[0].Primary {
		t.Fatalf("phones %+v %v", phones, err)
	}
	tags, err := w.contacts.ListTags(ctx, w.admin, first.Contacts[0].ContactID)
	if err != nil || len(tags) != 1 || tags[0].Tag != "synthetic" {
		t.Fatalf("tags %+v %v", tags, err)
	}
	addresses, err := w.contacts.ListAddresses(ctx, w.admin, first.Contacts[0].ContactID)
	if err != nil || len(addresses) != 1 || addresses[0].Line1 != "1 Synthetic Way" || addresses[0].City != "Kirksville" {
		t.Fatalf("addresses %+v %v", addresses, err)
	}
	body := practiceBody(t, w.pool)
	if strings.Contains(body, secretSSN) || strings.Contains(body, sourceID) || strings.Contains(body, verifiedSet) {
		t.Fatal("practice rows kept a source secret")
	}
	assertProtectedAudit(t, w.pool, sel.Revision, 1)
	again, err := w.commit.Commit(ctx, w.admin, sel)
	if err != nil || !again.Repeated || again.Contacts[0].ContactID != first.Contacts[0].ContactID || !again.Contacts[0].Repeated {
		t.Fatalf("repeat %+v %v", again, err)
	}
	if count(t, w.pool, `SELECT count(*) FROM contacts`) != 2 || count(t, w.pool, `SELECT count(*) FROM portable_contact_provenance`) != 1 || count(t, w.pool, `SELECT count(*) FROM audit_log WHERE entity = $1`, auditEntity) != 1 {
		t.Fatal("repeat wrote a duplicate")
	}
	staff := w.admin
	staff.Roles = []domain.Role{domain.RoleStaff}
	if _, err := w.commit.Commit(ctx, staff, sel); !errors.Is(err, portableapproval.ErrUnavailable) {
		t.Fatalf("staff commit: %v", err)
	}
	if count(t, w.pool, `SELECT count(*) FROM contacts`) != 2 {
		t.Fatal("refused commit wrote a contact")
	}
}

func TestCommitConcurrentReplay(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t, richLine(sourceID, secretName, ""))
	sel := w.approve(t, sourceID)
	var wg sync.WaitGroup
	start := make(chan struct{})
	results := make([]Result, 2)
	errs := make([]error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			results[i], errs[i] = w.commit.Commit(ctx, w.admin, sel)
		}(i)
	}
	close(start)
	wg.Wait()
	for i := range errs {
		if errs[i] != nil {
			t.Fatalf("commit %d: %v", i, errs[i])
		}
	}
	if results[0].Contacts[0].ContactID == "" || results[0].Contacts[0].ContactID != results[1].Contacts[0].ContactID {
		t.Fatalf("results %+v %+v", results[0], results[1])
	}
	if count(t, w.pool, `SELECT count(*) FROM contacts`) != 1 || count(t, w.pool, `SELECT count(*) FROM portable_contact_provenance`) != 1 || count(t, w.pool, `SELECT count(*) FROM audit_log WHERE entity = $1`, auditEntity) != 1 {
		t.Fatal("concurrent commit duplicated a row")
	}
}

func TestReadersMissUncommittedImport(t *testing.T) {
	ctx := context.Background()
	for _, rollback := range []bool{false, true} {
		name := "commit"
		if rollback {
			name = "rollback"
		}
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, richLine(sourceID, secretName, ""))
			if _, err := w.contacts.CreateContact(ctx, w.admin, practice.ContactInput{Kind: "person", FullName: "Already There"}); err != nil {
				t.Fatal(err)
			}
			sel := w.approve(t, sourceID)
			release := make(chan struct{})
			saw := make(chan struct{})
			setVisibleBarrier(func() error {
				close(saw)
				<-release
				if rollback {
					return errors.New("rollback import")
				}
				return nil
			})
			t.Cleanup(func() { setVisibleBarrier(nil) })
			done := make(chan error, 1)
			go func() {
				_, err := w.commit.Commit(context.Background(), w.admin, sel)
				done <- err
			}()
			<-saw
			if seen, email := importVisible(t, w, secretName); seen || email {
				t.Fatalf("uncommitted import visible contact=%v email=%v", seen, email)
			}
			if !importVisibleName(t, w, "Already There") {
				t.Fatal("committed contact hidden during import")
			}
			close(release)
			err := <-done
			if rollback {
				if err == nil {
					t.Fatal("rollback import succeeded")
				}
				if seen, email := importVisible(t, w, secretName); seen || email {
					t.Fatalf("rolled-back import stayed visible contact=%v email=%v", seen, email)
				}
				if !importVisibleName(t, w, "Already There") {
					t.Fatal("committed contact missing after rollback")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			setVisibleBarrier(nil)
			if seen, email := importVisible(t, w, secretName); !seen || !email {
				t.Fatalf("committed import missing contact=%v email=%v", seen, email)
			}
			again, err := w.commit.Commit(ctx, w.admin, sel)
			if err != nil || !again.Repeated {
				t.Fatalf("replay %+v %v", again, err)
			}
		})
	}
}

func importVisible(t *testing.T, w *world, name string) (contact bool, email bool) {
	t.Helper()
	rows, err := w.contacts.ListContacts(context.Background(), w.admin)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row.FullName != name {
			continue
		}
		contact = true
		emails, err := w.contacts.ListEmails(context.Background(), w.admin, row.ID)
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range emails {
			if item.Email == "synthetic@example.test" {
				email = true
			}
		}
	}
	return contact, email
}

func importVisibleName(t *testing.T, w *world, name string) bool {
	t.Helper()
	seen, _ := importVisible(t, w, name)
	return seen
}

func TestCommitRollsBack(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t, richLine(sourceID, secretName, secretSSN))
	sel := w.approve(t, sourceID)
	published := count(t, w.pool, `SELECT count(*) FROM audit_log WHERE field = 'approval_published'`)
	var listDuring []domain.Contact
	var readErr error
	fault := errors.New("rollback fault")
	setCommitFault(func() error {
		listDuring, readErr = w.contacts.ListContacts(ctx, w.admin)
		return fault
	})
	t.Cleanup(func() { setCommitFault(nil) })
	if _, err := w.commit.Commit(ctx, w.admin, sel); !errors.Is(err, fault) {
		t.Fatalf("commit did not reach the rollback barrier: %v", err)
	}
	if readErr != nil || len(listDuring) != 0 {
		t.Fatalf("ordinary practice read exposed an uncommitted contact: count=%d err=%v", len(listDuring), readErr)
	}
	if count(t, w.pool, `SELECT count(*) FROM contacts`) != 0 || count(t, w.pool, `SELECT count(*) FROM portable_contact_provenance`) != 0 || count(t, w.pool, `SELECT count(*) FROM audit_log WHERE entity = $1`, auditEntity) != 0 {
		t.Fatal("faulted commit left a contact, provenance row, or commit audit")
	}
	if count(t, w.pool, `SELECT count(*) FROM audit_log WHERE field = 'approval_published'`) != published {
		t.Fatal("rollback removed the approval audit")
	}
	list, err := w.contacts.ListContacts(ctx, w.admin)
	if err != nil || len(list) != 0 {
		t.Fatalf("memory kept a rolled-back contact: %+v %v", list, err)
	}
}

func TestCommitFailsClosed(t *testing.T) {
	ctx := context.Background()
	t.Run("stale", func(t *testing.T) {
		w := newWorld(t, richLine(sourceID, secretName, ""))
		sel := w.approve(t, sourceID)
		w.contracts.contract.TableVersion = "2151"
		if _, err := w.commit.Commit(ctx, w.admin, sel); !errors.Is(err, portableapproval.ErrStale) {
			t.Fatalf("stale: %v", err)
		}
		if count(t, w.pool, `SELECT count(*) FROM contacts`) != 0 || count(t, w.pool, `SELECT count(*) FROM portable_contact_provenance`) != 0 {
			t.Fatal("stale approval wrote")
		}
	})
	t.Run("revoked", func(t *testing.T) {
		w := newWorld(t, richLine(sourceID, secretName, ""))
		sel := w.approve(t, sourceID)
		w.users.deactivate(w.admin.UserID)
		if _, err := w.commit.Commit(ctx, w.other, sel); !errors.Is(err, portableapproval.ErrStale) {
			t.Fatalf("revoked approver: %v", err)
		}
		if count(t, w.pool, `SELECT count(*) FROM portable_contact_provenance`) != 0 {
			t.Fatal("revoked approval reserved a source identity")
		}
	})
	t.Run("destination", func(t *testing.T) {
		w := newWorld(t, richLine(sourceID, secretName, ""))
		sel := w.approve(t, sourceID)
		first, err := w.commit.Commit(ctx, w.admin, sel)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.contacts.UpdateContact(ctx, w.admin, first.Contacts[0].ContactID, practice.ContactInput{Kind: "person", FullName: "Changed Person"}); err != nil {
			t.Fatal(err)
		}
		if _, err := w.commit.Commit(ctx, w.admin, sel); !errors.Is(err, ErrConflict) {
			t.Fatalf("changed destination: %v", err)
		}
		var name string
		if err := w.pool.QueryRowContext(ctx, `SELECT full_name FROM contacts WHERE id = $1`, string(first.Contacts[0].ContactID)).Scan(&name); err != nil {
			t.Fatal(err)
		}
		if name != "Changed Person" || count(t, w.pool, `SELECT count(*) FROM contacts`) != 1 {
			t.Fatalf("destination was overwritten: %s", name)
		}
	})
	t.Run("identity", func(t *testing.T) {
		w := newWorld(t, richLine(sourceID, secretName, ""))
		sel := w.approve(t, sourceID)
		if _, err := w.commit.Commit(ctx, w.admin, sel); err != nil {
			t.Fatal(err)
		}
		w.addJob(t, "job-2", richLine(sourceID, "Other Person", ""))
		other := w.approveJob(t, "job-2", sourceID)
		if _, err := w.commit.Commit(ctx, w.admin, other); !errors.Is(err, ErrConflict) {
			t.Fatalf("conflicting identity: %v", err)
		}
		if count(t, w.pool, `SELECT count(*) FROM contacts`) != 1 || count(t, w.pool, `SELECT count(*) FROM contacts WHERE full_name = $1`, secretName) != 1 {
			t.Fatal("conflicting identity wrote or replaced a contact")
		}
	})
	t.Run("history", func(t *testing.T) {
		w := newWorld(t, `{"id":"c-hist","kind":"person","full_name":"Hist","history":{"reason":"unavailable_source"}}`)
		_, err := w.approval.Revision(ctx, w.admin, portableapproval.Selection{
			FirmID: w.install, JobID: "job-1", ProfileID: profileID, EvidenceReference: evidenceRef, EvidenceRevision: revCurrent, SourceIDs: []string{"c-hist"},
		})
		denial, ok := err.(portableapproval.Denial)
		if !ok || denial.Reason != portableapproval.ReasonUnmapped {
			t.Fatalf("history approval: %v", err)
		}
		if count(t, w.pool, `SELECT count(*) FROM contacts`) != 0 || count(t, w.pool, `SELECT count(*) FROM portable_contact_provenance`) != 0 || count(t, w.pool, `SELECT count(*) FROM audit_log WHERE entity = $1`, auditEntity) != 0 {
			t.Fatal("withheld history wrote")
		}
	})
	t.Run("ended email", func(t *testing.T) {
		w := newWorld(t, `{"id":"c-ended","kind":"person","full_name":"Ended","emails":[{"id":"e-old","email":"old@example.test","effective_from":"2010-01-01","effective_to":"2019-12-31"}]}`)
		_, err := w.approval.Revision(ctx, w.admin, portableapproval.Selection{
			FirmID: w.install, JobID: "job-1", ProfileID: profileID, EvidenceReference: evidenceRef, EvidenceRevision: revCurrent, SourceIDs: []string{"c-ended"},
		})
		denial, ok := err.(portableapproval.Denial)
		if !ok || denial.Reason != portableapproval.ReasonUnmapped {
			t.Fatalf("ended email approval: %v", err)
		}
		if count(t, w.pool, `SELECT count(*) FROM contacts`) != 0 || count(t, w.pool, `SELECT count(*) FROM portable_contact_provenance`) != 0 {
			t.Fatal("ended email wrote")
		}
	})
}

func TestCommitRejectsStaleSourceBeforeWrite(t *testing.T) {
	ctx := context.Background()
	t.Run("cancelled", func(t *testing.T) {
		w := newWorld(t, richLine(sourceID, secretName, ""))
		sel := w.approve(t, sourceID)
		if err := w.repo.Cancel(ctx, portableimport.Scope{Owner: w.install, Job: "job-1"}); err != nil {
			t.Fatal(err)
		}
		if _, err := w.commit.Commit(ctx, w.admin, sel); !errors.Is(err, portableapproval.ErrUnavailable) && !errors.Is(err, ErrUnavailable) {
			t.Fatalf("cancelled job: %v", err)
		}
		if count(t, w.pool, `SELECT count(*) FROM contacts`) != 0 || count(t, w.pool, `SELECT count(*) FROM portable_contact_provenance`) != 0 {
			t.Fatal("cancelled job wrote a contact")
		}
	})
	t.Run("superseded", func(t *testing.T) {
		w := newWorld(t, richLine(sourceID, secretName, ""))
		sel := w.approve(t, sourceID)
		if err := w.source.RegisterEvidence(ctx, w.admin, evidenceAt(w.install, revNext)); err != nil {
			t.Fatal(err)
		}
		if _, err := w.commit.Commit(ctx, w.admin, sel); !errors.Is(err, portableapproval.ErrStale) {
			t.Fatalf("superseded evidence: %v", err)
		}
		if count(t, w.pool, `SELECT count(*) FROM contacts`) != 0 || count(t, w.pool, `SELECT count(*) FROM portable_contact_provenance`) != 0 {
			t.Fatal("superseded evidence wrote a contact")
		}
	})
}

func TestCommitHoldsExclusionThroughWrite(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t, richLine(sourceID, secretName, ""))
	sel := w.approve(t, sourceID)
	scope := portableimport.Scope{Owner: w.install, Job: "job-1"}
	finished := make(chan error, 1)
	entered := make(chan struct{})
	restore := portableimport.SetLockWaitObserver(func() { close(entered) })
	t.Cleanup(restore)
	setBeforeWrite(func() error {
		go func() {
			finished <- w.repo.Cancel(context.Background(), scope)
		}()
		<-entered
		busy, err := w.repo.ExclusionBusy(scope)
		if err != nil || !busy {
			t.Errorf("exclusion was not held when cancellation arrived: %v %v", busy, err)
		}
		return nil
	})
	t.Cleanup(func() { setBeforeWrite(nil) })
	setCommitFault(func() error {
		select {
		case err := <-finished:
			t.Errorf("cancellation finished during the write: %v", err)
		default:
		}
		busy, err := w.repo.ExclusionBusy(scope)
		if err != nil || !busy {
			t.Errorf("exclusion dropped during the write: %v %v", busy, err)
		}
		return nil
	})
	t.Cleanup(func() { setCommitFault(nil) })
	if _, err := w.commit.Commit(ctx, w.admin, sel); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-finished:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancellation did not finish after the write released the exclusion")
	}
	if count(t, w.pool, `SELECT count(*) FROM contacts`) != 1 {
		t.Fatal("the waited cancellation removed or blocked the contact")
	}
}

func TestCommitRollbackKeepsRecoveredAudit(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t, richLine(sourceID, secretName, ""))
	sel := w.approve(t, sourceID)
	scope := portableimport.Scope{Owner: w.install, Job: "job-1"}
	stored, ok, err := w.repo.ContactApproval(ctx, scope)
	if err != nil || !ok || stored.OutcomeAuditID == "" {
		t.Fatalf("approval %+v %v", stored, err)
	}
	if _, err := w.pool.ExecContext(ctx, `DELETE FROM audit_log WHERE id = $1`, stored.OutcomeAuditID); err != nil {
		t.Fatal(err)
	}
	if !removeName(t, w.dir, "contact-approval.audited") {
		t.Fatal("approval stamp was not stored")
	}
	setCommitFault(func() error { return errors.New("rollback fault") })
	t.Cleanup(func() { setCommitFault(nil) })
	if _, err := w.commit.Commit(ctx, w.admin, sel); err == nil {
		t.Fatal("faulted commit succeeded")
	}
	if count(t, w.pool, `SELECT count(*) FROM contacts`) != 0 || count(t, w.pool, `SELECT count(*) FROM portable_contact_provenance`) != 0 {
		t.Fatal("rolled-back commit left a contact")
	}
	if count(t, w.pool, `SELECT count(*) FROM audit_log WHERE id = $1`, stored.OutcomeAuditID) != 1 {
		t.Fatal("recovered approval audit was rolled back with the contact")
	}
	if !nameExists(w.dir, "contact-approval.audited") {
		t.Fatal("audited stamp was not written after the audit commit")
	}
	if err := w.repo.Cancel(ctx, scope); err != nil {
		t.Fatal(err)
	}
	if _, err := w.repo.Cleanup(ctx, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if count(t, w.pool, `SELECT count(*) FROM audit_log WHERE id = $1`, stored.OutcomeAuditID) != 1 {
		t.Fatal("cancellation or cleanup removed the recovered approval audit")
	}
}

func TestCommitRejectsEnclosingTransaction(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t, richLine(sourceID, secretName, ""))
	sel := w.approve(t, sourceID)
	err := audit.WithTx(ctx, w.pool, func(ctx context.Context) error {
		_, err := w.commit.Commit(ctx, w.admin, sel)
		if !errors.Is(err, ErrUnavailable) {
			t.Fatalf("enclosing transaction: %v", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if count(t, w.pool, `SELECT count(*) FROM contacts`) != 0 || count(t, w.pool, `SELECT count(*) FROM portable_contact_provenance`) != 0 {
		t.Fatal("enclosing transaction wrote a contact")
	}
}

func TestCommitSerializesDistinctEvidence(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t, richLine("c-left", "Left Person", ""))
	left := w.approve(t, "c-left")
	w.stageEvidence(t, "job-2", "evidence-2", richLine("c-right", "Right Person", ""))
	right := w.approveReferenced(t, "job-2", "evidence-2", "c-right")
	entered := make(chan struct{})
	var once sync.Once
	restore := practice.SetMutationWaitObserver(func() { once.Do(func() { close(entered) }) })
	t.Cleanup(restore)
	var rightResult Result
	var rightErr error
	finished := make(chan struct{})
	failLeft := true
	setCommitFault(func() error {
		if !failLeft {
			return nil
		}
		failLeft = false
		go func() {
			defer close(finished)
			rightResult, rightErr = w.commit.Commit(context.Background(), w.admin, right)
		}()
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Error("the other job did not wait for the practice store")
		}
		return errors.New("left commit failed")
	})
	t.Cleanup(func() { setCommitFault(nil) })
	if _, err := w.commit.Commit(ctx, w.admin, left); err == nil {
		t.Fatal("left commit succeeded")
	}
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("right commit did not finish")
	}
	if rightErr != nil || rightResult.Repeated || len(rightResult.Contacts) != 1 || rightResult.Contacts[0].SourceID != "c-right" {
		t.Fatalf("right commit %+v %v", rightResult, rightErr)
	}
	got, err := w.contacts.GetContact(ctx, w.admin, rightResult.Contacts[0].ContactID)
	if err != nil || got.FullName != "Right Person" {
		t.Fatalf("readable contact %+v %v", got, err)
	}
	again, err := w.commit.Commit(ctx, w.admin, right)
	if err != nil || !again.Repeated || again.Contacts[0].ContactID != rightResult.Contacts[0].ContactID {
		t.Fatalf("replay %+v %v", again, err)
	}
	if count(t, w.pool, `SELECT count(*) FROM contacts`) != 1 || count(t, w.pool, `SELECT count(*) FROM contacts WHERE full_name = 'Left Person'`) != 0 {
		t.Fatal("failed commit remained visible or the committed contact was lost")
	}
}

func (w *world) stageEvidence(t *testing.T, job, reference, line string) {
	t.Helper()
	ctx := context.Background()
	raw := archive(t, job, line)
	if _, err := w.repo.Stage(ctx, portableimport.Scope{Owner: w.install, Job: job}, bytes.NewReader(raw), int64(len(raw))); err != nil {
		t.Fatal(err)
	}
	if err := w.source.RegisterEvidence(ctx, w.admin, portableimport.Evidence{
		FirmID: w.install, Reference: reference, Revision: revCurrent, Namespace: namespaceOK,
		SourceSystem: verifiedSys, DatasetID: verifiedSet, Payload: []byte(secretRaw),
	}); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	payload := sha256.Sum256([]byte(secretRaw))
	if err := w.source.RecordEvidenceReview(ctx, w.admin, portablesource.EvidenceReview{
		FirmID: w.install, ProfileID: profileID, JobID: job, ArchiveSHA256: hex.EncodeToString(sum[:]),
		Reference: reference, Revision: revCurrent, Namespace: namespaceOK, SourceSystem: verifiedSys, DatasetID: verifiedSet,
		PayloadSHA256: hex.EncodeToString(payload[:]),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.source.Confirm(ctx, w.admin, portablesource.Confirmation{
		FirmID: w.install, ProfileID: profileID, JobID: job, EvidenceReference: reference, EvidenceRevision: revCurrent,
	}); err != nil {
		t.Fatal(err)
	}
}

func (w *world) approveReferenced(t *testing.T, job, reference string, ids ...string) portableapproval.Selection {
	t.Helper()
	sel := portableapproval.Selection{FirmID: w.install, JobID: job, ProfileID: profileID, EvidenceReference: reference, EvidenceRevision: revCurrent, SourceIDs: ids}
	revision, err := w.approval.Revision(context.Background(), w.admin, sel)
	if err != nil {
		t.Fatal(err)
	}
	sel.Revision = revision
	if _, err := w.approval.Approve(context.Background(), w.admin, sel); err != nil {
		t.Fatal(err)
	}
	return sel
}

func removeName(t *testing.T, root, name string) bool {
	t.Helper()
	removed := false
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() || entry.Name() != name {
			return nil
		}
		if err := os.Remove(path); err != nil {
			return err
		}
		removed = true
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return removed
}

func nameExists(root, name string) bool {
	found := false
	_ = filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err == nil && !entry.IsDir() && entry.Name() == name {
			found = true
		}
		return nil
	})
	return found
}

type world struct {
	t         *testing.T
	pool      *sql.DB
	repo      *portableimport.Repository
	approval  *portableapproval.Service
	contacts  *practice.Service
	commit    *Service
	admin     domain.Principal
	other     domain.Principal
	users     *userDir
	contracts *contractStub
	install   string
	dir       string
	source    *portablesource.Service
}

func openWorld(t *testing.T) *world {
	t.Helper()
	ctx := context.Background()
	pool := commitDB(t)
	store, err := practice.OpenDurable(ctx, pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.EnableProjection(ctx); err != nil {
		t.Fatal(err)
	}
	contacts := practice.NewWithKey(store, nil, bytes.Repeat([]byte{7}, 32))
	key := bytes.Repeat([]byte{7}, 32)
	dir := t.TempDir()
	repo, err := portableimport.OpenRepository(dir, key)
	if err != nil {
		t.Fatal(err)
	}
	rec, err := audit.New(audit.NewPostgres(pool), nil)
	if err != nil {
		t.Fatal(err)
	}
	admin := principal(t, 4)
	other := principal(t, 5)
	users := &userDir{users: map[domain.ID]domain.User{}}
	users.put(admin, domain.RoleAdmin, true)
	users.put(other, domain.RoleAdmin, true)
	version, sum := portabledata.ContactsImportContract()
	contracts := &contractStub{contract: portableapproval.Contract{FormatVersion: version, SchemaSHA256: sum, TableVersion: "2150"}}
	approval, err := portableapproval.New(repo, users, contracts, rec)
	if err != nil {
		t.Fatal(err)
	}
	gate, err := portablesource.NewInstallGate(users, repo.InstallationID())
	if err != nil {
		t.Fatal(err)
	}
	source, err := portablesource.New(repo, gate, rec)
	if err != nil {
		t.Fatal(err)
	}
	writer, err := New(repo, approval, contacts, store, rec, nil)
	if err != nil {
		t.Fatal(err)
	}
	w := &world{t: t, pool: pool, repo: repo, approval: approval, contacts: contacts, commit: writer, admin: admin, other: other, users: users, contracts: contracts, install: repo.InstallationID(), dir: dir, source: source}
	if err := source.RegisterProfile(ctx, admin, portableimport.Profile{FirmID: w.install, ID: profileID, Namespace: namespaceOK, SourceSystem: verifiedSys, DatasetID: verifiedSet}); err != nil {
		t.Fatal(err)
	}
	if err := source.RegisterEvidence(ctx, admin, evidenceAt(w.install, revCurrent)); err != nil {
		t.Fatal(err)
	}
	return w
}

func newWorld(t *testing.T, line string) *world {
	t.Helper()
	w := openWorld(t)
	w.addJob(t, "job-1", line)
	return w
}

func (w *world) addJob(t *testing.T, job, line string) {
	t.Helper()
	w.addArchive(t, job, archive(t, job, line))
}

func (w *world) addArchive(t *testing.T, job string, raw []byte) {
	t.Helper()
	ctx := context.Background()
	if _, err := w.repo.Stage(ctx, portableimport.Scope{Owner: w.install, Job: job}, bytes.NewReader(raw), int64(len(raw))); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	payload := sha256.Sum256([]byte(secretRaw))
	revision := revCurrent
	if job != "job-1" {
		revision = revNext
		if err := w.source.RegisterEvidence(ctx, w.admin, evidenceAt(w.install, revision)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.source.RecordEvidenceReview(ctx, w.admin, portablesource.EvidenceReview{
		FirmID: w.install, ProfileID: profileID, JobID: job, ArchiveSHA256: hex.EncodeToString(sum[:]),
		Reference: evidenceRef, Revision: revision, Namespace: namespaceOK, SourceSystem: verifiedSys, DatasetID: verifiedSet,
		PayloadSHA256: hex.EncodeToString(payload[:]),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.source.Confirm(ctx, w.admin, portablesource.Confirmation{FirmID: w.install, ProfileID: profileID, JobID: job, EvidenceReference: evidenceRef, EvidenceRevision: revision}); err != nil {
		t.Fatal(err)
	}
}

func (w *world) approve(t *testing.T, ids ...string) portableapproval.Selection {
	t.Helper()
	return w.approveJob(t, "job-1", ids...)
}

func (w *world) approveJob(t *testing.T, job string, ids ...string) portableapproval.Selection {
	t.Helper()
	sel := portableapproval.Selection{FirmID: w.install, JobID: job, ProfileID: profileID, EvidenceReference: evidenceRef, EvidenceRevision: revCurrent, SourceIDs: ids}
	if job != "job-1" {
		sel.EvidenceRevision = revNext
	}
	revision, err := w.approval.Revision(context.Background(), w.admin, sel)
	if err != nil {
		t.Fatal(err)
	}
	sel.Revision = revision
	if _, err := w.approval.Approve(context.Background(), w.admin, sel); err != nil {
		t.Fatal(err)
	}
	return sel
}

func commitDB(t *testing.T) *sql.DB {
	t.Helper()
	raw := os.Getenv("TOGAVSU_TEST_DATABASE_URL")
	if raw == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("TOGAVSU_TEST_DATABASE_URL is required in CI")
		}
		t.Skip("TOGAVSU_TEST_DATABASE_URL is not set")
	}
	ctx := context.Background()
	admin, err := db.OpenPostgres(raw, "")
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	sum := sha256.Sum256([]byte("portable-commit/" + t.Name()))
	name := "c" + hex.EncodeToString(sum[:8])
	if _, err := admin.ExecContext(ctx, "DROP DATABASE IF EXISTS "+name); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.ExecContext(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		admin, err := db.OpenPostgres(raw, "")
		if err != nil {
			return
		}
		defer admin.Close()
		_, _ = admin.ExecContext(context.Background(), `SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = $1 AND pid <> pg_backend_pid()`, name)
		_, _ = admin.ExecContext(context.Background(), "DROP DATABASE IF EXISTS "+name)
	})
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	plain, err := db.OpenPostgres(u.String(), "")
	if err != nil {
		t.Fatal(err)
	}
	ms, err := db.Embedded()
	if err != nil {
		t.Fatal(err)
	}
	extra, err := os.ReadFile("../core/migrations/1550_event_module.sql")
	if err != nil {
		t.Fatal(err)
	}
	release, err := db.LoadFS(fstest.MapFS{"1550_event_module.sql": {Data: extra}})
	if err != nil {
		t.Fatal(err)
	}
	ms = append(ms, release...)
	if err := db.Apply(ctx, plain, db.ApplySpec{Owner: db.CoreOwner, Schema: "core", Dialect: "postgres", Migrations: ms}); err != nil {
		t.Fatal(err)
	}
	_ = plain.Close()
	out, err := db.OpenPostgres(u.String(), "core")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = out.Close() })
	if err := audit.InstallPrivileges(ctx, out); err != nil {
		t.Fatal(err)
	}
	return out
}

func count(t *testing.T, pool *sql.DB, q string, args ...any) int {
	t.Helper()
	var n int
	if err := pool.QueryRowContext(context.Background(), q, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func assertNoNotifications(t *testing.T, pool *sql.DB) {
	t.Helper()
	var n int
	if err := pool.QueryRowContext(context.Background(), `SELECT count(*) FROM information_schema.tables WHERE table_schema = current_schema() AND table_name = 'notifications'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n == 0 {
		return
	}
	if count(t, pool, `SELECT count(*) FROM notifications`) != 0 {
		t.Fatal("commit wrote a notification")
	}
}

func practiceBody(t *testing.T, pool *sql.DB) string {
	t.Helper()
	rows, err := pool.QueryContext(context.Background(), `SELECT body FROM practice_records`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var b strings.Builder
	for rows.Next() {
		var body string
		if err := rows.Scan(&body); err != nil {
			t.Fatal(err)
		}
		b.WriteString(body)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func assertProtectedAudit(t *testing.T, pool *sql.DB, revision string, wrote int) {
	t.Helper()
	rows, err := pool.QueryContext(context.Background(), `SELECT entity, field, new_value, reason FROM audit_log`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var commitTrace string
	for rows.Next() {
		var entity, field, value, reason string
		if err := rows.Scan(&entity, &field, &value, &reason); err != nil {
			t.Fatal(err)
		}
		blob := entity + field + value + reason
		if strings.Contains(blob, secretSSN) || strings.Contains(blob, sourceID) || strings.Contains(blob, secretRaw) {
			t.Fatalf("audit kept a protected value in %s %s", entity, field)
		}
		if entity == auditEntity {
			commitTrace = value
			if strings.Contains(value, secretName) || strings.Contains(value, verifiedSet) || strings.Contains(value, verifiedSys) || strings.Contains(value, "synthetic@example.test") {
				t.Fatalf("commit audit kept contact text: %s", value)
			}
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{"revision=" + revision, "profile=" + profileID, "evidence=" + evidenceRef, "evidence_revision=" + revCurrent, "binding=", "contacts=" + strconv.Itoa(wrote)} {
		if !strings.Contains(commitTrace, part) {
			t.Fatalf("commit audit %q missing %s", commitTrace, part)
		}
	}
	if err := audit.RawAsWriter(context.Background(), pool, "UPDATE audit_log SET reason = 'raw' WHERE entity = $1", auditEntity); err == nil || !strings.Contains(err.Error(), "permission denied") {
		t.Fatalf("commit audit accepted an update: %v", err)
	}
	if err := audit.RawAsWriter(context.Background(), pool, "DELETE FROM audit_log WHERE entity = $1", auditEntity); err == nil || !strings.Contains(err.Error(), "permission denied") {
		t.Fatalf("commit audit accepted a delete: %v", err)
	}
}

type userDir struct {
	mu    sync.Mutex
	users map[domain.ID]domain.User
}

func (d *userDir) put(principal domain.Principal, role domain.Role, active bool) {
	roles, err := domain.MarshalRoles([]domain.Role{role})
	if err != nil {
		panic(err)
	}
	d.mu.Lock()
	d.users[principal.UserID] = domain.User{Meta: domain.Meta{ID: principal.UserID}, Roles: roles, Active: active}
	d.mu.Unlock()
}

func (d *userDir) deactivate(id domain.ID) {
	d.mu.Lock()
	user := d.users[id]
	user.Active = false
	d.users[id] = user
	d.mu.Unlock()
}

func (d *userDir) Get(_ context.Context, id domain.ID) (domain.User, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	user, ok := d.users[id]
	if !ok {
		return domain.User{}, repository.ErrNotFound
	}
	return user, nil
}

type contractStub struct {
	mu       sync.Mutex
	contract portableapproval.Contract
}

func (c *contractStub) ContactsContract(context.Context) (portableapproval.Contract, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.contract, nil
}

func principal(t *testing.T, node uint16) domain.Principal {
	t.Helper()
	id, err := domain.ComposeV7(1_767_225_600_000, node, 5)
	if err != nil {
		t.Fatal(err)
	}
	return domain.Principal{UserID: id, Roles: []domain.Role{domain.RoleAdmin}, Source: domain.SourceUI}
}

func evidenceAt(firm, revision string) portableimport.Evidence {
	return portableimport.Evidence{
		FirmID: firm, Reference: evidenceRef, Revision: revision, Namespace: namespaceOK,
		SourceSystem: verifiedSys, DatasetID: verifiedSet, Payload: []byte(secretRaw),
	}
}

func richLine(id, name, ssn string) string {
	line := `{"id":"` + id + `","kind":"person","full_name":"` + name + `","given_name":"Synthetic","family_name":"Person","archived":false,"emails":[{"id":"e1","label":"work","primary":true,"email":"synthetic@example.test","effective_from":"2026-01-02"}],"phones":[{"id":"p1","label":"work","primary":true,"phone_e164":"+16605550100"}],"addresses":[{"id":"a1","label":"office","primary":true,"line1":"1 Synthetic Way","city":"Kirksville","region":"MO","postal_code":"63501","country":"US"}],"tags":[{"id":"t1","tag":"synthetic"}]}`
	if ssn == "" {
		return line
	}
	return strings.TrimSuffix(line, "}") + `,"ssn_ein":"` + ssn + `"}`
}

func archive(t *testing.T, exportID, line string, extra ...string) []byte {
	t.Helper()
	contacts := append([]string{line}, extra...)
	const schema = `{
  "type": "object",
  "required": ["id", "kind", "full_name"],
  "properties": {"id": {"type": "string"}, "kind": {"type": "string"}, "full_name": {"type": "string"}}
}`
	manifest, err := json.Marshal(map[string]any{
		"format": "togavsu-portable-data", "format_version": 1, "export_id": exportID,
		"application_version": "dev", "created_at": "2026-12-16T15:30:00Z", "completeness": "partial",
		"source_system": verifiedSys, "source_dataset_id": verifiedSet,
		"entities": []map[string]any{{"name": "contacts", "count": len(contacts), "schema": "schemas/contacts.schema.json"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	members := []struct{ name, contents string }{
		{"manifest.json", string(manifest)},
		{"README.txt", "Synthetic portable archive\n"},
		{"schemas/contacts.schema.json", schema},
		{"data/contacts.jsonl", strings.Join(contacts, "\n") + "\n"},
	}
	var buffer bytes.Buffer
	writer := zip.NewWriter(&buffer)
	var checksums strings.Builder
	for _, member := range members {
		entry, err := writer.Create(member.name)
		if err != nil {
			t.Fatal(err)
		}
		hash := sha256.New()
		if _, err := io.WriteString(io.MultiWriter(entry, hash), member.contents); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&checksums, "%x  %s\n", hash.Sum(nil), member.name)
	}
	entry, err := writer.Create("checksums.sha256")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(entry, checksums.String()); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}
