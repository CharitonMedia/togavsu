// Package portabledocumentapproval is the administrator approval for one
// verified portable original.
//
// Approve binds the installation and upload scope, the staged archive digest,
// the verified source profile and evidence, the exact source file and version
// and its digest, and the reviewed destination matter, folder, and display
// name. Those source facts are read from the staged archive through the
// document planner. Revalidate checks that same revision again, with the
// caller's current authority, the original approver's current authority, and
// the current destination permission, including matter walls.
//
// An approval audit value is revision, profile, evidence, evidence_revision,
// and binding. binding is the published source-association audit id. The
// approval value does not include the display name, the original digest, or
// the archive bytes. CommitAllowed stays false and DomainWrites stays zero.
// There is no HTTP route and no destination file write. The document commit
// service is the writer: it calls Revalidate, then AuthorizeCommit while it
// holds the staging exclusion, and it stores the original only through the
// file service.
package portabledocumentapproval
