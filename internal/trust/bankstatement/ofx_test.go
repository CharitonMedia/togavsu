package bankstatement

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func d(s string) time.Time {
	t, err := time.Parse(time.DateOnly, s)
	if err != nil {
		panic(err)
	}
	return t
}

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

type wantLine struct {
	id, posted string
	cents      int64
	desc       string
	check, ref string
	typ        string
}

type wantStatement struct {
	label, last4, currency string
	start, end             string
	balance                *int64
	balanceAsOf            string
	lines                  []wantLine
	duplicates             int
}

func cents(c int64) *int64 { return &c }

func checkStatement(t *testing.T, got Statement, want wantStatement) {
	t.Helper()
	if got.Account.Label() != want.label || got.Account.Last4 != want.last4 {
		t.Errorf("account = %q last4 %q, want %q %q", got.Account.Label(), got.Account.Last4, want.label, want.last4)
	}
	if fp := got.Account.Fingerprint([]byte("synthetic-test-secret")); len(fp) != 64 {
		t.Errorf("account fingerprint %q isn't an HMAC-SHA256", fp)
	}
	if got.Currency != want.currency {
		t.Errorf("currency = %q, want %q", got.Currency, want.currency)
	}
	if want.start != "" && !got.Start.Equal(d(want.start)) {
		t.Errorf("start = %v, want %s", got.Start, want.start)
	}
	if want.end != "" && !got.End.Equal(d(want.end)) {
		t.Errorf("end = %v, want %s", got.End, want.end)
	}
	switch {
	case want.balance == nil && got.LedgerBalance != nil:
		t.Errorf("ledger balance = %+v, want none", got.LedgerBalance)
	case want.balance != nil && got.LedgerBalance == nil:
		t.Errorf("no ledger balance, want %d", *want.balance)
	case want.balance != nil:
		if got.LedgerBalance.AmountCents != *want.balance || !got.LedgerBalance.AsOf.Equal(d(want.balanceAsOf)) {
			t.Errorf("ledger balance = %+v, want %d on %s", got.LedgerBalance, *want.balance, want.balanceAsOf)
		}
	}
	if got.Duplicates != want.duplicates {
		t.Errorf("duplicates = %d, want %d", got.Duplicates, want.duplicates)
	}
	if len(got.Lines) != len(want.lines) {
		t.Fatalf("got %d lines, want %d: %+v", len(got.Lines), len(want.lines), got.Lines)
	}
	for i, w := range want.lines {
		g := got.Lines[i]
		if g.ID != w.id || !g.PostedOn.Equal(d(w.posted)) || g.AmountCents != w.cents || g.Description != w.desc ||
			g.CheckNumber != w.check || g.Reference != w.ref || g.Type != w.typ {
			t.Errorf("line %d = %+v\nwant %+v", i, g, w)
		}
		if g.SourceLine <= 0 {
			t.Errorf("line %d has no source line", i)
		}
		if g.PostedOn.Location() != time.UTC {
			t.Errorf("line %d posted in %v, want UTC", i, g.PostedOn.Location())
		}
	}
}

