// Package portabledocuments validates original file versions and renditions
// inside a portable business archive.
//
// Validation is read-only. The caller supplies one immutable archive and keeps
// it unchanged for the whole call. This package does not open ordinary files
// and does not try to prove that a mutable source stayed still. It reuses the
// merged portable schema check on that input, then pairs file, version, and
// rendition records with the archive members and their checksums. Results keep
// digests, sizes, and record IDs. They do not keep archive payloads, display
// names, or incoming names.
//
// The archive contract already fixes the member layout
// documents/<file-id>/<version-id>/original and
// documents/<file-id>/<version-id>/renditions/<rendition-id>, the member
// metadata of media type, size, checksum, and timestamp, typed references
// {"entity","id"}, withheld references that carry a reason and no ID, and
// manifest completeness plus exclusions. The record fields below are the
// remaining shape this package needs. They are a proposal for the integration
// lead, not a published schema.
//
//   - files: id, current_version, optional matter, contact, and folder.
//     name and arrived_name may be present. Only PlaceMatterFiles reads name,
//     and no result serializes it.
//   - file_versions: id, file, number, media_type, size_bytes, sha256,
//     saved_at, quarantined, optional member.
//   - file_renditions: id, file_version, kind, number, media_type, size_bytes,
//     sha256, made_at, optional member.
//   - file_links: id, from_file, to_file, kind.
//   - exclusions: entity file_versions, file_renditions, or documents; id;
//     reason. A documents exclusion uses an empty id and withholds every
//     document byte. Reasons are tokens such as quarantined, unavailable,
//     and not_requested.
//   - A withheld reference is {"withheld":"<reason>"} and is valid only where
//     the reference itself is optional.
//
// Quarantined or excluded bytes stay closed on this pass. A declared original
// or rendition above the read ceiling fails without a second read.
//
// Prepare runs those same checks on the same input. A successful preparation
// carries original version order, metadata, file links, and exclusions.
// OpenOriginal reads one verified original from that pinned archive and checks
// its digest again. Excluded originals and rendition bytes stay closed. The
// result keeps digests, sizes, and record IDs. It does not keep payloads,
// display names, incoming names, or member paths.
//
// Create and SaveVersion assign new version numbers and do not accept a
// declared digest or a pinned archive. Create also requires a display name,
// which Prepare does not carry. Link accepts conversion_of,
// grouped_photo_source, and attachment, while the archive stores
// conversion_of, photos_of, and email_attachment. Portable import staging
// marks file versions not applicable and does not read their bytes. Prepare
// and Plan do not write domain rows or copy bytes to disk.
//
// Plan turns that preparation into a destination handoff. The caller supplies
// the only matter, contact, and folder destinations. A referenced id with no
// single valid destination stays on the handoff and is held. A withheld
// reference is not filled in from a mapping. Link intent is recorded only for
// an archive kind whose file-service relationship is verified, and only when
// both files are ready to insert and share one destination matter. Plan does
// not write a file, a database row, a route, a permission, or a retention change.
//
// SupportedOriginal reports the single verified source version 1 from a
// handoff and does not write. A longer history stays on Import.
// Import is the one write in this package. It accepts a handoff with exactly
// one new matter document whose originals are a contiguous verified history:
// source numbers 1, 2, 3, and so on, with no gaps, and whose current version
// is the last of them. A document with only version 1 uses the original
// single-version write. A longer history publishes every original before the
// file becomes visible. The caller supplies the reviewed destination display
// name, matter, and folder. Held documents, gaps, a current version that is
// not last, missing originals, unsupported access declarations, links,
// renditions, and contradictory or missing destinations are refused. Import
// rechecks every original through the file service and does not add a route,
// commit on its own, or write a link or a rendition.
//
// PlaceMatterFiles is the migration's file step. An administrator authorizes
// the migration once; there is no per-file review. The archive is read once.
// Each matter document whose archived matter id has a stored mapping goes
// through the same file-service write as Import, at the root of that mapped
// matter's files, under the archived file name. A source folder is not
// recreated and does not keep a file out. A file with no mapped matter, an
// unknown source matter, a contact, a withheld or contradictory original, or
// no usable name is reported by source id, source matter id, and fixed
// reason, and the other files continue. A repeated run replays files already
// stored for the same source identity. Links and renditions are counted and
// not written; a link kind the file service cannot store does not block the
// files.
//
// A matter, contact, or folder id never forms an archive path, so it follows
// the stored source-mapping rule rather than the path-token rule. That keeps
// canonical source ids such as a MyCase "matters:<MyCase ID>". File, version,
// rendition, and link ids stay strict path tokens.
package portabledocuments
