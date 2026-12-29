package core

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/testkit"
)

// Run against a fresh in-process core and disposable Postgres database for each
// viewport. The Playwright installation is supplied by the browser QC runner.
func TestSetupRetryBrowser(t *testing.T) {
	if os.Getenv("TOGAVSU_SETUP_PLAYWRIGHT") == "" || os.Getenv("TOGAVSU_QC_DIR") == "" {
		t.Skip("TOGAVSU_SETUP_PLAYWRIGHT and TOGAVSU_QC_DIR are required")
	}
	for _, width := range []int{1280, 390} {
		t.Run(fmt.Sprint(width), func(t *testing.T) {
			app, srv := start(t, testDSN(t))
			raw, err := json.Marshal(map[string]any{
				"base": srv.URL, "input": setupRequest(testkit.SetupCode(t)),
				"width": width, "out": os.Getenv("TOGAVSU_QC_DIR"),
			})
			if err != nil {
				t.Fatal(err)
			}
			plan := filepath.Join(t.TempDir(), "plan.json")
			if err := os.WriteFile(plan, raw, 0600); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command("node", "testdata/setup-retry-browser.mjs", plan)
			if output, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("setup browser: %v\n%s", err, output)
			} else {
				t.Log(string(output))
			}
			hash, guesses, complete := codeState(t, app)
			if hash != nil || guesses != 0 || complete != 1 {
				t.Fatal("browser retry did not finish with the original setup code")
			}
		})
	}
}
