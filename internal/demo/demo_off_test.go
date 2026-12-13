//go:build !demo

package demo

import "testing"

func TestNormalBuildDisabled(t *testing.T) {
	if Enabled || LockedSetting("security.password_optional") {
		t.Fatal("normal build has demo policy")
	}
}
