package main

import (
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
)

// The supervisor image builds from a fixed list of copied packages with an empty
// go.mod. Every internal package cmd/supervisor imports must be on that list.
func TestDockerfileCopiesEverySupervisorPackage(t *testing.T) {
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go toolchain not on PATH")
	}
	out, err := exec.Command(goBin, "list", "-deps", ".").Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	const prefix = "github.com/CharitonMedia/togavsu/"
	var need []string
	for _, pkg := range strings.Fields(string(out)) {
		if strings.HasPrefix(pkg, prefix) {
			need = append(need, strings.TrimPrefix(pkg, prefix))
		}
	}
	if len(need) == 0 {
		t.Fatal("go list found no togavsu packages")
	}
	raw, err := os.ReadFile("../../Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	stage := string(raw)
	if i := strings.Index(stage, "AS supervisor-build"); i >= 0 {
		stage = stage[i:]
	}
	if i := strings.Index(stage, "\nFROM "); i >= 0 {
		stage = stage[:i]
	}
	copied := map[string]bool{}
	for _, m := range regexp.MustCompile(`(?m)^COPY (\S+) \./(\S+)$`).FindAllStringSubmatch(stage, -1) {
		copied[m[1]] = true
	}
	for _, dir := range need {
		if !copied[dir] {
			t.Errorf("Dockerfile supervisor-build does not copy %s", dir)
		}
	}
	// The no-go.mod fallbacks in the CI scripts mirror the same list.
	for _, script := range []string{"../../scripts/ci/test-supervisor.sh", "../../scripts/ci/test-backup-integration.sh"} {
		body, err := os.ReadFile(script)
		if err != nil {
			t.Fatal(err)
		}
		for _, dir := range need {
			if dir == "cmd/supervisor" && !strings.Contains(script, "test-supervisor.sh") {
				continue
			}
			if !strings.Contains(string(body), `"$root/`+dir+`"`) {
				t.Errorf("%s does not copy %s", script, dir)
			}
		}
	}
}
