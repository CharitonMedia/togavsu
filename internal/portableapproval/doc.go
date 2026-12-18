// Package portableapproval is the contacts-only import approval boundary.
//
// Approve binds an explicit preview revision. That revision is the SHA-256 of
// the sealed archive digest, the verified source profile and evidence binding,
// the selected ready contact projections, and the destination contract this
// process can actually read. Revalidate checks that same revision again, with
// the caller's current authority and the original approver's current authority.
//
// There is no destination map from a source contact id onto an existing
// contact row, and no per-row version to read. Contacts that name a source
// user, module, workflow, or custom-field definition are denied as unmapped.
// The destination facts in the revision are the portable contacts schema hash
// from portabledata and the contacts table version last changed by migration
// 2150_contact_creation_provenance.sql. This package does not invent row ids
// or row versions to fill that gap.
//
// Sensitive approval bytes stay in the encrypted staging seal. An approval
// audit value is `revision`, `profile`, `evidence`, `evidence_revision`, and
// `binding`. `binding` is the published source-association audit id. That row
// holds the verified source system, dataset, and evidence revision, and it
// remains after the staging scope is cancelled or removed. Approval and
// revalidation require that publication row to exist and match the sealed
// binding. The original administrator's source retry appends a missing row.
// Until that row matches, approval returns an error and does not publish
// a contact seal. The approval
// value does not include evidence payload, contact names, source contact ids,
// or the dataset id. An older intent whose value is the JSON binding, or only
// the preview revision, is accepted when it matches the seal and is not
// rewritten. CommitAllowed stays false. There is no
// HTTP route and no domain write. Wider entities stay outside this boundary.
// A later transactional writer is expected to call Revalidate and to insert
// only the granted contacts through the normal contact service.
package portableapproval
