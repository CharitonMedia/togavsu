// Package portablesource binds one staged portable archive to independent
// source evidence.
//
// Confirm checks the authenticated administrator and the install firm before
// it reads an import profile, an evidence revision, or the staged digest.
// Manifest claims, a caller-supplied digest, and a verified flag are not
// inputs. The bound source system and dataset are copied from the evidence
// record. Registration alone does not establish review. An administrator
// explicitly records a review of the sealed revision's identity and payload
// digest for one profile and staged archive before confirmation can use it.
// Publication also checks that at least one reviewer still administers the
// installation. A replacement review appends a separate audit entry.
// A conflicting or superseded revision
// does not replace a stored association. The association is sealed with the core field key. Its audit
// row names the digest, firm, profile, evidence reference, and administrator,
// and it does not contain the evidence payload.
//
// Confirmation holds the evidence-reference lock and the staging scope lock,
// in that order after the repository root lock, while it rechecks the current
// revision and publishes the association. Registration uses that same evidence
// lock. An intent audit row is written before publication and a separate
// published row is written after it. Neither row is deleted or rewritten. A
// restart finishes a pending publication or appends the missing published row
// before the association is returned. CommitAllowed stays false. This package
// does not write domain rows and it has no HTTP route. The destination
// identity is the installation id stored in the staging repository. It is
// not the editable firm name. This branch has not been released, and earlier
// commits on it addressed associations by that name. There is no on-disk
// migration from those names. Another administrator can finish a pending
// operation only when a grant names that actor, installation, owner, job,
// and operation. Core has no such grant, so takeover is refused. The
// initiating administrator can retry. The original intent row stays as
// written.
package portablesource
