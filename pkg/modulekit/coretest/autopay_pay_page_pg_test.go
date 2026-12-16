package coretest_test

import (
	"encoding/json"
	"net/http"
	"net/url"
	"os/exec"
	"regexp"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

// payPageDriver runs the core's own pay page script (/portal/pay/hostedfields.js) in node
// against the running core, as the client's browser would: every fetch the script makes
// goes to the core with the client's session cookie and the page's CSRF token. The page's
// elements, form attributes and starting hidden and disabled states come from the HTML the
// core served. It waits until every request the page made has been answered, reads the
// page, and when the autopay box shows it types the amount, ticks the box and submits,
// then reads the page again.
const payPageDriver = `const vm=require('node:vm');
const [script,base,cookie,raw]=process.argv.slice(1),cfg=JSON.parse(raw),elements={},pending=[],log=[];let loaded=0;
function element(id){const label={hidden:false};return elements[id]={id,value:'',checked:false,hidden:cfg.hidden.includes(id),disabled:cfg.disabled.includes(id),required:false,textContent:'',handlers:{},label,closest(){return label;},addEventListener(n,f){this.handlers[n]=f;},appendChild(){},getAttribute(k){return Object.prototype.hasOwnProperty.call(cfg.attrs,k)?cfg.attrs[k]:null;}};}
for(const id of cfg.ids)element(id);
const form=elements['pay-form'];form.elements={csrf:{value:cfg.csrf}};form.querySelectorAll=()=>[];form.querySelector=()=>null;
const document={getElementById:id=>elements[id]||null,createElement:()=>({}),createTextNode:t=>t,head:{appendChild(){loaded++;}}};
const window={crypto:require('node:crypto').webcrypto,location:{href:'/portal/pay'}};
function send(path,request){const p=(async()=>{const headers=Object.assign({},request&&request.headers,{Cookie:cookie});
 const res=await fetch(base+path,{method:(request&&request.method)||'GET',headers,body:request&&request.body});const text=await res.text();
 log.push({path,status:res.status,sent:request&&request.body?JSON.parse(request.body):null,answer:text});
 return{ok:res.ok,status:res.status,async json(){return JSON.parse(text);}};})();pending.push(p);return p;}
async function settle(){for(;;){const n=pending.length;await Promise.allSettled(pending);for(let i=0;i<8;i++)await new Promise(setImmediate);if(pending.length===n)return;}}
function read(){return{autopay_hidden:elements['autopay'].hidden,submit_disabled:elements['pay-submit'].disabled,error:elements['pay-error'].textContent,href:window.location.href,loaded};}
(async()=>{vm.runInNewContext(script,{window,document,fetch:send});await settle();const before=read();let after=null;
 if(!elements['autopay'].hidden){elements['pay-amount'].value='50.00';elements['autopay-on'].checked=true;await form.handlers.submit({preventDefault(){}});await settle();after=read();}
 process.stdout.write(JSON.stringify({before,after,log}));})().catch(e=>{console.error(e);process.exitCode=1;});`

type pageState struct {
	AutopayHidden  bool   `json:"autopay_hidden"`
	SubmitDisabled bool   `json:"submit_disabled"`
	Error          string `json:"error"`
	Href           string `json:"href"`
	Loaded         int    `json:"loaded"`
}

type pageRequest struct {
	Path   string         `json:"path"`
	Status int            `json:"status"`
	Sent   map[string]any `json:"sent"`
	Answer string         `json:"answer"`
}

type pageRun struct {
	Before pageState     `json:"before"`
	After  *pageState    `json:"after"`
	Log    []pageRequest `json:"log"`
}

// answer is the core's answer to the page's request to path, as a Resp; nil when the
// page made none.
func (r pageRun) answer(path string) *coretest.Resp {
	for _, req := range r.Log {
		if req.Path == path {
			out := &coretest.Resp{Code: req.Status, Body: req.Answer}
			_ = json.Unmarshal([]byte(req.Answer), &out.JSON)
			return out
		}
	}
	return nil
}

// driveClientPayPage opens the client's pay page for c.Open and runs it (payPageDriver).
func driveClientPayPage(t *testing.T, c *coretest.Core) pageRun {
	t.Helper()
	page := c.Client.Must(http.StatusOK, "GET", "/portal/pay?matter_id="+c.Open, nil)
	script := c.Client.Must(http.StatusOK, "GET", "/portal/pay/hostedfields.js", nil)
	cfg := map[string]any{"ids": []string{}, "hidden": []string{}, "disabled": []string{}, "attrs": map[string]string{}}
	for _, tag := range regexp.MustCompile(`<[a-z]+\s[^>]*\bid="[^"]+"[^>]*>`).FindAllString(page.Body, -1) {
		id := regexp.MustCompile(`\bid="([^"]+)"`).FindStringSubmatch(tag)[1]
		cfg["ids"] = append(cfg["ids"].([]string), id)
		if regexp.MustCompile(`\shidden[\s>]`).MatchString(tag) {
			cfg["hidden"] = append(cfg["hidden"].([]string), id)
		}
		if regexp.MustCompile(`\sdisabled[\s>]`).MatchString(tag) {
			cfg["disabled"] = append(cfg["disabled"].([]string), id)
		}
		if id == "pay-form" {
			for _, m := range regexp.MustCompile(`\b(data-[a-z-]+)="([^"]*)"`).FindAllStringSubmatch(tag, -1) {
				cfg["attrs"].(map[string]string)[m[1]] = m[2]
			}
		}
	}
	csrf := regexp.MustCompile(`name="csrf" value="([^"]+)"`).FindStringSubmatch(page.Body)
	if csrf == nil || cfg["attrs"].(map[string]string)["data-matter"] != c.Open {
		t.Fatalf("pay page without its form: %s", page.Body)
	}
	cfg["csrf"] = csrf[1]
	base, err := url.Parse(c.URL)
	if err != nil {
		t.Fatal(err)
	}
	var cookies []string
	for _, ck := range c.Client.HTTP.Jar.Cookies(base) {
		cookies = append(cookies, ck.Name+"="+ck.Value)
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("node", "-e", payPageDriver, script.Body, strings.TrimRight(c.URL, "/"), strings.Join(cookies, "; "), string(raw))
	out, err := cmd.Output()
	if err != nil {
		stderr := ""
		if ee, ok := err.(*exec.ExitError); ok {
			stderr = string(ee.Stderr)
		}
		t.Fatalf("pay page: %v\n%s\n%s", err, out, stderr)
	}
	var run pageRun
	if err := json.Unmarshal(out, &run); err != nil {
		t.Fatalf("pay page output: %v\n%s", err, out)
	}
	return run
}

// TestPayPageCompletesModuleAutopay drives the client's pay page with a processor module
// that provides start_autopay_payment from opening to a completed payment: the page loads
// no LawPay fields and shows the autopay box, the client ticks it and submits, the core
// opens the module's page and the browser goes there, the payer pays on it, the module
// records the charge under its grant, and autopay turns on from that charge. At no point
// does the page say the module has the payment before it does.
func TestPayPageCompletesModuleAutopay(t *testing.T) {
	c, pp := planModuleFixture(t)
	run := driveClientPayPage(t, c)
	if run.Before.AutopayHidden || run.Before.SubmitDisabled || run.Before.Loaded != 0 || run.Before.Error != "" {
		t.Fatalf("pay page with the module before submitting: %+v", run.Before)
	}
	if run.After == nil {
		t.Fatal("the page was not submitted")
	}
	start := run.answer("/api/v1/payments/processor-initializations")
	if start == nil || start.Code != http.StatusCreated || start.JSON["autopay"] != true {
		t.Fatalf("processor initialization from the page: %+v", run.Log)
	}
	session := pp.LastSession(start.JSON["id"].(string))
	if !session.Open || !strings.HasPrefix(session.URL, "https://") || run.After.Href != session.URL {
		t.Fatalf("the browser isn't on the module's page: %+v, session %+v", run.After, session)
	}
	if strings.Contains(run.After.Error, "has your payment") {
		t.Fatalf("the page said the module has the payment before any was made: %q", run.After.Error)
	}
	if c.Count(`SELECT count(*) FROM core.invoice_autopay`) != 0 {
		t.Fatal("autopay turned on before the payer paid")
	}

	// The payer enters the card on the module's page and the module records the charge.
	if r := pp.Pay(*start, "synthetic-page-charge-1"); r.Code != http.StatusCreated {
		t.Fatalf("module payment: %d %s", r.Code, r.Body)
	}
	if n := c.Count(`SELECT count(*) FROM core.payments WHERE id = $1 AND reference_number = 'synthetic-page-charge-1' AND status = 'completed' AND destination = 'trust' AND amount_cents = 5000`, start.JSON["payment_id"]); n != 1 {
		t.Fatalf("completed payment rows: %d", n)
	}
	list := c.Client.Must(http.StatusOK, "GET", "/api/v1/invoice-autopay?status=active&matter_id="+c.Open, nil)
	rows, _ := list.JSON["data"].([]any)
	if len(rows) != 1 {
		t.Fatalf("autopay after the payment: %s", list.Body)
	}
	row := rows[0].(map[string]any)
	if row["source_charge_id"] != "synthetic-page-charge-1" || row["source_payment_id"] != start.JSON["payment_id"] || row["processor"] != "synthetic-plans" {
		t.Fatalf("autopay source: %v", row)
	}
}
