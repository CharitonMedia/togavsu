// Package portabledocumentcommit writes one explicitly approved portable original.
//
// Commit recovers a missing approval audit before the file transaction, then
// holds the evidence and scope exclusion until that transaction finishes.
// Under that exclusion it rechecks, without trusting the caller for an archive,
// source id, or destination, the exact approval revision, the caller's current
// authority, the original approver's current authority, the destination matter
// and folder permission, and the verified original still staged for that upload.
// The file service then stores that original, its provenance, and its audit in
// one transaction. The same check runs again inside that transaction, so a
// concurrent cancel, replacement, or revocation rolls the write back.
//
// A bearer caller is decided from its stored API token, not from the scopes
// it authenticated with. Inside the file transaction, on the first write and
// on both replay exits, the token row is read FOR SHARE before the user and
// folder rows: a token revoked, stripped of files:write, or no longer the
// caller's is refused, and a revocation that arrives later waits for the
// commit.
//
// A signed-in caller is decided from the browser session it authenticated
// with, under identity's rule for a signed-in request: the session must exist,
// belong to the caller, not be signed out or deleted, and not be past its
// absolute or idle expiry. That is checked before the upload or approval is
// read, and again inside the file transaction on the first write and on both
// replay exits, where the session row is read FOR SHARE before the user and
// folder rows. A sign-out or session deletion that arrives later waits for the
// commit. Expiry is measured at a clock read after the session, user and
// folder locks are all held, again after the in-transaction recheck, and, on a
// replay, again after the stored original is verified, so a session that
// expires while the commit waits or works is refused.
//
// The caller is checked before the upload or approval is read, and the
// commit can then wait on staging locks and row locks. A refusal that
// describes the approval (missing, unverified, stale, replaced, conflicting,
// cancelled, or unreadable) is returned only if the caller passes that same
// check again once the wait and the staging exclusion are over. A caller whose
// role, account, token, or session ended meanwhile gets the uniform
// unavailable response.
//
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
