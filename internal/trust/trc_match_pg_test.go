package trust

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/trust/bankstatement"
)

// Synthetic bank account number for the statement files. Only its last four (4242, the
// test trust account's) may be stored or shown anywhere.
const fullAccountNumber = "9876504242"

type ofxLine struct {
	fitid, posted, amount, name, check string
}

// ofxFile is a one-statement OFX 1 file for the test account.
func ofxFile(end, balance string, lines ...ofxLine) []byte {
	var b strings.Builder
	b.WriteString("OFXHEADER:100\nDATA:OFXSGML\nVERSION:103\nSECURITY:NONE\nENCODING:USASCII\nCHARSET:1252\nCOMPRESSION:NONE\nOLDFILEUID:NONE\nNEWFILEUID:NONE\n\n")
	b.WriteString("<OFX><SIGNONMSGSRSV1><SONRS><STATUS><CODE>0<SEVERITY>INFO</STATUS><DTSERVER>20261201<LANGUAGE>ENG</SONRS></SIGNONMSGSRSV1>\n")
	b.WriteString("<BANKMSGSRSV1><STMTTRNRS><TRNUID>1<STATUS><CODE>0<SEVERITY>INFO</STATUS><STMTRS><CURDEF>USD\n")
	b.WriteString("<BANKACCTFROM><BANKID>111000025<ACCTID>" + fullAccountNumber + "<ACCTTYPE>CHECKING</BANKACCTFROM>\n")
	b.WriteString("<BANKTRANLIST><DTSTART>20261101<DTEND>" + strings.ReplaceAll(end, "-", "") + "\n")
	for _, l := range lines {
		typ := "CREDIT"
		if strings.HasPrefix(l.amount, "-") {
			typ = "DEBIT"
		}
		b.WriteString("<STMTTRN><TRNTYPE>" + typ + "<DTPOSTED>" + strings.ReplaceAll(l.posted, "-", "") + "<TRNAMT>" + l.amount + "<FITID>" + l.fitid)
		if l.check != "" {
			b.WriteString("<CHECKNUM>" + l.check)
		}
		b.WriteString("<NAME>" + l.name + "</STMTTRN>\n")
	}
	b.WriteString("</BANKTRANLIST><LEDGERBAL><BALAMT>" + balance + "<DTASOF>" + strings.ReplaceAll(end, "-", "") + "</LEDGERBAL></STMTRS></STMTTRNRS></BANKMSGSRSV1></OFX>\n")
	return []byte(b.String())
}

func importBody(name string, data []byte, extra map[string]any) map[string]any {
	body := map[string]any{"file_name": name, "content_base64": base64.StdEncoding.EncodeToString(data)}
	for k, v := range extra {
		body[k] = v
	}
	return body
}

// dated posts an entry with a check or slip date.
func (e *env) dated(who domain.Principal, typ string, cents int64, on, method string, matter domain.ID) Entry {
	e.t.Helper()
	in := e.in(typ, cents)
	in.EffectiveOn, in.Method = on, method
	if method != "check" {
		in.CheckNumber = ""
	}
	if !matter.IsZero() {
		in.MatterID = matter
	}
	return e.post(who, in).Entry
}

func decodeJSON[T any](t *testing.T, code int, want int, body []byte) T {
	t.Helper()
	var v T
	if code != want {
		t.Fatalf("status %d, want %d: %s", code, want, body)
	}
	if err := json.Unmarshal(body, &v); err != nil {
		t.Fatalf("%v: %s", err, body)
	}
	return v
}

type linePage struct {
	Data []BankLine `json:"data"`
}

// byDate orders bank lines by bank date, then amount, for checks that read them in
// statement order. The API pages them by id.
func byDate(lines []BankLine) []BankLine {
	sort.Slice(lines, func(i, j int) bool {
		if lines[i].PostedOn != lines[j].PostedOn {
			return lines[i].PostedOn < lines[j].PostedOn
		}
		return lines[i].AmountCents < lines[j].AmountCents
	})
	return lines
}

// noAccountNumber checks every table in the trust test schema for the full account
// number. Only its last four may be stored.
func (e *env) noAccountNumber() {
	e.t.Helper()
	rows, err := e.db.QueryContext(e.ctx, `SELECT table_name FROM information_schema.tables WHERE table_schema = current_schema() AND table_type = 'BASE TABLE'`)
	if err != nil {
		e.t.Fatal(err)
	}
	var tables []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			e.t.Fatal(err)
		}
		tables = append(tables, n)
	}
	rows.Close()
	if len(tables) < 5 {
		e.t.Fatalf("only %d tables found", len(tables))
	}
	for _, table := range tables {
		var n int
		if err := e.db.QueryRowContext(e.ctx, `SELECT COUNT(*) FROM "`+table+`" t WHERE t::text LIKE '%98765%'`).Scan(&n); err != nil {
			e.t.Fatalf("%s: %v", table, err)
		}
		if n != 0 {
			e.t.Fatalf("table %s holds the full bank account number", table)
		}
	}
}

// TRC-02: an OFX file imports its lines and fills the statement's ending balance and
// date; importing it again skips every line. The full account number is never stored
// or answered, only the last four digits.
func TestPGTRC02OFXImport(t *testing.T) {
	e := newEnv(t)
	srv := e.server(t)
	staff := e.as(t, srv, "staff")
	file := ofxFile("2026-11-30", "1250.00",
		ofxLine{"F1", "2026-11-05", "1500.00", "Deposit Avery Sample", ""},
		ofxLine{"F2", "2026-11-12", "-250.00", "Check", "1001"},
	)
	path := "/api/v1/trust/accounts/" + string(e.account) + "/statements"
	code, body, _ := staff.do("POST", path, importBody("november.ofx", file, nil), "Idempotency-Key", "imp-1")
	res := decodeJSON[ImportResult](t, code, http.StatusCreated, body)
	if res.Imported != 2 || res.AlreadyImported != 0 || res.Import.Format != "ofx" || res.Import.StatementEndOn != "2026-11-30" ||
		res.Import.StatementBalanceCents == nil || *res.Import.StatementBalanceCents != 125000 || len(res.Import.SHA256) != 64 {
		t.Fatalf("first import: %+v", res)
	}
	if strings.Contains(string(body), "98765") {
		t.Fatalf("the response holds the account number: %s", body)
	}
	// The same key answers the stored result and stores nothing more.
	code, again, _ := staff.do("POST", path, importBody("november.ofx", file, nil), "Idempotency-Key", "imp-1")
	if code != http.StatusCreated || !bytes.Equal(bytes.TrimSpace(again), bytes.TrimSpace(body)) || e.count("bank_statement_imports") != 1 {
		t.Fatalf("replay %d %s", code, again)
	}
	// TRC-02: a second import of the same file skips every line.
	code, body, _ = staff.do("POST", path, importBody("november-again.ofx", file, nil))
	res = decodeJSON[ImportResult](t, code, http.StatusCreated, body)
	if res.Imported != 0 || res.AlreadyImported != 2 || e.count("bank_statement_lines") != 2 || e.count("bank_statement_imports") != 2 {
		t.Fatalf("reimport: %+v", res)
	}
	code, body, _ = staff.do("GET", "/api/v1/trust/accounts/"+string(e.account)+"/bank-lines", nil)
	lines := byDate(decodeJSON[linePage](t, code, http.StatusOK, body).Data)
	if len(lines) != 2 || lines[0].AmountCents != 150000 || lines[1].AmountCents != -25000 || lines[1].CheckNumber != "1001" || lines[0].PostedOn != "2026-11-05" {
		t.Fatalf("bank lines %+v", lines)
	}
	code, body, _ = staff.do("GET", path, nil)
	var imports struct {
		Data []BankImport `json:"data"`
	}
	if imports = decodeJSON[struct {
		Data []BankImport `json:"data"`
	}](t, code, http.StatusOK, body); len(imports.Data) != 2 {
		t.Fatalf("imports %s", body)
	}
	// A file for another account is refused and stores nothing.
	other := bytes.ReplaceAll(file, []byte(fullAccountNumber), []byte("9876501111"))
	code, body, _ = staff.do("POST", path, importBody("other.ofx", other, nil))
	if code != http.StatusBadRequest || !strings.Contains(string(body), "ends in 4242") || e.count("bank_statement_imports") != 2 {
		t.Fatalf("other account's file %d %s", code, body)
	}
	e.noAccountNumber()
	// The ledger is untouched by import.
	if e.count("trust_ledger") != 0 {
		t.Fatal("an import wrote the ledger")
	}
}

