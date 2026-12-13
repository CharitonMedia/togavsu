package adapters

import (
	"encoding/json"
	"errors"
	"strconv"
	"strings"
)

const decimalBase = 2 * 5
const centDigits = 1 + 1

var errAmount = errors.New("lawpay: enter an amount like 250 or 250.00")

// ParseDollars reads an amount a person typed (250, 250.5, 250.00, $1,250.00) into whole
// cents without floating point. A negative amount, more than two decimals or anything
// else is refused.
func ParseDollars(s string) (int64, error) {
	s = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(s), "$"))
	s = strings.ReplaceAll(s, ",", "")
	if s == "" {
		return 0, errAmount
	}
	whole, frac, dot := strings.Cut(s, ".")
	if whole == "" {
		whole = "0"
	}
	if dot && (frac == "" || len(frac) > centDigits) {
		return 0, errAmount
	}
	for len(frac) < centDigits {
		frac += "0"
	}
	w, err := ParseCents(whole)
	if err != nil {
		return 0, errAmount
	}
	f, err := ParseCents(frac)
	if err != nil {
		return 0, errAmount
	}
	if w > (1<<62)/100 {
		return 0, errAmount
	}
	return w*100 + f, nil
}

// plainDollars formats cents as 1234.56 for a form field.
func plainDollars(c int64) string {
	return strconv.FormatInt(c/100, decimalBase) + "." + leftPad(strconv.FormatInt(c%100, decimalBase))
}

func leftPad(s string) string {
	if len(s) < centDigits {
		return "0" + s
	}
	return s
}

// FormatDollars displays integer cents without a floating-point conversion.
func FormatDollars(c int64) string { return "$" + plainDollars(c) }

// ErrCents is an amount that is not a non-negative whole number of cents.
var ErrCents = errors.New("adapters: an amount is a non-negative whole number of cents")

// ParseCents reads an integer number of cents. A fraction, a sign, an exponent or anything
// else that isn't digits is refused, so no amount is ever converted through dollars.
func ParseCents(s string) (int64, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, ErrCents
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return 0, ErrCents
		}
	}
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return 0, ErrCents
	}
	return v, nil
}

// ParseCentsJSON reads a cents value that arrives as a JSON number or a JSON string. An
// absent value is zero.
func ParseCentsJSON(raw json.RawMessage) (int64, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return 0, nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return ParseCents(s)
	}
	return ParseCents(string(raw))
}
