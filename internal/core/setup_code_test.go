package core

import (
	"bytes"
	"crypto/sha256"
	"go/ast"
	"go/parser"
	"go/token"
	"regexp"
	"strings"
	"testing"
)

func TestSetupCodeFormat(t *testing.T) {
	format := regexp.MustCompile(`^[2-9A-HJKMNP-Z]{4}-[2-9A-HJKMNP-Z]{4}-[2-9A-HJKMNP-Z]{4}$`)
	seen := map[string]bool{}
	for i := 0; i < 100; i++ {
		code, err := newSetupCode()
		if err != nil || !format.MatchString(code) || seen[code] {
			t.Fatalf("code format or random generation failed: %v", err)
		}
		seen[code] = true
	}
}

func TestSetupCodeNormalizationHashAndCompare(t *testing.T) {
	canonical := "K7QM-4WTP-9HXC"
	want := sha256.Sum256([]byte("K7QM4WTP9HXC"))
	for _, code := range []string{canonical, "k7qm4wtp9hxc", " k7qm - 4wTp - 9hXC ", "K7QM\t4WTP\n9HXC", "K7QM\u00a04WTP9HXC"} {
		if got := normalizeSetupCode(code); got != "K7QM4WTP9HXC" {
			t.Fatalf("normalization: %q", got)
		}
		got := hashSetupCode(code)
		if !bytes.Equal(got[:], want[:]) || !matchesSetupCode(want[:], code) {
			t.Fatal("equivalent setup code did not hash or compare equally")
		}
	}
	for _, code := range []string{"", "K7QM-4WTP-9HX", "K7QM-4WTP-9HXCC", "X7QM-4WTP-9HXC", "K7QM-4WTP-9HXX", "K7QM_4WTP_9HXC"} {
		if matchesSetupCode(want[:], code) {
			t.Fatal("incorrect code matched")
		}
	}
	for _, hash := range [][]byte{nil, want[:len(want)-1], append(want[:], 0)} {
		if matchesSetupCode(hash, canonical) {
			t.Fatal("invalid stored hash matched")
		}
	}
}

// Structural verification avoids a flaky timing benchmark: comparison must use
// crypto/subtle on the fixed-size SHA-256 digest of the normalized guess.
func TestSetupCodeUsesConstantTimeComparison(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "setup_code.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	imported, compared, hashed := false, false, false
	for _, im := range file.Imports {
		imported = imported || im.Path.Value == `"crypto/subtle"`
	}
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "matchesSetupCode" {
			continue
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok {
				if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
					if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "subtle" && sel.Sel.Name == "ConstantTimeCompare" {
						compared = true
					}
				}
				if name, ok := call.Fun.(*ast.Ident); ok && name.Name == "hashSetupCode" {
					hashed = true
				}
			}
			return true
		})
	}
	if !imported || !compared || !hashed {
		t.Fatal("setup credential comparison must hash the guess and use crypto/subtle.ConstantTimeCompare")
	}
	var out bytes.Buffer
	if err := printSetupCode(&out, "K7QM-4WTP-9HXC", false); err != nil || strings.TrimSpace(out.String()) != "TOGAVSU SETUP CODE: K7QM-4WTP-9HXC" {
		t.Fatal("setup-code output is not the exact script-readable line", err)
	}
}
