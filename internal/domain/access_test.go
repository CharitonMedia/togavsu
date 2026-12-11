package domain

import (
	"context"
	"errors"
	"testing"
)

func principal(roles ...Role) Principal {
	return Principal{UserID: "user-1", Roles: roles, Source: SourceUI}
}

func TestDecide(t *testing.T) {
	matter := ID("matter-1")
	cases := []struct {
		name string
		p    Principal
		in   AccessInput
		want Decision
	}{
		{"anon", Principal{}, AccessInput{Resource: ResMatter, Action: ActionRead}, Decision{Reason: ReasonUnauthenticated}},
		{"admin settings", principal(RoleAdmin), AccessInput{Resource: ResSettings, Action: ActionWrite}, Decision{Allow: true}},
		// Patrick, Dec 11 2026: "An admin can't admin if they are walled out."
		{"admin off wall", principal(RoleAdmin), AccessInput{Resource: ResMatter, Action: ActionWrite, MatterID: matter, Walled: true}, Decision{Allow: true}},
		{"admin and staff off wall", principal(RoleStaff, RoleAdmin), AccessInput{Resource: ResFile, Action: ActionRead, MatterID: matter, Walled: true}, Decision{Allow: true}},
		{"attorney off wall", principal(RoleAttorney), AccessInput{Resource: ResMatter, Action: ActionRead, MatterID: matter, Walled: true}, Decision{Reason: ReasonMatterWall}},
		{"client off wall", principal(RoleClient), AccessInput{Resource: ResMatter, Action: ActionRead, MatterID: matter, Walled: true, ClientMatter: true, SharedWithClient: true}, Decision{Reason: ReasonMatterWall}},
		{"accountant off wall", principal(RoleAccountant), AccessInput{Resource: ResInvoice, Action: ActionRead, MatterID: matter, Walled: true}, Decision{Reason: ReasonMatterWall}},
		{"admin on wall", principal(RoleAdmin), AccessInput{Resource: ResMatter, Action: ActionRead, MatterID: matter, Walled: true, WallAllows: true}, Decision{Allow: true}},
		{"staff walled", principal(RoleStaff), AccessInput{Resource: ResFile, Action: ActionRead, MatterID: matter, Walled: true}, Decision{Reason: ReasonMatterWall}},
		{"attorney withdraw", principal(RoleAttorney), AccessInput{Resource: ResTrust, Action: ActionTrustWithdraw, MatterID: matter}, Decision{Allow: true}},
		{"staff withdraw", principal(RoleStaff), AccessInput{Resource: ResTrust, Action: ActionTrustWithdraw, MatterID: matter}, Decision{Reason: ReasonRole}},
		{"staff deposit", principal(RoleStaff), AccessInput{Resource: ResTrust, Action: ActionTrustDeposit, MatterID: matter}, Decision{Allow: true}},
		{"staff trust write", principal(RoleStaff), AccessInput{Resource: ResTrust, Action: ActionWrite, MatterID: matter}, Decision{Reason: ReasonRole}},
		{"staff conflict", principal(RoleStaff), AccessInput{Resource: ResConflictReason, Action: ActionConflictDecide}, Decision{Reason: ReasonRole}},
		{"staff reason redact", principal(RoleStaff), AccessInput{Resource: ResConflictReason, Action: ActionRead}, Decision{Allow: true, Redact: true, Reason: ReasonAttorneyOnly}},
		{"attorney reason", principal(RoleAttorney), AccessInput{Resource: ResConflictReason, Action: ActionRead}, Decision{Allow: true}},
		{"staff ssn redact", principal(RoleStaff), AccessInput{Resource: ResSensitiveContact, Action: ActionRead}, Decision{Allow: true, Redact: true, Reason: ReasonAttorneyOnly}},
		{"staff ssn write", principal(RoleStaff), AccessInput{Resource: ResSensitiveContact, Action: ActionWrite}, Decision{Reason: ReasonAttorneyOnly}},
		{"accountant read invoice", principal(RoleAccountant), AccessInput{Resource: ResInvoice, Action: ActionRead}, Decision{Allow: true}},
		{"accountant write invoice", principal(RoleAccountant), AccessInput{Resource: ResInvoice, Action: ActionWrite}, Decision{Reason: ReasonRole}},
		{"accountant note", principal(RoleAccountant), AccessInput{Resource: ResNote, Action: ActionRead}, Decision{Reason: ReasonRole}},
		{"accountant receipt", principal(RoleAccountant), AccessInput{Resource: ResFile, Action: ActionRead, FileClass: FileReceipt}, Decision{Allow: true}},
		{"accountant pdf", principal(RoleAccountant), AccessInput{Resource: ResFile, Action: ActionRead, FileClass: FileInvoicePDF}, Decision{Allow: true}},
		{"staff client sensitive", principal(RoleStaff, RoleClient), AccessInput{Resource: ResSensitiveContact, Action: ActionRead}, Decision{Allow: true, Redact: true, Reason: ReasonAttorneyOnly}},
		{"staff client conflict", principal(RoleStaff, RoleClient), AccessInput{Resource: ResConflictReason, Action: ActionRead}, Decision{Allow: true, Redact: true, Reason: ReasonAttorneyOnly}},
		{"staff client attorney file", principal(RoleStaff, RoleClient), AccessInput{Resource: ResFile, Action: ActionRead, MatterID: matter, AttorneyOnly: true}, Decision{Reason: ReasonAttorneyOnly}},
		{"staff attorney file", principal(RoleStaff), AccessInput{Resource: ResFile, Action: ActionRead, MatterID: matter, AttorneyOnly: true}, Decision{Reason: ReasonAttorneyOnly}},
		{"staff attorney file write", principal(RoleStaff), AccessInput{Resource: ResFile, Action: ActionWrite, MatterID: matter, AttorneyOnly: true}, Decision{Reason: ReasonAttorneyOnly}},
		{"accountant attorney receipt", principal(RoleAccountant), AccessInput{Resource: ResFile, Action: ActionRead, FileClass: FileReceipt, AttorneyOnly: true}, Decision{Reason: ReasonAttorneyOnly}},
		{"accountant attorney pdf", principal(RoleAccountant), AccessInput{Resource: ResFile, Action: ActionRead, FileClass: FileInvoicePDF, AttorneyOnly: true}, Decision{Reason: ReasonAttorneyOnly}},
		{"attorney attorney file", principal(RoleAttorney), AccessInput{Resource: ResFile, Action: ActionRead, MatterID: matter, AttorneyOnly: true}, Decision{Allow: true}},
		{"client attorney file", principal(RoleClient), AccessInput{Resource: ResFile, Action: ActionRead, MatterID: matter, ClientMatter: true, SharedWithClient: true, AttorneyOnly: true}, Decision{Reason: ReasonAttorneyOnly}},
		{"accountant file", principal(RoleAccountant), AccessInput{Resource: ResFile, Action: ActionRead, FileClass: FileGeneral}, Decision{Reason: ReasonRole}},
		{"accountant trust", principal(RoleAccountant), AccessInput{Resource: ResTrust, Action: ActionRead}, Decision{Allow: true}},
		{"accountant report", principal(RoleAccountant), AccessInput{Resource: ResBillingReport, Action: ActionRead}, Decision{Allow: true}},
		{"client wall", principal(RoleClient), AccessInput{Resource: ResFile, Action: ActionRead, MatterID: matter, Walled: true, ClientMatter: true, SharedWithClient: true}, Decision{Reason: ReasonMatterWall}},
		{"client shared", principal(RoleClient), AccessInput{Resource: ResFile, Action: ActionRead, MatterID: matter, ClientMatter: true, SharedWithClient: true}, Decision{Allow: true}},
		{"client hidden", principal(RoleClient), AccessInput{Resource: ResFile, Action: ActionRead, MatterID: matter, ClientMatter: true}, Decision{Reason: ReasonClientScope}},
		{"client other matter", principal(RoleClient), AccessInput{Resource: ResMatter, Action: ActionRead, MatterID: matter, SharedWithClient: true}, Decision{Reason: ReasonClientScope}},
		{"client write", principal(RoleClient), AccessInput{Resource: ResNote, Action: ActionWrite, MatterID: matter, ClientMatter: true, SharedWithClient: true}, Decision{Reason: ReasonRole}},
		{"client trust", principal(RoleClient), AccessInput{Resource: ResTrust, Action: ActionRead, MatterID: matter, ClientMatter: true}, Decision{Allow: true}},
		{"client trust deposit", principal(RoleClient), AccessInput{Resource: ResTrust, Action: ActionTrustDeposit, MatterID: matter, ClientMatter: true}, Decision{Reason: ReasonRole}},
		{"client trust write", principal(RoleClient), AccessInput{Resource: ResTrust, Action: ActionWrite, MatterID: matter, ClientMatter: true}, Decision{Reason: ReasonRole}},
		{"client trust other matter", principal(RoleClient), AccessInput{Resource: ResTrust, Action: ActionRead, MatterID: matter}, Decision{Reason: ReasonClientScope}},
		{"attorney settings write", principal(RoleAttorney), AccessInput{Resource: ResSettings, Action: ActionWrite}, Decision{Reason: ReasonRole}},
		{"staff approve", principal(RoleStaff), AccessInput{Resource: ResInvoice, Action: ActionApproveInvoice}, Decision{Reason: ReasonRole}},
		{"attorney approve", principal(RoleAttorney), AccessInput{Resource: ResInvoice, Action: ActionApproveInvoice}, Decision{Allow: true}},
		{"union write", principal(RoleAccountant, RoleAttorney), AccessInput{Resource: ResInvoice, Action: ActionWrite}, Decision{Allow: true}},
		{"system wall", SystemPrincipal(), AccessInput{Resource: ResMatter, Action: ActionRead, MatterID: matter, Walled: true}, Decision{Allow: true, Reason: ReasonSystem}},
		{"books reader invoice", Principal{ModuleID: "quickbooks", Source: SourceService, Roles: []Role{RoleAccountant}}, AccessInput{Resource: ResInvoice, Action: ActionRead}, Decision{Allow: true}},
		{"books reader walled", Principal{ModuleID: "quickbooks", Source: SourceService, Roles: []Role{RoleAccountant}}, AccessInput{Resource: ResInvoice, Action: ActionRead, MatterID: matter, Walled: true}, Decision{Reason: ReasonMatterWall}},
		{"books reader write", Principal{ModuleID: "quickbooks", Source: SourceService, Roles: []Role{RoleAccountant}}, AccessInput{Resource: ResInvoice, Action: ActionWrite}, Decision{Reason: ReasonRole}},
		{"service no roles", Principal{ModuleID: "quickbooks", Source: SourceService}, AccessInput{Resource: ResInvoice, Action: ActionRead}, Decision{Reason: ReasonUnauthenticated}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := Decide(tc.p, tc.in)
			if got != tc.want {
				t.Fatalf("got %+v want %+v", got, tc.want)
			}
		})
	}
}

