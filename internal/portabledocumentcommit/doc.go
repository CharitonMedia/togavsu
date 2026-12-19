// Package portabledocumentcommit writes one explicitly approved portable original.
//
// The people are authorized once, in the request's preflight, and that
// decision holds for the whole request. Before any staged data is read, the
// caller must be a current trusted administrator of this installation
// (active, not required to change password, admin role, stored user row)
// with a live credential it owns: a browser session that is not signed out,
// deleted, or past its absolute or idle expiry, or an API token that is not
// revoked and holds files:write both as it authenticated and as it is stored.
// As soon as the stored approval names its destination and approver, the
// caller's permission to add a file there, including matter walls, and then
// the original approver's current authority and permission for that same
// destination, including matter walls, complete that decision. Nothing later
// in the request reads either person's session, token, user row, role,
// account state, or scopes again to decide whether it may continue, whether
// the caller and the approver are the same person or not: a sign-out,
// expiry, revocation, deactivation, or role change of either that lands
// while the request runs lets it finish, revalidation, write, replay and
// result alike. Every request that starts afterwards is refused.
//
// What is written is a separate decision, and it is checked throughout.
// Commit recovers a missing approval audit before the file transaction, then
// holds the evidence and scope exclusion until that transaction finishes.
// Under that exclusion it rechecks, without trusting the caller for an
// archive, source id, or destination, the exact approval revision and
// evidence, that the approval operation and its publication audit are the
// ones preflight decided (same approver), the destination's placement and
// matter walls, and the verified original still staged for that upload. The
// file service then stores that original, its provenance, and its audit in
// one transaction. The same check runs again inside that transaction, with
// the destination folder row locked, so a concurrent cancel, replacement, or
// folder move or deletion rolls the write back or waits for it. Both replay
// exits make that decision in their own transaction before they return a
// stored file. The file service's own placement and matter-wall rule for a
// new or replayed file still applies, to the caller as it authenticated.

// Source file and version ids and the declared media type follow one rule at
// planning, staging, approval, both file writers, and replay
// (domain.PortableSourceID, domain.PortableMediaType), so nothing is approved
// that cannot be committed. A seal written before that rule, under the looser
// earlier one, stays readable so its abandonment, cancellation, expiry and
// publication audit can finish, but it is refused as stale here and by
// revalidation (portableimport.CommittableDocumentApproval).
//
// The same approved original is replayed without another file, provenance row,
// or audit row. A different original for that source identity fails closed.
// An existing file is never overwritten.
//
// A new original is an arrival: after its transaction has durably committed,
// the file service runs the normal file.version_created subscriber, so Doc
// Tender processes it once (PRD 8.21, internal/files/CONTRACT.md). A replay or
// a rollback is not notified. The commit must own its transaction; a call
// inside one is refused before anything is read or stored.
//
// The caller supplies the upload's firm and job and the approval revision.
// Approval itself still cannot commit: its grant keeps CommitAllowed false,
// and this package is the only writer. There is no HTTP route.
package portabledocumentcommit
