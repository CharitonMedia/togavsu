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
