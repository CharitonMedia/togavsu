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
//     name and arrived_name may be present and are ignored.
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
// The authorized file service cannot take this preparation yet. Create and
// SaveVersion assign new version numbers and do not accept a declared digest
// or a pinned archive. Create also requires a display name, which this package
// does not carry. Link accepts conversion_of, grouped_photo_source, and
// attachment, while the archive stores conversion_of, photos_of, and
// email_attachment. Portable import staging marks file versions not applicable
// and does not read their bytes. Prepare does not call either package, write
// domain rows, or copy bytes to disk.
package portabledocuments
