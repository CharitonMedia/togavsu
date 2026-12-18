// Package portablecommit writes an explicitly approved new-contacts migration.
//
// Commit recovers a missing approval audit before the contact transaction, then
// holds the evidence and scope exclusion until that transaction finishes.
// Under that exclusion it rechecks, without writing, the exact selection and
// revision, the caller's current authority, the original approver's current
// authority, the verified source and evidence binding, and the destination
// contacts schema this process can read. The contact transaction then reserves the
// verified installation, source system, dataset, entity, and source id, and in
// that same transaction writes a new contact through the practice contact
// service, the provenance row, and the commit audit.
//
// The same approved projection is replayed without another contact, provenance
// row, or audit row. A different projection for that source identity, or a
// destination contact that no longer matches the approved facts, fails closed.
// An existing contact is never overwritten or linked by name, email, or phone.
//
// Projections that carry a source user, module, workflow, custom field, withheld
// history, or any other field the contact service cannot store are refused.
// Source created_at and updated_at stay on the provenance row; the contact
// service assigns destination identity and timestamps. No route, notification,
// matter, user, or access grant is written. Approval itself still cannot commit:
// its grant keeps CommitAllowed false, and this package is the only writer.
package portablecommit
