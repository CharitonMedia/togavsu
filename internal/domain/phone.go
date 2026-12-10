package domain

import (
	"errors"
	"regexp"
)

// ErrPhone is returned when a phone number is not E.164.
var ErrPhone = errors.New("invalid phone")

var e164 = regexp.MustCompile(`^\+[1-9][0-9]{1,14}$`)

// ParseE164 returns a canonical E.164 phone number.
func ParseE164(s string) (string, error) {
	if !e164.MatchString(s) {
		return "", ErrPhone
	}
	return s, nil
}

// e164Lookup is the strict form a phone lookup takes (CORE-43): a plus, a nonzero
// country code digit and 7 to 15 digits in all.
var e164Lookup = regexp.MustCompile(`^\+[1-9][0-9]{6,14}$`)

// ValidLookupE164 reports whether s is a full E.164 number a phone lookup accepts.
func ValidLookupE164(s string) bool { return e164Lookup.MatchString(s) }

// NormalizePhone reads a stored phone number in the forms people type it and returns its
// E.164 form, or false when it can't. Spaces, dashes, dots and brackets are dropped. A
// number that starts with a plus keeps its country code. Ten digits are a US or Canada
// number (+1), and eleven digits starting with 1 are the same with the 1 typed.
func NormalizePhone(s string) (string, bool) {
	plus := false
	digits := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c >= '0' && c <= '9':
			digits = append(digits, c)
		case c == '+' && len(digits) == 0 && !plus:
			plus = true
		case c == ' ' || c == '-' || c == '.' || c == '(' || c == ')' || c == '\t':
		default:
			return "", false
		}
	}
	out := string(digits)
	switch {
	case plus:
		out = "+" + out
	case len(digits) == NANPNationalDigits:
		out = "+1" + out
	case len(digits) == NANPNationalDigits+1 && digits[0] == '1':
		out = "+" + out
	default:
		return "", false
	}
	if !e164Lookup.MatchString(out) {
		return "", false
	}
	return out, true
}
