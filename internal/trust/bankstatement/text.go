package bankstatement

import (
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

func decodeCP1252(b []byte) string {
	var sb strings.Builder
	sb.Grow(len(b))
	for _, c := range b {
		switch {
		case c < 0x80:
			sb.WriteByte(c)
		case c < 0xA0:
			sb.WriteRune(cp1252Rune(c))
		default:
			sb.WriteRune(rune(c))
		}
	}
	return sb.String()
}

func decodeLatin1(b []byte) string {
	var sb strings.Builder
	sb.Grow(len(b))
	for _, c := range b {
		sb.WriteRune(rune(c))
	}
	return sb.String()
}

// unBOM strips a byte order mark. A UTF-16 file is decoded to UTF-8; ok reports whether
// the result is already text (UTF-8 or UTF-16 with a BOM).
func unBOM(b []byte) (text []byte, utf bool) {
	switch {
	case len(b) >= 3 && b[0] == 0xEF && b[1] == 0xBB && b[2] == 0xBF:
		return b[3:], true
	case len(b) >= 2 && b[0] == 0xFF && b[1] == 0xFE:
		return []byte(decodeUTF16(b[2:], false)), true
	case len(b) >= 2 && b[0] == 0xFE && b[1] == 0xFF:
		return []byte(decodeUTF16(b[2:], true)), true
	}
	return b, false
}

func decodeUTF16(b []byte, bigEndian bool) string {
	u := make([]uint16, 0, len(b)/2)
	for i := 0; i+1 < len(b); i += 2 {
		if bigEndian {
			u = append(u, uint16(b[i])<<8|uint16(b[i+1]))
		} else {
			u = append(u, uint16(b[i+1])<<8|uint16(b[i]))
		}
	}
	return string(utf16.Decode(u))
}

// decodeLoose reads bytes with no declared character set: UTF-8 when valid, else
// Windows-1252, which is what US bank exports without a header use.
func decodeLoose(b []byte) string {
	b, _ = unBOM(b)
	if utf8.Valid(b) {
		return string(b)
	}
	return decodeCP1252(b)
}

// decodeEntities replaces the XML and SGML character references OFX uses. An & that
// starts no known reference stays as it is, since SGML files often carry a bare &.
func decodeEntities(s string) string {
	if !strings.Contains(s, "&") {
		return s
	}
	var sb strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] != '&' {
			sb.WriteByte(s[i])
			continue
		}
		end := strings.IndexByte(s[i:], ';')
		if end < 2 || end > 10 {
			sb.WriteByte('&')
			continue
		}
		name := s[i+1 : i+end]
		if r, ok := entity(name); ok {
			sb.WriteRune(r)
			i += end
			continue
		}
		sb.WriteByte('&')
	}
	return sb.String()
}

func entity(name string) (rune, bool) {
	switch name {
	case "amp":
		return '&', true
	case "lt":
		return '<', true
	case "gt":
		return '>', true
	case "quot":
		return '"', true
	case "apos":
		return '\'', true
	case "nbsp":
		return ' ', true
	}
	if len(name) > 1 && name[0] == '#' {
		base, digits := 10, name[1:]
		if digits[0] == 'x' || digits[0] == 'X' {
			base, digits = 16, digits[1:]
		}
		var n rune
		if digits == "" {
			return 0, false
		}
		for _, c := range digits {
			var d rune
			switch {
			case c >= '0' && c <= '9':
				d = c - '0'
			case base == 16 && c >= 'a' && c <= 'f':
				d = c - 'a' + 10
			case base == 16 && c >= 'A' && c <= 'F':
				d = c - 'A' + 10
			default:
				return 0, false
			}
			n = n*rune(base) + d
			if n > utf8.MaxRune {
				return 0, false
			}
		}
		return n, true
	}
	return 0, false
}

// cp1252Rune maps Windows-1252 bytes 0x80 to 0x9F. The other bytes above 0x7F are the
// same as Latin-1. The five unassigned bytes map to the matching C1 code point, as
// browsers do.
func cp1252Rune(c byte) rune {
	table := [32]rune{
		0x20AC, 0x0081, 0x201A, 0x0192, 0x201E, 0x2026, 0x2020, 0x2021,
		0x02C6, 0x2030, 0x0160, 0x2039, 0x0152, 0x008D, 0x017D, 0x008F,
		0x0090, 0x2018, 0x2019, 0x201C, 0x201D, 0x2022, 0x2013, 0x2014,
		0x02DC, 0x2122, 0x0161, 0x203A, 0x0153, 0x009D, 0x017E, 0x0178,
	}
	return table[c-0x80]
}
