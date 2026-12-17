// Package portableimport builds a deterministic preview of portable core records.
//
// Stage verifies the archive with portabledata before it accepts any record.
// Accepted records keep the source system, dataset, entity, and original ID.
// The same facts stage once; a later export of those facts is unchanged, and a
// different projection conflicts without replacing the stored one. Malformed
// records, unsupported records, duplicate identities, and missing dependencies
// are reported. Nothing in this package writes domain rows, trust or billing
// ledgers, file bytes, audit history, or module schemas.
//
// Destination matter walls, attorney-only redaction, and file authorization are
// not evaluated here. A withheld reference is kept without a hidden ID.
// CommitAllowed is always false. Transactional commit, durable recovery, and
// the administrator preview are later work.
package portableimport
