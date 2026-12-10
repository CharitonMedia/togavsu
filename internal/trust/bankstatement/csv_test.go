package bankstatement

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

const acct = "trust-account-1"

func mustPropose(t *testing.T, data []byte) Proposal {
	t.Helper()
	p, err := ProposeMapping(data)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// TRC-03: CSVs in both amount styles, and one with no header row, read with the mapping
// ProposeMapping suggests from the header row.
func TestParseCSVFixtures(t *testing.T) {
	type line struct {
		posted     string
		cents      int64
		desc       string
		check, ref string
		occurrence int
		source     int
	}
	tests := []struct {
		file    string
		mapping Mapping
		lines   []line
	}{
		{"amount-style.csv",
			Mapping{DateFormat: "MM/DD/YYYY", Date: "Posted Date", Amount: "Amount", Description: "Description", CheckNumber: "Check Number", Reference: "Reference"},
			[]line{
				{"2026-11-03", 150000, "DEPOSIT AVERY SAMPLE", "", "R-100", 0, 5},
				{"2026-11-10", -25000, "CHECK 1001", "1001", "R-101", 0, 6},
				{"2026-11-15", -3550, "Testcounty Clerk, filing fee", "", "R-102", 0, 7},
				// Identical lines the same day get positions 0 and 1; the next day starts over.
				{"2026-11-30", -1200, "SERVICE CHARGE", "", "", 0, 8},
				{"2026-11-30", -1200, "SERVICE CHARGE", "", "", 1, 9},
				{"2026-12-01", -1200, "SERVICE CHARGE", "", "", 0, 10},
			}},
		{"debit-credit.csv",
			Mapping{DateFormat: "YYYY-MM-DD", Date: "Posting Date", Debit: "Debit", Credit: "Credit", Description: "Payee", CheckNumber: "Check #", Reference: "Ref No."},
			[]line{
				{"2026-11-03", 150000, "Avery Sample retainer", "", "TX1", 0, 2},
				{"2026-11-10", -25000, "Check 1001", "1001", "TX2", 0, 3},
				{"2026-11-15", -1500, "Wire fee", "", "TX3", 0, 4},
				// Different references make these two lines different, so both are position 0.
				{"2026-11-15", -1500, "Wire fee", "", "TX4", 0, 5},
			}},
		{"no-header.csv",
			Mapping{NoHeader: true, DateFormat: "MM/DD/YY", Date: "Column 1", Amount: "Column 2", Description: "Column 5"},
			[]line{
				{"2026-11-03", 150000, "DEPOSIT AVERY SAMPLE", "", "", 0, 1},
				{"2026-11-10", -25000, "CHECK 1001", "", "", 0, 2},
			}},
	}
	for _, tt := range tests {
		t.Run(tt.file, func(t *testing.T) {
			data := fixture(t, tt.file)
			p := mustPropose(t, data)
			if !reflect.DeepEqual(p.Mapping, tt.mapping) || len(p.Missing) != 0 {
				t.Fatalf("proposed %+v missing %v\nwant %+v", p.Mapping, p.Missing, tt.mapping)
			}
			if len(p.Sample) == 0 || len(p.Headers) == 0 {
				t.Errorf("proposal has no headers or sample: %+v", p)
			}
			f, err := ParseCSV(tt.file, data, acct, p.Mapping)
			if err != nil {
				t.Fatal(err)
			}
			if f.Format != FormatCSV || f.SHA256 != SHA256(data) || f.Size != len(data) || f.LineCount != len(tt.lines) || len(f.Statements) != 1 {
				t.Errorf("file = %+v", f)
			}
			st := f.Statements[0]
			if st.LedgerBalance != nil || !st.End.IsZero() || st.Account.Fingerprint([]byte("s")) != "" || st.Account.Label() != "Account in the file" {
				t.Errorf("CSV statement carries OFX-only fields: %+v", st)
			}
			if len(st.Lines) != len(tt.lines) {
				t.Fatalf("got %d lines, want %d", len(st.Lines), len(tt.lines))
			}
			ids := map[string]bool{}
			for i, w := range tt.lines {
				g := st.Lines[i]
				wantID := LineID(acct, d(w.posted), w.cents, w.desc, w.check, w.ref, w.occurrence)
				if g.ID != wantID || !g.PostedOn.Equal(d(w.posted)) || g.AmountCents != w.cents || g.Description != w.desc ||
					g.CheckNumber != w.check || g.Reference != w.ref || g.SourceLine != w.source {
					t.Errorf("line %d = %+v\nwant %+v", i, g, w)
				}
				if ids[g.ID] {
					t.Errorf("line %d repeats id %s", i, g.ID)
				}
				ids[g.ID] = true
			}
		})
	}
}

// TRC-03: the mapping saved from the first import, stored as JSON, reads a second file
// from the same bank for the same account without asking again. Lines in both files get
// the same ids, so the importer skips them.
func TestParseCSVSavedMappingAndRepeatImport(t *testing.T) {
	first := fixture(t, "debit-credit.csv")
	saved, err := json.Marshal(mustPropose(t, first).Mapping)
	if err != nil {
		t.Fatal(err)
	}
	var m Mapping
	if err := json.Unmarshal(saved, &m); err != nil {
		t.Fatal(err)
	}
	a, err := ParseCSV("november.csv", first, acct, m)
	if err != nil {
		t.Fatal(err)
	}
	// December's export repeats the last two November lines and adds one; its columns
	// are in another order and the header case differs.
	second := []byte("posting date,Transaction Date,DEBIT,CREDIT,Payee,Check #,Ref No.\n" +
		"2026-11-15,2026-11-14,15.00,,Wire fee,,TX3\n" +
		"2026-11-15,2026-11-14,15.00,,Wire fee,,TX4\n" +
		"2026-12-02,2026-12-01,,200.00,Avery Sample retainer,,TX5\n")
	b, err := ParseCSV("december.csv", second, acct, m)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, l := range a.Statements[0].Lines {
		seen[l.ID] = true
	}
	skipped, added := 0, 0
	for _, l := range b.Statements[0].Lines {
		if seen[l.ID] {
			skipped++
		} else {
			added++
		}
	}
	if skipped != 2 || added != 1 {
		t.Errorf("second import skipped %d and added %d, want 2 and 1", skipped, added)
	}
	again, err := ParseCSV("november.csv", first, acct, m)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(again, a) {
		t.Error("reading the same file twice gave different results")
	}
	other, err := ParseCSV("november.csv", first, "trust-account-2", m)
	if err != nil {
		t.Fatal(err)
	}
	if other.Statements[0].Lines[0].ID == a.Statements[0].Lines[0].ID {
		t.Error("two accounts got the same line id")
	}
}

func TestLineID(t *testing.T) {
	base := LineID(acct, d("2026-11-30"), -1200, "SERVICE CHARGE", "", "", 0)
	if !strings.HasPrefix(base, "csv-") || len(base) != 4+64 {
		t.Errorf("id %q", base)
	}
	if LineID(acct, d("2026-11-30"), -1200, "  SERVICE   CHARGE ", "", "", 0) != base {
		t.Error("spacing in the description changed the id")
	}
	for name, other := range map[string]string{
		"account":     LineID("trust-account-2", d("2026-11-30"), -1200, "SERVICE CHARGE", "", "", 0),
		"date":        LineID(acct, d("2026-12-01"), -1200, "SERVICE CHARGE", "", "", 0),
		"amount":      LineID(acct, d("2026-11-30"), 1200, "SERVICE CHARGE", "", "", 0),
		"description": LineID(acct, d("2026-11-30"), -1200, "SERVICE CHARGES", "", "", 0),
		"position":    LineID(acct, d("2026-11-30"), -1200, "SERVICE CHARGE", "", "", 1),
		"field shift": LineID(acct+"2026-11-30", d("2026-11-30"), -1200, "SERVICE CHARGE", "", "", 0),
	} {
		if other == base {
			t.Errorf("changing the %s kept the id", name)
		}
	}
}

func TestParseCSVErrors(t *testing.T) {
	amount := Mapping{DateFormat: "MM/DD/YYYY", Date: "Date", Amount: "Amount", Description: "Description"}
	split := Mapping{DateFormat: "MM/DD/YYYY", Date: "Date", Debit: "Debit", Credit: "Credit", Description: "Description"}
	tests := []struct {
		name    string
		data    string
		mapping Mapping
		line    int
		want    string
	}{
		{"bad date", "Date,Amount,Description\n11/03/2026,1.00,A\n2026-11-04,1.00,B\n", amount, 3, `"2026-11-04" isn't a date in the format MM/DD/YYYY`},
		{"impossible date", "Date,Amount,Description\n02/30/2026,1.00,A\n", amount, 2, `"02/30/2026" isn't a date`},
		{"no date", "Date,Amount,Description\n,1.00,A\n", amount, 2, `no date in the "Date" column`},
		{"bad amount", "Date,Amount,Description\n11/03/2026,1.00,A\n\n11/04/2026,12.3.4,B\n", amount, 4, `The amount "12.3.4" isn't a number`},
		{"two signs", "Date,Amount,Description\n11/03/2026,(-1.00),A\n", amount, 2, "more than one sign"},
		{"both columns", "Date,Debit,Credit,Description\n11/03/2026,1.00,2.00,A\n", split, 2, `both the "Debit" and "Credit" columns`},
		{"bad debit", "Date,Debit,Credit,Description\n11/03/2026,ten,,A\n", split, 2, `"ten" isn't a number in the "Debit" column`},
		{"header missing", "When,Amount,Description\n11/03/2026,1.00,A\n", amount, 0, `no header row with the columns "Date", "Amount" and "Description"`},
		{"no header column", "11/03/2026,1.00\n", Mapping{NoHeader: true, DateFormat: "MM/DD/YYYY", Date: "Column 1", Amount: "Column 3"}, 0, `no "Column 3" column`},
		{"mapping without date", "x", Mapping{DateFormat: "MM/DD/YYYY", Amount: "Amount"}, 0, "Pick the column that holds the date."},
		{"mapping without format", "x", Mapping{Date: "Date", Amount: "Amount"}, 0, "Pick the date format"},
		{"mapping unknown format", "x", Mapping{Date: "Date", DateFormat: "DD MMM YYYY", Amount: "Amount"}, 0, "Pick the date format"},
		{"mapping without amount", "x", Mapping{Date: "Date", DateFormat: "YYYY-MM-DD"}, 0, "Pick the amount column"},
		{"mapping with both styles", "x", Mapping{Date: "Date", DateFormat: "YYYY-MM-DD", Amount: "A", Debit: "D"}, 0, "not both"},
		{"mapping bad delimiter", "x", Mapping{Date: "Date", DateFormat: "YYYY-MM-DD", Amount: "A", Delimiter: "#"}, 0, "column separator"},
		{"european amount without the setting", "Date,Amount,Description\n11/03/2026,\"12,34\",A\n", amount, 2, `"12,34" isn't a number`},
		{"bad direction", "Date,Amount,Type\n11/03/2026,1.00,Pending\n", Mapping{DateFormat: "MM/DD/YYYY", Date: "Date", Amount: "Amount", Direction: "Type"}, 2, `The "Type" column says "Pending", not debit or credit`},
		{"direction without amount", "x", Mapping{Date: "Date", DateFormat: "YYYY-MM-DD", Debit: "D", Direction: "T"}, 0, "goes with one amount column"},
		{"footer row", "Date,Amount,Description\n11/03/2026,1.00,A\nTotal,1.00,\n", amount, 3, `"Total" isn't a date`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := ParseCSV("bad.csv", []byte(tt.data), acct, tt.mapping)
			var pe *ParseError
			if !errors.As(err, &pe) {
				t.Fatalf("err = %v, want a ParseError", err)
			}
			if pe.Line != tt.line || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("err = %q (line %d), want line %d containing %q", err, pe.Line, tt.line, tt.want)
			}
		})
	}
	if _, err := ParseCSV("x.csv", []byte("Date,Amount\n"), " ", amount); err == nil {
		t.Error("ParseCSV took an empty account key")
	}
}

