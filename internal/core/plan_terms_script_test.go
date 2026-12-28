package core

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// Changing a term hides Send and the schedule it was drawn from until the terms match
// the preview again.
func TestPlanTermsScriptHidesSendWhenTermsChange(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node is not installed")
	}
	root := moduleRoot(t)
	const harness = `const vm=require('node:vm'),assert=require('node:assert/strict'),fs=require('node:fs');
const terms={value:'300.00'},fields={
 payer_contact_id:{value:'payer',type:'select'},total:terms,down_payment:{value:'0'},installment_count:{value:'2'},
 interval:{value:'month'},first_on:{value:'2026-12-22'},destination:{value:'trust'},note:{value:'Synthetic note'},invoice_ids:{type:'checkbox',checked:false,value:'inv'}
};
const button={disabled:false},schedule={hidden:false};
const send={hidden:false,querySelector(){return button;},addEventListener(type,fn){this[type]=fn;}},shown={hidden:false},stale={hidden:true};
const termsForm={querySelectorAll(sel){const name=/name="([^"]+)"/.exec(sel)[1];return [fields[name]||{value:''}];},addEventListener(type,fn){this[type]=fn;}};
const document={getElementById(id){return {'plan-terms':termsForm,'plan-send-form':send,'plan-send-schedule':shown,'plan-send-stale':stale,'plan-schedule':schedule}[id];}};
vm.runInNewContext(fs.readFileSync(process.argv[1],'utf8'),{document});
assert.equal(send.hidden,false);
terms.value='400.00';
termsForm.input();
assert.equal(send.hidden,true);assert.equal(button.disabled,true);assert.equal(schedule.hidden,true);
let prevented=false;send.submit({preventDefault(){prevented=true;}});assert.equal(prevented,true);assert.equal(shown.hidden,true);assert.equal(stale.hidden,false);
terms.value='300.00';
termsForm.input();
assert.equal(send.hidden,false);assert.equal(button.disabled,false);assert.equal(schedule.hidden,false);assert.equal(shown.hidden,false);assert.equal(stale.hidden,true);
`
	cmd := exec.Command("node", "-e", harness, filepath.Join(root, "web", "static", "plan-terms.js"))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("plan terms script: %v\n%s", err, out)
	}
}

func moduleRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("go.mod not found")
		}
		dir = parent
	}
}