// TRC-02: OFX-family files of several dialects give their lines, the ledger balance and
// the statement end date.
func TestParseOFXDialects(t *testing.T) {
	tests := []struct {
		file   string
		format Format
		want   []wantStatement
	}{
		{"ofx1-sgml-firsttestcounty.ofx", FormatOFX, []wantStatement{{
			label: "Checking ending 6789", last4: "6789", currency: "USD",
			start: "2026-11-01", end: "2026-11-30", balance: cents(420250), balanceAsOf: "2026-11-30",
			lines: []wantLine{
				{"FTB20261103001", "2026-11-03", 150000, "DEPOSIT AVERY SAMPLE Retainer 2026-0001", "", "", "DEP"},
				{"FTB20261110001", "2026-11-10", -25000, "CHECK 1001", "1001", "", "CHECK"},
				{"FTB20261115001", "2026-11-15", -3550, "Testcounty Clerk’s Office Filing fee", "", "778899", "DEBIT"},
				{"FTB20261130001", "2026-11-30", -1200, "SERVICE CHARGE", "", "", "FEE"},
			},
		}}},
		{"ofx2-xml-placeholdercu.ofx", FormatOFX, []wantStatement{{
			label: "Checking ending 3210", last4: "3210", currency: "USD",
			start: "2026-11-01", end: "2026-11-30", balance: cents(60042), balanceAsOf: "2026-11-30",
			lines: []wantLine{
				{"PCU-0001", "2026-11-04", 100000, "LawPay deposit Sample & Placeholder", "", "", "CREDIT"},
				{"PCU-0002", "2026-11-12", -40000, "Jordan Testwell Café reimbursement", "2002", "", "CHECK"},
				{"PCU-0003", "2026-11-30", 42, "Interest", "", "", "INT"},
			},
		}}},
		{"quicken.qfx", FormatQFX, []wantStatement{{
			label: "Checking ending 1234", last4: "1234", currency: "USD",
			start: "2026-11-01", end: "2026-11-30", balance: cents(65025), balanceAsOf: "2026-11-30",
			lines: []wantLine{
				// [+5.30:IST] keeps the date the bank wrote.
				{"QFX-77-1", "2026-11-06", 75025, "Deposit Riley Placeholder Señor Sample", "", "", "DEP"},
				{"QFX-77-2", "2026-11-18", -10000, "CHECK 1003", "0001003", "", "CHECK"},
			},
		}}},
		{"quickbooks.qbo", FormatQBO, []wantStatement{{
			label: "Checking ending 7788", last4: "7788", currency: "USD",
			start: "2026-11-01", end: "2026-11-30", balance: cents(200000), balanceAsOf: "2026-11-30",
			lines: []wantLine{
				// Two identical same-day settlements keep their own FITIDs.
				{"QBO202611090001", "2026-11-09", 100000, "ACH CREDIT EXAMPLE LAW LLC SETTLEMENT 2026-0001", "", "", "CREDIT"},
				{"QBO202611090002", "2026-11-09", 100000, "ACH CREDIT EXAMPLE LAW LLC SETTLEMENT 2026-0001", "", "", "CREDIT"},
			},
		}}},
		{"multi-account.ofx", FormatOFX, []wantStatement{
			{label: "Checking ending 1111", last4: "1111", currency: "USD", start: "2026-11-01", end: "2026-11-30",
				balance: cents(200000), balanceAsOf: "2026-11-30",
				lines: []wantLine{{"A1", "2026-11-02", 200000, "Operating deposit", "", "", "DEP"}}},
			{label: "Savings ending 2222", last4: "2222", currency: "USD", start: "2026-11-01", end: "2026-11-30",
				balance: cents(100000), balanceAsOf: "2026-11-30",
				lines: []wantLine{
					{"A1", "2026-11-03", 150000, "IOLTA deposit Avery Sample", "", "", "DEP"},
					{"A2", "2026-11-20", -50000, "Transfer to operating", "", "", "DEBIT"},
				}},
			{label: "Credit card ending 9999", last4: "9999", currency: "USD", start: "2026-11-01", end: "2026-11-30",
				balance: cents(-1999), balanceAsOf: "2026-11-30",
				lines: []wantLine{{"C1", "2026-11-05", -1999, "Office supplies", "", "", "DEBIT"}}},
		}},
	}
	for _, tt := range tests {
		t.Run(tt.file, func(t *testing.T) {
			data := fixture(t, tt.file)
			f, err := ParseOFX(tt.file, data)
			if err != nil {
				t.Fatal(err)
			}
			if f.Name != tt.file || f.Format != tt.format || f.Size != len(data) || f.SHA256 != SHA256(data) || len(f.SHA256) != 64 {
				t.Errorf("file = %q %q size %d sha %q", f.Name, f.Format, f.Size, f.SHA256)
			}
			total := 0
			for _, w := range tt.want {
				total += len(w.lines)
			}
			if f.LineCount != total {
				t.Errorf("line count = %d, want %d", f.LineCount, total)
			}
			if len(f.Statements) != len(tt.want) {
				t.Fatalf("got %d statements, want %d", len(f.Statements), len(tt.want))
			}
			for i, w := range tt.want {
				checkStatement(t, f.Statements[i], w)
			}
		})
	}
}