func TestParseCSVVariants(t *testing.T) {
	tests := []struct {
		name    string
		data    string
		mapping Mapping
		cents   []int64
		desc    []string
	}{
		{"semicolon", "Date;Amount;Description\n2026-11-03;-1.50;A\n", Mapping{Delimiter: ";", DateFormat: "YYYY-MM-DD", Date: "Date", Amount: "Amount", Description: "Description"}, []int64{-150}, []string{"A"}},
		{"tab", "Date\tAmount\n2026-11-03\t2\n", Mapping{Delimiter: "tab", DateFormat: "YYYY-MM-DD", Date: "Date", Amount: "Amount"}, []int64{200}, []string{""}},
		{"crlf and bom", "\xEF\xBB\xBFDate,Amount\r\n2026-11-03,3\r\n", Mapping{DateFormat: "YYYY-MM-DD", Date: "date", Amount: "AMOUNT"}, []int64{300}, []string{""}},
		{"windows-1252", "Date,Amount,Memo\n2026-11-03,4,Caf\xe9\n", Mapping{DateFormat: "YYYY-MM-DD", Date: "Date", Amount: "Amount", Description: "Memo"}, []int64{400}, []string{"Café"}},
		{"utf-16", string(utf16le("Date,Amount\n2026-11-03,5\n")), Mapping{DateFormat: "YYYY-MM-DD", Date: "Date", Amount: "Amount"}, []int64{500}, []string{""}},
		{"quoted newline in description", "Date,Amount,Description\n2026-11-03,6,\"two\nlines\"\n2026-11-04,7,B\n", Mapping{DateFormat: "YYYY-MM-DD", Date: "Date", Amount: "Amount", Description: "Description"}, []int64{600, 700}, []string{"two lines", "B"}},
		{"zero line", "Date,Debit,Credit\n2026-11-03,0.00,\n", Mapping{DateFormat: "YYYY-MM-DD", Date: "Date", Debit: "Debit", Credit: "Credit"}, []int64{0}, []string{""}},
		{"negative debit", "Date,Debit,Credit\n2026-11-03,-8.00,\n2026-11-04,,-9.00\n", Mapping{DateFormat: "YYYY-MM-DD", Date: "Date", Debit: "Debit", Credit: "Credit"}, []int64{-800, 900}, []string{"", ""}},
		{"credit column only", "Date,Credit\n2026-11-03,10\n", Mapping{DateFormat: "YYYY-MM-DD", Date: "Date", Credit: "Credit"}, []int64{1000}, []string{""}},
		{"date with time", "Date,Amount\n11/03/2026 12:00:00 AM,11\n", Mapping{DateFormat: "MM/DD/YYYY", Date: "Date", Amount: "Amount"}, []int64{1100}, []string{""}},
		{"rows with no amount are skipped", "Date,Amount\n11/03/2026,\n11/04/2026,1\n11/05/2026\n", Mapping{DateFormat: "MM/DD/YYYY", Date: "Date", Amount: "Amount"}, []int64{100}, []string{""}},
		{"decimal comma", "Datum;Betrag;Text\n03.11.2026;-1.234,56;A\n04.11.2026;7,5;B\n", Mapping{Delimiter: ";", DecimalComma: true, DateFormat: "DD.MM.YYYY", Date: "Datum", Amount: "Betrag", Description: "Text"}, []int64{-123456, 750}, []string{"A", "B"}},
		{"direction column", "Date,Transaction Type,Transaction Amount\n11/03/2026,Debit,50.00\n11/04/2026,CR,$7.00\n11/05/2026,withdrawal,-1.00\n", Mapping{DateFormat: "MM/DD/YYYY", Date: "Date", Amount: "Transaction Amount", Direction: "Transaction Type"}, []int64{-5000, 700, -100}, []string{"", "", ""}},
		{"header only", "Date,Amount\n", Mapping{DateFormat: "MM/DD/YYYY", Date: "Date", Amount: "Amount"}, []int64{}, []string{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f, err := ParseCSV("v.csv", []byte(tt.data), acct, tt.mapping)
			if err != nil {
				t.Fatal(err)
			}
			var gotC []int64
			var gotD []string
			for _, l := range f.Statements[0].Lines {
				gotC = append(gotC, l.AmountCents)
				gotD = append(gotD, l.Description)
			}
			if len(gotC) != len(tt.cents) || (len(gotC) > 0 && (!reflect.DeepEqual(gotC, tt.cents) || !reflect.DeepEqual(gotD, tt.desc))) {
				t.Errorf("amounts %v descriptions %q, want %v %q", gotC, gotD, tt.cents, tt.desc)
			}
		})
	}
}

