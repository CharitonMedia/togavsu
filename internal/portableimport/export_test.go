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
