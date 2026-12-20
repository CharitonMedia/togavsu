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
// cases.csv can contain Case/Matter Name, MyCase ID, Open Date, and Practice
// Area, and it can repeat the Lead Attorney and Originating Attorney headers.
// documents.csv can contain Name, Case Name, MyCase ID, and Versions; its
// MyCase ID is the document's, not the case's. No client column was
// confirmed. Those names are a subset. A column's presence does not establish
// how its values are encoded or that the export is complete.
//
// This package maps MyCase ID as text on those three areas, the basic person
// fields other than Company, and a case's Case/Matter Name and Practice Area
// text under exactly those headers. Company on a person, case dates, attorney
// headers, and documents.csv stay unresolved; a case is never joined to a
// document or a contact by name. Repeated mapped headers are
// ambiguous and are not chosen. Repeated unsupported headers do not block the
// mapped fields. Diagnostics use area codes, positions, and reason codes.
// Unverified cells are not copied into the result. Each mapped row, unresolved
// position, and diagnostic is counted before it is kept, and decoded bytes are
// counted across every member.
// Nothing here writes a domain record.
//
// BuildPreview projects mapped contact and company rows into a partial
// canonical contacts stream, and mapped case rows into a partial canonical
// matters stream. The stream id is the MyCase area, a colon, and the MyCase ID
// unchanged, so a person and a company may share a MyCase ID and a case keeps
// its own id. A person's full_name is the nonempty mapped name parts in given,
// middle, and family order, separated by one space. A company's full_name is
// the mapped Company cell. Phone text and archived text stay out of that
// archive: the export does not establish their encoding, and a phone row would
// need a source identity the export does not provide. A case contributes its
// MyCase ID, its trimmed Case/Matter Name as title, its trimmed Practice Area
// as a source practice_area label, and a client reference withheld with
// reason source_client_unavailable, the form the staged matter rules take for
// a required reference the source cannot supply. Open Date and the attorney
// headers stay unresolved, so the archive does not invent an opened date,
// client role, destination status, access grant, or matter wall, and it does
// not write a matter party. Each kept case reports the unavailable client and
// the unestablished party link as separate gaps, and a missing or unsupported
// title or practice area as its own gap. The archive repeats each of those
// reasons once, without source cell text.
// Other areas are reported and are not
// canonical records. Caller-supplied source metadata is copied and is not
// treated as verified. The archive does not post or approve domain rows.
package portablemycase
