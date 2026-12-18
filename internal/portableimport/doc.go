// Package portableimport builds a deterministic preview of portable core records.
//
// Stage copies the supplied archive once and checks that snapshot. Declaration
// checks use portabledata.VerifyCoreSchemas. Record-shape checks are separate
// and do not treat a self-declared source system or dataset as an authorized
// binding. A store holds one job until a verified binding exists, so a second
// archive cannot merge into it or read its projections.
//
// Caller-visible results omit record projections, archive member paths, and
// unrecognized source text. Caller authorization and encrypted durable staging
// are follow-up work. CommitAllowed is always false. This package does not
// write domain rows, ledgers, file bytes, audit history, or module schemas.
package portableimport
