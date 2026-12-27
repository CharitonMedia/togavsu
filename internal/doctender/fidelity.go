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

func formatSheetNumber(raw, format string) string {
	if raw == "" || format == "" {
		return raw
	}
	trimmed := strings.TrimSpace(raw)
	if _, err := strconv.ParseFloat(trimmed, floatBits); err != nil {
		return raw
	}
	plain, ok := expandSheetDecimal(trimmed)
	if !ok {
		return raw
	}
	sections := formatSections(format)
	if len(sections) == zero || formatSectionsHaveCondition(sections) {
		return raw
	}
	section, ok := selectFormatSection(sections, plain)
	if !ok {
		return raw
	}
	cur := parseSheetCurrencySection(section)
	if !cur.supported {
		return raw
	}
	if !sheetCurrencySectionRenderable(section) {
		return raw
	}
	decimals := currencyFormatDecimals(section)
	if storedFractionalDigits(plain) > decimals {
		if strings.HasPrefix(strings.TrimSpace(plain), cur.id) {
			return plain
		}
		return cur.id + plain
	}
	return cur.id + formatStoredCurrency(plain, decimals)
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

// currencyFormatDecimals counts 0, # and ? placeholders after the decimal point in
// one number-format section. "$"#,##0.000 is three decimals, not two.
func currencyFormatDecimals(section string) int {
	decimals := zero
	seenDot := false
	inQuote := false
	for i := zero; i < len(section); {
		c := section[i]
		if c == '"' {
			inQuote = !inQuote
			i++
			continue
		}
		if inQuote {
			i++
			continue
		}
		if next, skipped := skipFormatMarkup(section, i); skipped {
			i = next
			continue
		}
		if c == '.' {
			seenDot = true
			decimals = zero
			i++
			continue
		}
		if !seenDot {
			i++
			continue
		}
		if c == '0' || c == '#' || c == '?' {
			decimals++
			i++
			continue
		}
		if decimals > zero {
			break
		}
		i++
	}
	if !seenDot {
		return zero
	}
	return decimals
}

func formatSections(format string) []string {
	var sections []string
	start := zero
	inQuote := false
	for i := zero; i < len(format); {
		c := format[i]
		if c == '"' {
			inQuote = !inQuote
			i++
			continue
		}
		if inQuote {
			i++
			continue
		}
		if next, skipped := skipFormatMarkup(format, i); skipped {
			i = next
			continue
		}
		if c == ';' {
			sections = append(sections, format[start:i])
			start = i + one
		}
		i++
	}
	return append(sections, format[start:])
}

func skipFormatMarkup(format string, i int) (int, bool) {
	if i >= len(format) {
		return i, false
	}
	switch format[i] {
	case '\\', '_', '*':
		if i+one >= len(format) {
			return i + one, true
		}
		return skipFormatRune(format, i+one), true
	case '[':
		if end := strings.IndexByte(format[i:], ']'); end >= zero {
			return i + end + one, true
		}
	}
	return i, false
}

func skipFormatRune(format string, i int) int {
	if i >= len(format) {
		return i
	}
	_, size := utf8.DecodeRuneInString(format[i:])
	if size < one {
		return i + one
	}
	return i + size
}

func formatSectionsHaveCondition(sections []string) bool {
	for _, section := range sections {
		if formatSectionHasCondition(section) {
			return true
		}
	}
	return false
}

func formatSectionHasCondition(section string) bool {
	inQuote := false
	for i := zero; i < len(section); {
		c := section[i]
		if c == '"' {
			inQuote = !inQuote
			i++
			continue
		}
		if inQuote {
			i++
			continue
		}
		if c == '\\' || c == '_' || c == '*' {
			if next, skipped := skipFormatMarkup(section, i); skipped {
				i = next
				continue
			}
		}
		if c == '[' {
			end := strings.IndexByte(section[i:], ']')
			if end < zero {
				i++
				continue
			}
			inner := strings.TrimSpace(section[i+one : i+end])
			if inner != "" && (inner[zero] == '<' || inner[zero] == '>' || inner[zero] == '=') {
				return true
			}
			i += end + one
			continue
		}
		i++
	}
	return false
}

func selectFormatSection(sections []string, plain string) (string, bool) {
	if len(sections) == zero {
		return "", false
	}
	switch {
	case plain == "0":
		if len(sections) >= three {
			if !formatSectionHasPlaceholder(sections[two]) {
				return "", false
			}
			return sections[two], true
		}
		return sections[zero], true
	case strings.HasPrefix(plain, "-"):
		if len(sections) >= two {
			return "", false
		}
		return sections[zero], true
	default:
		return sections[zero], true
	}
}

func formatSectionHasPlaceholder(section string) bool {
	inQuote := false
	for i := zero; i < len(section); {
		c := section[i]
		if c == '"' {
			inQuote = !inQuote
			i++
			continue
		}
		if inQuote {
			i++
			continue
		}
		if next, skipped := skipFormatMarkup(section, i); skipped {
			i = next
			continue
		}
		if c == '0' || c == '#' || c == '?' {
			return true
		}
		i++
	}
	return false
}

func storedFractionalDigits(raw string) int {
	raw = strings.TrimSpace(raw)
	if i := strings.IndexAny(raw, "eE"); i >= zero {
		raw = raw[:i]
	}
	dot := strings.IndexByte(raw, '.')
	if dot < zero {
		return zero
	}
	return len(strings.TrimRight(raw[dot+one:], "0"))
}

func formatStoredCurrency(raw string, decimals int) string {
	if expanded, ok := expandSheetDecimal(raw); ok {
		raw = expanded
	}
	neg := strings.HasPrefix(raw, "-")
	if neg {
		raw = raw[one:]
	}
	intPart, frac := raw, ""
	if i := strings.IndexByte(raw, '.'); i >= zero {
		intPart, frac = raw[:i], raw[i+one:]
	}
	if i := strings.IndexAny(frac, "eE"); i >= zero {
		frac = frac[:i]
	}
	if intPart == "" {
		intPart = "0"
	}
	if decimals == zero {
		if neg {
			return "-" + intPart
		}
		return intPart
	}
	for len(frac) < decimals {
		frac += "0"
	}
	if len(frac) > decimals {
		frac = frac[:decimals]
	}
	out := intPart + "." + frac
	if neg {
		return "-" + out
	}
	return out
}

// sheetFormatHasCurrency reports a stored currency format. Locale-only tags such as
// [$-409] are not currency. Unsupported currency layouts still count so the reader
// can keep the stored number and record a conversion limit.
func sheetFormatHasCurrency(format string) bool {
	sections := formatSections(format)
	if len(sections) > three {
		sections = sections[:three]
	}
	for _, section := range sections {
		if parseSheetCurrencySection(section).present {
			return true
		}
	}
	return false
}

// sheetCurrencySectionRenderable reports whether a currency format section can be
// applied without dropping literals. Only a single prefix currency token, optional
// spaces, non-conditional non-currency brackets, Excel padding/fill, and a plain
// digit-placeholder run may appear.
func sheetCurrencySectionRenderable(section string) bool {
	seenPlaceholder := false
	endedNumber := false
	seenDot := false
	currencyTokens := zero
	lastNumber := byte(0)
	prevWasComma := false

	endNumber := func() bool {
		if lastNumber == ',' {
			return false
		}
		endedNumber = true
		return true
	}

	for i := zero; i < len(section); {
		c := section[i]
		switch {
		case (c == '_' || c == '*') && i+one < len(section):
			if seenPlaceholder && !endedNumber && !endNumber() {
				return false
			}
			i = skipFormatRune(section, i+one)
		case c == '"':
			lit, next, ok := readQuotedLiteral(section, i)
			if !ok || seenPlaceholder {
				return false
			}
			if _, currency := currencyLiteralID(lit); !currency {
				return false
			}
			currencyTokens++
			if currencyTokens > one {
				return false
			}
			i = next
		case c == '[':
			end := strings.IndexByte(section[i:], ']')
			if end < zero {
				return false
			}
			inner := section[i+one : i+end]
			trimmed := strings.TrimSpace(inner)
			if trimmed != "" && (trimmed[zero] == '<' || trimmed[zero] == '>' || trimmed[zero] == '=') {
				return false
			}
			if _, currency := bracketCurrencyID(inner); currency {
				if seenPlaceholder {
					return false
				}
				currencyTokens++
				if currencyTokens > one {
					return false
				}
			} else if seenPlaceholder && !endedNumber && !endNumber() {
				return false
			}
			i += end + one
		case c == '\\' && i+one < len(section):
			r, size := utf8.DecodeRuneInString(section[i+one:])
			if seenPlaceholder || !isCurrencySymbol(r) {
				return false
			}
			currencyTokens++
			if currencyTokens > one {
				return false
			}
			i += one + size
		default:
			r, size := utf8.DecodeRuneInString(section[i:])
			switch {
			case r == '0' || r == '#' || r == '?':
				if endedNumber {
					return false
				}
				seenPlaceholder = true
				lastNumber = byte(r)
				prevWasComma = false
				i += size
			case r == '.' || r == ',':
				if !seenPlaceholder || endedNumber {
					return false
				}
				if r == '.' {
					if seenDot || prevWasComma {
						return false
					}
					seenDot = true
					prevWasComma = false
				} else {
					if seenDot || prevWasComma {
						return false
					}
					prevWasComma = true
				}
				lastNumber = byte(r)
				i += size
			case r == ' ':
				if seenPlaceholder && !endedNumber && !endNumber() {
					return false
				}
				i += size
			case isCurrencySymbol(r):
				if seenPlaceholder {
					return false
				}
				currencyTokens++
				if currencyTokens > one {
					return false
				}
				i += size
			default:
				return false
			}
		}
	}
	if !seenPlaceholder || lastNumber == ',' || currencyTokens != one {
		return false
	}
	return true
}

type sheetCurrency struct {
	id        string
	supported bool
	present   bool
}

// parseSheetCurrencySection reads one OOXML format section and names the currency
// identifier when it can be applied as a prefix. Suffix currency, mixed prefix text
// and more than one currency token stay unsupported.
func parseSheetCurrencySection(section string) sheetCurrency {
	var ids []string
	seenPlaceholder := false
	extraPrefix := false
	for i := zero; i < len(section); {
		c := section[i]
		switch {
		case c == '"':
			lit, next, ok := readQuotedLiteral(section, i)
			if !ok {
				return sheetCurrency{}
			}
			if id, currency := currencyLiteralID(lit); currency {
				ids = append(ids, id)
				if seenPlaceholder {
					return sheetCurrency{present: true}
				}
			} else if !seenPlaceholder && strings.TrimSpace(lit) != "" {
				extraPrefix = true
			}
			i = next
		case c == '[':
			end := strings.IndexByte(section[i:], ']')
			if end < zero {
				i++
				continue
			}
			inner := section[i+one : i+end]
			if id, currency := bracketCurrencyID(inner); currency {
				ids = append(ids, id)
				if seenPlaceholder {
					return sheetCurrency{present: true}
				}
			}
			i += end + one
		case c == '\\' && i+one < len(section):
			r, size := utf8.DecodeRuneInString(section[i+one:])
			if isCurrencySymbol(r) {
				ids = append(ids, string(r))
				if seenPlaceholder {
					return sheetCurrency{present: true}
				}
			} else if !seenPlaceholder && !unicode.IsSpace(r) {
				extraPrefix = true
			}
			i += one + size
		case (c == '_' || c == '*') && i+one < len(section):
			i = skipFormatRune(section, i+one)
		default:
			r, size := utf8.DecodeRuneInString(section[i:])
			if r == '0' || r == '#' || r == '?' {
				seenPlaceholder = true
				i += size
				continue
			}
			if isCurrencySymbol(r) {
				ids = append(ids, string(r))
				if seenPlaceholder {
					return sheetCurrency{present: true}
				}
				i += size
				continue
			}
			if !seenPlaceholder && r != '.' && r != ',' && r != '_' && r != '*' && r != ' ' && r != '(' && r != ')' && r != '+' && r != '-' {
				extraPrefix = true
			}
			i += size
		}
	}
	if len(ids) == zero {
		return sheetCurrency{}
	}
	if extraPrefix || len(ids) != one || !seenPlaceholder {
		return sheetCurrency{present: true}
	}
	return sheetCurrency{id: ids[zero], supported: true, present: true}
}

func readQuotedLiteral(section string, start int) (string, int, bool) {
	if start >= len(section) || section[start] != '"' {
		return "", start, false
	}
	i := start + one
	var b strings.Builder
	for i < len(section) {
		if section[i] == '"' {
			if i+one < len(section) && section[i+one] == '"' {
				b.WriteByte('"')
				i += two
				continue
			}
			return b.String(), i + one, true
		}
		b.WriteByte(section[i])
		i++
	}
	return "", start, false
}

func currencyLiteralID(lit string) (string, bool) {
	if lit == "" {
		return "", false
	}
	for _, r := range lit {
		if isCurrencySymbol(r) {
			return lit, true
		}
	}
	if isCurrencyCodeLiteral(lit) {
		return lit, true
	}
	return "", false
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

// isoCurrencyCodes is a curated allowlist of real ISO-4217 alphabetic codes.
// Ordinary three-letter labels such as SKU, QTY, PCS, HRS and BOX are omitted.
var isoCurrencyCodes = map[string]struct{}{
	"AED": {}, "AFN": {}, "ALL": {}, "AMD": {}, "ANG": {}, "AOA": {}, "ARS": {}, "AUD": {}, "AWG": {}, "AZN": {},
	"BAM": {}, "BBD": {}, "BDT": {}, "BGN": {}, "BHD": {}, "BIF": {}, "BMD": {}, "BND": {}, "BOB": {}, "BRL": {},
	"BSD": {}, "BTN": {}, "BWP": {}, "BYN": {}, "BZD": {}, "CAD": {}, "CDF": {}, "CHF": {}, "CLP": {}, "CNY": {},
	"COP": {}, "CRC": {}, "CUP": {}, "CVE": {}, "CZK": {}, "DJF": {}, "DKK": {}, "DOP": {}, "DZD": {}, "EGP": {},
	"ERN": {}, "ETB": {}, "EUR": {}, "FJD": {}, "FKP": {}, "GBP": {}, "GEL": {}, "GHS": {}, "GIP": {}, "GMD": {},
	"GNF": {}, "GTQ": {}, "GYD": {}, "HKD": {}, "HNL": {}, "HTG": {}, "HUF": {}, "IDR": {}, "ILS": {}, "INR": {},
	"IQD": {}, "IRR": {}, "ISK": {}, "JMD": {}, "JOD": {}, "JPY": {}, "KES": {}, "KGS": {}, "KHR": {}, "KMF": {},
	"KPW": {}, "KRW": {}, "KWD": {}, "KYD": {}, "KZT": {}, "LAK": {}, "LBP": {}, "LKR": {}, "LRD": {}, "LSL": {},
	"LYD": {}, "MAD": {}, "MDL": {}, "MGA": {}, "MKD": {}, "MMK": {}, "MNT": {}, "MOP": {}, "MRU": {}, "MUR": {},
	"MVR": {}, "MWK": {}, "MXN": {}, "MYR": {}, "MZN": {}, "NAD": {}, "NGN": {}, "NIO": {}, "NOK": {}, "NPR": {},
	"NZD": {}, "OMR": {}, "PAB": {}, "PEN": {}, "PGK": {}, "PHP": {}, "PKR": {}, "PLN": {}, "PYG": {}, "QAR": {},
	"RON": {}, "RSD": {}, "RUB": {}, "RWF": {}, "SAR": {}, "SBD": {}, "SCR": {}, "SDG": {}, "SEK": {}, "SGD": {},
	"SHP": {}, "SLE": {}, "SOS": {}, "SRD": {}, "SSP": {}, "STN": {}, "SVC": {}, "SYP": {}, "SZL": {}, "THB": {},
	"TJS": {}, "TMT": {}, "TND": {}, "TOP": {}, "TRY": {}, "TTD": {}, "TWD": {}, "TZS": {}, "UAH": {}, "UGX": {},
	"USD": {}, "UYU": {}, "UZS": {}, "VES": {}, "VND": {}, "VUV": {}, "WST": {}, "XAF": {}, "XCD": {}, "XOF": {},
	"XPF": {}, "YER": {}, "ZAR": {}, "ZMW": {}, "ZWL": {},
}

func bracketCurrencyID(inner string) (string, bool) {
	if !strings.HasPrefix(inner, "$") {
		return "", false
	}
	rest := inner[one:]
	symbol := rest
	if i := strings.IndexByte(rest, '-'); i >= zero {
		symbol = rest[:i]
	}
	if symbol == "" {
		return "", false
	}
	return symbol, true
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