// B3-ALL-04: a full account or routing number written into a line's description, or
// into the file's name, is stored and answered with only its last four digits.
func TestPGTRCMatchMasksNumbersInLines(t *testing.T) {
	e := newEnv(t)
	srv := e.server(t)
	staff := e.as(t, srv, "staff")
	file := ofxFile("2026-11-30", "500.00",
		ofxLine{"M1", "2026-11-05", "500.00", "Transfer from " + fullAccountNumber + " routing 111000025", ""},
	)
	path := "/api/v1/trust/accounts/" + string(e.account) + "/statements"
	code, body, _ := staff.do("POST", path, importBody(fullAccountNumber+".ofx", file, nil))
	res := decodeJSON[ImportResult](t, code, http.StatusCreated, body)
	if res.Imported != 1 || res.Import.FileName != "****4242.ofx" || strings.Contains(string(body), "98765") {
		t.Fatalf("import %+v %s", res, body)
	}
	code, body, _ = staff.do("GET", "/api/v1/trust/accounts/"+string(e.account)+"/bank-lines", nil)
	lines := decodeJSON[linePage](t, code, http.StatusOK, body).Data
	if len(lines) != 1 || lines[0].Description != "Transfer from ****4242 routing ****0025" || strings.Contains(string(body), "111000025") {
		t.Fatalf("bank lines %s", body)
	}
	prev, err := e.svc.PreviewStatement(e.ctx, e.staff, e.account, ImportInput{FileName: fullAccountNumber + ".ofx", ContentBase64: base64.StdEncoding.EncodeToString(file)})
	if err != nil || prev.FileName != "****4242.ofx" {
		t.Fatalf("preview %+v %v", prev, err)
	}
	e.noAccountNumber()
	var n int
	if err := e.db.QueryRowContext(e.ctx, `SELECT COUNT(*) FROM bank_statement_lines t WHERE t::text LIKE '%111000025%'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("the routing number was stored: %d %v", n, err)
	}
}

// A file that holds statements for several accounts imports the one ending in the
// account's last four, or the one picked.
func TestPGTRCMatchMultiAccountFile(t *testing.T) {
	e := newEnv(t)
	data, err := readTestdata("multi-account.ofx")
	if err != nil {
		t.Fatal(err)
	}
	_, err = e.svc.ImportStatement(e.ctx, e.staff, e.account, ImportInput{FileName: "multi.ofx", ContentBase64: base64.StdEncoding.EncodeToString(data)}, "")
	if apiCode(err) != "validation" || !strings.Contains(err.Error(), "more than one account") {
		t.Fatalf("multi-account file without a pick: %v", err)
	}
	pick := 1
	res, err := e.svc.ImportStatement(e.ctx, e.staff, e.account, ImportInput{FileName: "multi.ofx", ContentBase64: base64.StdEncoding.EncodeToString(data), Statement: &pick}, "")
	if err != nil || res.Imported != 2 || res.Import.StatementBalanceCents == nil || *res.Import.StatementBalanceCents != 100000 {
		t.Fatalf("picked statement: %+v %v", res, err)
	}
	prev, err := e.svc.PreviewStatement(e.ctx, e.staff, e.account, ImportInput{FileName: "multi.ofx", ContentBase64: base64.StdEncoding.EncodeToString(data)})
	if err != nil || len(prev.Statements) != 3 || prev.Statements[1].Label != "Savings ending 2222" {
		t.Fatalf("preview %+v %v", prev, err)
	}
	e.noAccountNumber()
	var n int
	if err := e.db.QueryRowContext(e.ctx, `SELECT COUNT(*) FROM bank_statement_lines t WHERE t::text LIKE '%55500022222%'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("the multi-account file's number was stored: %d %v", n, err)
	}
}

func readTestdata(name string) ([]byte, error) {
	return os.ReadFile("bankstatement/testdata/" + name)
}

const debitCreditCSV = "Transaction Date,Posting Date,Payee,Debit,Credit,Check #,Ref No.\n" +
	"2026-11-02,2026-11-03,Avery Sample retainer,,\"1,500.00\",,TX1\n" +
	"2026-11-09,2026-11-10,Check 1001,250.00,,1001,TX2\n"

const debitCreditCSV2 = "Transaction Date,Posting Date,Payee,Debit,Credit,Check #,Ref No.\n" +
	"2026-11-09,2026-11-10,Check 1001,250.00,,1001,TX2\n" +
	"2026-11-20,2026-11-21,Wire fee,15.00,,,TX3\n"

// TRC-03: a debit and credit CSV imports after the columns are mapped; the next CSV for
// the account uses the saved mapping without asking.
func TestPGTRC03CSVMapping(t *testing.T) {
	e := newEnv(t)
	srv := e.server(t)
	staff := e.as(t, srv, "staff")
	path := "/api/v1/trust/accounts/" + string(e.account) + "/statements"
	code, body, _ := staff.do("POST", path, importBody("nov.csv", []byte(debitCreditCSV), nil))
	if code != http.StatusBadRequest || !strings.Contains(string(body), `"field":"mapping"`) || e.count("bank_statement_imports") != 0 {
		t.Fatalf("CSV with no mapping: %d %s", code, body)
	}
	code, body, _ = staff.do("POST", path+":preview", importBody("nov.csv", []byte(debitCreditCSV), nil))
	prev := decodeJSON[ImportPreview](t, code, http.StatusOK, body)
	if !prev.NeedsMapping || prev.Proposal == nil || prev.Proposal.Mapping.Debit != "Debit" || prev.Proposal.Mapping.Credit != "Credit" || e.count("bank_csv_mappings") != 0 {
		t.Fatalf("preview %s", body)
	}
	mapping := prev.Proposal.Mapping
	code, body, _ = staff.do("POST", path, importBody("nov.csv", []byte(debitCreditCSV), map[string]any{"mapping": mapping}))
	res := decodeJSON[ImportResult](t, code, http.StatusCreated, body)
	if res.Imported != 2 || !res.MappingSaved || res.Import.Format != "csv" || e.count("bank_csv_mappings") != 1 {
		t.Fatalf("mapped import %+v", res)
	}
	// TRC-03: the second file imports with the saved mapping, skipping the line it
	// shares with the first.
	code, body, _ = staff.do("POST", path, importBody("dec.csv", []byte(debitCreditCSV2), nil))
	res = decodeJSON[ImportResult](t, code, http.StatusCreated, body)
	if res.Imported != 1 || res.AlreadyImported != 1 || res.MappingSaved {
		t.Fatalf("second CSV %+v", res)
	}
	code, body, _ = staff.do("GET", "/api/v1/trust/accounts/"+string(e.account)+"/bank-lines", nil)
	lines := byDate(decodeJSON[linePage](t, code, http.StatusOK, body).Data)
	want := []int64{150000, -25000, -1500}
	if len(lines) != 3 {
		t.Fatalf("lines %+v", lines)
	}
	for i, l := range lines {
		if l.AmountCents != want[i] {
			t.Fatalf("line %d is %d, want %d", i, l.AmountCents, want[i])
		}
	}
	// A bad mapping is a plain validation error and stores nothing.
	before := e.count("bank_statement_imports")
	bad := bankstatement.Mapping{DateFormat: "MM/DD/YYYY", Amount: "Debit"}
	code, body, _ = staff.do("POST", path, importBody("bad.csv", []byte(debitCreditCSV), map[string]any{"mapping": bad}))
	if code != http.StatusBadRequest || !strings.Contains(string(body), "Pick the column that holds the date.") || e.count("bank_statement_imports") != before {
		t.Fatalf("bad mapping %d %s", code, body)
	}
}