type fakeWalls struct {
	view WallView
	err  error
}

func (f fakeWalls) View(context.Context, Principal, ID) (WallView, error) {
	return f.view, f.err
}

func TestAuthorize(t *testing.T) {
	p := Policy{}
	if _, err := p.Authorize(context.Background(), principal(RoleAdmin), ResourceRef{Resource: ResMatter, Action: ActionRead, MatterID: "m"}); !errors.Is(err, ErrWallReader) {
		t.Fatal(err)
	}
	p.Walls = fakeWalls{view: WallView{Walled: true, Allows: false}}
	d, err := p.Authorize(context.Background(), principal(RoleStaff), ResourceRef{Resource: ResMatter, Action: ActionRead, MatterID: "m"})
	if err != nil || d.Allow || d.Reason != ReasonMatterWall {
		t.Fatal(d, err)
	}
	p.Walls = fakeWalls{err: errors.New("db down")}
	if _, err := p.Authorize(context.Background(), principal(RoleAdmin), ResourceRef{Resource: ResMatter, Action: ActionRead, MatterID: "m"}); err == nil {
		t.Fatal("expected reader error")
	}
	d, err = p.Authorize(context.Background(), principal(RoleAdmin), ResourceRef{Resource: ResSettings, Action: ActionWrite})
	if err != nil || !d.Allow {
		t.Fatal(d, err)
	}
}

