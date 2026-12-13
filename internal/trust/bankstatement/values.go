package bankstatement

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// ParseAmount reads a bank amount into cents: an optional $, thousands commas, a minus
// sign before or after the number or before the $, parentheses for a negative, and a
// trailing CR (positive) or DR (negative). Commas must group thousands (1,500.00), so
// 12,34 is an error, not 1,234. More than two decimal places are accepted only when
// the extra digits are zeros. An empty string is an error.
func ParseAmount(s string) (int64, error) { return parseAmount(s, false) }

// parseAmount is ParseAmount; with decimalComma the comma is the decimal mark and points
// group thousands (1.500,00).
func parseAmount(s string, decimalComma bool) (int64, error) {
	v := strings.TrimSpace(s)
	if v == "" {
		return 0, fmt.Errorf("the amount is empty")
	}
	notNumber := fmt.Errorf("the amount %q isn't a number", s)
	neg := false
	upper := strings.ToUpper(v)
	switch {
	case strings.HasSuffix(upper, "DR"):
		neg, v = true, strings.TrimSpace(v[:len(v)-2])
	case strings.HasSuffix(upper, "CR"):
		v = strings.TrimSpace(v[:len(v)-2])
	}
	signs, dollars := 0, 0
	if strings.HasPrefix(v, "$(") {
		dollars++
		v = v[1:]
	}
	if strings.HasPrefix(v, "(") && strings.HasSuffix(v, ")") {
		signs++
		neg, v = !neg, strings.TrimSpace(v[1:len(v)-1])
	}
prefix:
	for {
		switch {
		case strings.HasPrefix(v, "$"):
			dollars++
			v = v[1:]
		case strings.HasPrefix(v, "-"), strings.HasPrefix(v, "+"):
			signs++
			neg = neg != (v[0] == '-')
			v = v[1:]
		case strings.HasPrefix(v, "\u2212"):
			signs++
			neg = !neg
			v = v[len("\u2212"):]
		default:
			break prefix
		}
		v = strings.TrimSpace(v)
	}
	if dollars > 1 {
		return 0, notNumber
	}
	if strings.HasSuffix(v, "-") {
		signs++
		neg, v = !neg, strings.TrimSpace(strings.TrimSuffix(v, "-"))
	}
	if signs > 1 {
		return 0, fmt.Errorf("the amount %q has more than one sign", s)
	}
	mark, group := byte('.'), ","
	if decimalComma {
		mark, group = ',', "."
	}
	whole, frac, hasMark := strings.Cut(v, string(mark))
	if strings.Contains(frac, group) || (strings.Contains(whole, group) && !grouped(whole, group)) {
		return 0, notNumber
	}
	v = strings.ReplaceAll(whole, group, "")
	if hasMark {
		v += "." + frac
	}
	cents, err := parseDecimal(v, '.')
	if err != nil {
		return 0, notNumber
	}
	if neg {
		cents = -cents
	}
	return cents, nil
}

// grouped reports whether whole is digits in thousands groups: 1,500 or 12,345,678.
func grouped(whole, sep string) bool {
	parts := strings.Split(whole, sep)
	if len(parts[0]) < 1 || len(parts[0]) > 3 {
		return false
	}
	for _, p := range parts[1:] {
		if len(p) != 3 {
			return false
		}
	}
	return true
}

// parseOFXAmount reads TRNAMT or BALAMT: an optional sign and a decimal number. OFX
// allows a comma as the decimal mark, so a comma is read as one when there's no point,
// unless three digits follow it.
func parseOFXAmount(s string) (int64, error) {
	v := strings.TrimSpace(s)
	neg := false
	if strings.HasPrefix(v, "-") {
		neg, v = true, v[1:]
	} else if strings.HasPrefix(v, "+") {
		v = v[1:]
	}
	mark := byte('.')
	if !strings.Contains(v, ".") && strings.Count(v, ",") == 1 {
		mark = ','
		// 1,000 could be a thousand or one; OFX has no thousands separator, but a bank
		// that wrote one would be read a thousand times too small, so refuse it.
		if _, frac, _ := strings.Cut(v, ","); len(frac) == 3 {
			return 0, fmt.Errorf("ambiguous comma")
		}
	}
	cents, err := parseDecimal(v, mark)
	if err != nil {
		return 0, err
	}
	if neg {
		cents = -cents
	}
	return cents, nil
}

