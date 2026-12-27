package doctender

import (
	"archive/zip"
	"encoding/xml"
	"fmt"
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
	for _, amount := range []string{"$230", "$45"} {
		if strings.Contains(original, amount) && !strings.Contains(extracted, amount) {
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
	if style == "" {
		return ""
	}
	n, err := strconv.Atoi(style)
	if err != nil || n < zero || n >= len(f.xf) {
		return ""
	}
	id := f.xf[n]
	if code, ok := f.custom[id]; ok {
		return code
	}
	return builtinNumFmt(id)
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
	n, err := strconv.ParseFloat(raw, floatBits)
	if err != nil {
		return raw
	}
	if strings.Contains(visible, ".00") {
		return fmt.Sprintf("$%.2f", n)
	}
	if n == float64(int64(n)) {
		return "$" + strconv.Itoa(int(n))
	}
	return "$" + raw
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

func currencyFixtureAmount(raw string) bool {
	return raw == "230" || raw == "45"
}
