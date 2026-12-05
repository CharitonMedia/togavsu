package practice

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

func TestModuleWritesCoreMatterIntakeFields(t *testing.T) {
	svc, store := newSvc(t)
	ctx := context.Background()
	staff := person(tid(3), domain.RoleStaff)
	putUser(t, store, staff, "Synthetic Staff")
	area := makeArea(t, svc, person(tid(1), domain.RoleAdmin), "Synthetic area")
	module := staff
	module.Source = domain.SourceModule
	module.ModuleID = "synthetic-intake"
	var w matterWrite
	if err := json.Unmarshal([]byte(`{"name":"Synthetic intake","intake_dob":"1980-01-02","opposing_party":"Opponent","situation_brief":"Situation","intake_flags":["flag"]}`), &w); err != nil {
		t.Fatal(err)
	}
	in := w.input()
	in.PracticeAreaID = area
	m, err := svc.CreateMatter(ctx, module, in)
	if err != nil {
		t.Fatal(err)
	}
	if m.IntakeDOB == nil || *m.IntakeDOB != "1980-01-02" || m.OpposingParty == nil || *m.OpposingParty != "Opponent" || m.SituationBrief == nil || *m.SituationBrief != "Situation" || !reflect.DeepEqual(m.IntakeFlags, []string{"flag"}) || len(store.Values(m.ID)) != 0 {
		t.Fatalf("core intake: %+v", m)
	}
	var patch matterWrite
	if err := json.Unmarshal([]byte(`{"opposing_party":null,"intake_flags":[]}`), &patch); err != nil {
		t.Fatal(err)
	}
	m, err = svc.PatchMatter(ctx, module, m.ID, patch.patch())
	if err != nil || m.OpposingParty != nil || m.IntakeDOB == nil || m.SituationBrief == nil || len(m.IntakeFlags) != 0 {
		t.Fatalf("nullable patch: %+v %v", m, err)
	}
	m, err = svc.PatchMatter(ctx, module, m.ID, MatterPatch{})
	if err != nil || m.IntakeDOB == nil || *m.IntakeDOB != "1980-01-02" {
		t.Fatalf("omitted intake changed: %+v %v", m, err)
	}
}
