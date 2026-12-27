package doctender

import (
	"archive/zip"
	"encoding/xml"
	"errors"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// conversionLimitNote compares original visible text with extracted text and names
// fidelity limits. It never rewrites either text.
func conversionLimitNote(original, extracted string) string {
	var notes []string
	if strings.Contains(original, "Office") && !strings.Contains(extracted, "Office") {
		notes = append(notes, "extracted text split Office")
	}
	for _, amount := range currencyDisplayAmounts(original) {
		if !strings.Contains(extracted, amount) {
			notes = append(notes, "currency formatting for "+amount+" was not kept")
		}
	}
	if len(notes) == zero {
		return ""
	}
	return "conversion limit: " + strings.Join(notes, "; ")
}

func withConversionLimit(result, original, extracted string) string {
	note := conversionLimitNote(original, extracted)
	if note == "" {
		return result
	}
	if result == "" {
		return note
	}
	return result + "; " + note
}

// stageStatusLabel is the person-facing name of a unit status. Passed is completed;
// skipped stays skipped and is never labeled passed or completed.
func stageStatusLabel(status string) string {
	switch status {
	case unitPassed:
		return "completed"
	case unitSkipped:
		return "skipped"
	case unitFailed:
		return "failed"
	case unitPending:
		return "pending"
	default:
		return status
	}
}

func officeVisibleText(data []byte) string {
	cs, err := zipCarriers(data)
	if err != nil {
		return ""
	}
	return visibleZipText(cs)
}

// xlsxFormats maps a cell style index to its number format code.
type xlsxFormats struct {
	custom map[int]string
	xf     []int
}

func readXLSXFormats(zr *zip.Reader) xlsxFormats {
	out := xlsxFormats{custom: map[int]string{}}
	f, err := zr.Open("xl/styles.xml")
	if err != nil {
		return out
	}
	defer f.Close()
	raw, err := readCapped(f)
	if err != nil {
		return out
	}
	var styles struct {
		NumFmts []struct {
			ID   int    `xml:"numFmtId,attr"`
			Code string `xml:"formatCode,attr"`
		} `xml:"numFmts>numFmt"`
		XFs []struct {
			ID int `xml:"numFmtId,attr"`
		} `xml:"cellXfs>xf"`
	}
	if xml.Unmarshal(raw, &styles) != nil {
		return out
	}
	for _, n := range styles.NumFmts {
		out.custom[n.ID] = n.Code
	}
	for _, xf := range styles.XFs {
		out.xf = append(out.xf, xf.ID)
	}
	return out
}

func (f xlsxFormats) code(style string) string {
	id, ok := f.formatID(style)
	if !ok {
		return ""
	}
	if code, found := f.custom[id]; found {
		return code
	}
	return builtinNumFmt(id)
}

func (f xlsxFormats) formatID(style string) (int, bool) {
	if style == "" {
		return zero, false
	}
	n, err := strconv.Atoi(style)
	if err != nil || n < zero || n >= len(f.xf) {
		return zero, false
	}
	return f.xf[n], true
}

// sheetNumberFormatUnresolved reports a numeric cell whose display format cannot
// be kept: General or unstyled cells, missing or malformed styles.xml, and an
// unknown style index.
func sheetNumberFormatUnresolved(formats xlsxFormats, style string) bool {
	id, ok := formats.formatID(style)
	return !ok || id == zero
}

func sheetNumericValue(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || isNonNumericFloatWord(trimmed) {
		return false
	}
	_, err := strconv.ParseFloat(trimmed, floatBits)
	return err == nil || errors.Is(err, strconv.ErrRange)
}

func isNonNumericFloatWord(s string) bool {
	switch strings.ToLower(s) {
	case "inf", "+inf", "-inf", "infinity", "+infinity", "-infinity", "nan", "+nan", "-nan":
		return true
	}
	return false
}

func currencyDisplayAmounts(s string) []string {
	var out []string
	for i := zero; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == '$' {
			j := i + size
			if j >= len(s) || s[j] < '0' || s[j] > '9' {
				i += size
				continue
			}
			for j < len(s) && ((s[j] >= '0' && s[j] <= '9') || s[j] == ',' || s[j] == '.') {
				j++
			}
			start := i
			for start > zero {
				prev, prevSize := utf8.DecodeLastRuneInString(s[:start])
				if prev == utf8.RuneError && prevSize == one {
					break
				}
				if unicode.IsLetter(prev) {
					start -= prevSize
					continue
				}
				break
			}
			out = append(out, s[start:j])
			i = j
			continue
		}
		if isCurrencySymbol(r) {
			j := i + size
			if j < len(s) && s[j] >= '0' && s[j] <= '9' {
				for j < len(s) && ((s[j] >= '0' && s[j] <= '9') || s[j] == ',' || s[j] == '.') {
					j++
				}
				out = append(out, s[i:j])
				i = j
				continue
			}
		}
		i += size
	}
	return out
}

