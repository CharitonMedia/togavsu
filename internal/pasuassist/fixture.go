package pasuassist

import "github.com/CharitonMedia/togavsu/internal/domain"

// DraftThenSchedule is the reusable two-stage plan D06 can accept and run:
// a draft, then a scheduling proposal that depends on that draft. Creation
// stays in this package so later recovery work can start from a known plan.
func DraftThenSchedule(objective string) ProposeInput {
	return ProposeInput{
		Objective: objective,
		Title:     "Draft then schedule",
		Stages: []StageDraft{
			{
				Kind:         Draft,
				Title:        "Draft",
				Instructions: "Draft the requested office work from the supplied description.",
				OutputName:   "assistant-draft.md",
			},
			{
				Kind:         SchedulingProposal,
				Title:        "Schedule",
				Instructions: "Propose the follow-up schedule after the draft.",
				OutputName:   "assistant-schedule.md",
				DependsOn:    []int{domain.PasuTaskInitialVersion},
			},
		},
	}
}
