package modules_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/files"
	"github.com/CharitonMedia/togavsu/internal/modules"
)

// TestPGPumpSendsUploadEventToItsOwnerOnly: a module opens an upload, the pump runs, and
// file_upload.created is queued for that module and not for another module that holds
// the same scopes and subscription. Delivery history and the send check agree.
func TestPGPumpSendsUploadEventToItsOwnerOnly(t *testing.T) {
	e := newEnv(t)
	if _, err := e.svc.Pump(e.ctx); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"drop-one", "drop-two"} {
		pkg := e.build(func(f map[string][]byte) {
			m := patchContractManifest(f[modules.ManifestFile], id, "Drop "+id, "  - scope: files:write\n    reason: Upload scanned files.\n", "")
			f[modules.ManifestFile] = []byte(strings.Replace(string(m), "events:\n", "events:\n  - file_upload.created\n", 1))
		})
		if r := e.do("POST", "/api/v1/modules", pkg, e.as("admin")...); r.code != http.StatusAccepted {
			t.Fatalf("install %s: %d %s", id, r.code, r.body)
		}
		e.approveAll(id)
	}
	owner := domain.Principal{Source: domain.SourceService, ModuleID: "drop-one"}
	up, err := e.app.Files.CreateUpload(e.ctx, owner, files.UploadRequest{FileName: "scan.pdf", MatterID: e.open.ID, SizeBytes: 4})
	if err != nil {
		t.Fatal(err)
	}
	var eventID string
	if err := e.app.Pool.QueryRowContext(e.ctx, `SELECT id FROM core.events WHERE action = 'file_upload.created' AND record_id = $1`, string(up.ID)).Scan(&eventID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Pump(e.ctx); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]int{"drop-one": 1, "drop-two": 0} {
		if n := e.count(`SELECT COUNT(*) FROM core.module_deliveries WHERE module_id = $1 AND event_id = $2`, id, eventID); n != want {
			t.Errorf("%s: %d deliveries of the upload event, want %d", id, n, want)
		}
	}
	page, _, err := e.svc.Deliveries(e.ctx, e.admin, modules.DeliveryQuery{Module: "drop-one", Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	seen := false
	for _, d := range page {
		seen = seen || d.EventID == eventID
	}
	if !seen {
		t.Error("the owner's delivery history leaves out its upload event")
	}
	if _, err := e.svc.Deliver(e.ctx); err != nil {
		t.Fatal(err)
	}
	if n := e.count(`SELECT COUNT(*) FROM core.module_deliveries WHERE event_id = $1 AND last_error LIKE 'withheld%'`, eventID); n != 0 {
		t.Error("the send check withheld the upload event from its owner")
	}
}