// builtinNumFmt is the OOXML built-in currency and number formats this reader applies.
func builtinNumFmt(id int) string {
	switch id {
	case builtinFmtCurrency, builtinFmtCurrencyRed:
		return `"$"#,##0`
	case builtinFmtCurrencyCents, builtinFmtCurrencyCentsRed:
		return `"$"#,##0.00`
	}
	return ""
}

const (
	builtinFmtCurrency         = zero + 5
	builtinFmtCurrencyRed      = zero + 6
	builtinFmtCurrencyCents    = zero + 7
	builtinFmtCurrencyCentsRed = zero + 8
	floatBits                  = zero + 64
	// maxDecimalExponent bounds scientific-notation expansion so strings.Repeat
	// cannot allocate an unbounded run of zeros from a stored XLSX exponent.
	maxDecimalExponent = zero + 64
	// maxExpandedDecimalLen is a tight ceiling on the expanded plain decimal.
	maxExpandedDecimalLen = maxDecimalExponent + maxDecimalExponent
)

// formatSheetNumber applies only a complete prefix currency format. Rejecting
// everything outside this grammar keeps layout, scaling and optional digits
// from silently disappearing when a workbook is converted to Markdown.
func formatSheetNumber(raw, format string) string {
	if raw == "" || format == "" {
		return raw
	}
	id, pattern := sheetCurrencyToken(format)
	if format[zero] == '[' {
		var locale string
		var tagged bool
		id, locale, tagged = strings.Cut(id, "-")
		if tagged {
			if _, err := strconv.ParseUint(locale, 16, 32); err != nil {
				return raw
			}
		}
	}
	// A single space inside the token (as in "CAD ") survives cellText.
	// Reject padding, repeated spaces and mixed layout instructions.
	prefix := strings.TrimSuffix(id, " ")
	if prefix == "" || strings.ContainsFunc(prefix, func(r rune) bool {
		return !unicode.IsLetter(r) && !isCurrencySymbol(r)
	}) {
		return raw
	}
	integer, fraction, dot := strings.Cut(pattern, ".")
	if integer != "0" && integer != "#,##0" {
		return raw
	}
	if dot && (fraction == "" || len(fraction) > maxExpandedDecimalLen || strings.Trim(fraction, "0") != "") {
		return raw
	}

	plain, ok := expandSheetDecimal(raw)
	if !ok {
		return raw
	}
	unsigned, negative := strings.CutPrefix(plain, "-")
	whole, digits, _ := strings.Cut(unsigned, ".")
	if len(digits) > len(fraction) {
		// Never round away stored precision. Preserve the exact decimal
		// expansion for scientific input, without claiming a currency display.
		if strings.ContainsAny(raw, "eE") {
			return plain
		}
		return raw
	}

	var out strings.Builder
	if negative {
		out.WriteByte('-')
	}
	out.WriteString(id)
	for i := zero; i < len(whole); i++ {
		if integer == "#,##0" && i > zero && (len(whole)-i)%three == zero {
			out.WriteByte(',')
		}
		out.WriteByte(whole[i])
	}
	if dot {
		out.WriteByte('.')
		out.WriteString(digits)
		out.WriteString(fraction[len(digits):])
	}
	return out.String()
}