// TRC-04: a bank deposit 3 days after a ledger deposit of the same amount matches on
// its own. With two such ledger deposits in the window nothing matches, and the line
// shows both as candidates.
func TestPGTRC04AutoMatch(t *testing.T) {
	e := newEnv(t)
	dep := e.dated(e.staff, TypeDeposit, 150000, "2026-11-02", "check", "")
	far := e.dated(e.staff, TypeDeposit, 99900, "2026-11-01", "check", "")
	file := ofxFile("2026-11-30", "2499.00",
		ofxLine{"A1", "2026-11-05", "1500.00", "Deposit", ""},
		ofxLine{"A2", "2026-11-09", "999.00", "Deposit", ""},
	)
	res, err := e.svc.ImportStatement(e.ctx, e.staff, e.account, ImportInput{FileName: "nov.ofx", ContentBase64: base64.StdEncoding.EncodeToString(file)}, "")
	if err != nil || res.AutoMatched != 1 || res.NeedsPick != 0 {
		t.Fatalf("import %+v %v", res, err)
	}
	var automatic bool
	var ledger string
	if err := e.db.QueryRowContext(e.ctx, `SELECT automatic, ledger_id FROM trust_matches WHERE ledger_id IS NOT NULL`).Scan(&automatic, &ledger); err != nil || !automatic || ledger != string(dep.ID) {
		t.Fatalf("automatic match row %v %s %v", automatic, ledger, err)
	}
	// The 999.00 line is 8 days from its entry, beyond trust.recon_match_days (5).
	page, err := e.svc.BankLines(e.ctx, e.staff, e.account, BankLineFilter{Status: MatchStateUnmatched})
	if err != nil || len(page.Items) != 1 || len(page.Items[0].CandidateEntryIDs) != 0 {
		t.Fatalf("unmatched %+v %v", page, err)
	}
	// Widening the setting makes it a candidate; a single fit is still left to a person
	// once the import is done (automatic matching runs on import).
	if _, err := e.reg.Set(e.ctx, "trust.recon_match_days", "10", e.admin); err != nil {
		t.Fatal(err)
	}
	page, _ = e.svc.BankLines(e.ctx, e.staff, e.account, BankLineFilter{Status: MatchStateUnmatched})
	if len(page.Items[0].CandidateEntryIDs) != 1 || page.Items[0].CandidateEntryIDs[0] != far.ID {
		t.Fatalf("candidates with 10 days %+v", page.Items)
	}

	// Two ledger deposits of 1,500 in the window: no automatic match, both candidates.
	t.Run("two candidates", func(t *testing.T) { twoCandidates(t) })
	t.Run("check numbers", func(t *testing.T) { checkNumbersDiffer(t) })
}

func twoCandidates(t *testing.T) {
	e2 := newEnv(t)
	a := e2.dated(e2.staff, TypeDeposit, 150000, "2026-11-02", "check", "")
	b := e2.dated(e2.staff, TypeDeposit, 150000, "2026-11-03", "check", "")
	res, err := e2.svc.ImportStatement(e2.ctx, e2.staff, e2.account, ImportInput{FileName: "nov.ofx",
		ContentBase64: base64.StdEncoding.EncodeToString(ofxFile("2026-11-30", "1500.00", ofxLine{"B1", "2026-11-05", "1500.00", "Deposit", ""}))}, "")
	if err != nil || res.AutoMatched != 0 || res.NeedsPick != 1 || e2.count("trust_matches") != 0 {
		t.Fatalf("ambiguous import %+v %v", res, err)
	}
	srv := e2.server(t)
	code, body, _ := e2.as(t, srv, "accountant").do("GET", "/api/v1/trust/accounts/"+string(e2.account)+"/bank-lines?status=unmatched", nil)
	lines := decodeJSON[linePage](t, code, http.StatusOK, body).Data
	if len(lines) != 1 || len(lines[0].CandidateEntryIDs) != 2 || !containsID(lines[0].CandidateEntryIDs, a.ID) || !containsID(lines[0].CandidateEntryIDs, b.ID) {
		t.Fatalf("candidates %s", body)
	}
}

// A check number on both sides must agree.
func checkNumbersDiffer(t *testing.T) {
	e3 := newEnv(t)
	wd := e3.in(TypeWithdrawal, 25000)
	wd.EffectiveOn, wd.CheckNumber = "2026-11-10", "1002"
	e3.post(e3.attorney, wd)
	res, err := e3.svc.ImportStatement(e3.ctx, e3.staff, e3.account, ImportInput{FileName: "nov.ofx",
		ContentBase64: base64.StdEncoding.EncodeToString(ofxFile("2026-11-30", "-250.00", ofxLine{"C1", "2026-11-12", "-250.00", "Check", "1003"}))}, "")
	if err != nil || res.AutoMatched != 0 {
		t.Fatalf("different check numbers matched: %+v %v", res, err)
	}
}

// oldEntry inserts a ledger row as one made before trust_ledger_details existed: no
// details row, so matching falls back to its created date and description (PRD 7.3).
func (e *env) oldEntry(typ string, signed int64, created time.Time, desc string) domain.ID {
	e.t.Helper()
	id := mustID(e.t)
	if _, err := e.db.ExecContext(e.ctx, `INSERT INTO trust_ledger (id, created_at, updated_at, created_by, trust_account_id, client_id, matter_id, entry_type, amount_cents, method, description)
		VALUES ($1,$2,$2,$3,$4,$5,$6,$7,$8,'check',$9)`,
		string(id), created.UnixMicro(), string(e.staff.UserID), string(e.account), string(e.clientID), string(e.matter.ID), typ, signed, desc); err != nil {
		e.t.Fatal(err)
	}
	return id
}

// TRC-04 with entries from before the update: an old entry's described check number
// keeps it off a different check's bank line and lets the matching check through, and
// an old entry whose description names no check still matches by amount and date.
func TestPGTRCMatchOldEntryDescribedCheck(t *testing.T) {
	e := newEnv(t)
	e.dated(e.staff, TypeDeposit, 100000, "2026-10-01", "check", "")
	created := time.Date(2026, 11, 10, 17, 0, 0, 0, time.UTC)
	described := e.oldEntry(TypeWithdrawal, -25000, created, "Check 1001 to court")
	plain := e.oldEntry(TypeWithdrawal, -4000, created, "Filing fee 2026-0001, receipt 4471")
	if err := e.svc.RebuildBalances(e.ctx); err != nil {
		t.Fatal(err)
	}
	file := ofxFile("2026-11-30", "710.00",
		ofxLine{"O1", "2026-11-12", "-250.00", "Check", "1005"},
		ofxLine{"O2", "2026-11-13", "-250.00", "Check", "1001"},
		ofxLine{"O3", "2026-11-11", "-40.00", "Check", "1007"},
	)
	res, err := e.svc.ImportStatement(e.ctx, e.staff, e.account, ImportInput{FileName: "nov.ofx", ContentBase64: base64.StdEncoding.EncodeToString(file)}, "")
	if err != nil || res.AutoMatched != 2 || res.NeedsPick != 0 {
		t.Fatalf("import %+v %v", res, err)
	}
	page, err := e.svc.BankLines(e.ctx, e.staff, e.account, BankLineFilter{})
	if err != nil || len(page.Items) != 3 {
		t.Fatalf("lines %+v %v", page, err)
	}
	matchedTo := map[string]domain.ID{}
	for _, l := range page.Items {
		switch l.CheckNumber {
		case "1005":
			if l.Status != MatchStateUnmatched || len(l.CandidateEntryIDs) != 0 {
				t.Fatalf("check 1005 line took the entry described as check 1001: %+v", l)
			}
			continue
		}
		groups, err := e.svc.matchGroups(e.ctx, e.account, l.MatchID)
		if err != nil || l.Status != MatchStateMatched || len(groups) != 1 || len(groups[0].LedgerIDs) != 1 || !groups[0].Automatic {
			t.Fatalf("line %+v match %+v %v", l, groups, err)
		}
		matchedTo[l.CheckNumber] = groups[0].LedgerIDs[0]
	}
	if matchedTo["1001"] != described || matchedTo["1007"] != plain {
		t.Fatalf("matched %v, want 1001 to %s and 1007 to %s", matchedTo, described, plain)
	}
}

