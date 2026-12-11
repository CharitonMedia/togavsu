package supervisor

import (
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// The swap script runs in a helper container in production; these tests run the
// same script with sh against a temporary folder, with a mv that fails or kills
// the script at each call in turn, and check that the module's files end up
// either all the backup's or all as they were.

var swapOriginals = map[string]string{"a.txt": "current a", "sub/b.txt": "current b", ".hidden": "current hidden"}
var swapBackup = map[string]string{"a.txt": "backup a", "x.txt": "backup x"}

func swapScriptAt(dir string) string {
	return strings.Replace(moduleSwapScript, "cd "+ModuleDataMount, "cd '"+dir+"'", 1)
}

func writeTree(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func readTree(t *testing.T, root string) map[string]string {
	t.Helper()
	got := map[string]string{}
	err := filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() {
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		got[rel] = string(b)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func sameTree(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

func treeNames(m map[string]string) string {
	var names []string
	for k := range m {
		names = append(names, k)
	}
	sort.Strings(names)
	return strings.Join(names, ",")
}

// swapVolume makes a volume folder holding the current files and a staged copy.
func swapVolume(t *testing.T) string {
	t.Helper()
	vol := filepath.Join(t.TempDir(), "vol")
	writeTree(t, vol, swapOriginals)
	stage := filepath.Join(vol, ".togavsu-restore-new", "togavsu-data")
	writeTree(t, stage, swapBackup)
	return vol
}

// fakeMV puts a mv on PATH that runs the real one except at call k, where it
// fails, or with kill set, kills the script running it.
func fakeMV(t *testing.T, k int, kill bool) string {
	t.Helper()
	real, err := exec.LookPath("mv")
	if err != nil {
		t.Skip("no mv")
	}
	bin := t.TempDir()
	act := "exit 1"
	if kill {
		act = "kill -9 $PPID; exit 1"
	}
	script := "#!/bin/sh\nc=$(cat '" + bin + "/count' 2>/dev/null || echo 0)\nc=$((c+1))\necho $c > '" + bin + "/count'\nif [ $c -eq " + strconv.Itoa(k) + " ]; then " + act + "; fi\nexec '" + real + "' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "mv"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin
}

func runSwapStep(dir, path, step string) error {
	cmd := exec.Command("/bin/sh", "-c", swapScriptAt(dir), "module-data", step)
	if path != "" {
		cmd.Env = append(os.Environ(), "PATH="+path+":"+os.Getenv("PATH"))
	}
	return cmd.Run()
}

func checkLeftovers(t *testing.T, vol string) {
	t.Helper()
	ents, err := os.ReadDir(vol)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), ".togavsu-restore-") {
			t.Fatalf("left %s behind", e.Name())
		}
	}
}

func TestModuleSwapScriptMovesTheStagedCopyIn(t *testing.T) {
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip("no /bin/sh")
	}
	vol := swapVolume(t)
	if err := runSwapStep(vol, "", "swap"); err != nil {
		t.Fatal(err)
	}
	if got := readTree(t, vol); !sameTree(got, swapBackup) {
		t.Fatalf("files %s", treeNames(got))
	}
	checkLeftovers(t, vol)
}

// A move that fails at any point in the swap puts every current file back.
func TestModuleSwapScriptFailedMovePutsCurrentFilesBack(t *testing.T) {
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip("no /bin/sh")
	}
	// 3 current entries move aside, 2 staged ones move in, then the commit move.
	for k := 1; k <= 6; k++ {
		vol := swapVolume(t)
		if err := runSwapStep(vol, fakeMV(t, k, false), "swap"); err == nil {
			t.Fatalf("move %d: swap reported success", k)
		}
		got := readTree(t, vol)
		delete(got, ".togavsu-restore-new/togavsu-data/a.txt")
		delete(got, ".togavsu-restore-new/togavsu-data/x.txt")
		if !sameTree(got, swapOriginals) {
			t.Fatalf("move %d failed: files %s", k, treeNames(got))
		}
		if err := runSwapStep(vol, "", "settle"); err != nil {
			t.Fatal(err)
		}
		if got := readTree(t, vol); !sameTree(got, swapOriginals) {
			t.Fatalf("move %d failed, then settle: files %s", k, treeNames(got))
		}
		checkLeftovers(t, vol)
	}
}

// A swap killed at any move (a supervisor or helper that died) leaves settle to
// put every current file back, and a settle killed partway can run again.
func TestModuleSwapScriptKilledSwapSettlesBack(t *testing.T) {
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip("no /bin/sh")
	}
	for k := 1; k <= 6; k++ {
		vol := swapVolume(t)
		_ = runSwapStep(vol, fakeMV(t, k, true), "swap")
		// The settle after a killed swap is itself killed at its first move,
		// then run again in full.
		_ = runSwapStep(vol, fakeMV(t, 1, true), "settle")
		if err := runSwapStep(vol, "", "settle"); err != nil {
			t.Fatalf("move %d: settle: %v", k, err)
		}
		if got := readTree(t, vol); !sameTree(got, swapOriginals) {
			t.Fatalf("killed at move %d: files %s", k, treeNames(got))
		}
		checkLeftovers(t, vol)
	}
}
