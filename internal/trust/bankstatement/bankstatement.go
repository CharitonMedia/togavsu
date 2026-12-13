// Package bankstatement reads trust bank statement files for reconciliation (PRD 7.4).
//
// It reads OFX 1.x (SGML, leaf tags left open), OFX 2.x (XML), QFX and QBO (OFX with
// extra Intuit tags) and CSV files with a column mapping. It does no I/O and keeps no
// state: the caller passes the file's bytes and gets back the statements and lines,
// with each line's id, so it can skip lines it already imported.
//
// Rules:
//   - An OFX-family line's id is its FITID. A CSV line's id is LineID: a hash of the
//     caller's account key, the date, the amount, the description and the line's
//     position among identical lines that day, so the same export read twice gives the
//     same ids and two identical same-day lines still get two ids.
//   - Amounts are whole cents in int64, never floats. Money in is positive, money out
//     negative.
//   - Dates are calendar dates as the bank wrote them, returned as UTC midnight.
//   - The full bank account number in an OFX file never leaves this package. Account
//     carries the last four digits, Fingerprint gives a keyed one-way id, and Matches
//     compares a number the caller already holds. Errors never quote it or a FITID.
//   - Errors are *ParseError values naming the file line when there is one.
package bankstatement

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Format is the kind of statement file.
type Format string

const (
	FormatOFX Format = "ofx"
	FormatQFX Format = "qfx"
	FormatQBO Format = "qbo"
	FormatCSV Format = "csv"
)

// File is one statement file as read.
type File struct {
	Name   string `json:"name"`
	SHA256 string `json:"sha256"` // lowercase hex of the raw bytes
	Size   int    `json:"size"`
	Format Format `json:"format"`
	// LineCount is the number of transaction lines in the file across every statement,
	// after identical repeats inside one statement are dropped.
	LineCount int `json:"line_count"`
	// Statements holds one entry per account statement in the file. A CSV file always
	// has exactly one.
	Statements []Statement `json:"statements"`
}

// Statement is one account's part of a file.
type Statement struct {
	Account  Account `json:"account"`
	Currency string  `json:"currency,omitempty"`
	// Start and End are DTSTART and DTEND from the OFX transaction list, zero when absent
	// and always zero for CSV.
	Start time.Time `json:"start,omitzero"`
	End   time.Time `json:"end,omitzero"`
	// LedgerBalance is LEDGERBAL (BALAMT and DTASOF), nil when absent and for CSV.
	LedgerBalance *Balance `json:"ledger_balance,omitempty"`
	Lines         []Line   `json:"lines"`
	// SkippedLines lists CSV file lines after the header that had no amount, such as a
	// bank's beginning balance line, so the result screen can say what was left out.
	SkippedLines []int `json:"skipped_lines,omitempty"`
	// Duplicates counts OFX lines dropped because an identical line with the same FITID
	// came earlier in the same statement.
	Duplicates int `json:"duplicates,omitempty"`
}

// Balance is a statement balance on a date.
type Balance struct {
	AmountCents int64     `json:"amount_cents"`
	AsOf        time.Time `json:"as_of"`
}

// Line is one bank transaction.
type Line struct {
	ID          string    `json:"id"`
	PostedOn    time.Time `json:"posted_on"`
	AmountCents int64     `json:"amount_cents"`
	Description string    `json:"description"`
	CheckNumber string    `json:"check_number,omitempty"`
	Reference   string    `json:"reference,omitempty"`
	// Name, Memo and Type are OFX NAME (or PAYEE NAME), MEMO and TRNTYPE. Description
	// is built from Name and Memo.
	Name string `json:"name,omitempty"`
	Memo string `json:"memo,omitempty"`
	Type string `json:"type,omitempty"`
	// Corrects and CorrectAction are OFX CORRECTFITID and CORRECTACTION (REPLACE or
	// DELETE). A correction whose target is in the same statement is applied there and
	// both lines leave Lines; one whose target came in an earlier file stays, for the
	// caller to apply to the line it already holds.
	Corrects      string `json:"corrects,omitempty"`
	CorrectAction string `json:"correct_action,omitempty"`
	// SourceLine is the file line the transaction starts on.
	SourceLine int `json:"source_line"`
}

// Account identifies the bank account a statement belongs to without exposing its
// number. The zero Account is a CSV file's, which names no account.
type Account struct {
	Type string `json:"type,omitempty"` // ACCTTYPE, or CREDITCARD for a card statement
	// Last4 is the last four characters of ACCTID, empty when ACCTID is four characters
	// or fewer so the whole number never shows.
	Last4 string `json:"last4,omitempty"`

	bankID string
	number string
}

// Matches reports whether number is this account's ACCTID, ignoring spaces and dashes.
func (a Account) Matches(number string) bool {
	n := normalizeAccountNumber(number)
	return n != "" && n == a.number
}