// TRC-02: reading the same file again gives the same ids and file hash, so the importer
// skips every line.
func TestParseOFXStableIDs(t *testing.T) {
	for _, name := range []string{"ofx1-sgml-firsttestcounty.ofx", "quickbooks.qbo"} {
		data := fixture(t, name)
		a, err := ParseOFX(name, data)
		if err != nil {
			t.Fatal(err)
		}
		b, err := ParseOFX(name, append([]byte(nil), data...))
		if err != nil {
			t.Fatal(err)
		}
		if a.SHA256 != b.SHA256 {
			t.Errorf("%s: hash changed", name)
		}
		imported := map[string]bool{}
		for _, l := range a.Statements[0].Lines {
			imported[l.ID] = true
		}
		for _, l := range b.Statements[0].Lines {
			if !imported[l.ID] {
				t.Errorf("%s: second read has new id %q", name, l.ID)
			}
		}
	}
}

func TestMultiAccountPick(t *testing.T) {
	f, err := ParseOFX("multi-account.ofx", fixture(t, "multi-account.ofx"))
	if err != nil {
		t.Fatal(err)
	}
	var savings *Statement
	for i := range f.Statements {
		if f.Statements[i].Account.Matches("555-000-22222") {
			savings = &f.Statements[i]
		}
	}
	if savings == nil || savings.Account.Type != "SAVINGS" {
		t.Fatalf("Matches didn't find savings: %v", savings)
	}
	if f.Statements[0].Account.Matches("55500022222") || f.Statements[0].Account.Matches("") {
		t.Error("checking matched the savings number or an empty one")
	}
	secret := []byte("synthetic-test-secret")
	fp := savings.Account.Fingerprint(secret)
	again, _ := ParseOFX("multi-account.ofx", fixture(t, "multi-account.ofx"))
	st, ok := again.StatementFor(secret, fp)
	if !ok || st.Account.Last4 != "2222" {
		t.Errorf("StatementFor = %v %v", st, ok)
	}
	if _, ok := again.StatementFor(secret, "nope"); ok {
		t.Error("StatementFor found an unknown fingerprint")
	}
	if _, ok := again.StatementFor([]byte("another-secret"), fp); ok {
		t.Error("a fingerprint matched under another secret")
	}
	if f.Statements[0].Account.Fingerprint(secret) == fp {
		t.Error("two accounts share a fingerprint")
	}
	if savings.Account.Fingerprint(nil) != "" || (Account{}).Fingerprint(secret) != "" {
		t.Error("fingerprint without a secret or account")
	}
}

const sgmlHead = "OFXHEADER:100\nDATA:OFXSGML\nVERSION:102\nENCODING:USASCII\nCHARSET:1252\n\n"

func stmt(trns string) string {
	return sgmlHead + "<OFX><BANKMSGSRSV1><STMTTRNRS><STMTRS><CURDEF>USD\n<BANKACCTFROM><BANKID>1<ACCTID>000123456789<ACCTTYPE>CHECKING</BANKACCTFROM>\n<BANKTRANLIST><DTSTART>20261101<DTEND>20261130\n" +
		trns + "</BANKTRANLIST></STMTRS></STMTTRNRS></BANKMSGSRSV1></OFX>\n"
}