func utf16le(s string) []byte {
	out := []byte{0xFF, 0xFE}
	for _, r := range s {
		out = append(out, byte(r), byte(r>>8))
	}
	return out
}

func TestProposeMapping(t *testing.T) {
	tests := []struct {
		name    string
		data    string
		want    Mapping
		missing []string
	}{
		{"checking export",
			"Details,Posting Date,Description,Amount,Type,Balance,Check or Slip #\nDEBIT,11/30/2026,SERVICE CHARGE,-12.00,FEE,100.00,\n",
			Mapping{DateFormat: "MM/DD/YYYY", Date: "Posting Date", Amount: "Amount", Description: "Description", CheckNumber: "Check or Slip #"}, nil},
		{"card export with debit and credit",
			"Transaction Date,Posted Date,Card No.,Description,Category,Debit,Credit\n2026-11-02,2026-11-03,1234,Supplies,Office,19.99,\n",
			Mapping{DateFormat: "YYYY-MM-DD", Date: "Posted Date", Debit: "Debit", Credit: "Credit", Description: "Description"}, nil},
		{"withdrawals and deposits",
			"Date,Transaction Description,Withdrawals,Deposits,Reference Number\n3/4/2026,Deposit,,100.00,9\n",
			Mapping{DateFormat: "MM/DD/YYYY", Date: "Date", Debit: "Withdrawals", Credit: "Deposits", Description: "Transaction Description", Reference: "Reference Number"}, nil},
		{"day first dates",
			"Date;Amount;Narrative\n25/11/2026;-1,00;A\n03/11/2026;2,00;B\n",
			Mapping{Delimiter: ";", DecimalComma: true, DateFormat: "DD/MM/YYYY", Date: "Date", Amount: "Amount", Description: "Narrative"}, nil},
		{"ambiguous dates prefer month first",
			"Date,Amount\n03/11/2026,1\n",
			Mapping{DateFormat: "MM/DD/YYYY", Date: "Date", Amount: "Amount"}, nil},
		{"title rows above header",
			"Example Law LLC\nIOLTA statement\n\nDate,Amount,Memo,Chk #\n2026-11-03,1,A,\n",
			Mapping{DateFormat: "YYYY-MM-DD", Date: "Date", Amount: "Amount", Description: "Memo", CheckNumber: "Chk #"}, nil},
		{"no amount column",
			"Date,Description\n2026-11-03,A\n",
			Mapping{DateFormat: "YYYY-MM-DD", Date: "Date", Description: "Description"}, []string{"amount"}},
		{"unreadable dates",
			"Date,Amount\nNov 3 2026,1\n",
			Mapping{Date: "Date", Amount: "Amount"}, []string{"date format"}},
		{"nothing known",
			"Foo,Bar\nx,y\n",
			Mapping{}, []string{"date", "amount"}},
		{"data with no header",
			"2026-11-03,PAYMENT,-4.00\n2026-11-04,DEPOSIT,5\n",
			Mapping{NoHeader: true, DateFormat: "YYYY-MM-DD", Date: "Column 1", Amount: "Column 3", Description: "Column 2"}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := mustPropose(t, []byte(tt.data))
			if !reflect.DeepEqual(p.Mapping, tt.want) || !reflect.DeepEqual(p.Missing, tt.missing) {
				t.Errorf("got %+v missing %v\nwant %+v missing %v", p.Mapping, p.Missing, tt.want, tt.missing)
			}
		})
	}
	if _, err := ProposeMapping([]byte("\n\n")); err == nil || !strings.Contains(err.Error(), "empty") {
		t.Errorf("empty file err = %v", err)
	}
	// The sample stops after a few rows however long the file is.
	long := "Date,Amount\n" + strings.Repeat("2026-11-03,1\n", 20)
	if p := mustPropose(t, []byte(long)); len(p.Sample) != 5 || !reflect.DeepEqual(p.Headers, []string{"Date", "Amount"}) {
		t.Errorf("sample %d rows, headers %v", len(p.Sample), p.Headers)
	}
}

