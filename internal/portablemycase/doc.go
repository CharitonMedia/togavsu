// Package portablemycase reads a MyCase export without guessing fields.
//
// MyCase documents a Contacts CSV, a Cases CSV, and a full-backup ZIP in
// "Migrating out of MyCase"
// (https://supportcenter.mycase.com/en/articles/9370346-migrating-out-of-mycase).
// That article names the backup areas and the items the backup leaves out. It
// does not publish column headers or ZIP paths.
//
// A header-only inspection of a preserved export confirmed three native
// filenames and a column subset. people.csv can contain MyCase ID, First Name,
// Middle Name, Last Name, Company, Work Phone, Home Phone, Mobile Phone, and
// Archived. companies.csv can contain MyCase ID, Company, and Archived.
// cases.csv can contain MyCase ID, Open Date, and Practice Area, and it can
// repeat the Lead Attorney and Originating Attorney headers. Those names are
// a subset. A column's presence does not establish how its values are encoded
// or that the export is complete.
//
// This package maps MyCase ID as text on those three areas, and the basic
// person fields other than Company. Company on a person, case dates, practice
// area, and attorney headers stay unresolved. Repeated mapped headers are
// ambiguous and are not chosen. Repeated unsupported headers do not block the
// mapped fields. Diagnostics use area codes, positions, and reason codes.
// Unverified cells are not copied into the result. Each mapped row, unresolved
// position, and diagnostic is counted before it is kept, and decoded bytes are
// counted across every member.
// Nothing here writes a domain record.
package portablemycase