func TestParseOFXDuplicates(t *testing.T) {
	trn := "<STMTTRN><TRNTYPE>DEP<DTPOSTED>20261103<TRNAMT>10.00<FITID>X1<NAME>Deposit</STMTTRN>\n"
	f, err := ParseOFX("dup.ofx", []byte(stmt(trn+trn+"<STMTTRN><TRNTYPE>DEP<DTPOSTED>20261103<TRNAMT>10.00<FITID>X2<NAME>Deposit</STMTTRN>\n")))
	if err != nil {
		t.Fatal(err)
	}
	st := f.Statements[0]
	if len(st.Lines) != 2 || st.Duplicates != 1 || f.LineCount != 2 || st.Lines[0].ID != "X1" || st.Lines[1].ID != "X2" {
		t.Errorf("lines %+v duplicates %d count %d", st.Lines, st.Duplicates, f.LineCount)
	}

	clash := "<STMTTRN><TRNTYPE>DEP<DTPOSTED>20261103<TRNAMT>99.00<FITID>X1<NAME>Deposit</STMTTRN>\n"
	_, err = ParseOFX("clash.ofx", []byte(stmt(trn+clash)))
	var pe *ParseError
	if !errors.As(err, &pe) || pe.Line != 11 || !strings.Contains(err.Error(), "same id (FITID) as the one on line 10") || strings.Contains(err.Error(), "X1") {
		t.Errorf("clashing FITID error = %v", err)
	}
}

func TestParseOFXErrors(t *testing.T) {
	ok := "<STMTTRN><TRNTYPE>DEP<DTPOSTED>20261103<TRNAMT>10.00<FITID>X1<NAME>Deposit</STMTTRN>\n"
	tests := []struct {
		name, data string
		line       int
		want       string
	}{
		{"not ofx", "Date,Amount\n11/03/2026,10.00\n", 0, "isn't an OFX, QFX or QBO statement"},
		{"no statement", sgmlHead + "<OFX><SIGNONMSGSRSV1><SONRS><STATUS><CODE>0</STATUS></SONRS></SIGNONMSGSRSV1></OFX>", 0, "no bank or credit card statement"},
		{"bad charset", strings.Replace(sgmlHead, "CHARSET:1252", "CHARSET:437", 1) + "<OFX></OFX>", 0, `character set "437"`},
		{"bad xml charset", `<?xml version="1.0" encoding="EBCDIC"?><OFX></OFX>`, 0, `character set "EBCDIC"`},
		{"cut off tag", sgmlHead + "<OFX><BANKMSGSRSV1\n", 7, "isn't closed with >"},
		{"open comment", sgmlHead + "<OFX>\n<!-- never closed", 8, "comment isn't closed"},
		{"empty tag", sgmlHead + "<OFX>\n<>\n</OFX>", 8, "empty tag"},
		{"no account", sgmlHead + "<OFX><STMTRS><CURDEF>USD\n</STMTRS></OFX>", 7, "has no account"},
		{"no acctid", sgmlHead + "<OFX><STMTRS>\n<BANKACCTFROM><BANKID>1\n</BANKACCTFROM></STMTRS></OFX>", 8, "has no ACCTID"},
		{"no fitid", stmt("<STMTTRN><TRNTYPE>DEP<DTPOSTED>20261103<TRNAMT>10.00</STMTTRN>\n"), 10, "has no FITID"},
		{"no date", stmt("<STMTTRN><TRNAMT>10.00<FITID>X9</STMTTRN>\n"), 10, "has no posted date"},
		{"bad date", stmt(ok + "<STMTTRN>\n<DTPOSTED>2026-11-03\n<TRNAMT>1<FITID>X2</STMTTRN>\n"), 12, `"2026-11-03" isn't an OFX date`},
		{"impossible date", stmt("<STMTTRN><DTPOSTED>20260231<TRNAMT>1<FITID>X2</STMTTRN>\n"), 10, `"20260231" isn't an OFX date`},
		{"bad time", stmt("<STMTTRN><DTPOSTED>20261103250000<TRNAMT>1<FITID>X2</STMTTRN>\n"), 10, "isn't an OFX date"},
		{"bad zone", stmt("<STMTTRN><DTPOSTED>20261103120000[5x]<TRNAMT>1<FITID>X2</STMTTRN>\n"), 10, "isn't an OFX date"},
		{"no amount", stmt("<STMTTRN><DTPOSTED>20261103<FITID>X3</STMTTRN>\n"), 10, "has no amount (TRNAMT)"},
		{"bad amount", stmt("<STMTTRN><DTPOSTED>20261103\n<TRNAMT>1O.00\n<FITID>X3</STMTTRN>\n"), 11, `(TRNAMT) "1O.00" isn't a number`},
		{"too many places", stmt("<STMTTRN><DTPOSTED>20261103<TRNAMT>1.005<FITID>X3</STMTTRN>\n"), 10, "isn't a number"},
		{"bad dtend", strings.Replace(stmt(ok), "<DTEND>20261130", "<DTEND>soon", 1), 9, "statement end date (DTEND)"},
		{"bad balance", strings.Replace(stmt(ok), "</BANKTRANLIST>", "</BANKTRANLIST><LEDGERBAL><BALAMT>lots<DTASOF>20261130</LEDGERBAL>", 1), 11, `ledger balance "lots"`},
		{"no balance amount", strings.Replace(stmt(ok), "</BANKTRANLIST>", "</BANKTRANLIST><LEDGERBAL><DTASOF>20261130</LEDGERBAL>", 1), 11, "has no BALAMT"},
		{"bad balance date", strings.Replace(stmt(ok), "</BANKTRANLIST>", "</BANKTRANLIST><LEDGERBAL><BALAMT>1<DTASOF>yesterday</LEDGERBAL>", 1), 11, "(DTASOF)"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := ParseOFX("bad.ofx", []byte(tt.data))
			var pe *ParseError
			if !errors.As(err, &pe) {
				t.Fatalf("err = %v, want a ParseError", err)
			}
			if pe.Line != tt.line || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("err = %q (line %d), want line %d containing %q", err, pe.Line, tt.line, tt.want)
			}
			if tt.line > 0 && !strings.HasPrefix(err.Error(), fmt.Sprintf("line %d: ", tt.line)) {
				t.Errorf("err = %q doesn't start with its line", err)
			}
			if strings.Contains(err.Error(), "123456789") {
				t.Errorf("error quotes the account number: %q", err)
			}
		})
	}
}