func TestParseAmount(t *testing.T) {
	good := map[string]int64{
		"1500":         150000,
		"1,500.00":     150000,
		"$1,500.00":    150000,
		"+$1,500.00":   150000,
		"-1500.5":      -150050,
		"$(5.00)":      -500,
		"1,234,567.89": 123456789,
		"-$35.50":      -3550,
		"$-35.50":      -3550,
		"- $35.50":     -3550,
		"(250.00)":     -25000,
		"($250.00)":    -25000,
		"35.50-":       -3550,
		"−35.50":       -3550,
		".5":           50,
		"0.00":         0,
		"12.300":       1230,
		"100.00 CR":    10000,
		"100.00 DR":    -10000,
		"100.00dr":     -10000,
		" 7 ":          700,
		"007.10":       710,
	}
	for in, want := range good {
		got, err := ParseAmount(in)
		if err != nil || got != want {
			t.Errorf("ParseAmount(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "  ", "$", "abc", "1.2.3", "1.005", "--1", "-1-", "$$1", "1e5", "12 34", "(1", "()", "9999999999999999.00", "1,5.0,0x", "12,34", "1,2,3", "1234,567", "1,23.00", ",100", "1.00,5"} {
		if got, err := ParseAmount(bad); err == nil {
			t.Errorf("ParseAmount(%q) = %d, want an error", bad, got)
		}
	}
}

func TestParseDate(t *testing.T) {
	tests := []struct{ in, format, want string }{
		{"11/30/2026", "MM/DD/YYYY", "2026-11-30"},
		{"1/5/2026", "MM/DD/YYYY", "2026-01-05"},
		{"1/5/2026", "M/D/YYYY", "2026-01-05"},
		{"1/5/26", "M/D/YY", "2026-01-05"},
		{"01/05/26", "mm/dd/yy", "2026-01-05"},
		{"2026-11-30", "YYYY-MM-DD", "2026-11-30"},
		{"2026-11-30T00:00:00Z", "YYYY-MM-DD", "2026-11-30"},
		{"2026/11/30", "YYYY/MM/DD", "2026-11-30"},
		{"20261130", "YYYYMMDD", "2026-11-30"},
		{"11-30-2026", "MM-DD-YYYY", "2026-11-30"},
		{"11-30-26", "MM-DD-YY", "2026-11-30"},
		{"30/11/2026", "DD/MM/YYYY", "2026-11-30"},
		{"30/11/26", "DD/MM/YY", "2026-11-30"},
		{"30.11.2026", "DD.MM.YYYY", "2026-11-30"},
		{"30-11-2026", "DD-MM-YYYY", "2026-11-30"},
		{"2/29/2024", "MM/DD/YYYY", "2024-02-29"},
		{"11/30/2026 3:04 PM", "MM/DD/YYYY", "2026-11-30"},
	}
	for _, tt := range tests {
		got, err := ParseDate(tt.in, tt.format)
		if err != nil || !got.Equal(d(tt.want)) {
			t.Errorf("ParseDate(%q, %q) = %v, %v; want %s", tt.in, tt.format, got, err, tt.want)
		}
	}
	bad := []struct{ in, format string }{
		{"", "MM/DD/YYYY"}, {"13/01/2026", "MM/DD/YYYY"}, {"2/29/2026", "MM/DD/YYYY"}, {"11/30/26", "MM/DD/YYYY"},
		{"11/30/2026", "MM/DD/YY"}, {"2026-11-30", "MM/DD/YYYY"}, {"11/30/2026 later", "MM/DD/YYYY"},
		{"2026113", "YYYYMMDD"}, {"11/30", "MM/DD/YYYY"}, {"111/30/2026", "MM/DD/YYYY"}, {"a/b/c", "MM/DD/YYYY"},
		{"11/30/2026", "someday"},
	}
	for _, tt := range bad {
		if got, err := ParseDate(tt.in, tt.format); err == nil {
			t.Errorf("ParseDate(%q, %q) = %v, want an error", tt.in, tt.format, got)
		}
	}
	// Every listed format reads a date it writes.
	for _, f := range DateFormats {
		if canonicalDateFormat(f) != f {
			t.Errorf("format %q isn't canonical", f)
		}
	}
}

func TestFormatCents(t *testing.T) {
	for c, want := range map[int64]string{0: "0.00", 5: "0.05", -150000: "-1,500.00", 123456789: "1,234,567.89", 100000000: "1,000,000.00"} {
		if got := FormatCents(c); got != want {
			t.Errorf("FormatCents(%d) = %q, want %q", c, got, want)
		}
	}
}

// A CSV file names no account and its lines carry nothing but what the bank printed.
func TestCSVNoAccountNumber(t *testing.T) {
	f, err := ParseCSV("amount-style.csv", fixture(t, "amount-style.csv"), acct, mustPropose(t, fixture(t, "amount-style.csv")).Mapping)
	if err != nil {
		t.Fatal(err)
	}
	js, _ := json.Marshal(f)
	if strings.Contains(string(js), acct) || strings.Contains(string(js), `"key"`) {
		t.Errorf("CSV output holds the account key: %s", js)
	}
}

// A bank's opening balance line has a date and no amount; it's skipped and listed.
func TestParseCSVSkippedLines(t *testing.T) {
	data := []byte("Description,,Summary Amt.\nBeginning balance as of 11/01/2026,,\"1,000.00\"\n\nDate,Description,Amount,Running Bal.\n" +
		"11/01/2026,Beginning balance as of 11/01/2026,,\"1,000.00\"\n11/03/2026,DEPOSIT AVERY SAMPLE,\"1,500.00\",\"2,500.00\"\n")
	p := mustPropose(t, data)
	want := Mapping{DateFormat: "MM/DD/YYYY", Date: "Date", Amount: "Amount", Description: "Description"}
	if !reflect.DeepEqual(p.Mapping, want) {
		t.Fatalf("proposed %+v", p.Mapping)
	}
	f, err := ParseCSV("stmt.csv", data, acct, p.Mapping)
	if err != nil {
		t.Fatal(err)
	}
	st := f.Statements[0]
	if f.LineCount != 1 || st.Lines[0].AmountCents != 150000 || !reflect.DeepEqual(st.SkippedLines, []int{5}) {
		t.Errorf("lines %+v skipped %v", st.Lines, st.SkippedLines)
	}
}

// Two same-day checks with the same amount and description keep their ids when a later
// export lists them in the other order.
func TestParseCSVCheckOrder(t *testing.T) {
	m := Mapping{DateFormat: "MM/DD/YYYY", Date: "Date", Amount: "Amount", Description: "Description", CheckNumber: "Check"}
	first, err := ParseCSV("a.csv", []byte("Date,Description,Amount,Check\n11/02/2026,CHECK,-100.00,101\n"), acct, m)
	if err != nil {
		t.Fatal(err)
	}
	second, err := ParseCSV("b.csv", []byte("Date,Description,Amount,Check\n11/02/2026,CHECK,-100.00,102\n11/02/2026,CHECK,-100.00,101\n"), acct, m)
	if err != nil {
		t.Fatal(err)
	}
	l := second.Statements[0].Lines
	if l[1].ID != first.Statements[0].Lines[0].ID || l[0].ID == l[1].ID {
		t.Errorf("check 101 id changed with row order: %s vs %s", l[1].ID, first.Statements[0].Lines[0].ID)
	}
}

func TestProposeMappingMoreBanks(t *testing.T) {
	tests := []struct {
		name string
		data string
		want Mapping
	}{
		{"title row with a date",
			"Account:,Trust ...1234\nFrom:,11/01/2026\nTo:,11/30/2026\n\nDate,Description,Amount\n11/03/2026,A,1.00\n",
			Mapping{DateFormat: "MM/DD/YYYY", Date: "Date", Amount: "Amount", Description: "Description"}},
		{"unsigned amounts with a type column",
			"Account Number,Transaction Date,Transaction Amount,Transaction Type,Balance,Description\n360123456789,11/03/26,50.00,Debit,950.00,ATM\n360123456789,11/04/26,7.00,Credit,957.00,Interest\n",
			Mapping{DateFormat: "MM/DD/YY", Date: "Transaction Date", Amount: "Transaction Amount", Direction: "Transaction Type", Description: "Description"}},
		{"signed amounts keep no direction",
			"Details,Posting Date,Description,Amount,Type\nDEBIT,11/30/2026,FEE,-12.00,FEE\n",
			Mapping{DateFormat: "MM/DD/YYYY", Date: "Posting Date", Amount: "Amount", Description: "Description"}},
		{"decimal comma",
			"Date;Amount;Description\n30.11.2026;-1.234,56;A\n",
			Mapping{Delimiter: ";", DecimalComma: true, DateFormat: "DD.MM.YYYY", Date: "Date", Amount: "Amount", Description: "Description"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := mustPropose(t, []byte(tt.data))
			if !reflect.DeepEqual(p.Mapping, tt.want) {
				t.Errorf("got %+v\nwant %+v", p.Mapping, tt.want)
			}
		})
	}
}

// The mapping preview shows no account or card number (B3-ALL-04).
func TestProposalSampleMasksNumbers(t *testing.T) {
	data := "Account Number,Card No.,Date,Amount,Reference,Description\n" +
		"360123456789,1234,11/03/2026,1.00,4000 0000 0000 9999,Transfer\n"
	p := mustPropose(t, []byte(data))
	got := p.Sample[0]
	want := []string{"****6789", "****", "11/03/2026", "1.00", "****9999", "Transfer"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("sample = %q, want %q", got, want)
	}
	js, _ := json.Marshal(p)
	for _, secret := range []string{"360123456789", "4000 0000 0000 9999"} {
		if strings.Contains(string(js), secret) {
			t.Errorf("proposal holds %q", secret)
		}
	}
}
