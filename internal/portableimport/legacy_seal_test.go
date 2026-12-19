package portableimport

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
)

// LegacyApprovalFields is one entry of testdata/legacy-document-approvals.json:
// the source system, dataset, source ids, and media type an approval seal
// held when an earlier release wrote it. A nil field keeps the current value.
type LegacyApprovalFields struct {
	Name            string  `json:"name"`
	Lifecycle       bool    `json:"lifecycle"`
	SourceSystem    *string `json:"source_system"`
	DatasetID       *string `json:"dataset_id"`
	SourceFileID    *string `json:"source_file_id"`
	SourceVersionID *string `json:"source_version_id"`
	MediaType       *string `json:"media_type"`
}

// Apply writes the entry's fields into approval.
func (f LegacyApprovalFields) Apply(approval *DocumentApproval) {
	for _, field := range []struct {
		from *string
		to   *string
	}{
		{f.SourceSystem, &approval.SourceSystem}, {f.DatasetID, &approval.DatasetID},
		{f.SourceFileID, &approval.SourceFileID}, {f.SourceVersionID, &approval.SourceVersionID},
		{f.MediaType, &approval.MediaType},
	} {
		if field.from != nil {
			*field.to = *field.from
		}
	}
}

// LegacyDocumentApprovals reads the checked-in fixture: legacy entries that
// earlier releases accepted and the current rules refuse, and refused entries
// that no release accepted.
func LegacyDocumentApprovals(t *testing.T) (legacy, refused []LegacyApprovalFields) {
	t.Helper()
	raw, err := os.ReadFile("testdata/legacy-document-approvals.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Legacy  []LegacyApprovalFields `json:"legacy"`
		Refused []LegacyApprovalFields `json:"refused"`
	}
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(raw, &envelope); err != nil {
		t.Fatal(err)
	}
	delete(envelope, "about")
	trimmed, err := json.Marshal(envelope)
	if err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(bytes.NewReader(trimmed))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Legacy) == 0 || len(doc.Refused) == 0 {
		t.Fatal("the legacy approval fixture is empty")
	}
	return doc.Legacy, doc.Refused
}

func currentApproval(scope Scope) DocumentApproval {
	digest := strings.Repeat("a", digestHexLen())
	return DocumentApproval{
		Revision: strings.Repeat("b", digestHexLen()), ArchiveDigest: digest, FirmID: scope.Owner, JobID: scope.Job,
		ProfileID: "profile-1", Namespace: "synthetic.namespace", SourceSystem: "verified-system", DatasetID: "verified-dataset",
		EvidenceReference: "evidence-1", EvidenceRevision: "rev-2", AdministratorID: "admin-1",
		OperationID: "operation-1", IntentAuditID: "intent-1", OutcomeAuditID: "outcome-1",
		SourceFileID: "file-1", SourceVersionID: "ver-1", OriginalSHA256: strings.Repeat("c", digestHexLen()),
		SizeBytes: 12, MediaType: "application/pdf", MatterID: "matter-1", DisplayName: "Letter.pdf",
	}
}

// sealApproval writes approval as the repository seals one, under name.
func sealApproval(t *testing.T, r *Repository, scope Scope, name string, approval DocumentApproval) {
	t.Helper()
	raw, err := json.Marshal(approval)
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := sealWith(r.key, documentApprovalAAD(scope, approval.ArchiveDigest), raw)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(r.scopePath(scope), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := replaceSealed(r.scopePath(scope), r.root, name, sealed); err != nil {
		t.Fatal(err)
	}
}

// A pending or published seal an earlier release wrote, including a 256-byte
// or 1024-byte source id and a media type earlier releases allowed, decodes,
// so its lifecycle and audit can finish. It is not committable and it is not
// a valid new approval. A seal that no release accepted is still corrupt.
func TestLegacyDocumentSealsStayReadable(t *testing.T) {
	scope := Scope{Owner: "firm-1", Job: "job-1"}
	r, err := OpenRepository(t.TempDir(), bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatal(err)
	}
	current := currentApproval(scope)
	if !storedDocumentApproval(scope, current) || !CommittableDocumentApproval(current) || !validDocumentApproval(scope, current) {
		t.Fatal("the current approval is refused")
	}
	legacy, refused := LegacyDocumentApprovals(t)
	for _, entry := range legacy {
		approval := current
		entry.Apply(&approval)
		if reflect.DeepEqual(approval, current) {
			t.Fatalf("%s: the fixture changes nothing", entry.Name)
		}
		if !storedDocumentApproval(scope, approval) {
			t.Errorf("%s: an earlier release's seal is no longer readable", entry.Name)
		}
		if CommittableDocumentApproval(approval) || validDocumentApproval(scope, approval) {
			t.Errorf("%s: a legacy seal passes the current write contract", entry.Name)
		}
		for _, name := range []string{fileDocumentApprovalPending, fileDocumentApproval} {
			sealApproval(t, r, scope, name, approval)
			got, ok, err := r.readDocumentApproval(scope, approval.ArchiveDigest, name)
			if err != nil || !ok || !reflect.DeepEqual(got, approval) {
				t.Errorf("%s, %s: read %+v ok=%v %v", entry.Name, name, got.SourceFileID, ok, err)
			}
		}
	}
	for _, entry := range refused {
		approval := current
		entry.Apply(&approval)
		if storedDocumentApproval(scope, approval) || validDocumentApproval(scope, approval) {
			t.Errorf("%s: a seal no release accepted is readable", entry.Name)
		}
		for _, name := range []string{fileDocumentApprovalPending, fileDocumentApproval} {
			sealApproval(t, r, scope, name, approval)
			if _, ok, err := r.readDocumentApproval(scope, approval.ArchiveDigest, name); !errors.Is(err, ErrCorrupt) || ok {
				t.Errorf("%s, %s: read ok=%v %v", entry.Name, name, ok, err)
			}
		}
	}
}

// A new approval is held to the current rule before anything is locked or
// read: no legacy field can be written into a new seal.
func TestFreshDocumentApprovalRefusesLegacyFields(t *testing.T) {
	ctx := context.Background()
	scope := Scope{Owner: "firm-1", Job: "job-1"}
	r, err := OpenRepository(t.TempDir(), bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatal(err)
	}
	phase := func(string, DocumentApproval) error {
		t.Fatal("a refused approval reached an audit phase")
		return nil
	}
	authorize := func() error {
		t.Fatal("a refused approval reached authorization")
		return nil
	}
	legacy, refused := LegacyDocumentApprovals(t)
	for _, entry := range append(append([]LegacyApprovalFields(nil), legacy...), refused...) {
		approval := currentApproval(scope)
		entry.Apply(&approval)
		if _, err := r.PublishDocumentApproval(ctx, scope, approval, phase, authorize, nil); !errors.Is(err, ErrScope) {
			t.Errorf("%s: new approval %v", entry.Name, err)
		}
	}
}
