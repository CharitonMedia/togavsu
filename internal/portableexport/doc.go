// Package portableexport writes a contacts archive in the portable data format.
//
// The archive is a ZIP the existing verifier can check offline: manifest header,
// canonical JSONL, stable contact ids, a bundled schema, checksums and an
// explicit partial coverage status. This package does not read the database and
// does not change Contacts CSV or TOGAVBK1 backups.
//
// Completeness stays partial. matter_parties are omitted so this contacts-only
// archive does not publish matter ids without a matters stream, and
// practice_records contact copies are not compared here. Unknown coverage must
// not be reported as complete. A later projection can narrow those warnings
// after the integration lead reconciles those sources.
//
// Shared wiring belongs to the integration lead. Leave internal/portabledata
// to #260. Do not add a migration, route, or audit call in this package.
// Proposed call site: a practice service method that lists contacts with
// ListContacts, then CurrentEmails, CurrentPhones, CurrentAddresses, ListTags
// and CustomFields. Use the same visible-contact set as the Contacts CSV for
// contact-type custom fields: a link the caller cannot read is withheld with
// an empty value and no hidden id. Pass an identifier only when the authorized
// projection already holds readable plaintext. Staff redaction hides whether
// an identifier exists, so that case stays Included false and does not add a
// warning. A sensitive reader whose plaintext cannot be recovered sets
// Identifier.Unavailable. Pass SourceIdentity from the firm's authorized
// dataset record; do not invent it in this package. Record the export audit
// from the service after WriteContacts returns nil. Give WriteContacts the
// caller's unpublished encrypted sink. Discard that sink when WriteContacts
// returns an error. Do not write a temporary ZIP or send archive bytes on an
// HTTP response from this package.
//
// AC-003, AC-006, AC-036, AC-038 and AC-039 constrain this slice. The writer
// publishes only the projection it is given, writes no trust ledger, module
// schema or file bytes, and keeps withheld references free of hidden ids.
// Those criteria are not accepted for the product.
package portableexport
