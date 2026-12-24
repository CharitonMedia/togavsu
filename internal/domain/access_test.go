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
		{"admin matter", principal(RoleAdmin), AccessInput{Resource: ResMatter, Action: ActionWrite, MatterID: matter}, Decision{Allow: true}},
		{"attorney matter", principal(RoleAttorney), AccessInput{Resource: ResMatter, Action: ActionRead, MatterID: matter}, Decision{Allow: true}},
		{"staff matter file", principal(RoleStaff), AccessInput{Resource: ResFile, Action: ActionRead, MatterID: matter}, Decision{Allow: true}},
		{"staff matter write", principal(RoleStaff), AccessInput{Resource: ResMatter, Action: ActionWrite, MatterID: matter}, Decision{Allow: true}},
		{"attorney withdraw", principal(RoleAttorney), AccessInput{Resource: ResTrust, Action: ActionTrustWithdraw, MatterID: matter}, Decision{Allow: true}},
		{"staff withdraw", principal(RoleStaff), AccessInput{Resource: ResTrust, Action: ActionTrustWithdraw, MatterID: matter}, Decision{Allow: true}},
		{"staff deposit", principal(RoleStaff), AccessInput{Resource: ResTrust, Action: ActionTrustDeposit, MatterID: matter}, Decision{Allow: true}},
		{"staff trust write", principal(RoleStaff), AccessInput{Resource: ResTrust, Action: ActionWrite, MatterID: matter}, Decision{Allow: true}},
		{"staff conflict", principal(RoleStaff), AccessInput{Resource: ResConflictReason, Action: ActionConflictDecide}, Decision{Allow: true}},
		{"staff reason", principal(RoleStaff), AccessInput{Resource: ResConflictReason, Action: ActionRead}, Decision{Allow: true}},
		{"attorney reason", principal(RoleAttorney), AccessInput{Resource: ResConflictReason, Action: ActionRead}, Decision{Allow: true}},
		{"staff ssn", principal(RoleStaff), AccessInput{Resource: ResSensitiveContact, Action: ActionRead}, Decision{Allow: true}},
		{"staff ssn write", principal(RoleStaff), AccessInput{Resource: ResSensitiveContact, Action: ActionWrite}, Decision{Allow: true}},
		{"accountant read invoice", principal(RoleAccountant), AccessInput{Resource: ResInvoice, Action: ActionRead}, Decision{Allow: true}},
		{"accountant write invoice", principal(RoleAccountant), AccessInput{Resource: ResInvoice, Action: ActionWrite}, Decision{Reason: ReasonRole}},
		{"accountant note", principal(RoleAccountant), AccessInput{Resource: ResNote, Action: ActionRead}, Decision{Reason: ReasonRole}},
		{"accountant receipt", principal(RoleAccountant), AccessInput{Resource: ResFile, Action: ActionRead, FileClass: FileReceipt}, Decision{Allow: true}},
		{"accountant pdf", principal(RoleAccountant), AccessInput{Resource: ResFile, Action: ActionRead, FileClass: FileInvoicePDF}, Decision{Allow: true}},
		{"staff client sensitive", principal(RoleStaff, RoleClient), AccessInput{Resource: ResSensitiveContact, Action: ActionRead}, Decision{Allow: true}},
		{"staff client conflict", principal(RoleStaff, RoleClient), AccessInput{Resource: ResConflictReason, Action: ActionRead}, Decision{Allow: true}},
		{"staff client attorney file", principal(RoleStaff, RoleClient), AccessInput{Resource: ResFile, Action: ActionRead, MatterID: matter, AttorneyOnly: true}, Decision{Allow: true}},
		{"staff attorney file", principal(RoleStaff), AccessInput{Resource: ResFile, Action: ActionRead, MatterID: matter, AttorneyOnly: true}, Decision{Allow: true}},
		{"staff attorney file write", principal(RoleStaff), AccessInput{Resource: ResFile, Action: ActionWrite, MatterID: matter, AttorneyOnly: true}, Decision{Allow: true}},
		{"staff settings write", principal(RoleStaff), AccessInput{Resource: ResSettings, Action: ActionWrite}, Decision{Reason: ReasonRole}},
		{"staff user write", principal(RoleStaff), AccessInput{Resource: ResUser, Action: ActionWrite}, Decision{Reason: ReasonRole}},
		{"module staff ssn redact", Principal{Source: SourceService, ModuleID: "m", Roles: []Role{RoleStaff}}, AccessInput{Resource: ResSensitiveContact, Action: ActionRead}, Decision{Allow: true, Redact: true, Reason: ReasonAttorneyOnly}},
		{"module staff withdraw", Principal{Source: SourceService, ModuleID: "m", Roles: []Role{RoleStaff}}, AccessInput{Resource: ResTrust, Action: ActionTrustWithdraw, MatterID: matter}, Decision{Reason: ReasonRole}},
		{"module staff attorney file", Principal{Source: SourceService, ModuleID: "m", Roles: []Role{RoleStaff}}, AccessInput{Resource: ResFile, Action: ActionRead, MatterID: matter, AttorneyOnly: true}, Decision{Reason: ReasonAttorneyOnly}},
		{"accountant ssn", principal(RoleAccountant), AccessInput{Resource: ResSensitiveContact, Action: ActionRead}, Decision{Reason: ReasonRole}},
		{"accountant attorney receipt", principal(RoleAccountant), AccessInput{Resource: ResFile, Action: ActionRead, FileClass: FileReceipt, AttorneyOnly: true}, Decision{Reason: ReasonAttorneyOnly}},
		{"accountant attorney pdf", principal(RoleAccountant), AccessInput{Resource: ResFile, Action: ActionRead, FileClass: FileInvoicePDF, AttorneyOnly: true}, Decision{Reason: ReasonAttorneyOnly}},
		{"attorney attorney file", principal(RoleAttorney), AccessInput{Resource: ResFile, Action: ActionRead, MatterID: matter, AttorneyOnly: true}, Decision{Allow: true}},
		{"client shared attorney file", principal(RoleClient), AccessInput{Resource: ResFile, Action: ActionRead, MatterID: matter, ClientMatter: true, SharedWithClient: true, AttorneyOnly: true}, Decision{Allow: true}},
		{"client unshared attorney file", principal(RoleClient), AccessInput{Resource: ResFile, Action: ActionRead, MatterID: matter, ClientMatter: true, AttorneyOnly: true}, Decision{Reason: ReasonClientScope}},
		{"client attorney file elsewhere", principal(RoleClient), AccessInput{Resource: ResFile, Action: ActionRead, MatterID: matter, SharedWithClient: true, AttorneyOnly: true}, Decision{Reason: ReasonClientScope}},
		{"client attorney file write", principal(RoleClient), AccessInput{Resource: ResFile, Action: ActionWrite, MatterID: matter, ClientMatter: true, SharedWithClient: true, AttorneyOnly: true}, Decision{Reason: ReasonRole}},
		{"accountant shared attorney receipt", principal(RoleAccountant), AccessInput{Resource: ResFile, Action: ActionRead, FileClass: FileReceipt, SharedWithClient: true, AttorneyOnly: true}, Decision{Reason: ReasonAttorneyOnly}},
		{"client accountant attorney receipt elsewhere", principal(RoleClient, RoleAccountant), AccessInput{Resource: ResFile, Action: ActionRead, FileClass: FileReceipt, SharedWithClient: true, AttorneyOnly: true}, Decision{Reason: ReasonAttorneyOnly}},
		{"module shared attorney file", Principal{Source: SourceService, ModuleID: "m", Roles: []Role{RoleStaff}}, AccessInput{Resource: ResFile, Action: ActionRead, MatterID: matter, ClientMatter: true, SharedWithClient: true, AttorneyOnly: true}, Decision{Reason: ReasonAttorneyOnly}},
		{"accountant file", principal(RoleAccountant), AccessInput{Resource: ResFile, Action: ActionRead, FileClass: FileGeneral}, Decision{Reason: ReasonRole}},
		{"accountant trust", principal(RoleAccountant), AccessInput{Resource: ResTrust, Action: ActionRead}, Decision{Allow: true}},
		{"accountant report", principal(RoleAccountant), AccessInput{Resource: ResBillingReport, Action: ActionRead}, Decision{Allow: true}},
		{"client shared", principal(RoleClient), AccessInput{Resource: ResFile, Action: ActionRead, MatterID: matter, ClientMatter: true, SharedWithClient: true}, Decision{Allow: true}},
		{"client hidden", principal(RoleClient), AccessInput{Resource: ResFile, Action: ActionRead, MatterID: matter, ClientMatter: true}, Decision{Reason: ReasonClientScope}},
		{"client other matter", principal(RoleClient), AccessInput{Resource: ResMatter, Action: ActionRead, MatterID: matter, SharedWithClient: true}, Decision{Reason: ReasonClientScope}},
		{"client write", principal(RoleClient), AccessInput{Resource: ResNote, Action: ActionWrite, MatterID: matter, ClientMatter: true, SharedWithClient: true}, Decision{Reason: ReasonRole}},
		{"client trust", principal(RoleClient), AccessInput{Resource: ResTrust, Action: ActionRead, MatterID: matter, ClientMatter: true}, Decision{Allow: true}},
		{"client trust deposit", principal(RoleClient), AccessInput{Resource: ResTrust, Action: ActionTrustDeposit, MatterID: matter, ClientMatter: true}, Decision{Reason: ReasonRole}},
		{"client trust write", principal(RoleClient), AccessInput{Resource: ResTrust, Action: ActionWrite, MatterID: matter, ClientMatter: true}, Decision{Reason: ReasonRole}},
		{"client trust other matter", principal(RoleClient), AccessInput{Resource: ResTrust, Action: ActionRead, MatterID: matter}, Decision{Reason: ReasonClientScope}},
		{"attorney settings write", principal(RoleAttorney), AccessInput{Resource: ResSettings, Action: ActionWrite}, Decision{Reason: ReasonRole}},
		{"staff approve", principal(RoleStaff), AccessInput{Resource: ResInvoice, Action: ActionApproveInvoice}, Decision{Allow: true}},
		{"attorney approve", principal(RoleAttorney), AccessInput{Resource: ResInvoice, Action: ActionApproveInvoice}, Decision{Allow: true}},
		{"union write", principal(RoleAccountant, RoleAttorney), AccessInput{Resource: ResInvoice, Action: ActionWrite}, Decision{Allow: true}},
		{"system matter", SystemPrincipal(), AccessInput{Resource: ResMatter, Action: ActionRead, MatterID: matter}, Decision{Allow: true, Reason: ReasonSystem}},
		{"books reader invoice", Principal{ModuleID: "quickbooks", Source: SourceService, Roles: []Role{RoleAccountant}}, AccessInput{Resource: ResInvoice, Action: ActionRead}, Decision{Allow: true}},
		{"books reader matter invoice", Principal{ModuleID: "quickbooks", Source: SourceService, Roles: []Role{RoleAccountant}}, AccessInput{Resource: ResInvoice, Action: ActionRead, MatterID: matter}, Decision{Allow: true}},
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

