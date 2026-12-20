package portablematters

import (
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/portabledocuments"
)

// The practice area is the one configured with exactly the source label, with
// surrounding whitespace removed. Nothing else matches.
func TestPracticeAreaMatchesExactNameOnly(t *testing.T) {
	areas := map[string][]domain.PracticeArea{
		"Synthetic Probate": {{Meta: domain.Meta{ID: "area-1"}, Name: "Synthetic Probate", Active: true}},
		"Synthetic Twin":    {{Meta: domain.Meta{ID: "area-2"}, Name: "Synthetic Twin", Active: true}, {Meta: domain.Meta{ID: "area-3"}, Name: "Synthetic Twin", Active: true}},
		"Synthetic Closed":  {{Meta: domain.Meta{ID: "area-4"}, Name: "Synthetic Closed"}},
	}
	for _, tc := range []struct {
		label  string
		id     domain.ID
		reason string
	}{
		{label: "Synthetic Probate", id: "area-1"},
		{label: "  Synthetic Probate ", id: "area-1"},
		{label: "synthetic probate", reason: PracticeAreaUnmapped},
		{label: "Synthetic  Probate", reason: PracticeAreaUnmapped},
		{label: "Probate", reason: PracticeAreaUnmapped},
		{label: "Synthetic Twin", reason: PracticeAreaAmbiguous},
		{label: "Synthetic Closed", reason: PracticeAreaInactive},
		{label: " ", reason: PracticeAreaUnavailable},
		{label: "", reason: PracticeAreaUnavailable},
	} {
		id, reason := practiceArea(areas, portabledocuments.StagedMatter{SourceID: "matters:1", Title: "T", PracticeArea: tc.label})
		if id != tc.id || reason != tc.reason {
			t.Fatalf("%q: got %q %q, want %q %q", tc.label, id, reason, tc.id, tc.reason)
		}
	}
}
