// Package portableimport builds a deterministic preview of portable core records.
//
// Stage copies the supplied archive once and checks that snapshot. Declaration
// checks use portabledata.VerifyCoreSchemas. Record-shape checks are separate
// and do not treat a self-declared source system or dataset as an authorized
// binding. A store holds one job until a verified binding exists, so a second
// archive cannot merge into it or read its projections.
//
// Caller-visible results omit record projections, archive member paths, and
// unrecognized source text. Store keeps one job in process memory. Repository
// persists the verified snapshot and that preview as AES-256-GCM bytes bound
// to an authorized owner and job, using the core field key, so a later process
// can replay the preview. Manifest source fields stay unverified claims.
// The same seal stores an import profile, an independent evidence revision,
// and one association from the staged digest to that evidence. This package
// does not decide that the association is authorized.
// CommitAllowed is always false. This package does not write domain rows,
// ledgers, file bytes, audit history, or module schemas, and it has no
// approval route. A contact approval and a single-original document approval
// may be sealed beside the association. Neither seal authorizes a commit or
// writes a destination file.
//
// The settings registry has no retention lifetime for this staging. Cleanup
// removes sealed jobs, cancellation markers, and unpublished partials strictly
// older than a caller-supplied cutoff. No core sweep calls Cleanup. A registry
// key and that sweep are the remaining lifecycle wiring. Persistence is files
// on the core data volume, not a schema migration: MigrationRanges has no
// portable-import block, and the integration lead owns any future number.
package portableimport