type fakeMatters struct {
	view MatterView
	err  error
}

func (f fakeMatters) View(context.Context, Principal, ID) (MatterView, error) {
	return f.view, f.err
}

func TestAuthorize(t *testing.T) {
	p := Policy{}
	if _, err := p.Authorize(context.Background(), principal(RoleAdmin), ResourceRef{Resource: ResMatter, Action: ActionRead, MatterID: "m"}); !errors.Is(err, ErrMatterReader) {
		t.Fatal(err)
	}
	p.Matters = fakeMatters{}
	d, err := p.Authorize(context.Background(), principal(RoleStaff), ResourceRef{Resource: ResMatter, Action: ActionRead, MatterID: "m"})
	if err != nil || !d.Allow {
		t.Fatal(d, err)
	}
	d, err = p.Authorize(context.Background(), principal(RoleClient), ResourceRef{Resource: ResFile, Action: ActionRead, MatterID: "m", SharedWithClient: true})
	if err != nil || d.Allow || d.Reason != ReasonClientScope {
		t.Fatal(d, err)
	}
	p.Matters = fakeMatters{view: MatterView{ClientMatter: true}}
	d, err = p.Authorize(context.Background(), principal(RoleClient), ResourceRef{Resource: ResFile, Action: ActionRead, MatterID: "m", SharedWithClient: true})
	if err != nil || !d.Allow {
		t.Fatal(d, err)
	}
	p.Matters = fakeMatters{err: errors.New("db down")}
	if _, err := p.Authorize(context.Background(), principal(RoleAdmin), ResourceRef{Resource: ResMatter, Action: ActionRead, MatterID: "m"}); err == nil {
		t.Fatal("expected reader error")
	}
	d, err = p.Authorize(context.Background(), principal(RoleAdmin), ResourceRef{Resource: ResSettings, Action: ActionWrite})
	if err != nil || !d.Allow {
		t.Fatal(d, err)
	}
}

func TestServicePrincipalKeepsRedaction(t *testing.T) {
	p := Principal{Source: SourceService, ModuleID: "synthetic", Roles: []Role{RoleStaff}}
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
