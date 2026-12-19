package domain

import (
	"mime"
	"strings"
	"unicode"
	"unicode/utf8"
)

// maxPortableSourceLabel is the longest source system or dataset name, in
// bytes, that portable source registration accepts.
const maxPortableSourceLabel = 1 << 8

// PortableSourceLabel reports whether value can be a portable source system
// or dataset name. Source registration, archive staging, document approval,
// and the file writer all use this one rule, so a name that can be approved
// can always be committed.
//
// The name is an opaque label. It is stored and compared exactly as approved
// and is never a path, an object key, or part of a file name, so a name such
// as "Legacy DMS", "Smith/2019", or `Legacy\DMS` is accepted unchanged. An
// empty name, a name longer than registration allows, leading or trailing
// white space, a control character (a NUL, tab, or newline included), or
// bytes that are not UTF-8 are refused. An archive manifest naming such a
// source is read as naming none. Source file and version ids keep their own
// stricter token rules.
func PortableSourceLabel(value string) bool {
	if value == "" || len(value) > maxPortableSourceLabel || strings.TrimSpace(value) != value || !utf8.ValidString(value) {
		return false
	}
	for _, r := range value {
		if r < ' ' || r == '\u007f' {
			return false
		}
	}
	return true
}

// maxPortableSourceID is the longest source file or version id, in bytes. The
// file writer has always refused a longer one, and the version history key
// holds two of them beside the installation, system, and dataset names, so a
// longer bound could pass approval and still fail the index.
const maxPortableSourceID = 1<<8 - 1

// PortableSourceID reports whether value can be a portable source file or
// version id. The document planner, archive staging, document approval, both
// file writers, and the replay lookup all use this one rule, so an id that can
// be approved can always be committed and replayed.
//
// The id is also a segment of the archive member path
// documents/<file>/<version>/original, so it is ASCII letters, digits, '.',
// '_', and '-' only, is not "." or "..", and is 1 to 255 bytes long.
func PortableSourceID(value string) bool {
	if value == "" || value == "." || value == ".." || len(value) > maxPortableSourceID {
		return false
	}
	for i := 0; i < len(value); i++ {
		switch c := value[i]; {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '.', c == '_', c == '-':
		default:
			return false
		}
	}
	return true
}

// PortableMediaType reports whether value can be the declared media type of a
// portable original. Document approval, the importer, and both file writers
// use this one rule, so a media type that can be approved can always be
// stored. Provenance keeps the declared text unchanged.
//
// The value is 1 to 255 bytes of UTF-8 with no control character, and parses
// as a media type with one type and one subtype. Parameter white space, as in
// "text/plain; charset=utf-8", is accepted; a tab is a control character and
// is refused.
func PortableMediaType(value string) bool {
	if value == "" || len(value) > maxPortableSourceID || !utf8.ValidString(value) {
		return false
	}
	for _, r := range value {
		if unicode.IsControl(r) {
			return false
		}
	}
	parsed, _, err := mime.ParseMediaType(value)
	if err != nil {
		return false
	}
	kind, subtype, ok := strings.Cut(parsed, "/")
	return ok && kind != "" && subtype != "" && !strings.Contains(subtype, "/")
}
