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

// Module files may carry names like the restore's own; they are the module's and
// are never taken for restore state.
var swapOriginals = map[string]string{"a.txt": "current a", "sub/b.txt": "current b", ".hidden": "current hidden",
	".togavsu-restore-done/keep.txt": "module file", ".togavsu-restore-new": "module file"}
var swapBackup = map[string]string{"a.txt": "backup a", "x.txt": "backup x", ".togavsu-restore-old/y.txt": "module file in the backup"}

// swapState is the state folder of the import these tests run.
const swapState = ".togavsu-restore-0123456789abcdef0123456789abcdef"

// swapMoves counts the moves of a full swap: 5 current entries move aside, 3
// staged ones move in, then the commit move.
const swapMoves = 9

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
	if err := runSwapStep(vol, "", "prepare"); err != nil {
		t.Fatal(err)
	}
	writeTree(t, filepath.Join(vol, swapState, "new", "togavsu-data"), swapBackup)
	return vol
}

// withoutState drops the files inside the import's state folder.
func withoutState(m map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range m {
		if !strings.HasPrefix(k, swapState+"/") {
			out[k] = v
		}
	}
	return out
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
	cmd := exec.Command("/bin/sh", "-c", swapScriptAt(dir), "module-data", step, swapState)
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
		if _, err := os.Stat(filepath.Join(vol, e.Name(), "sig")); strings.HasPrefix(e.Name(), ".togavsu-restore-") && err == nil {
			t.Fatalf("left %s behind", e.Name())
		}
	}
	if _, err := os.Lstat(filepath.Join(vol, swapState)); err == nil {
		t.Fatalf("left %s behind", swapState)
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

func TestModuleSwapScriptRejectsSymlinkRoot(t *testing.T) {
	vol := swapVolume(t)
	root := filepath.Join(vol, swapState, "new", moduleDataRoot)
	elsewhere := filepath.Join(t.TempDir(), "elsewhere")
	if err := os.Rename(root, elsewhere); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, root); err != nil {
		t.Fatal(err)
	}
	if err := runSwapStep(vol, "", "swap"); err == nil {
		t.Fatal("swap followed a symlink at the staged data root")
	}
	if err := runSwapStep(vol, "", "discard"); err != nil {
		t.Fatal(err)
	}
	if got := readTree(t, vol); !sameTree(got, swapOriginals) {
		t.Fatalf("changed originals: %s", treeNames(got))
	}
	if got := readTree(t, elsewhere); !sameTree(got, swapBackup) {
		t.Fatalf("changed link target: %s", treeNames(got))
	}
}

// A move that fails at any point in the swap puts every current file back.
func TestModuleSwapScriptFailedMovePutsCurrentFilesBack(t *testing.T) {
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip("no /bin/sh")
	}
	for k := 1; k <= swapMoves; k++ {
		vol := swapVolume(t)
		if err := runSwapStep(vol, fakeMV(t, k, false), "swap"); err == nil {
			t.Fatalf("move %d: swap reported success", k)
		}
		if got := withoutState(readTree(t, vol)); !sameTree(got, swapOriginals) {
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
	for k := 1; k <= swapMoves; k++ {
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

// A discard after a failed write removes the stage and the state folder and keeps
// the module's files, those with restore-like names included.
func TestModuleSwapScriptDiscardKeepsModuleFiles(t *testing.T) {
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip("no /bin/sh")
	}
	vol := swapVolume(t)
	if err := runSwapStep(vol, "", "discard"); err != nil {
		t.Fatal(err)
	}
	if got := readTree(t, vol); !sameTree(got, swapOriginals) {
		t.Fatalf("files %s", treeNames(got))
	}
	checkLeftovers(t, vol)
}

// A name and public signature alone cannot distinguish module files from state.
func TestModuleSwapScriptPreservesArchivedLookalike(t *testing.T) {
	vol := swapVolume(t)
	name := ".togavsu-restore-feedfeedfeedfeedfeedfeedfeedfeed"
	caught := filepath.Join(vol, swapState, "new", "togavsu-data", name)
	files := map[string]string{"sig": moduleStateSig + "\n", "old/a.txt": "module-owned data"}
	writeTree(t, caught, files)
	if err := runSwapStep(vol, "", "swap"); err != nil {
		t.Fatal(err)
	}
	if err := runSwapStep(vol, "", "settle"); err != nil {
		t.Fatal(err)
	}
	expected := map[string]string{}
	for k, v := range swapBackup {
		expected[k] = v
	}
	for k, v := range files {
		expected[filepath.Join(name, k)] = v
	}
	if got := readTree(t, vol); !sameTree(got, expected) {
		t.Fatalf("files %s", treeNames(got))
	}
}

// A backup containing the exact randomly chosen import folder cannot overwrite
// active restore metadata. Fail before moving any existing module files.
func TestModuleSwapScriptRejectsImportNameCollision(t *testing.T) {
	vol := swapVolume(t)
	writeTree(t, filepath.Join(vol, swapState, "new", "togavsu-data", swapState), map[string]string{"payload": "keep"})
	if err := runSwapStep(vol, "", "swap"); err == nil {
		t.Fatal("accepted import folder collision")
	}
	if got := withoutState(readTree(t, vol)); !sameTree(got, swapOriginals) {
		t.Fatalf("changed originals: %s", treeNames(got))
	}
	if err := runSwapStep(vol, "", "discard"); err != nil {
		t.Fatal(err)
	}
	if got := readTree(t, vol); !sameTree(got, swapOriginals) {
		t.Fatalf("changed originals: %s", treeNames(got))
	}
}

// A folder the module made that looks like restore state, signature and all, is
// the module's: settle acts only on the state folder the supervisor recorded, so
// the module's files stay as they are.
func TestModuleSwapScriptSettleLeavesAModuleMadeStateFolderAlone(t *testing.T) {
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip("no /bin/sh")
	}
	vol := filepath.Join(t.TempDir(), "vol")
	files := map[string]string{"a.txt": "current a",
		".togavsu-restore-feedfeedfeedfeedfeedfeedfeedfeed/sig":       moduleStateSig + "\n",
		".togavsu-restore-feedfeedfeedfeedfeedfeedfeedfeed/in":        "0:0 700\n",
		".togavsu-restore-feedfeedfeedfeedfeedfeedfeedfeed/old/b.txt": "module file"}
	writeTree(t, vol, files)
	if err := runSwapStep(vol, "", "settle"); err != nil {
		t.Fatal(err)
	}
	if got := readTree(t, vol); !sameTree(got, files) {
		t.Fatalf("files %s", treeNames(got))
	}
}
