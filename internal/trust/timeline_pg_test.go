package trust

import (
	"net/http"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// Match and statement import events have no matter, so the matter timeline, Activities
// and the events API read them through their account's bank reconciliation read: a
// caller outside the wall of any matter with money in the account sees neither.
func TestPGTRC10WallsEventReads(t *testing.T) {
	e := newEnv(t)
	walledClient := e.contact("Avery Sample")
	m2 := e.newMatter("2026-0002", "Sample v. Placeholder", "hourly", 0, walledClient)
	e.wall(m2.ID, e.attorney.UserID, e.admin.UserID)
	e.dated(e.staff, TypeDeposit, 150000, "2026-11-02", "check", "")
	walled := e.in(TypeDeposit, 731300)
	walled.MatterID, walled.ClientID, walled.EffectiveOn = m2.ID, walledClient, "2026-11-03"
	posted := e.post(e.attorney, walled)
	file := ofxFile("2026-11-30", "8813.00", ofxLine{"X1", "2026-11-04", "1500.00", "Deposit", ""}, ofxLine{"X2", "2026-11-05", "7313.00", "Deposit", ""})
	srv := e.server(t)
	code, body, _ := e.as(t, srv, "attorney").do("POST", "/api/v1/trust/accounts/"+string(e.account)+"/statements", importBody("nov.ofx", file, nil))
	if res := decodeJSON[ImportResult](t, code, http.StatusCreated, body); res.AutoMatched != 2 {
		t.Fatalf("attorney import %s", body)
	}
	ms, err := e.svc.matchGroups(e.ctx, e.account, "")
	if err != nil || len(ms) == 0 {
		t.Fatalf("matches %v %d", err, len(ms))
	}
	var imp string
	if err := e.db.QueryRowContext(e.ctx, `SELECT id FROM bank_statement_imports WHERE trust_account_id = $1`, string(e.account)).Scan(&imp); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.MatchEventReadable(e.ctx, e.attorney, ms[0].ID); err != nil {
		t.Fatalf("attorney on the wall: match %v", err)
	}
	if err := e.svc.ImportEventReadable(e.ctx, e.attorney, domain.ID(imp)); err != nil {
		t.Fatalf("attorney on the wall: import %v", err)
	}
	for name, who := range map[string]domain.Principal{"staff": e.staff, "client": e.client} {
		if err := e.svc.MatchEventReadable(e.ctx, who, ms[0].ID); err == nil {
			t.Fatalf("%s outside the wall reads a match event", name)
		}
		if err := e.svc.ImportEventReadable(e.ctx, who, domain.ID(imp)); err == nil {
			t.Fatalf("%s outside the wall reads an import event", name)
		}
	}
	// A missing group reads as not found. RecordExists reads the store with no reader:
	// the walled entry is stored, whoever can open it, and an unknown id is not.
	const missing = "01900000-0000-7000-8000-000000000009"
	if err := e.svc.MatchEventReadable(e.ctx, e.attorney, missing); apiCode(err) != "not_found" {
		t.Fatalf("missing group: %v", err)
	}
	if exists, err := e.svc.RecordExists(e.ctx, "entry", posted.Entry.ID); err != nil || !exists {
		t.Fatalf("walled entry: %v %v", exists, err)
	}
	if exists, err := e.svc.RecordExists(e.ctx, "entry", missing); err != nil || exists {
		t.Fatalf("missing entry: %v %v", exists, err)
	}
}
