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
// Sensitive approval bytes stay in the encrypted staging seal. The audit row
// records the revision and the binding coordinates, not projections, names, or
// identifiers from inside a contact. CommitAllowed stays false. There is no
// HTTP route and no domain write. Wider entities stay outside this boundary.
// A later transactional writer is expected to call Revalidate and to insert
// only the granted contacts through the normal contact service.
package portableapproval