// The check number read from an old entry's description: only one plainly named after
// the word check, never an amount, date, case number or a guess between two checks.
func TestTRCMatchDescribedCheck(t *testing.T) {
	for desc, want := range map[string]string{
		"Check 1001 to court":                   "1001",
		"Ck #1001":                              "1001",
		"check no. 1001 to Testcounty clerk":    "1001",
		"CHK#001001":                            "1001",
		"Check number 1001":                     "1001",
		"Check: 1001, refund":                   "1001",
		"Paid by check 1001; check 1001 voided": "1001",
		"Filing fee 2026-0001, receipt 4471":    "",
		"Check for $250.00":                     "",
		"Check 250.00 refund":                   "",
		"check 12/01/2026":                      "",
		"Checks 1001 and 1002":                  "",
		"Check 1001 replaces check 998":         "",
		"Deposit 1001":                          "",
		"Recheck 1001":                          "",
		"Paycheck 1001":                         "",
	} {
		if got := describedCheck(desc); got != want {
			t.Errorf("describedCheck(%q) = %q, want %q", desc, got, want)
		}
	}
}

// TRC-05: card deposits of 100, 250 and 650 on one day and a bank deposit of 1,000 the
// next day give one suggestion covering all four, accepted with one click.
func TestPGTRC05SettlementSuggestion(t *testing.T) {
	e := newEnv(t)
	var ids []domain.ID
	for _, c := range []int64{10000, 25000, 65000} {
		ids = append(ids, e.dated(e.staff, TypeDeposit, c, "2026-11-16", "card", "").ID)
	}
	e.dated(e.staff, TypeDeposit, 40000, "2026-11-16", "check", "")
	file := ofxFile("2026-11-30", "1000.00", ofxLine{"S1", "2026-11-17", "1000.00", "Card settlement", ""})
	res, err := e.svc.ImportStatement(e.ctx, e.staff, e.account, ImportInput{FileName: "nov.ofx", ContentBase64: base64.StdEncoding.EncodeToString(file)}, "")
	if err != nil || res.AutoMatched != 0 || res.Suggestions != 1 {
		t.Fatalf("import %+v %v", res, err)
	}
	srv := e.server(t)
	staff := e.as(t, srv, "staff")
	code, body, _ := staff.do("GET", "/api/v1/trust/match-suggestions?trust_account_id="+string(e.account), nil)
	sugs := decodeJSON[struct {
		Data []Suggestion `json:"data"`
	}](t, code, http.StatusOK, body).Data
	if len(sugs) != 1 || len(sugs[0].LedgerIDs) != 3 || len(sugs[0].BankLineIDs) != 1 || sugs[0].AmountCents != 100000 {
		t.Fatalf("suggestions %s", body)
	}
	for _, id := range ids {
		if !containsID(sugs[0].LedgerIDs, id) {
			t.Fatalf("suggestion lacks %s: %s", id, body)
		}
	}
	// One click on the bank lines screen accepts it: the form carries every id.
	code, page, _ := staff.do("GET", "/trust/bank/"+string(e.account), nil)
	if code != http.StatusOK {
		t.Fatalf("bank lines page %d %s", code, page)
	}
	forms := pageForms(t, page)["/trust/bank/"+string(e.account)+"/match"]
	if len(forms) < 1 {
		t.Fatalf("no match forms: %s", page)
	}
	accept := formValues(forms[0])
	if len(accept["ledger_id"]) != 3 || len(accept["bank_line_id"]) != 1 || !hasField(forms[0], "csrf") || accept.Get("idempotency_key") == "" {
		t.Fatalf("accept form %v", forms[0])
	}
	code, _, h := staff.do("POST", "/trust/bank/"+string(e.account)+"/match", accept)
	if code != http.StatusSeeOther || !strings.Contains(h.Get("Location"), "notice=Matched+1+bank+lines+and+3+ledger+entries") {
		t.Fatalf("accept %d %v", code, h)
	}
	code, body, _ = staff.do("GET", "/api/v1/trust/match-suggestions?trust_account_id="+string(e.account), nil)
	if sugs = decodeJSON[struct {
		Data []Suggestion `json:"data"`
	}](t, code, http.StatusOK, body).Data; len(sugs) != 0 {
		t.Fatalf("suggestion still open %s", body)
	}
	var auto bool
	if err := e.db.QueryRowContext(e.ctx, `SELECT bool_or(automatic) FROM trust_matches`).Scan(&auto); err != nil || auto {
		t.Fatalf("an accepted suggestion is a match by hand: %v %v", auto, err)
	}
}

// formValues is exactly the form's fields, repeated names kept.
func formValues(fields []formField) url.Values {
	v := url.Values{}
	for _, f := range fields {
		v.Add(f.name, f.value)
	}
	return v
}

func hasField(fields []formField, name string) bool {
	for _, f := range fields {
		if f.name == name {
			return true
		}
	}
	return false
}