func TestServicePrincipalNeverCrossesWall(t *testing.T) {
	p := Principal{Source: SourceService, ModuleID: "synthetic", Roles: []Role{RoleStaff}}
	for _, resource := range []Resource{ResContact, ResMatter, ResNote, ResFile} {
		for _, action := range []Action{ActionRead, ActionWrite} {
			if d := Decide(p, AccessInput{Resource: resource, Action: action, MatterID: "matter", Walled: true}); d.Allow {
				t.Fatalf("service crossed wall: %s %s", resource, action)
			}
		}
	}
	if d := Decide(p, AccessInput{Resource: ResSensitiveContact, Action: ActionRead}); !d.Redact {
		t.Fatal("service bypassed attorney-only redaction")
	}
}

func TestEventAttributionKeepsDelegatedPerson(t *testing.T) {
	for _, tc := range []struct {
		source ActorSource
		user   ID
		roles  []Role
		kind   string
		actor  ID
	}{
		{SourceModule, "person", []Role{RoleStaff}, "staff", "person"},
		{SourceModule, "person", []Role{RoleClient}, "client", "person"},
		{SourceService, "", []Role{RoleStaff}, "module", "synthetic"},
		{SourceAPIToken, "person", []Role{RoleStaff}, "agent", "person"},
	} {
		p := Principal{Source: tc.source, UserID: tc.user, Roles: tc.roles, ModuleID: "synthetic"}
		if p.EventActor() != tc.actor || p.EventActorKind() != tc.kind {
			t.Fatalf("actor attribution: %+v: %s %s", tc, p.EventActor(), p.EventActorKind())
		}
	}
}