// expandSheetDecimal rewrites a stored XLSX number, including scientific notation
// such as 2.30E+2, as an exact plain decimal before currency formatting.
func expandSheetDecimal(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", false
	}
	neg := false
	switch s[zero] {
	case '-':
		neg = true
		s = s[one:]
	case '+':
		s = s[one:]
	}
	mant, exp := s, zero
	if i := strings.IndexAny(s, "eE"); i >= zero {
		n, err := strconv.Atoi(s[i+one:])
		if err != nil {
			return "", false
		}
		if n < -maxDecimalExponent || n > maxDecimalExponent {
			return "", false
		}
		exp = n
		mant = s[:i]
	}
	if mant == "" {
		return "", false
	}
	intPart, frac := mant, ""
	if i := strings.IndexByte(mant, '.'); i >= zero {
		intPart, frac = mant[:i], mant[i+one:]
	}
	if intPart == "" && frac == "" {
		return "", false
	}
	for _, part := range []string{intPart, frac} {
		for i := zero; i < len(part); i++ {
			if part[i] < '0' || part[i] > '9' {
				return "", false
			}
		}
	}
	digits := intPart + frac
	point := len(intPart) + exp
	if expandedSheetDecimalLen(len(digits), point) > maxExpandedDecimalLen {
		return "", false
	}
	var plain string
	switch {
	case point <= zero:
		plain = "0." + strings.Repeat("0", -point) + digits
	case point >= len(digits):
		plain = digits + strings.Repeat("0", point-len(digits))
	default:
		plain = digits[:point] + "." + digits[point:]
	}
	plain = trimExpandedDecimal(plain)
	if neg && plain != "0" {
		return "-" + plain, true
	}
	return plain, true
}

func expandedSheetDecimalLen(digitsLen, point int) int {
	switch {
	case point <= zero:
		return two + (-point) + digitsLen
	case point >= digitsLen:
		return point
	default:
		return digitsLen + one
	}
}

func trimExpandedDecimal(plain string) string {
	intPart, frac := plain, ""
	if i := strings.IndexByte(plain, '.'); i >= zero {
		intPart, frac = plain[:i], strings.TrimRight(plain[i+one:], "0")
	}
	intPart = strings.TrimLeft(intPart, "0")
	if intPart == "" {
		intPart = "0"
	}
	if frac == "" {
		return intPart
	}
	return intPart + "." + frac
}

// sheetFormatHasCurrency scans the three numeric sections, including layouts
// we cannot render. The fourth section applies only to text. Consume whole
// tokens so a quoted or escaped semicolon cannot start another section.
func sheetFormatHasCurrency(format string) bool {
	section := one
	for format != "" {
		if format[zero] == ';' {
			section++
			if section > three {
				break
			}
		}
		id, rest := sheetCurrencyToken(format)
		if id != "" {
			return true
		}
		format = rest
	}
	return false
}

// sheetCurrencyToken consumes one format token and returns its currency
// identifier (including any locale tag). Padding and fill consume a full
// rune, even for _€. A locale alone, as in [$-409], has no identifier.
func sheetCurrencyToken(format string) (id, rest string) {
	switch format[zero] {
	case '"':
		lit, rest, closed := strings.Cut(format[one:], `"`)
		if closed && (strings.ContainsFunc(lit, isCurrencySymbol) || isCurrencyCodeLiteral(lit)) {
			return lit, rest
		}
		return "", rest
	case '[':
		inner, rest, closed := strings.Cut(format[one:], "]")
		id, currency := strings.CutPrefix(inner, "$")
		if closed && currency && !strings.HasPrefix(id, "-") {
			return id, rest
		}
		return "", rest
	case '_', '*':
		_, size := utf8.DecodeRuneInString(format[one:])
		return "", format[one+size:]
	case '\\':
		format = format[one:]
	}
	r, size := utf8.DecodeRuneInString(format)
	if isCurrencySymbol(r) {
		id = string(r)
	}
	return id, format[size:]
}

func isCurrencyCodeLiteral(lit string) bool {
	trimmed := strings.TrimSpace(lit)
	if utf8.RuneCountInString(trimmed) != three {
		return false
	}
	for _, r := range trimmed {
		if r < 'A' || r > 'Z' {
			return false
		}
	}
	_, ok := isoCurrencyCodes[trimmed]
	return ok
}