func TestParseOFXDialectQuirks(t *testing.T) {
	trn := "<STMTTRN><TRNTYPE>DEP<DTPOSTED>%s<TRNAMT>%s<FITID>Q1<NAME>%s</STMTTRN>\n"
	tests := []struct {
		name          string
		posted, amt   string
		nameTag       string
		wantDay       string
		wantCents     int64
		wantDesc      string
		transformData func(string) string
	}{
		{"date only", "20261103", "10.00", "A", "2026-11-03", 1000, "A", nil},
		{"hhmm", "202611030930", "10", "A", "2026-11-03", 1000, "A", nil},
		{"millis no zone", "20261103093000.123", ".5", "A", "2026-11-03", 50, "A", nil},
		{"zone name only offset", "20261103235959[-8]", "-0.01", "A", "2026-11-03", -1, "A", nil},
		{"zone with colon only", "20261103000000[0:]", "+1,5", "A", "2026-11-03", 150, "A", nil},
		{"tenths offset", "20261103000000[-3.5:NST]", "1", "A", "2026-11-03", 100, "A", nil},
		{"bare ampersand", "20261103", "1", "Sample & Placeholder", "2026-11-03", 100, "Sample & Placeholder", nil},
		{"numeric entity", "20261103", "1", "Sample &#38; Placeholder &#x41;", "2026-11-03", 100, "Sample & Placeholder A", nil},
		{"lowercase tags", "20261103", "1", "a", "2026-11-03", 100, "a", strings.ToLower},
		{"all on one line", "20261103", "1", "A", "2026-11-03", 100, "A", func(s string) string { return strings.ReplaceAll(s, "\n", "") }},
		{"utf-8 bom", "20261103", "1", "A", "2026-11-03", 100, "A", func(s string) string { return "\xEF\xBB\xBF" + s }},
		{"header-less body", "20261103", "1", "A", "2026-11-03", 100, "A", func(s string) string { return strings.TrimPrefix(s, sgmlHead) }},
		{"zone name only", "20261103120000[EST]", "1", "A", "2026-11-03", 100, "A", nil},
		{"self-closing empty memo", "20261103", "1", "A<MEMO/>", "2026-11-03", 100, "A", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			data := stmt(fmt.Sprintf(trn, tt.posted, tt.amt, tt.nameTag))
			if tt.transformData != nil {
				data = tt.transformData(data)
			}
			f, err := ParseOFX("q.ofx", []byte(data))
			if err != nil {
				t.Fatal(err)
			}
			l := f.Statements[0].Lines[0]
			if !l.PostedOn.Equal(d(tt.wantDay)) || l.AmountCents != tt.wantCents || l.Description != tt.wantDesc {
				t.Errorf("line = %+v", l)
			}
		})
	}
}

