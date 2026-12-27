package pasuassist

import (
	"encoding/json"
	"os"
	"slices"
	"testing"
)

func TestDerivedKindsOrdinaryObjectives(t *testing.T) {
	list := derivedKinds("List three items for an inventory test", false)
	if !slices.Equal(list, []StageKind{Draft}) {
		t.Fatalf("inventory list objective: %v", list)
	}
	draft := derivedKinds("Draft three synthetic inventory review steps using only the supplied description.", false)
	if !slices.Equal(draft, []StageKind{Draft}) {
		t.Fatalf("draft inventory objective: %v", draft)
	}
	again := derivedKinds("List three items for an inventory test", false)
	if !slices.Equal(list, again) {
		t.Fatalf("same objective produced different kinds: %v then %v", list, again)
	}
}

func TestDerivedKindsKeepsKeywordStages(t *testing.T) {
	got := derivedKinds("Summarize the filing record and draft the hearing notice.", false)
	want := []StageKind{DocumentSummary, Draft}
	if !slices.Equal(got, want) {
		t.Fatalf("keyword stages: got %v want %v", got, want)
	}
	sched := derivedKinds("Propose a hearing calendar for the April deadline.", false)
	if !slices.Equal(sched, []StageKind{SchedulingProposal}) {
		t.Fatalf("scheduling objective: %v", sched)
	}
}

func TestDerivedKindsVagueObjectiveStaysEmpty(t *testing.T) {
	for _, objective := range []string{
		"hello",
		"hello there",
		"hi there",
		"good morning",
		"thanks",
		"hey assistant",
		"Hello there!",
		"  thanks  ",
		"Hello, how are you?",
		"Hi, how are you doing?",
		"What's up?",
		"Whats up",
		"How's it going?",
		"How are you?",
		"Good morning, how are you?",
		"Just saying hi",
		"Testing",
		"Test",
		"Ping",
		"Hey there, can you hear me?",
		"Thanks so much",
		"Nice to meet you",
		"Good to see you",
		"Hi, nice to meet you!",
		"Good morning, good to see you",
		"Pleased to meet you",
		"Great to see you",
		"How is your day?",
		"Hello team",
	} {
		if got := derivedKinds(objective, false); len(got) != 0 {
			t.Fatalf("vague objective %q derived stages: %v", objective, got)
		}
	}
}

func TestDerivedKindsKeepsOrdinaryOfficeRequests(t *testing.T) {
	for _, objective := range []string{
		"Prepare a summary of the intake checklist",
		"Outline next steps for the client call",
		"Compare two fee agreements",
	} {
		if got := derivedKinds(objective, false); len(got) == 0 {
			t.Fatalf("office objective %q derived no stages", objective)
		}
	}
	for _, objective := range []string{
		"Do payroll",
		"Run payroll",
		"Check billing",
		"Review intake",
		"List three items for an inventory test",
		"Draft three synthetic inventory review steps using only the supplied description.",
		"Email team",
	} {
		if got := derivedKinds(objective, false); !slices.Equal(got, []StageKind{Draft}) {
			t.Fatalf("office objective %q: got %v want draft", objective, got)
		}
	}
}

func TestDerivedKindsKeepsActionableObjectivesAfterGreetingWords(t *testing.T) {
	got := derivedKinds("hello, list three items for an inventory test", false)
	if !slices.Equal(got, []StageKind{Draft}) {
		t.Fatalf("actionable objective after a greeting: %v", got)
	}
}

func TestDerivedKindsPinnedInputAddsSummary(t *testing.T) {
	got := derivedKinds("List three items for an inventory test", true)
	want := []StageKind{DocumentSummary, Draft}
	if !slices.Equal(got, want) {
		t.Fatalf("pinned ordinary objective: got %v want %v", got, want)
	}
}

func TestDraftThenScheduleFixture(t *testing.T) {
	in := DraftThenSchedule("Review the synthetic inventory and propose the follow-up meeting.")
	if in.Objective == "" || len(in.Stages) != 2 {
		t.Fatalf("fixture: %+v", in)
	}
	if in.Stages[0].Kind != Draft || in.Stages[1].Kind != SchedulingProposal {
		t.Fatalf("fixture kinds: %+v", in.Stages)
	}
	if !slices.Equal(in.Stages[1].DependsOn, []int{1}) {
		t.Fatalf("fixture dependency: %v", in.Stages[1].DependsOn)
	}
}

func TestDraftThenScheduleJSONFixture(t *testing.T) {
	raw, err := os.ReadFile("testdata/draft-then-schedule.json")
	if err != nil {
		t.Fatal(err)
	}
	var in ProposeInput
	if err := json.Unmarshal(raw, &in); err != nil {
		t.Fatal(err)
	}
	want := DraftThenSchedule(in.Objective)
	if in.Title != want.Title || len(in.Stages) != len(want.Stages) {
		t.Fatalf("json fixture: %+v", in)
	}
	for i := range want.Stages {
		got, expect := in.Stages[i], want.Stages[i]
		if got.Kind != expect.Kind || got.Title != expect.Title || got.Instructions != expect.Instructions ||
			got.OutputName != expect.OutputName || !slices.Equal(got.DependsOn, expect.DependsOn) {
			t.Fatalf("json stage %d: got %+v want %+v", i+1, got, expect)
		}
	}
}
