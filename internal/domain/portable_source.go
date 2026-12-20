package domain

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// maxPortableSourceLabel is the longest source system or dataset name, in
// bytes, that portable source registration accepts.
const maxPortableSourceLabel = 1 << 8

// PortableSourceLabel reports whether value can be a portable source system
// or dataset name. The upload form, source evidence intake, the stored matter
// mapping, matter-file placement, and the file writer's provenance all use
// this one rule, so a dataset ID an administrator can stage and confirm can
// always be imported under that same ID.
//
// The name is an opaque label. It is stored and compared exactly as entered
// and is never a path, an object key, or part of a file name, so a name such
// as "Firm Export" or "Smith/2019" is accepted unchanged. An empty name, a
// name longer than registration allows, leading or trailing white space, a
// control character (a NUL, tab, or newline included), or bytes that are not
// UTF-8 are refused. Source file, version, and matter ids keep their own
// stricter token rules.
func PortableSourceLabel(value string) bool {
	if value == "" || len(value) > maxPortableSourceLabel || strings.TrimSpace(value) != value || !utf8.ValidString(value) {
		return false
	}
	return !strings.ContainsFunc(value, unicode.IsControl)
}