func TestParseOFXDate(t *testing.T) {
	tests := []struct {
		in      string
		day     string
		instant string
	}{
		{"20261130", "2026-11-30", "2026-11-30T00:00:00Z"},
		{"20261130235959.000[-5:EST]", "2026-11-30", "2026-12-01T04:59:59Z"},
		{"20261130120000[+5.30:IST]", "2026-11-30", "2026-11-30T06:30:00Z"},
		{"20261130120000[+5.5:IST]", "2026-11-30", "2026-11-30T06:30:00Z"},
		{"20261130120000[0:GMT]", "2026-11-30", "2026-11-30T12:00:00Z"},
		{"20240229", "2024-02-29", "2024-02-29T00:00:00Z"},
	}
	for _, tt := range tests {
		day, instant, err := parseOFXDate(tt.in)
		if err != nil {
			t.Errorf("%s: %v", tt.in, err)
			continue
		}
		if !day.Equal(d(tt.day)) || instant.UTC().Format(time.RFC3339) != tt.instant {
			t.Errorf("%s = %v %v", tt.in, day, instant.UTC())
		}
	}
	for _, bad := range []string{"", "2026113", "20261130.", "2026113012", "20261130120000.000[-5:EST", "20251229[99]", "20261130[+5.123]", "20261130120060x"} {
		if _, _, err := parseOFXDate(bad); err == nil {
			t.Errorf("%q parsed", bad)
		}
	}
}

func TestDetectFormat(t *testing.T) {
	tests := []struct {
		name string
		data string
		want Format
	}{
		{"a.OFX", "", FormatOFX},
		{"a.qfx", "", FormatQFX},
		{"a.QBO", "", FormatQBO},
		{"a.csv", "OFXHEADER:100", FormatCSV},
		{"download", "OFXHEADER:100\n<OFX>", FormatOFX},
		{"download", "OFXHEADER:100\n<OFX><INTU.BID>1", FormatQFX},
		{"download", "Date,Amount\n", FormatCSV},
	}
	for _, tt := range tests {
		if got := DetectFormat(tt.name, []byte(tt.data)); got != tt.want {
			t.Errorf("DetectFormat(%q, %q) = %q, want %q", tt.name, tt.data, got, tt.want)
		}
	}
}