// wallsByMatter walls the matters it lists; a user on a matter's list passes it.
type wallsByMatter map[ID][]ID

func (w wallsByMatter) View(_ context.Context, p Principal, matter ID) (WallView, error) {
	users, walled := w[matter]
	view := WallView{Walled: walled}
	for _, u := range users {
		if u == p.UserID {
			view.Allows = true
		}
	}
	return view, nil
}

// contactWalls is wallsByMatter that also knows which matters a contact is on.
type contactWalls struct {
	wallsByMatter
	on map[ID][]ID
}

func (c contactWalls) RecordMatters(_ context.Context, id ID) ([]ID, error) { return c.on[id], nil }

// A stored answer (an Idempotency-Key replay) goes through the wall again before it is
// shown: someone walled out since the first request is kept from it, an admin passes,
// and an id that names no walled matter passes.
func TestReplayBlocked(t *testing.T) {
	walled := ID("018f1a00-7b3c-7d4e-8a11-333333333333")
	open := ID("018f1a00-7b3c-7d4e-8a11-444444444444")
	p := Policy{Walls: wallsByMatter{walled: {"user-on"}}}
	answer := []byte(`{"id":"018f1a00-7b3c-7d4e-8a11-555555555555","matter_id":"` + string(open) + `","link":"/matters/018F1A00-7B3C-7D4E-8A11-333333333333"}`)
	ctx := context.Background()
	cases := []struct {
		name string
		p    Principal
		want bool
	}{
		{"staff walled out", principal(RoleStaff), true},
		{"attorney walled out", principal(RoleAttorney), true},
		{"admin off the wall", principal(RoleAdmin), false},
		{"staff on the wall", Principal{UserID: "user-on", Roles: []Role{RoleStaff}, Source: SourceUI}, false},
		{"system", Principal{Source: SourceSystem}, false},
	}
	for _, tc := range cases {
		got, err := p.ReplayBlocked(ctx, tc.p, nil, answer)
		if err != nil || got != tc.want {
			t.Fatalf("%s: got %v, %v; want %v", tc.name, got, err, tc.want)
		}
	}
	if got, err := p.ReplayBlocked(ctx, principal(RoleStaff), []byte(`{"matter_id":"`+string(open)+`"}`)); err != nil || got {
		t.Fatalf("open matter: %v %v", got, err)
	}
	if got, err := p.ReplayBlocked(ctx, principal(RoleStaff), []byte("/api/v1/matters/"+string(walled)+"/notes"), nil); err != nil || !got {
		t.Fatalf("walled matter in the path: %v %v", got, err)
	}
	if _, err := (Policy{}).ReplayBlocked(ctx, principal(RoleStaff), answer); !errors.Is(err, ErrWallReader) {
		t.Fatalf("no reader: %v", err)
	}
	if got, err := (Policy{}).ReplayBlocked(ctx, principal(RoleAdmin), answer); err != nil || got {
		t.Fatalf("admin needs no reader: %v %v", got, err)
	}

	// A contact sits on its matters: its answer is kept back from someone who can read
	// none of them, and shown to someone who can read one, or to an admin.
	contact := ID("018f1a00-7b3c-7d4e-8a11-666666666666")
	saved := []byte(`{"id":"` + string(contact) + `","full_name":"Synthetic Contact"}`)
	only := Policy{Walls: contactWalls{wallsByMatter{walled: {"user-on"}}, map[ID][]ID{contact: {walled}}}}
	both := Policy{Walls: contactWalls{wallsByMatter{walled: {"user-on"}}, map[ID][]ID{contact: {walled, open}}}}
	for _, tc := range []struct {
		name string
		p    Policy
		pr   Principal
		want bool
	}{
		{"staff off the contact's only matter", only, principal(RoleStaff), true},
		{"admin off the contact's only matter", only, principal(RoleAdmin), false},
		{"staff on the contact's matter", only, Principal{UserID: "user-on", Roles: []Role{RoleStaff}, Source: SourceUI}, false},
		{"staff with one open matter", both, principal(RoleStaff), false},
	} {
		if got, err := tc.p.ReplayBlocked(ctx, tc.pr, nil, saved); err != nil || got != tc.want {
			t.Fatalf("%s: got %v, %v; want %v", tc.name, got, err, tc.want)
		}
	}

	// Only typed references count. A walled matter's id typed into a note on an open
	// matter is free text; a receipt kept as a JSON string still names its matter.
	note := []byte(`{"id":"018f1a00-7b3c-7d4e-8a11-777777777777","matter_id":"` + string(open) + `","body":"see ` + string(walled) + ` and /matters/` + string(walled) + `"}`)
	if got, err := p.ReplayBlocked(ctx, principal(RoleStaff), nil, note); err != nil || got {
		t.Fatalf("id inside a note: %v %v", got, err)
	}
	if got, err := (Policy{}).ReplayBlocked(ctx, principal(RoleStaff), []byte(`{"notes":"`+string(walled)+`"}`)); err != nil || got {
		t.Fatalf("free text needs no reader: %v %v", got, err)
	}
	receipt := []byte(`{"status":"paid","data":"{\"payment_id\":\"018f1a00-7b3c-7d4e-8a11-888888888888\",\"matter_id\":\"` + string(walled) + `\"}"}`)
	if got, err := p.ReplayBlocked(ctx, principal(RoleStaff), nil, receipt); err != nil || !got {
		t.Fatalf("receipt kept as text: %v %v", got, err)
	}
	listed := []byte(`{"matter_ids":["` + string(open) + `","` + string(walled) + `"]}`)
	if got, err := p.ReplayBlocked(ctx, principal(RoleStaff), listed); err != nil || !got {
		t.Fatalf("id list: %v %v", got, err)
	}
}