// isoCurrencyCodes covers ISO 4217 List One (2026-09-17) except XTS (testing)
// and XXX (no currency). Keep ANG, BGN, CUC and ZWL for older workbooks.
var isoCurrencyCodes = map[string]struct{}{
	"AED": {}, "AFN": {}, "ALL": {}, "AMD": {}, "ANG": {}, "AOA": {}, "ARS": {}, "AUD": {}, "AWG": {}, "AZN": {},
	"BAM": {}, "BBD": {}, "BDT": {}, "BGN": {}, "BHD": {}, "BIF": {}, "BMD": {}, "BND": {}, "BOB": {}, "BOV": {},
	"BRL": {}, "BSD": {}, "BTN": {}, "BWP": {}, "BYN": {}, "BZD": {}, "CAD": {}, "CDF": {}, "CHE": {}, "CHF": {},
	"CHW": {}, "CLF": {}, "CLP": {}, "CNY": {}, "COP": {}, "COU": {}, "CRC": {}, "CUC": {}, "CUP": {}, "CVE": {},
	"CZK": {}, "DJF": {}, "DKK": {}, "DOP": {}, "DZD": {}, "EGP": {}, "ERN": {}, "ETB": {}, "EUR": {}, "FJD": {},
	"FKP": {}, "GBP": {}, "GEL": {}, "GHS": {}, "GIP": {}, "GMD": {}, "GNF": {}, "GTQ": {}, "GYD": {}, "HKD": {},
	"HNL": {}, "HTG": {}, "HUF": {}, "IDR": {}, "ILS": {}, "INR": {}, "IQD": {}, "IRR": {}, "ISK": {}, "JMD": {},
	"JOD": {}, "JPY": {}, "KES": {}, "KGS": {}, "KHR": {}, "KMF": {}, "KPW": {}, "KRW": {}, "KWD": {}, "KYD": {},
	"KZT": {}, "LAK": {}, "LBP": {}, "LKR": {}, "LRD": {}, "LSL": {}, "LYD": {}, "MAD": {}, "MDL": {}, "MGA": {},
	"MKD": {}, "MMK": {}, "MNT": {}, "MOP": {}, "MRU": {}, "MUR": {}, "MVR": {}, "MWK": {}, "MXN": {}, "MXV": {},
	"MYR": {}, "MZN": {}, "NAD": {}, "NGN": {}, "NIO": {}, "NOK": {}, "NPR": {}, "NZD": {}, "OMR": {}, "PAB": {},
	"PEN": {}, "PGK": {}, "PHP": {}, "PKR": {}, "PLN": {}, "PYG": {}, "QAR": {}, "RON": {}, "RSD": {}, "RUB": {},
	"RWF": {}, "SAR": {}, "SBD": {}, "SCR": {}, "SDG": {}, "SEK": {}, "SGD": {}, "SHP": {}, "SLE": {}, "SOS": {},
	"SRD": {}, "SSP": {}, "STN": {}, "SVC": {}, "SYP": {}, "SZL": {}, "THB": {}, "TJS": {}, "TMT": {}, "TND": {},
	"TOP": {}, "TRY": {}, "TTD": {}, "TWD": {}, "TZS": {}, "UAH": {}, "UGX": {}, "USD": {}, "USN": {}, "UYI": {},
	"UYU": {}, "UYW": {}, "UZS": {}, "VED": {}, "VES": {}, "VND": {}, "VUV": {}, "WST": {}, "XAD": {}, "XAF": {},
	"XAG": {}, "XAU": {}, "XBA": {}, "XBB": {}, "XBC": {}, "XBD": {}, "XCD": {}, "XCG": {}, "XDR": {}, "XOF": {},
	"XPD": {}, "XPF": {}, "XPT": {}, "XSU": {}, "XUA": {}, "YER": {}, "ZAR": {}, "ZMW": {}, "ZWG": {}, "ZWL": {},
}

func isCurrencySymbol(r rune) bool {
	switch r {
	case '$', '¢', '£', '¤', '¥', '€', '₩', '₪', '₫', '₹', '₽':
		return true
	}
	return unicode.Is(unicode.Sc, r)
}

func sheetOriginalText(rows [][]string) string {
	var b strings.Builder
	for _, row := range rows {
		for _, cell := range row {
			if cell == "" {
				continue
			}
			if b.Len() > zero {
				b.WriteByte(' ')
			}
			b.WriteString(cell)
		}
	}
	return b.String()
}

const storedNumberLimit = "conversion limit: spreadsheet amounts are the stored numbers; currency symbols are kept only when the workbook stores a currency format"
