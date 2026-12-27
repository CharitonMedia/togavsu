package doctender

import (
	"archive/zip"
	"encoding/xml"
	"strconv"
	"strings"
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
	for i := zero; i < len(s); i++ {
		if s[i] != '$' {
			continue
		}
		j := i + one
		if j >= len(s) || s[j] < '0' || s[j] > '9' {
			continue
		}
		for j < len(s) && ((s[j] >= '0' && s[j] <= '9') || s[j] == ',' || s[j] == '.') {
			j++
		}
		out = append(out, s[i:j])
		i = j - one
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
)

func formatSheetNumber(raw, format string) string {
	visible := excelFormatForCurrency(format)
	if raw == "" || visible == "" || !strings.Contains(visible, "$") {
		return raw
	}
	if _, err := strconv.ParseFloat(raw, floatBits); err != nil {
		return raw
	}
	decimals := currencyFormatDecimals(visible)
	if storedFractionalDigits(raw) > decimals {
		if strings.HasPrefix(strings.TrimSpace(raw), "$") {
			return raw
		}
		return "$" + raw
	}
	return "$" + formatStoredCurrency(raw, decimals)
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
	raw = strings.TrimSpace(raw)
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

// sheetFormatHasCurrency reports a stored currency format after locale, color and
// condition brackets are removed. [$-409] is a locale tag, not a dollar sign.
func sheetFormatHasCurrency(format string) bool {
	return strings.Contains(excelFormatForCurrency(format), "$")
}

// excelFormatForCurrency drops OOXML bracket tags that are not currency. Locale tags
// look like [$-409]; currency locale tags look like [$$-409] and stay.
func excelFormatForCurrency(format string) string {
	var b strings.Builder
	for i := zero; i < len(format); {
		if format[i] != '[' {
			b.WriteByte(format[i])
			i++
			continue
		}
		end := strings.IndexByte(format[i:], ']')
		if end < zero {
			b.WriteByte(format[i])
			i++
			continue
		}
		tag := format[i : i+end+one]
		inner := tag[one : len(tag)-one]
		if strings.HasPrefix(inner, "$$") {
			b.WriteString(tag)
		}
		i += end + one
	}
	return b.String()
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