// No full bank account number, Intuit user id or routing number leaves the package in
// what a caller would store, log, print or send (PRD 3 and B3-ALL-04).
func TestNoAccountNumberLeaves(t *testing.T) {
	secrets := []string{"000123456789", "9876-5432-10", "9876543210", "7700001234", "4455667788",
		"55500011111", "55500022222", "4000000000009999", "synthetic-quicken-user", "011000015", "222000111"}
	for _, name := range []string{"ofx1-sgml-firsttestcounty.ofx", "ofx2-xml-placeholdercu.ofx", "quicken.qfx", "quickbooks.qbo", "multi-account.ofx"} {
		f, err := ParseOFX(name, fixture(t, name))
		if err != nil {
			t.Fatal(err)
		}
		js, err := json.Marshal(f)
		if err != nil {
			t.Fatal(err)
		}
		printed := []string{string(js), fmt.Sprintf("%v", f), fmt.Sprintf("%+v", *f), fmt.Sprintf("%#v", f.Statements), fmt.Sprint(f.Statements[0].Account)}
		for _, out := range printed {
			for _, s := range secrets {
				if strings.Contains(out, s) {
					t.Errorf("%s: output holds %q: %s", name, s, out)
				}
			}
		}
	}
}

func TestDecodeEntities(t *testing.T) {
	for in, want := range map[string]string{
		"a &amp; b":       "a & b",
		"&lt;x&gt;":       "<x>",
		"&quot;&apos;":    `"'`,
		"AT&T":            "AT&T",
		"a &bogus; b":     "a &bogus; b",
		"&#169;&#xA9;":    "©©",
		"&#;&#x;&#12a;":   "&#;&#x;&#12a;",
		"&#99999999999;":  "&#99999999999;",
		"tail &":          "tail &",
		"&nbsp;x":         " x",
		"none":            "none",
		"&#X41;&amp&amp;": "A&amp&",
	} {
		if got := decodeEntities(in); got != want {
			t.Errorf("decodeEntities(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestDecodeText(t *testing.T) {
	if got := decodeCP1252([]byte{'a', 0x80, 0x92, 0x81, 0xE9}); got != "a€’\u0081é" {
		t.Errorf("cp1252 = %q", got)
	}
	if got := decodeLatin1([]byte{0x80, 0xF1}); got != "\u0080ñ" {
		t.Errorf("latin1 = %q", got)
	}
	le := []byte{0xFF, 0xFE, 'D', 0, 'a', 0, 0xE9, 0}
	be := []byte{0xFE, 0xFF, 0, 'D', 0, 'a', 0, 0xE9}
	for _, b := range [][]byte{le, be} {
		if got := decodeLoose(b); got != "Daé" {
			t.Errorf("utf16 = %q", got)
		}
	}
	if got := decodeLoose([]byte("caf\xe9")); got != "café" {
		t.Errorf("loose cp1252 = %q", got)
	}
	// A file labeled UTF-8 that isn't is read as Windows-1252.
	text, err := decodeOFX([]byte("OFXHEADER:100\nENCODING:UTF-8\nCHARSET:NONE\n\n<OFX>caf\xe9"))
	if err != nil || !strings.HasSuffix(text, "café") {
		t.Errorf("mislabeled utf-8 = %q %v", text, err)
	}
	text, err = decodeOFX([]byte(`<?xml version="1.0" encoding="ISO-8859-1"?><OFX>Se` + "\xf1" + `or`))
	if err != nil || !strings.HasSuffix(text, "Señor") {
		t.Errorf("xml latin1 = %q %v", text, err)
	}
	text, err = decodeOFX([]byte("<?xml version='1.0' encoding='windows-1252'?><OFX>\x93q\x94"))
	if err != nil || !strings.HasSuffix(text, "“q”") {
		t.Errorf("xml cp1252 = %q %v", text, err)
	}
}

func TestParseOFXCorrections(t *testing.T) {
	trn := func(fitid, amt, extra string) string {
		return "<STMTTRN><TRNTYPE>DEP<DTPOSTED>20261103<TRNAMT>" + amt + "<FITID>" + fitid + "<NAME>Deposit" + extra + "</STMTTRN>\n"
	}
	f, err := ParseOFX("c.ofx", []byte(stmt(
		trn("A", "10.00", "")+
			trn("B", "20.00", "")+
			trn("A2", "11.00", "<CORRECTFITID>A<CORRECTACTION>REPLACE")+
			trn("B-DEL", "20.00", "<CORRECTFITID>B<CORRECTACTION>delete")+
			trn("OLD-DEL", "5.00", "<CORRECTFITID>EARLIER<CORRECTACTION>DELETE"))))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, l := range f.Statements[0].Lines {
		got = append(got, fmt.Sprintf("%s %d %s %s", l.ID, l.AmountCents, l.Corrects, l.CorrectAction))
	}
	want := []string{"A2 1100  ", "OLD-DEL 500 EARLIER DELETE"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("lines = %q, want %q", got, want)
	}
	_, err = ParseOFX("c.ofx", []byte(stmt(trn("A", "1", "<CORRECTFITID>Z<CORRECTACTION>UNDO"))))
	if err == nil || !strings.Contains(err.Error(), `CORRECTACTION "UNDO"`) {
		t.Errorf("bad action err = %v", err)
	}
}

// Empty SGML leaves have no value to end them, so later tags nest under them. Fields
// are still found.
func TestParseOFXEmptyLeaves(t *testing.T) {
	f, err := ParseOFX("e.ofx", []byte(stmt("<STMTTRN><TRNTYPE>CHECK<DTPOSTED>20261103<TRNAMT>-1<FITID>E1<NAME><MEMO><CHECKNUM>55<REFNUM>R9</STMTTRN>\n<STMTTRN><TRNTYPE>DEP<DTPOSTED>20261104<TRNAMT>2<FITID>E2<NAME>Next</STMTTRN>\n")))
	if err != nil {
		t.Fatal(err)
	}
	l := f.Statements[0].Lines
	if len(l) != 2 || l[0].CheckNumber != "55" || l[0].Reference != "R9" || l[0].Description != "" || l[1].Description != "Next" {
		t.Errorf("lines = %+v", l)
	}
}

// A transaction left unclosed doesn't swallow the next one.
func TestParseOFXUnclosedAggregate(t *testing.T) {
	f, err := ParseOFX("u.ofx", []byte(stmt("<STMTTRN><TRNTYPE>DEP<DTPOSTED>20261103<TRNAMT>1<FITID>a<NAME>x\n<STMTTRN><TRNTYPE>DEP<DTPOSTED>20261104<TRNAMT>2<FITID>b<NAME>y\n")))
	if err != nil {
		t.Fatal(err)
	}
	l := f.Statements[0].Lines
	if f.LineCount != 2 || len(l) != 2 || l[0].ID != "a" || l[1].ID != "b" || l[1].SourceLine != 11 {
		t.Errorf("lines = %+v", l)
	}
}

func TestAccountLast4(t *testing.T) {
	for number, want := range map[string]string{"000123456789": "6789", "12-34-5": "2345", "1234": "", "12": ""} {
		a := newAccount("CHECKING", "1", number)
		if a.Last4 != want {
			t.Errorf("Last4(%q) = %q, want %q", number, a.Last4, want)
		}
		if want == "" && (a.Label() != "Checking account" || strings.Contains(fmt.Sprintf("%v %+v %#v", a, a, a), number)) {
			t.Errorf("short number %q shows: %v", number, a)
		}
	}
}

func TestParseOFXAmount(t *testing.T) {
	for in, want := range map[string]int64{"1500.00": 150000, "-12.5": -1250, "+.5": 50, "1,5": 150, "1,50": 150, "  7 ": 700} {
		if got, err := parseOFXAmount(in); err != nil || got != want {
			t.Errorf("parseOFXAmount(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "1,000", "1,000.00", "1.2.3", "--1", "abc", "1,2,3"} {
		if got, err := parseOFXAmount(bad); err == nil {
			t.Errorf("parseOFXAmount(%q) = %d, want an error", bad, got)
		}
	}
}
