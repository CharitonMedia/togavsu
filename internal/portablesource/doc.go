// Package portablesource binds one staged portable archive to independent
// source evidence.
//
// Confirm checks the authenticated administrator and the install firm before
// it reads an import profile, an evidence revision, or the staged digest.
// Manifest claims, a caller-supplied digest, and a verified flag are not
// inputs. The bound source system and dataset are copied from the evidence
// record. A conflicting or superseded revision does not replace a stored
// association. The association is sealed with the core field key. Its audit
// row names the digest, firm, profile, evidence reference, and administrator,
// and it does not contain the evidence payload.
//
// CommitAllowed stays false. This package does not write domain rows and it
// has no HTTP route. The destination firm is the settings value firm.name.
// The install has no firm UUID, so a renamed firm fails closed against an
// association stored under the previous name.
package portablesource
