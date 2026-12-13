package bankstatement

import (
	"os"
	"path/filepath"
	"testing"
)

func addFixtures(f *testing.F) {
	paths, _ := filepath.Glob(filepath.Join("testdata", "*"))
	for _, p := range paths {
		if b, err := os.ReadFile(p); err == nil {
			f.Add(b)
		}
	}
}

// The readers return a result or an error for any bytes and never panic.
func FuzzParseOFX(f *testing.F) {
	addFixtures(f)
	// Invalid UTF-8 before <OFX> once made decodeOFX slice past the end.
	f.Add([]byte("\x8a\xc4|\x1c\xe0<\xde\x19\xfek\xb4\xf7<OFX>"))
	f.Add([]byte("<OFX><STMTRS><BANKACCTFROM><ACCTID>1</BANKACCTFROM><BANKTRANLIST><STMTTRN><FITID>&#x;<"))
	f.Fuzz(func(t *testing.T, data []byte) {
		file, err := ParseOFX("f.ofx", data)
		if err == nil && len(file.Statements) == 0 {
			t.Fatal("no error and no statements")
		}
	})
}

func FuzzParseCSV(f *testing.F) {
	addFixtures(f)
	f.Add([]byte("Date,Debit,Credit\n\"1/2/26,(1),\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		p, err := ProposeMapping(data)
		if err != nil || p.Mapping.Validate() != nil {
			return
		}
		if _, err := ParseCSV("f.csv", data, acct, p.Mapping); err != nil {
			if _, ok := err.(*ParseError); !ok {
				t.Fatalf("error isn't a ParseError: %v", err)
			}
		}
	})
}
