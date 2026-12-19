package portableimport

import (
	"encoding/json"
	"path/filepath"
)

// ReplaceDocumentOperation rewrites the published seal's operation and audit
// identities and drops the audited stamp. Tests use it to present a
// replacement whose publication audit was never recorded. The facts and the
// revision stay as they were. This file is compiled only into the portable
// import tests, so a production consumer cannot call it.
func (r *Repository) ReplaceDocumentOperation(scope Scope, operationID, intentAuditID, outcomeAuditID string) error {
	if err := r.available(); err != nil {
		return err
	}
	body, published, err := r.publishedBody(scope)
	if err != nil {
		return err
	}
	if !published {
		return ErrNotPublished
	}
	approval, ok, err := r.readDocumentApproval(scope, body.SnapshotDigest, fileDocumentApproval)
	if err != nil {
		return err
	}
	if !ok {
		return ErrNotPublished
	}
	approval.OperationID = operationID
	approval.IntentAuditID = intentAuditID
	approval.OutcomeAuditID = outcomeAuditID
	if !validDocumentApproval(scope, approval) {
		return ErrScope
	}
	raw, err := json.Marshal(approval)
	if err != nil {
		return ErrCorrupt
	}
	sealed, err := sealWith(r.key, documentApprovalAAD(scope, approval.ArchiveDigest), raw)
	if err != nil {
		return err
	}
	if err := replaceSealed(r.scopePath(scope), r.root, fileDocumentApproval, sealed); err != nil {
		return err
	}
	return removeIfExists(filepath.Join(r.scopePath(scope), fileDocumentApprovalAudited))
}

// RewriteDocumentSeal reads the pending (pending true) or published document
// approval seal, applies change, and seals the result in place exactly as the
// repository seals one. The result must meet only the structural rule seals
// were written under before the source id, source name, and media type rules
// were tightened, so a test can place on disk the seal an earlier release
// wrote. Rewriting the published seal drops its audited stamp when
// dropAudited is set, so its publication audit has to be recovered. This file
// is compiled only into the portable import tests.
func (r *Repository) RewriteDocumentSeal(scope Scope, pending, dropAudited bool, change func(*DocumentApproval)) error {
	if err := r.available(); err != nil {
		return err
	}
	body, published, err := r.publishedBody(scope)
	if err != nil {
		return err
	}
	if !published {
		return ErrNotPublished
	}
	name := fileDocumentApproval
	if pending {
		name = fileDocumentApprovalPending
	}
	approval, ok, err := r.readDocumentApproval(scope, body.SnapshotDigest, name)
	if err != nil {
		return err
	}
	if !ok {
		return ErrNotPublished
	}
	change(&approval)
	if !storedDocumentApproval(scope, approval) {
		return ErrScope
	}
	raw, err := json.Marshal(approval)
	if err != nil {
		return ErrCorrupt
	}
	sealed, err := sealWith(r.key, documentApprovalAAD(scope, approval.ArchiveDigest), raw)
	if err != nil {
		return err
	}
	if err := replaceSealed(r.scopePath(scope), r.root, name, sealed); err != nil {
		return err
	}
	if dropAudited && !pending {
		return removeIfExists(filepath.Join(r.scopePath(scope), fileDocumentApprovalAudited))
	}
	return nil
}
