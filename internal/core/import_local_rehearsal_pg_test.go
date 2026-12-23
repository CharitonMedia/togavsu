package core

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// TestImportLocalRehearsalEndToEnd covers IMPORT-07 and IMPORT-08 against a real isolated
// Togavsu core and Postgres instance by driving scripts/import_rehearsal.py over native
// HTTP APIs with the committed synthetic fixture bundle. It verifies no-write dry run
// validation (including unknown fields, missing required inputs, duplicates, and ambiguous
// mappings), dependency-ordered transfer, full readback reconciliation (dates, identifiers,
// relationships, note/file provenance, downloaded file SHA-256 hashes, record counts,
// integer-cent invoice/payment/trust totals by matter and account, and exception reporting),
// and zero-duplication idempotent reruns.
func TestImportLocalRehearsalEndToEnd(t *testing.T) {
	pythonBin, err := exec.LookPath("python3")
	if err != nil {
		pythonBin, err = exec.LookPath("python")
		if err != nil {
			t.Fatalf("python3/python required for local rehearsal test: %v", err)
		}
	}

	ctx := context.Background()
	app, srv := start(t, testDSN(t))
	admin := firstRun(t, srv.URL)

	// Issue a scoped API token matching the documented runbook scopes.
	tokResp := admin.must(http.StatusCreated, "POST", "/api/v1/api-tokens", map[string]any{
		"name": "synthetic-local-rehearsal",
		"scopes": []string{
			"conflicts:read", "conflicts:write",
			"contacts:read", "contacts:write",
			"expenses:read", "expenses:write",
			"files:read", "files:write",
			"invoices:read", "invoices:write",
			"matters:read", "matters:write",
			"notes:read", "notes:write",
			"payments:read", "payments:write",
			"settings:read", "settings:write",
			"time:read", "time:write",
			"trust:read", "trust:write", "trust:withdraw",
		},
	})
	token := str(t, tokResp.json, "secret")

	repoRoot := filepath.Clean(filepath.Join("..", ".."))
	scriptPath := filepath.Join(repoRoot, "scripts", "import_rehearsal.py")
	bundlePath := filepath.Join(repoRoot, "scripts", "fixtures", "import_rehearsal", "bundle.json")

	tmpDir := t.TempDir()
	statePath := filepath.Join(tmpDir, "state.json")
	stateFreshPath := filepath.Join(tmpDir, "state-fresh.json")

	runTool := func(args ...string) (int, []byte) {
		t.Helper()
		cmdArgs := append([]string{scriptPath}, args...)
		cmd := exec.Command(pythonBin, cmdArgs...)
		cmd.Env = append(os.Environ(), "TOGAVSU_IMPORT_TOKEN="+token)
		out, runErr := cmd.CombinedOutput()
		if runErr == nil {
			return 0, out
		}
		if ee, ok := runErr.(*exec.ExitError); ok {
			return ee.ExitCode(), out
		}
		t.Fatalf("run %v failed: %v\n%s", args, runErr, out)
		return -1, out
	}

	pgCount := func(table string) int {
		t.Helper()
		var n int
		if err := app.Pool.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+table).Scan(&n); err != nil {
			t.Fatalf("count %s: %v", table, err)
		}
		return n
	}

	// 1. Clean no-write dry run against the empty isolated core writes zero records.
	dryReportPath := filepath.Join(tmpDir, "dry-report.json")
	code, out := runTool("dry-run", "--bundle", bundlePath, "--base-url", srv.URL, "--state", statePath, "--report", dryReportPath)
	if code != 0 {
		t.Fatalf("dry-run exited %d: %s", code, out)
	}
	if pgCount("core.matters") != 0 || pgCount("trust_ledger") != 0 {
		t.Fatalf("dry-run wrote rows to Postgres: matters=%d trust_ledger=%d", pgCount("core.matters"), pgCount("trust_ledger"))
	}

	// 2. Negative dry run detects unknown fields, missing required inputs, duplicates, and
	// ambiguous mappings while writing zero records.
	rawBundle, err := os.ReadFile(bundlePath)
	if err != nil {
		t.Fatal(err)
	}
	var bad map[string]any
	if err := json.Unmarshal(rawBundle, &bad); err != nil {
		t.Fatal(err)
	}
	bad["unknown_root_field"] = true
	badMatters := bad["matters"].([]any)
	badMatters = append(badMatters, map[string]any{
		"source_id": "m-bad", "number": "SYN-2023-001", "name": "Bad Duplicate Closed",
		"practice_area_source_id": "pa-missing", "billing_type": "hourly",
		"status": "closed", "opened_on": "2023-02-01",
	})
	bad["matters"] = badMatters
	badDir := filepath.Join(tmpDir, "bad-bundle")
	if err := os.MkdirAll(filepath.Join(badDir, "files"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, fn := range []string{"synthetic-engagement-letter.txt", "synthetic-exhibit-a.txt"} {
		b, rerr := os.ReadFile(filepath.Join(filepath.Dir(bundlePath), "files", fn))
		if rerr != nil {
			t.Fatal(rerr)
		}
		if werr := os.WriteFile(filepath.Join(badDir, "files", fn), b, 0o600); werr != nil {
			t.Fatal(werr)
		}
	}
	badBundlePath := filepath.Join(badDir, "bundle.json")
	badBytes, _ := json.Marshal(bad)
	if err := os.WriteFile(badBundlePath, badBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	badReportPath := filepath.Join(tmpDir, "bad-report.json")
	code, out = runTool("dry-run", "--bundle", badBundlePath, "--base-url", srv.URL, "--report", badReportPath)
	if code != 2 {
		t.Fatalf("negative dry-run exited %d, want 2: %s", code, out)
	}
	var badReport map[string]any
	if b, err := os.ReadFile(badReportPath); err != nil || json.Unmarshal(b, &badReport) != nil {
		t.Fatalf("read bad report: %v", err)
	}
	badFindings := badReport["validation"].(map[string]any)["findings"].(map[string]any)
	for _, bucket := range []string{"unknown_fields", "missing_required", "duplicates", "ambiguous_mappings"} {
		if items, _ := badFindings[bucket].([]any); len(items) == 0 {
			t.Fatalf("negative dry-run missed %s finding: %v", bucket, badFindings)
		}
	}
	if pgCount("core.matters") != 0 || pgCount("trust_ledger") != 0 {
		t.Fatalf("negative dry-run wrote rows to Postgres")
	}

	// 3. Apply the synthetic bundle and verify full readback reconciliation.
	applyReportPath := filepath.Join(tmpDir, "apply-report.json")
	code, out = runTool("apply", "--bundle", bundlePath, "--base-url", srv.URL, "--state", statePath, "--report", applyReportPath)
	if code != 0 {
		t.Fatalf("apply exited %d: %s", code, out)
	}
	var applyReport map[string]any
	if b, err := os.ReadFile(applyReportPath); err != nil || json.Unmarshal(b, &applyReport) != nil {
		t.Fatalf("read apply report: %v", err)
	}
	recon := applyReport["reconciliation"].(map[string]any)
	if recon["ok"] != true {
		t.Fatalf("reconciliation failed: %v", recon["mismatches"])
	}
	// Verify integer-cent totals and exception counts.
	trustByMatter := recon["trust_balances_by_matter_cents"].(map[string]any)["actual"].(map[string]any)
	trustByAcct := recon["trust_balances_by_account_cents"].(map[string]any)["actual"].(map[string]any)
	if int64(trustByMatter["m-open-1"].(float64)) != 200_00 ||
		int64(trustByMatter["m-open-2"].(float64)) != 125_50 ||
		int64(trustByAcct["ta-iolta"].(float64)) != 325_50 {
		t.Fatalf("trust balances mismatch: matter=%v acct=%v", trustByMatter, trustByAcct)
	}
	exceptions := recon["exceptions"].(map[string]any)
	if int(exceptions["unresolved_count"].(float64)) != 1 || int(exceptions["unsupported_count"].(float64)) != 2 {
		t.Fatalf("exception report counts mismatch: %v", exceptions)
	}

	// Verify exact Postgres row counts (trust payment posted ONCE, zero adjustments).
	mattersAfter := pgCount("core.matters")
	ledgerAfter := pgCount("trust_ledger")
	if mattersAfter != 3 || ledgerAfter != 5 {
		t.Fatalf("unexpected Postgres counts: matters=%d (want 3) trust_ledger=%d (want 5)", mattersAfter, ledgerAfter)
	}
	var adjCount int
	if err := app.Pool.QueryRowContext(ctx, `SELECT COUNT(*) FROM trust_ledger WHERE entry_type = 'adjustment'`).Scan(&adjCount); err != nil || adjCount != 0 {
		t.Fatalf("unexpected adjustment entries: %d (%v)", adjCount, err)
	}
	paymentsBefore := len(admin.must(http.StatusOK, "GET", "/api/v1/payments", nil).json["data"].([]any))
	notesBefore := len(admin.must(http.StatusOK, "GET", "/api/v1/notes", nil).json["data"].([]any))
	filesBefore := len(admin.must(http.StatusOK, "GET", "/api/v1/files", nil).json["data"].([]any))

	// 4. Idempotent rerun #1 (with saved state file): zero writes, zero duplicates.
	rerun1Path := filepath.Join(tmpDir, "rerun1-report.json")
	code, out = runTool("apply", "--bundle", bundlePath, "--base-url", srv.URL, "--state", statePath, "--report", rerun1Path)
	if code != 0 {
		t.Fatalf("rerun #1 exited %d: %s", code, out)
	}
	var rerun1 map[string]any
	if b, err := os.ReadFile(rerun1Path); err != nil || json.Unmarshal(b, &rerun1) != nil {
		t.Fatalf("read rerun1 report: %v", err)
	}
	if int(rerun1["apply"].(map[string]any)["api_writes"].(float64)) != 0 || rerun1["reconciliation"].(map[string]any)["ok"] != true {
		t.Fatalf("rerun #1 was not idempotent: %v", rerun1)
	}

	// 5. Idempotent rerun #2 (with fresh empty state + --reuse-existing): zero writes, zero duplicates.
	rerun2Path := filepath.Join(tmpDir, "rerun2-report.json")
	code, out = runTool("apply", "--bundle", bundlePath, "--base-url", srv.URL, "--state", stateFreshPath, "--reuse-existing", "--report", rerun2Path)
	if code != 0 {
		t.Fatalf("rerun #2 exited %d: %s", code, out)
	}
	var rerun2 map[string]any
	if b, err := os.ReadFile(rerun2Path); err != nil || json.Unmarshal(b, &rerun2) != nil {
		t.Fatalf("read rerun2 report: %v", err)
	}
	if int(rerun2["apply"].(map[string]any)["api_writes"].(float64)) != 0 || rerun2["reconciliation"].(map[string]any)["ok"] != true {
		t.Fatalf("rerun #2 was not idempotent: %v", rerun2)
	}

	// Authoritative counts remain strictly unchanged after both reruns.
	if pgCount("core.matters") != mattersAfter || pgCount("trust_ledger") != ledgerAfter {
		t.Fatalf("reruns duplicated matters or trust_ledger rows")
	}
	if got := len(admin.must(http.StatusOK, "GET", "/api/v1/payments", nil).json["data"].([]any)); got != paymentsBefore {
		t.Fatalf("reruns duplicated payments: before=%d after=%d", paymentsBefore, got)
	}
	if got := len(admin.must(http.StatusOK, "GET", "/api/v1/notes", nil).json["data"].([]any)); got != notesBefore {
		t.Fatalf("reruns duplicated notes: before=%d after=%d", notesBefore, got)
	}
	if got := len(admin.must(http.StatusOK, "GET", "/api/v1/files", nil).json["data"].([]any)); got != filesBefore {
		t.Fatalf("reruns duplicated files: before=%d after=%d", filesBefore, got)
	}

	// 6. Standalone read-only reconcile exits 0 with zero writes.
	recPath := filepath.Join(tmpDir, "reconcile-report.json")
	code, out = runTool("reconcile", "--bundle", bundlePath, "--base-url", srv.URL, "--state", statePath, "--report", recPath)
	if code != 0 {
		t.Fatalf("reconcile exited %d: %s", code, out)
	}
}