// Manual match and unmatch (PRD 7.5): totals must agree, items are matched once, and an
// unmatch is a new row. The ledger and earlier match rows never change.
func TestPGTRCMatchManualAndUnmatch(t *testing.T) {
	e := newEnv(t)
	d1 := e.dated(e.staff, TypeDeposit, 30000, "2026-11-02", "check", "")
	d2 := e.dated(e.staff, TypeDeposit, 20000, "2026-11-20", "check", "")
	file := ofxFile("2026-11-30", "500.00", ofxLine{"M1", "2026-11-25", "500.00", "Deposit", ""})
	if _, err := e.svc.ImportStatement(e.ctx, e.staff, e.account, ImportInput{FileName: "nov.ofx", ContentBase64: base64.StdEncoding.EncodeToString(file)}, ""); err != nil {
		t.Fatal(err)
	}
	lines, _ := e.svc.BankLines(e.ctx, e.staff, e.account, BankLineFilter{})
	line := lines.Items[0].ID
	srv := e.server(t)
	accountant := e.as(t, srv, "accountant")
	ledgerRows := e.count("trust_ledger")
	code, body, _ := accountant.do("POST", "/api/v1/trust/matches", MatchInput{TrustAccountID: e.account, BankLineIDs: []domain.ID{line}, LedgerIDs: []domain.ID{d1.ID}})
	if code != http.StatusBadRequest || !strings.Contains(string(body), "total 500.00") {
		t.Fatalf("unequal totals %d %s", code, body)
	}
	code, body, _ = accountant.do("POST", "/api/v1/trust/matches", MatchInput{TrustAccountID: e.account, BankLineIDs: []domain.ID{line}, LedgerIDs: []domain.ID{d1.ID, d2.ID}}, "Idempotency-Key", "m-1")
	m := decodeJSON[Match](t, code, http.StatusCreated, body)
	if m.AmountCents != 50000 || m.Automatic || len(m.LedgerIDs) != 2 {
		t.Fatalf("match %+v", m)
	}
	code, body, _ = accountant.do("POST", "/api/v1/trust/matches", MatchInput{TrustAccountID: e.account, LedgerIDs: []domain.ID{d1.ID, d2.ID}})
	if code != http.StatusConflict {
		t.Fatalf("matching a matched entry %d %s", code, body)
	}
	code, body, _ = accountant.do("GET", "/api/v1/trust/matches/"+string(m.ID), nil)
	if got := decodeJSON[Match](t, code, http.StatusOK, body); got.ID != m.ID || got.Unmatched {
		t.Fatalf("get match %s", body)
	}
	code, body, _ = accountant.do("POST", "/api/v1/trust/matches/"+string(m.ID)+"/unmatch", nil, "Idempotency-Key", "u-1")
	if um := decodeJSON[Match](t, code, http.StatusOK, body); !um.Unmatched || um.UnmatchedAt == nil {
		t.Fatalf("unmatch %s", body)
	}
	if code, body, _ = accountant.do("POST", "/api/v1/trust/matches/"+string(m.ID)+"/unmatch", nil); code != http.StatusConflict {
		t.Fatalf("second unmatch %d %s", code, body)
	}
	if e.count("trust_matches") != 4 || e.count("trust_ledger") != ledgerRows {
		t.Fatalf("rows: matches %d ledger %d", e.count("trust_matches"), e.count("trust_ledger"))
	}
	// trust_matches is append-only for the app role.
	if _, err := e.db.ExecContext(e.ctx, `UPDATE trust_matches SET automatic = TRUE`); err == nil {
		t.Fatal("trust_matches allowed an update")
	}
	if _, err := e.db.ExecContext(e.ctx, `DELETE FROM trust_matches`); err == nil {
		t.Fatal("trust_matches allowed a delete")
	}
	// Two entries that net to zero may be matched with no bank line.
	rev, err := e.svc.Reverse(e.ctx, e.attorney, d1.ID, ReverseInput{Reason: "synthetic mistake"}, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Match(e.ctx, e.staff, MatchInput{TrustAccountID: e.account, LedgerIDs: []domain.ID{d1.ID, rev.Entry.ID}}, ""); err != nil {
		t.Fatalf("entry and reversal: %v", err)
	}
	// The client role can't import or match.
	if _, err := e.svc.Match(e.ctx, e.client, MatchInput{TrustAccountID: e.account, BankLineIDs: []domain.ID{line}, LedgerIDs: []domain.ID{d2.ID}}, ""); apiCode(err) != "forbidden" {
		t.Fatalf("client match %v", err)
	}
	if _, err := e.svc.ImportStatement(e.ctx, e.client, e.account, ImportInput{FileName: "a.ofx", ContentBase64: base64.StdEncoding.EncodeToString(file)}, ""); apiCode(err) != "forbidden" {
		t.Fatalf("client import %v", err)
	}
}

// worksheetFixture builds TRC-06's account: a matched deposit, a deposit in transit and
// an outstanding check. without drops the ledger entry of that description.
func worksheetFixture(t *testing.T, without string) (*env, string) {
	e := newEnv(t)
	type row struct {
		desc, typ, on, check string
		cents                int64
	}
	for _, r := range []row{
		{"Retainer Avery Sample", TypeDeposit, "2026-11-03", "", 100000},
		{"Deposit in transit", TypeDeposit, "2026-11-29", "", 50000},
		{"Filing fee check", TypeWithdrawal, "2026-11-27", "1002", 20000},
		{"Cleared check", TypeWithdrawal, "2026-11-10", "1001", 10000},
	} {
		if r.desc == without {
			continue
		}
		in := e.in(r.typ, r.cents)
		in.Description, in.EffectiveOn, in.CheckNumber = r.desc, r.on, r.check
		who := e.staff
		if r.typ != TypeDeposit {
			who = e.attorney
		}
		e.post(who, in)
	}
	file := ofxFile("2026-11-30", "900.00",
		ofxLine{"W1", "2026-11-04", "1000.00", "Deposit", ""},
		ofxLine{"W2", "2026-11-12", "-100.00", "Check", "1001"},
	)
	if _, err := e.svc.ImportStatement(e.ctx, e.staff, e.account, ImportInput{FileName: "nov.ofx", ContentBase64: base64.StdEncoding.EncodeToString(file)}, ""); err != nil {
		t.Fatal(err)
	}
	return e, "/api/v1/trust/accounts/" + string(e.account) + "/worksheet?end=2026-11-30"
}

// TRC-06: a deposit in transit and an outstanding check bring the statement, the ledger
// and the client balances into agreement; with a ledger entry missing from the fixture
// the worksheet shows the exact difference.
func TestPGTRC06Worksheet(t *testing.T) {
	e, path := worksheetFixture(t, "")
	srv := e.server(t)
	accountant := e.as(t, srv, "accountant")
	code, body, _ := accountant.do("GET", path, nil)
	w := decodeJSON[Worksheet](t, code, http.StatusOK, body)
	if !w.Balanced || w.StatementBalanceSource != BalanceFromStatement || *w.StatementBalanceCents != 90000 || w.DepositsInTransitCents != 50000 ||
		w.OutstandingOutCents != 20000 || *w.AdjustedBankCents != 120000 || w.BookCents != 120000 || w.ClientsCents != 120000 ||
		len(w.DepositsInTransit) != 1 || len(w.OutstandingOut) != 1 || w.OutstandingOut[0].CheckNumber != "1002" || len(w.Differences) != 0 {
		t.Fatalf("worksheet %s", body)
	}
	if len(w.Clients) != 1 || w.Clients[0].ClientName != "Casey Client" || w.Clients[0].MatterLabel == "" {
		t.Fatalf("client balances %+v", w.Clients)
	}
	// A typed balance overrides the statement's.
	code, body, _ = accountant.do("GET", path+"&statement_balance_cents=91000", nil)
	if w = decodeJSON[Worksheet](t, code, http.StatusOK, body); w.Balanced || w.StatementBalanceSource != BalanceTyped || w.Differences[0].AmountCents != 1000 {
		t.Fatalf("typed balance %s", body)
	}
	// The screen shows the same result with the end date's statement balance.
	code, page, _ := accountant.do("GET", "/trust/bank/"+string(e.account)+"/worksheet?end=2026-11-30", nil)
	if code != http.StatusOK || !strings.Contains(string(page), "<strong>Balanced.</strong>") || !strings.Contains(string(page), "Deposit in transit") {
		t.Fatalf("worksheet page %d %s", code, page)
	}

	// The matched deposit's ledger entry left out: the bank still shows it, so the
	// adjusted bank balance is exactly 1,000.00 more than the ledger and the clients.
	t.Run("entry missing", worksheetMissingEntry)
}

func worksheetMissingEntry(t *testing.T) {
	e2, path2 := worksheetFixture(t, "Retainer Avery Sample")
	w2, err := e2.svc.Worksheet(e2.ctx, e2.attorney, e2.account, "2026-11-30", nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = path2
	if w2.Balanced || w2.BookCents != 20000 || *w2.AdjustedBankCents != 120000 || len(w2.Differences) != 2 {
		t.Fatalf("missing entry %+v", w2)
	}
	for _, d := range w2.Differences {
		if d.AmountCents != 100000 {
			t.Fatalf("difference %+v, want 1000.00", d)
		}
	}
	if len(w2.UnmatchedBankLines) != 1 || w2.UnmatchedBankLines[0].AmountCents != 100000 {
		t.Fatalf("bank-only line %+v", w2.UnmatchedBankLines)
	}
	if _, err := e2.svc.Worksheet(e2.ctx, e2.attorney, e2.account, "30/11/2026", nil); apiCode(err) != "validation" {
		t.Fatalf("bad end date %v", err)
	}
}

// TRC-10 (import, matching and worksheet): someone outside a wall on a matter with money
// in the account gets not_found from every bank import, matching and worksheet call,
// and nothing is stored. Someone on every wall sees the whole account.
func TestPGTRC10Walls(t *testing.T) {
	e := newEnv(t)
	walledClient := e.contact("Avery Sample")
	m2 := e.newMatter("2026-0002", "Sample v. Placeholder", "hourly", 0, walledClient)
	e.wall(m2.ID, e.attorney.UserID, e.admin.UserID)
	e.dated(e.staff, TypeDeposit, 150000, "2026-11-02", "check", "")
	walled := e.in(TypeDeposit, 731300)
	walled.MatterID, walled.ClientID, walled.EffectiveOn = m2.ID, walledClient, "2026-11-03"
	e.post(e.attorney, walled)
	file := ofxFile("2026-11-30", "8813.00", ofxLine{"X1", "2026-11-04", "1500.00", "Deposit", ""}, ofxLine{"X2", "2026-11-05", "7313.00", "Deposit", ""})
	srv := e.server(t)
	attorney, other, staff := e.as(t, srv, "attorney"), e.as(t, srv, "other"), e.as(t, srv, "staff")
	acct := "/api/v1/trust/accounts/" + string(e.account)

	// The attorney on every wall imports; both lines match on their own.
	code, body, _ := attorney.do("POST", acct+"/statements", importBody("nov.ofx", file, nil))
	if res := decodeJSON[ImportResult](t, code, http.StatusCreated, body); res.AutoMatched != 2 {
		t.Fatalf("attorney import %s", body)
	}
	lines, _ := e.svc.BankLines(e.ctx, e.attorney, e.account, BankLineFilter{})
	ms, _ := e.svc.matchGroups(e.ctx, e.account, "")
	counts := func() string {
		return fmt.Sprint(e.count("bank_statement_imports"), e.count("bank_statement_lines"), e.count("bank_csv_mappings"), e.count("trust_matches"), e.count("trust_idempotency"))
	}
	before := counts()
	hidden := []string{"731300", "7313.00", "Avery Sample", "Sample v. Placeholder"}
	for _, c := range []caller{other, staff} {
		calls := []struct {
			method, path string
			body         any
		}{
			{"POST", acct + "/statements", importBody("again.ofx", file, nil)},
			{"POST", acct + "/statements:preview", importBody("again.ofx", file, nil)},
			{"POST", acct + "/statements", importBody("nov.csv", []byte(debitCreditCSV), map[string]any{"mapping": bankstatement.Mapping{DateFormat: "YYYY-MM-DD", Date: "Transaction Date", Debit: "Debit", Credit: "Credit"}})},
			{"GET", acct + "/statements", nil},
			{"GET", acct + "/bank-lines", nil},
			{"GET", acct + "/unmatched-entries", nil},
			{"GET", acct + "/worksheet?end=2026-11-30", nil},
			{"GET", "/api/v1/trust/match-suggestions?trust_account_id=" + string(e.account), nil},
			{"POST", "/api/v1/trust/matches", MatchInput{TrustAccountID: e.account, BankLineIDs: []domain.ID{lines.Items[0].ID}, LedgerIDs: ms[0].LedgerIDs}},
			{"GET", "/api/v1/trust/matches/" + string(ms[0].ID), nil},
			{"POST", "/api/v1/trust/matches/" + string(ms[0].ID) + "/unmatch", nil},
			{"GET", "/trust/bank/" + string(e.account), nil},
			{"GET", "/trust/bank/" + string(e.account) + "/worksheet?end=2026-11-30", nil},
		}
		for _, call := range calls {
			code, body, _ := c.do(call.method, call.path, call.body, "Idempotency-Key", "walled-"+c.as)
			if code != http.StatusNotFound {
				t.Fatalf("%s %s %s: %d %s", c.as, call.method, call.path, code, body)
			}
			for _, h := range hidden {
				if strings.Contains(string(body), h) {
					t.Fatalf("%s %s leaks %q: %s", c.as, call.path, h, body)
				}
			}
		}
		// The Bank statements list names the account and says why nothing shows.
		code, page, _ := c.do("GET", "/trust/bank", nil)
		if code != http.StatusOK || !strings.Contains(string(page), "not cleared to see") || strings.Contains(string(page), "/trust/bank/"+string(e.account)+"/import") {
			t.Fatalf("%s bank list %d %s", c.as, code, page)
		}
	}
	if after := counts(); after != before {
		t.Fatalf("a refused call stored something: %s then %s", before, after)
	}
	// On every wall: the whole account, both matters.
	w, err := e.svc.Worksheet(e.ctx, e.attorney, e.account, "2026-11-30", nil)
	if err != nil || !w.Balanced || w.BookCents != 881300 || len(w.Clients) != 2 {
		t.Fatalf("full worksheet %+v %v", w, err)
	}
}

// The screens work in a browser: each form is submitted with exactly its fields, the
// import form as multipart with the file, and every result is a plain page with links.
func TestPGTRCMatchPages(t *testing.T) {
	e := newEnv(t)
	at := time.Date(2026, 12, 1, 15, 0, 0, 0, time.UTC)
	e.svc.now = func() time.Time { return at }
	srv := e.server(t)
	staff := e.as(t, srv, "staff")
	code, page, _ := staff.do("GET", "/trust/bank", nil)
	if code != http.StatusOK || !strings.Contains(string(page), "IOLTA ****4242") {
		t.Fatalf("bank list %d %s", code, page)
	}
	action := "/trust/bank/" + string(e.account) + "/import"
	forms := pageForms(t, page)[action]
	if len(forms) != 1 {
		t.Fatalf("import forms %v", pageForms(t, page))
	}
	upload := func(fields []formField, name string, data []byte) (int, []byte, http.Header) {
		t.Helper()
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		for _, f := range fields {
			if f.typ == "file" {
				fw, err := mw.CreateFormFile(f.name, name)
				if err != nil {
					t.Fatal(err)
				}
				fw.Write(data)
				continue
			}
			mw.WriteField(f.name, f.value)
		}
		mw.Close()
		req, _ := http.NewRequest("POST", srv.URL+action, &buf)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		req.Header.Set("X-Test-As", "staff")
		noFollow := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		res, err := noFollow.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		out, _ := io.ReadAll(res.Body)
		return res.StatusCode, out, res.Header
	}
	if !hasField(forms[0], "csrf") || !hasField(forms[0], "idempotency_key") || !hasField(forms[0], "file") {
		t.Fatalf("import form fields %v", forms[0])
	}
	// The first CSV asks for the columns and carries the file on.
	code, page, _ = upload(forms[0], "nov.csv", []byte(debitCreditCSV))
	if code != http.StatusOK || !strings.Contains(string(page), "Pick which column holds each value") {
		t.Fatalf("mapping form %d %s", code, page)
	}
	mapForms := pageForms(t, page)[action]
	if len(mapForms) != 1 {
		t.Fatalf("mapping forms %s", page)
	}
	vals := formValues(mapForms[0])
	if vals.Get("debit") != "Debit" || vals.Get("credit") != "Credit" || vals.Get("date") == "" || vals.Get("amount") != "" || vals.Get("direction") != "" || vals.Get("upload_id") == "" || vals.Get("content_base64") != "" {
		t.Fatalf("proposed mapping %v", vals)
	}
	// Checkboxes left unticked aren't sent.
	vals.Del("no_header")
	vals.Del("decimal_comma")
	code, page, _ = staff.do("POST", action, vals)
	if code != http.StatusOK || !strings.Contains(string(page), "Statement imported") || !strings.Contains(string(page), "saved for this account") ||
		!strings.Contains(string(page), `href="/trust/bank/`+string(e.account)+`"`) || strings.HasPrefix(strings.TrimSpace(string(page)), "{") {
		t.Fatalf("import result %d %s", code, page)
	}
	// The second CSV imports straight away with the saved mapping.
	code, page, _ = staff.do("GET", "/trust/bank", nil)
	code, page, _ = upload(pageForms(t, page)[action][0], "dec.csv", []byte(debitCreditCSV2))
	if code != http.StatusOK || !strings.Contains(string(page), "Statement imported") || strings.Contains(string(page), "Pick which column") {
		t.Fatalf("second CSV %d %s", code, page)
	}
	// An empty upload is a plain error back on the list.
	code, _, h := upload(nil, "", nil)
	if code != http.StatusSeeOther || !strings.Contains(h.Get("Location"), "error=") {
		t.Fatalf("no file %d %v", code, h)
	}

	// Create ledger entry on the wire fee line opens the new-entry form filled in; posting
	// it matches the entry to the line. A module's service token can't withdraw, so it
	// sees no link for that money-out line; staff and attorneys get the link.
	wireFeeLink := func(page []byte) string {
		for _, part := range strings.Split(string(page), `href="`) {
			if part = html.UnescapeString(part); strings.HasPrefix(part, "/trust/ledger?") && strings.Contains(part, "Wire+fee") {
				return part[:strings.Index(part, `"`)]
			}
		}
		return ""
	}
	module := e.as(t, srv, "module")
	code, page, _ = module.do("GET", "/trust/bank/"+string(e.account), nil)
	if code != http.StatusOK || wireFeeLink(page) != "" || !strings.Contains(html.UnescapeString(string(page)), "Your role can't create this entry.") {
		t.Fatalf("module bank lines %d %s", code, page)
	}
	code, page, _ = staff.do("GET", "/trust/bank/"+string(e.account), nil)
	if code != http.StatusOK || wireFeeLink(page) == "" {
		t.Fatalf("staff bank lines %d %s", code, page)
	}
	attorney := e.as(t, srv, "attorney")
	code, page, _ = attorney.do("GET", "/trust/bank/"+string(e.account), nil)
	link := wireFeeLink(page)
	if code != http.StatusOK || link == "" {
		t.Fatalf("no Create ledger entry link for the attorney: %d %s", code, page)
	}
	code, page, _ = attorney.do("GET", link, nil)
	entryForms := pageForms(t, page)["/trust/ledger"]
	if code != http.StatusOK || len(entryForms) != 1 {
		t.Fatalf("ledger page %d %d", code, len(entryForms))
	}
	ev := formValues(entryForms[0])
	if ev.Get("amount") != "15.00" || ev.Get("entry_type") != "withdrawal" || ev.Get("effective_on") != "2026-11-21" || ev.Get("description") != "Wire fee" ||
		ev.Get("method") != "other" || ev.Get("bank_line_id") == "" || ev.Get("trust_account_id") != string(e.account) {
		t.Fatalf("prefilled form %v", ev)
	}
	ev.Set("matter_id", string(e.matter.ID))
	code, _, h = attorney.do("POST", "/trust/ledger", ev)
	if code != http.StatusSeeOther || !strings.Contains(h.Get("Location"), "/trust/bank/"+string(e.account)) || !strings.Contains(h.Get("Location"), "matched+to+the+bank+line") {
		t.Fatalf("create entry %d %v", code, h)
	}
	// Unmatch it from the Matched table.
	code, page, _ = staff.do("GET", "/trust/bank/"+string(e.account), nil)
	var unmatch []formField
	var unmatchAction string
	for act, fs := range pageForms(t, page) {
		if strings.HasSuffix(act, "/unmatch") {
			unmatch, unmatchAction = fs[0], act
		}
	}
	if unmatch == nil {
		t.Fatalf("no unmatch form: %s", page)
	}
	code, _, h = staff.do("POST", unmatchAction, formValues(unmatch))
	if code != http.StatusSeeOther || !strings.Contains(h.Get("Location"), "notice=Match+undone") {
		t.Fatalf("unmatch %d %v", code, h)
	}
	// Match by hand: tick the 1,500 credit line and a 1,500 entry.
	dep := e.dated(e.staff, TypeDeposit, 150000, "2026-11-25", "check", "")
	code, page, _ = staff.do("GET", "/trust/bank/"+string(e.account), nil)
	var hand []formField
	for _, fs := range pageForms(t, page)["/trust/bank/"+string(e.account)+"/match"] {
		if hasField(fs, "bank_line_id") && hasField(fs, "ledger_id") && len(fs) > 4 {
			hand = fs
		}
	}
	if hand == nil {
		t.Fatalf("no match by hand form: %s", page)
	}
	lines, _ := e.svc.BankLines(e.ctx, e.staff, e.account, BankLineFilter{Status: MatchStateUnmatched})
	var credit domain.ID
	for _, l := range lines.Items {
		if l.AmountCents == 150000 {
			credit = l.ID
		}
	}
	hv := url.Values{}
	for _, f := range hand {
		switch {
		case f.typ != "checkbox":
			hv.Add(f.name, f.value)
		case f.value == string(credit) || f.value == string(dep.ID):
			hv.Add(f.name, f.value)
		}
	}
	code, _, h = staff.do("POST", "/trust/bank/"+string(e.account)+"/match", hv)
	if code != http.StatusSeeOther || !strings.Contains(h.Get("Location"), "notice=Matched+1+bank+lines+and+1+ledger+entries") {
		t.Fatalf("match by hand %d %v", code, h)
	}
	// The worksheet form is a GET with the end date and an optional balance.
	code, page, _ = staff.do("GET", "/trust/bank/"+string(e.account)+"/worksheet", nil)
	wsForms := pageForms(t, page)["/trust/bank/"+string(e.account)+"/worksheet"]
	if code != http.StatusOK || len(wsForms) != 1 {
		t.Fatalf("worksheet page %d %s", code, page)
	}
	wv := formValues(wsForms[0])
	wv.Set("statement_balance", "abc")
	code, page, _ = staff.do("GET", "/trust/bank/"+string(e.account)+"/worksheet?"+wv.Encode(), nil)
	if code != http.StatusOK || !strings.Contains(string(page), "Enter the statement balance as an amount") {
		t.Fatalf("bad balance %d %s", code, page)
	}
	e.noAccountNumber()
}

// A module's service token can't withdraw: a money-out bank line shows it no Create
// ledger entry link, and the new-entry form won't take a withdrawal or other money-out
// prefill from it, so it can't post a deposit for money that left the account. Staff
// withdraw the same as attorneys, so staff get the link.
func TestPGTRCMatchStaffNoWithdrawalPrefill(t *testing.T) {
	e := newEnv(t)
	srv := e.server(t)
	file := ofxFile("2026-11-30", "-40.00", ofxLine{"S1", "2026-11-20", "-40.00", "Bank service fee", ""})
	if _, err := e.svc.ImportStatement(e.ctx, e.staff, e.account, ImportInput{FileName: "nov.ofx", ContentBase64: base64.StdEncoding.EncodeToString(file)}, ""); err != nil {
		t.Fatal(err)
	}
	module := e.as(t, srv, "module")
	code, page, _ := module.do("GET", "/trust/bank/"+string(e.account), nil)
	if code != http.StatusOK || strings.Contains(string(page), "/trust/ledger?") || !strings.Contains(html.UnescapeString(string(page)), "Your role can't create this entry.") {
		t.Fatalf("module bank lines %d %s", code, page)
	}
	ledgerLink := func(page []byte) string {
		link := ""
		for _, part := range strings.Split(string(page), `href="`) {
			if part = html.UnescapeString(part); strings.HasPrefix(part, "/trust/ledger?") {
				link = part[:strings.Index(part, `"`)]
			}
		}
		return link
	}
	staff := e.as(t, srv, "staff")
	_, page, _ = staff.do("GET", "/trust/bank/"+string(e.account), nil)
	if link := ledgerLink(page); link == "" || !strings.Contains(link, "entry_type=withdrawal") {
		t.Fatalf("staff link %q", link)
	}
	attorney := e.as(t, srv, "attorney")
	_, page, _ = attorney.do("GET", "/trust/bank/"+string(e.account), nil)
	link := ledgerLink(page)
	if link == "" || !strings.Contains(link, "entry_type=withdrawal") {
		t.Fatalf("attorney link %q", link)
	}
	q, err := url.ParseQuery(link[strings.Index(link, "?")+1:])
	if err != nil {
		t.Fatal(err)
	}
	for _, typ := range []string{TypeWithdrawal, TypeRefund, TypeTransfer, TypeAdjustment, "bogus"} {
		q.Set("entry_type", typ)
		code, page, _ = module.do("GET", "/trust/ledger?"+q.Encode(), nil)
		forms := pageForms(t, page)["/trust/ledger"]
		if code != http.StatusOK || len(forms) != 1 || !strings.Contains(html.UnescapeString(string(page)), "Your role can't create that entry.") {
			t.Fatalf("%s: module ledger page %d %s", typ, code, page)
		}
		vals := formValues(forms[0])
		if vals.Get("amount") != "" || vals.Get("bank_line_id") != "" || vals.Get("description") != "" || vals.Get("entry_type") != TypeDeposit {
			t.Fatalf("%s: module form was filled from the money-out line: %v", typ, vals)
		}
		if strings.Contains(string(page), "Filled in from a bank line") {
			t.Fatalf("%s: module form says it was filled in", typ)
		}
	}
	// A deposit prefill still works for the module token.
	q.Set("entry_type", TypeDeposit)
	_, page, _ = module.do("GET", "/trust/ledger?"+q.Encode(), nil)
	if vals := formValues(pageForms(t, page)["/trust/ledger"][0]); vals.Get("amount") != "40.00" || vals.Get("bank_line_id") == "" {
		t.Fatalf("deposit prefill for the module token %v", vals)
	}
	// Staff get the withdrawal prefill, the same as an attorney.
	q.Set("entry_type", TypeWithdrawal)
	_, page, _ = staff.do("GET", "/trust/ledger?"+q.Encode(), nil)
	if vals := formValues(pageForms(t, page)["/trust/ledger"][0]); vals.Get("amount") != "40.00" || vals.Get("entry_type") != TypeWithdrawal || vals.Get("bank_line_id") == "" {
		t.Fatalf("withdrawal prefill for staff %v", vals)
	}
	if e.count("trust_ledger") != 0 {
		t.Fatal("a page view wrote the ledger")
	}
}

// postImport sends the Import form with a chosen file the way a browser does.
func postImport(t *testing.T, srv *httptest.Server, who, action string, fields []formField, name string, data []byte) (int, []byte, http.Header) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for _, f := range fields {
		if f.typ == "file" {
			fw, err := mw.CreateFormFile(f.name, name)
			if err != nil {
				t.Fatal(err)
			}
			fw.Write(data)
			continue
		}
		mw.WriteField(f.name, f.value)
	}
	mw.Close()
	req, _ := http.NewRequest("POST", srv.URL+action, &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("X-Test-As", who)
	noFollow := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := noFollow.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	out, _ := io.ReadAll(res.Body)
	return res.StatusCode, out, res.Header
}

var base64Run = regexp.MustCompile(`[A-Za-z0-9+/_-]{16,}={0,2}`)

// holdsNumber reports whether page carries any of numbers as text, as hex, or inside
// any base64 run (standard or URL alphabet, at any alignment).
func holdsNumber(page []byte, numbers ...string) string {
	text := string(page)
	for _, n := range numbers {
		if strings.Contains(text, n) || strings.Contains(strings.ToLower(text), hex.EncodeToString([]byte(n))) {
			return n
		}
	}
	for _, run := range base64Run.FindAllString(text, -1) {
		run = strings.TrimRight(run, "=")
		for skip := 0; skip < 4 && skip < len(run); skip++ {
			part := run[skip:]
			part = part[:len(part)/4*4]
			for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.URLEncoding} {
				raw, err := enc.DecodeString(part)
				if err != nil {
					continue
				}
				for _, n := range numbers {
					if bytes.Contains(raw, []byte(n)) {
						return n + " in base64"
					}
				}
			}
		}
	}
	return ""
}

// B3-ALL-04: a file waiting on the statement pick or the CSV mapping stays on the
// server, sealed, and the page's form carries only its id. No page carries the account
// numbers in any encoding; the file belongs to the person who uploaded it; it's gone
// once imported, and an old one can't be used.
func TestPGTRCMatchUploadWaitsOnServer(t *testing.T) {
	e := newEnv(t)
	srv := e.server(t)
	staff := e.as(t, srv, "staff")
	data, err := readTestdata("multi-account.ofx")
	if err != nil {
		t.Fatal(err)
	}
	numbers := []string{"55500011111", "55500022222", "4000000000009999", "111000025"}
	if holdsNumber([]byte(base64.StdEncoding.EncodeToString(data)), numbers...) == "" {
		t.Fatal("the base64 search misses the file itself")
	}
	action := "/trust/bank/" + string(e.account) + "/import"
	_, page, _ := staff.do("GET", "/trust/bank", nil)
	form := pageForms(t, page)[action][0]
	code, page, _ := postImport(t, srv, "staff", action, form, "multi.ofx", data)
	if code != http.StatusOK || !strings.Contains(string(page), "more than one account") {
		t.Fatalf("statement picker %d %s", code, page)
	}
	if hit := holdsNumber(page, numbers...); hit != "" {
		t.Fatalf("the statement picker page holds %s", hit)
	}
	pick := pageForms(t, page)[action]
	if len(pick) != 1 {
		t.Fatalf("picker forms %s", page)
	}
	vals := formValues(pick[0])
	if vals.Get("upload_id") == "" || vals.Has("content_base64") || vals.Has("file_name") {
		t.Fatalf("picker form fields %v", vals)
	}
	if e.count("bank_import_uploads") != 1 {
		t.Fatal("the waiting file isn't on the server")
	}
	// The waiting file is sealed: the row holds no account number in any form.
	for _, n := range numbers {
		var found bool
		if err := e.db.QueryRowContext(e.ctx, `SELECT EXISTS (SELECT 1 FROM bank_import_uploads t WHERE position(convert_to($1, 'UTF8') IN t.content) > 0
			OR t::text LIKE '%'||$1||'%' OR encode(t.content, 'hex') LIKE '%'||encode(convert_to($1, 'UTF8'), 'hex')||'%')`, n).Scan(&found); err != nil || found {
			t.Fatalf("the waiting file row holds %s: %v", n, err)
		}
	}
	// Someone else can't import another person's waiting file.
	attorney := e.as(t, srv, "attorney")
	code, _, h := attorney.do("POST", action, vals)
	if code != http.StatusSeeOther || !strings.Contains(h.Get("Location"), "error=") || e.count("bank_statement_imports") != 0 {
		t.Fatalf("another person's waiting file %d %v", code, h)
	}
	// The person who uploaded it picks the statement and imports; the file is gone after.
	vals.Set("statement", "0")
	code, page, _ = staff.do("POST", action, vals)
	if code != http.StatusOK || !strings.Contains(string(page), "Statement imported") || e.count("bank_import_uploads") != 0 || e.count("bank_statement_imports") != 1 {
		t.Fatalf("picked import %d %s", code, page)
	}
	if hit := holdsNumber(page, numbers...); hit != "" {
		t.Fatalf("the import result page holds %s", hit)
	}
	code, _, h = staff.do("POST", action, vals)
	if code != http.StatusSeeOther || !strings.Contains(h.Get("Location"), "Pick+it+again") {
		t.Fatalf("waiting file after import %d %v", code, h)
	}

	// A CSV with the account number in a row waits for its mapping the same way, and
	// the mapping page's sample rows show only the last four.
	csv := "Date,Amount,Description\n2026-11-03,500.00,Transfer from 55500011111\n"
	code, page, _ = postImport(t, srv, "staff", action, form, "nov.csv", []byte(csv))
	if code != http.StatusOK || !strings.Contains(string(page), "Pick which column holds each value") || !strings.Contains(string(page), "****1111") {
		t.Fatalf("mapping page %d %s", code, page)
	}
	if hit := holdsNumber(page, numbers...); hit != "" {
		t.Fatalf("the mapping page holds %s", hit)
	}
	mvals := formValues(pageForms(t, page)[action][0])
	// A file older than the idle sign-out time can't be used, and the next upload
	// clears it away.
	if _, err := e.db.ExecContext(e.ctx, `UPDATE bank_import_uploads SET created_at = created_at - interval '13 hours'`); err != nil {
		t.Fatal(err)
	}
	mvals.Del("no_header")
	mvals.Del("decimal_comma")
	code, _, h = staff.do("POST", action, mvals)
	if code != http.StatusSeeOther || !strings.Contains(h.Get("Location"), "Pick+it+again") || e.count("bank_csv_mappings") != 0 {
		t.Fatalf("expired waiting file %d %v", code, h)
	}
	if _, _, _ = postImport(t, srv, "attorney", action, form, "nov.csv", []byte(csv)); e.count("bank_import_uploads") != 1 {
		t.Fatalf("the expired file wasn't cleared: %d rows", e.count("bank_import_uploads"))
	}
	e.noAccountNumber()
}
