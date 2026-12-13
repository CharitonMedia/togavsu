package core

import (
	"bytes"
	"os/exec"
	"strings"
	"testing"
)

func TestSetupLinkClearsBrowserAddress(t *testing.T) {
	var page bytes.Buffer
	if err := pages.ExecuteTemplate(&page, "setup", view{Title: "Set up Togavsu", Form: map[string]string{"setup_code": "K7QM-4WTP-9HXC"}}); err != nil {
		t.Fatal(err)
	}
	_, script, ok := strings.Cut(page.String(), "<script>")
	if !ok {
		t.Fatal("missing address cleanup")
	}
	script, _, _ = strings.Cut(script, "</script>")
	const harness = `const vm=require('node:vm'),assert=require('node:assert/strict');
for (const [address,want] of [
 ['https://firm.example/setup?code=SECRET','/setup'],
 ['https://firm.example/setup?keep=yes&code=SECRET#form','/setup?keep=yes#form'],
 ['https://firm.example/setup?code=OLD&code=SECRET','/setup'],
 ['https://firm.example/setup',null]]) {
 const calls=[];
 vm.runInNewContext(process.argv[1],{URL,window:{location:{href:address}},history:{replaceState(state,title,path){calls.push(path)}}});
 assert.deepEqual(calls,want===null?[]:[want]);
}`
	if out, err := exec.Command("node", "-e", harness, script).CombinedOutput(); err != nil {
		t.Fatalf("URL cleanup: %v\n%s", err, out)
	}
}