// Fingerprint is a stable id for the account, so a caller can remember which account in
// a multi-account file it used last time without keeping the number. It's an HMAC-SHA256
// of BANKID and ACCTID under secret, which the caller keeps in its secret store: a plain
// hash of a routing number and an account number whose last four are known can be
// reversed by trying every number. It's empty for a CSV file's Account or an empty secret.
func (a Account) Fingerprint(secret []byte) string {
	if a.number == "" || len(secret) == 0 {
		return ""
	}
	m := hmac.New(sha256.New, secret)
	m.Write([]byte(a.bankID + "\x00" + a.number))
	return hex.EncodeToString(m.Sum(nil))
}

// Label names the account for a person picking it, by type and last four.
func (a Account) Label() string {
	if a.number == "" {
		return "Account in the file"
	}
	kind := "Account"
	switch strings.ToUpper(a.Type) {
	case "CHECKING":
		kind = "Checking"
	case "SAVINGS":
		kind = "Savings"
	case "MONEYMRKT":
		kind = "Money market"
	case "CREDITCARD":
		kind = "Credit card"
	case "CREDITLINE":
		kind = "Credit line"
	}
	if a.Last4 == "" {
		return kind + " account"
	}
	return kind + " ending " + a.Last4
}

// String is Label, so formatting an Account never prints the number.
func (a Account) String() string { return a.Label() }

// GoString keeps %#v from printing the number.
func (a Account) GoString() string {
	return fmt.Sprintf("bankstatement.Account{Type:%q, Last4:%q}", a.Type, a.Last4)
}

func newAccount(kind, bankID, number string) Account {
	n := normalizeAccountNumber(number)
	last4 := ""
	if len(n) > 4 {
		last4 = n[len(n)-4:]
	}
	return Account{Type: strings.ToUpper(kind), Last4: last4, bankID: strings.TrimSpace(bankID), number: n}
}

func normalizeAccountNumber(s string) string {
	return strings.Map(func(r rune) rune {
		if r == ' ' || r == '-' || r == '\t' {
			return -1
		}
		return r
	}, s)
}

// StatementFor returns the statement whose account has the given Fingerprint under secret.
func (f *File) StatementFor(secret []byte, fingerprint string) (*Statement, bool) {
	if fingerprint == "" {
		return nil, false
	}
	for i := range f.Statements {
		if hmac.Equal([]byte(f.Statements[i].Account.Fingerprint(secret)), []byte(fingerprint)) {
			return &f.Statements[i], true
		}
	}
	return nil, false
}

// ParseError is bad input, with the file line when known.
type ParseError struct {
	Line int    // 1-based file line, 0 when the problem isn't on one line
	Msg  string // a plain sentence
}

func (e *ParseError) Error() string {
	if e.Line > 0 {
		return fmt.Sprintf("line %d: %s", e.Line, e.Msg)
	}
	return e.Msg
}

func errAt(line int, format string, args ...any) error {
	return &ParseError{Line: line, Msg: fmt.Sprintf(format, args...)}
}

// SHA256 is the lowercase hex SHA-256 of data.
func SHA256(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// LineID is a CSV line's id (PRD 7.4): a hash of the account key, the posted date, the
// amount, the description and occurrence, the line's 0-based position among identical
// lines that day. Lines are identical when date, amount, description, check number and
// reference all agree, and the check number and reference go into the hash too: two
// checks with the same amount and description on one day are different lines, and
// keying them by row order would swap their ids when a later export lists them the
// other way round. The description is compared with outer spaces trimmed and inner runs
// of spaces collapsed.
func LineID(account string, posted time.Time, amountCents int64, description, checkNumber, reference string, occurrence int) string {
	h := sha256.New()
	for _, part := range []string{
		account,
		posted.Format("2006-01-02"),
		strconv.FormatInt(amountCents, 10),
		normalizeDescription(description),
		strings.TrimSpace(checkNumber),
		strings.TrimSpace(reference),
		strconv.Itoa(occurrence),
	} {
		// Length-prefixed so no choice of fields can collide with another.
		fmt.Fprintf(h, "%d:%s;", len(part), part)
	}
	return "csv-" + hex.EncodeToString(h.Sum(nil))
}

func normalizeDescription(s string) string { return strings.Join(strings.Fields(s), " ") }

// DetectFormat names the file's format from its extension, or from its content when the
// extension doesn't say.
func DetectFormat(name string, data []byte) Format {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".ofx":
		return FormatOFX
	case ".qfx":
		return FormatQFX
	case ".qbo":
		return FormatQBO
	case ".csv":
		return FormatCSV
	}
	head := data
	if len(head) > 4096 {
		head = head[:4096]
	}
	up := strings.ToUpper(string(head))
	if strings.Contains(up, "OFXHEADER") || strings.Contains(up, "<OFX>") {
		if strings.Contains(strings.ToUpper(string(data)), "<INTU.BID>") {
			return FormatQFX
		}
		return FormatOFX
	}
	return FormatCSV
}

// date is a calendar date at UTC midnight, or an error when it isn't a real date.
func date(y, m, d int) (time.Time, bool) {
	t := time.Date(y, time.Month(m), d, 0, 0, 0, 0, time.UTC)
	if t.Year() != y || int(t.Month()) != m || t.Day() != d {
		return time.Time{}, false
	}
	return t, true
}
