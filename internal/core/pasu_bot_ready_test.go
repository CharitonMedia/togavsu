package core

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// TestPasuReadyBots holds that every ready-made bot can be saved as it stands.
func TestPasuReadyBots(t *testing.T) {
	seen := map[string]bool{}
	for _, b := range pasuReadyBots {
		if b.Key == "" || seen[b.Key] || seen[b.Name] {
			t.Errorf("%q isn't one of a kind", b.Name)
		}
		seen[b.Key], seen[b.Name] = true, true
		if !slices.Contains(pasuBotShapes, b.Shape) || !slices.Contains(pasuBotColors, b.Color) {
			t.Errorf("%s has no such face: %s, %s", b.Name, b.Shape, b.Color)
		}
		if n := len([]rune(b.Instructions)); n == 0 || n > domain.PasuBotInstructionsMaxChars || len(b.Role) > domain.PasuBotRoleMaxChars {
			t.Errorf("%s says too much or nothing", b.Name)
		}
		if b.job == nil {
			continue
		}
		var job pasuScheduleSet
		if err := json.Unmarshal([]byte(b.Job()), &job); err != nil || job != *b.job {
			t.Errorf("%s: the page gets %s, %v", b.Name, b.Job(), err)
		}
		if _, err := job.next(time.Now()); err != nil || job.SeesDays == 0 || job.Input == "" {
			t.Errorf("%s has a job that can't be set up: %+v, %v", b.Name, job, err)
		}
	}
}