// parseDecimal reads unsigned digits with an optional decimal mark into cents.
func parseDecimal(v string, mark byte) (int64, error) {
	// maxAmountDigits keeps whole dollars inside int64 cents.
	const maxAmountDigits = 15
	whole, frac, hasMark := strings.Cut(v, string(mark))
	if whole == "" && (!hasMark || frac == "") {
		return 0, fmt.Errorf("no digits")
	}
	if !digitsOnly(whole) || !digitsOnly(frac) {
		return 0, fmt.Errorf("not a number")
	}
	whole = strings.TrimLeft(whole, "0")
	if len(whole) > maxAmountDigits {
		return 0, fmt.Errorf("too large")
	}
	if len(frac) > 2 {
		if strings.Trim(frac[2:], "0") != "" {
			return 0, fmt.Errorf("more than two decimal places")
		}
		frac = frac[:2]
	}
	for len(frac) < 2 {
		frac += "0"
	}
	n, err := strconv.ParseInt("0"+whole+frac, 10, 64)
	if err != nil {
		return 0, err
	}
	return n, nil
}

func digitsOnly(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// FormatCents writes cents as a plain dollar amount for messages, such as -1,500.00.
func FormatCents(c int64) string {
	sign := ""
	u := uint64(c)
	if c < 0 {
		sign, u = "-", uint64(-c)
	}
	whole := strconv.FormatUint(u/100, 10)
	for i := len(whole) - 3; i > 0; i -= 3 {
		whole = whole[:i] + "," + whole[i:]
	}
	return fmt.Sprintf("%s%s.%02d", sign, whole, u%100)
}

// parseOFXDate reads an OFX date: YYYYMMDD, optionally followed by HHMM or HHMMSS,
// milliseconds after a point, and a [offset:zone] bracket such as [-5:EST],
// [+5.30:IST] or [0]. It returns the calendar date as written and the instant.
func parseOFXDate(s string) (day time.Time, instant time.Time, err error) {
	v := strings.TrimSpace(s)
	bad := fmt.Errorf("%q isn't an OFX date. It should look like 20261130 or 20261130120000[-5:EST]", s)
	zone := ""
	if i := strings.IndexByte(v, '['); i >= 0 {
		if !strings.HasSuffix(v, "]") {
			return day, instant, bad
		}
		zone, v = v[i+1:len(v)-1], v[:i]
	}
	if i := strings.IndexByte(v, '.'); i >= 0 {
		if i != 14 || !digitsOnly(v[i+1:]) || len(v) == i+1 {
			return day, instant, bad
		}
		v = v[:i]
	}
	if !digitsOnly(v) || (len(v) != 8 && len(v) != 12 && len(v) != 14) {
		return day, instant, bad
	}
	num := func(a, b int) int { n, _ := strconv.Atoi(v[a:b]); return n }
	var ok bool
	if day, ok = date(num(0, 4), num(4, 6), num(6, 8)); !ok {
		return time.Time{}, instant, bad
	}
	h, m, sec := 0, 0, 0
	if len(v) >= 12 {
		h, m = num(8, 10), num(10, 12)
	}
	if len(v) == 14 {
		sec = num(12, 14)
	}
	if h > 23 || m > 59 || sec > 60 {
		return time.Time{}, instant, bad
	}
	offset, err := parseOFXOffset(zone)
	if err != nil {
		return time.Time{}, instant, bad
	}
	loc := time.FixedZone("", offset)
	instant = time.Date(day.Year(), day.Month(), day.Day(), h, m, sec, 0, loc)
	return day, instant, nil
}

// parseOFXOffset reads the part of a date bracket before the colon as hours from GMT.
// A bracket with only a zone name, such as [EST], counts as GMT.
// A fraction of one digit is tenths of an hour and of two digits is minutes, so -3.5
// and -3.30 are both three and a half hours. An empty bracket or none is GMT.
func parseOFXOffset(zone string) (int, error) {
	off, _, _ := strings.Cut(zone, ":")
	off = strings.TrimSpace(off)
	if off == "" || isLetters(off) {
		// [EST] names a zone with no offset; only the written day is used for lines.
		return 0, nil
	}
	sign := 1
	switch off[0] {
	case '-':
		sign, off = -1, off[1:]
	case '+':
		off = off[1:]
	}
	hours, frac, _ := strings.Cut(off, ".")
	if hours == "" || len(hours) > 2 || !digitsOnly(hours) || !digitsOnly(frac) || len(frac) > 2 {
		return 0, fmt.Errorf("bad offset")
	}
	h, _ := strconv.Atoi(hours)
	mins := 0
	switch len(frac) {
	case 1:
		mins = int(frac[0]-'0') * 6
	case 2:
		mins, _ = strconv.Atoi(frac)
	}
	if h > 14 || mins > 59 {
		return 0, fmt.Errorf("bad offset")
	}
	return sign * (h*3600 + mins*60), nil
}

// dateLayout is one CSV date format: the order of day, month and year and the separator.
type dateLayout struct {
	order string // three of D, M, Y (four-digit year) or y (two-digit year)
	sep   string // "" for no separator
}

// DateFormats lists the CSV date formats a mapping can name, in the order
// ProposeMapping tries them. A one-digit month or day is accepted wherever the format
// shows two, and a time after the date (such as 11/30/2026 12:00:00 AM) is ignored.
var DateFormats = []string{
	"MM/DD/YYYY", "MM/DD/YY", "YYYY-MM-DD", "YYYY/MM/DD", "YYYYMMDD",
	"MM-DD-YYYY", "MM-DD-YY", "DD/MM/YYYY", "DD/MM/YY", "DD.MM.YYYY", "DD-MM-YYYY",
}

var dateLayouts = map[string]dateLayout{
	"MM/DD/YYYY": {"MDY", "/"}, "MM/DD/YY": {"MDy", "/"},
	"YYYY-MM-DD": {"YMD", "-"}, "YYYY/MM/DD": {"YMD", "/"}, "YYYYMMDD": {"YMD", ""},
	"MM-DD-YYYY": {"MDY", "-"}, "MM-DD-YY": {"MDy", "-"},
	"DD/MM/YYYY": {"DMY", "/"}, "DD/MM/YY": {"DMy", "/"},
	"DD.MM.YYYY": {"DMY", "."}, "DD-MM-YYYY": {"DMY", "-"},
	// Spellings people type for the same formats.
	"M/D/YYYY": {"MDY", "/"}, "M/D/YY": {"MDy", "/"}, "D/M/YYYY": {"DMY", "/"}, "D/M/YY": {"DMy", "/"},
}

// canonicalDateFormat returns the DateFormats name for f, or "" when f is unknown.
func canonicalDateFormat(f string) string {
	l, ok := dateLayouts[strings.ToUpper(strings.TrimSpace(f))]
	if !ok {
		return ""
	}
	for _, name := range DateFormats {
		if dateLayouts[name] == l {
			return name
		}
	}
	return ""
}

// ParseDate reads a CSV date in one of DateFormats. A two-digit year is in 2000 to 2099.
func ParseDate(s, format string) (time.Time, error) {
	l, ok := dateLayouts[strings.ToUpper(strings.TrimSpace(format))]
	if !ok {
		return time.Time{}, fmt.Errorf("%q isn't a date format Togavsu knows", format)
	}
	v := strings.TrimSpace(s)
	bad := fmt.Errorf("%q isn't a date in the format %s", s, canonicalDateFormat(format))
	if i := strings.IndexAny(v, " T"); i > 0 {
		if !timeSuffix(v[i+1:]) {
			return time.Time{}, bad
		}
		v = v[:i]
	}
	var parts []string
	if l.sep == "" {
		if len(v) != 8 {
			return time.Time{}, bad
		}
		parts = []string{v[:4], v[4:6], v[6:]}
	} else {
		parts = strings.Split(v, l.sep)
	}
	if len(parts) != 3 {
		return time.Time{}, bad
	}
	var y, m, d int
	for i, c := range l.order {
		p := parts[i]
		if p == "" || !digitsOnly(p) {
			return time.Time{}, bad
		}
		n, _ := strconv.Atoi(p)
		switch c {
		case 'Y':
			if len(p) != 4 {
				return time.Time{}, bad
			}
			y = n
		case 'y':
			if len(p) != 2 {
				return time.Time{}, bad
			}
			y = 2000 + n
		case 'M':
			if len(p) > 2 {
				return time.Time{}, bad
			}
			m = n
		case 'D':
			if len(p) > 2 {
				return time.Time{}, bad
			}
			d = n
		}
	}
	t, ok := date(y, m, d)
	if !ok {
		return time.Time{}, bad
	}
	return t, nil
}

// timeSuffix reports whether s looks like a clock time a bank appends to a date.
func timeSuffix(s string) bool {
	s = strings.TrimSpace(s)
	if s == "" || s[0] < '0' || s[0] > '9' {
		return false
	}
	for _, r := range s {
		if !strings.ContainsRune("0123456789:.+-Z APMapm", r) {
			return false
		}
	}
	return true
}

func isLetters(s string) bool {
	for i := 0; i < len(s); i++ {
		if !(s[i] >= 'A' && s[i] <= 'Z' || s[i] >= 'a' && s[i] <= 'z') {
			return false
		}
	}
	return s != ""
}
