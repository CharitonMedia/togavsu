package doctender

import (
	"archive/zip"
	"encoding/xml"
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
	if strings.TrimSpace(raw) == "" {
		return false
	}
	_, err := strconv.ParseFloat(raw, floatBits)
	return err == nil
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
	cur := parseSheetCurrency(format)
	if raw == "" || !cur.supported {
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
	decimals := currencyFormatDecimals(format)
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
// the positive number-format section. "$"#,##0.000 is three decimals, not two.
func currencyFormatDecimals(format string) int {
	section := positiveFormatSection(format)
	decimals := zero
	seenDot := false
	inQuote := false
	for i := zero; i < len(section); i++ {
		c := section[i]
		if c == '"' {
			inQuote = !inQuote
			continue
		}
		if inQuote {
			continue
		}
		if c == '\\' && i+one < len(section) {
			i++
			continue
		}
		if c == '[' {
			if end := strings.IndexByte(section[i:], ']'); end >= zero {
				i += end
				continue
			}
		}
		if c == '.' {
			seenDot = true
			decimals = zero
			continue
		}
		if !seenDot {
			continue
		}
		if c == '0' || c == '#' || c == '?' {
			decimals++
			continue
		}
		if decimals > zero {
			break
		}
	}
	if !seenDot {
		return zero
	}
	return decimals
}

func positiveFormatSection(format string) string {
	inQuote := false
	for i := zero; i < len(format); i++ {
		c := format[i]
		if c == '"' {
			inQuote = !inQuote
			continue
		}
		if inQuote {
			continue
		}
		if c == '\\' && i+one < len(format) {
			i++
			continue
		}
		if c == ';' {
			return format[:i]
		}
	}
	return format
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
	return parseSheetCurrency(format).present
}

type sheetCurrency struct {
	id        string
	supported bool
	present   bool
}

// parseSheetCurrency reads the positive OOXML format section and names the currency
// identifier when it can be applied as a prefix. Suffix currency, mixed prefix text
// and more than one currency token stay unsupported.
func parseSheetCurrency(format string) sheetCurrency {
	section := positiveFormatSection(format)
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
	return true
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
