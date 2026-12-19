package domain

import (
	"strings"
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
