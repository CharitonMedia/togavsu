package core

import (
	"strings"
	"testing"
)

// The owner's ruling of January 1, 2027: Togavsu vouches for no Anthropic product.
func TestNoAnthropicProductIsVouchedFor(t *testing.T) {
	rows := 0
	for _, g := range aiPrivacy() {
		for _, r := range g.Rows {
			if !strings.Contains(r.Name, "Claude") && !strings.Contains(r.Policy, "claude.com") && !strings.Contains(r.Policy, "anthropic.com") {
				continue
			}
			rows++
			if g.Fits {
				t.Errorf("%q is listed as meeting the checks", r.Name)
			}
			if !strings.HasPrefix(r.Training, "They say") || !strings.HasPrefix(r.Kept, "They say") || r.Policy == "" {
				t.Errorf("%q isn't worded as their own statement: %+v", r.Name, r)
			}
		}
	}
	if rows != 2 {
		t.Errorf("%d Claude rows, want one for each kind of plan", rows)
	}
}
