package modules

import "testing"

func TestStartupOfDistinguishesApprovalAndBringUp(t *testing.T) {
	cases := []struct {
		row  modRow
		want string
	}{
		{modRow{Status: StatusAwaiting}, StartupPending},
		{modRow{Status: StatusInstalled, Enabled: true, StartupState: StartupStarting}, StartupStarting},
		{modRow{Status: StatusInstalled, Enabled: true, StartupState: StartupRunning}, StartupRunning},
		{modRow{Status: StatusInstalled, Enabled: true, StartupState: StartupFailed, StartupError: "phone didn't start"}, StartupFailed},
		{modRow{Status: StatusInstalled, Enabled: true, StartupError: "container exited"}, StartupFailed},
		{modRow{Status: StatusInstalled, Enabled: true, LastError: "help: covers refused"}, StartupRunning},
		{modRow{Status: StatusInstalled, Enabled: true}, StartupRunning},
		{modRow{Status: StatusDisabled, Enabled: false}, StartupInstalled},
		{modRow{Status: StatusUninstalling, Enabled: false}, StartupInstalled},
		{modRow{Status: StatusRemoved, Enabled: false}, StartupInstalled},
	}
	for _, tc := range cases {
		if got := startupOf(tc.row); got != tc.want {
			t.Fatalf("%+v: startup %q, want %q", tc.row, got, tc.want)
		}
	}
}

func TestHealthRunningAndFailed(t *testing.T) {
	if !healthRunning(ModuleHealth{State: "running"}) || !healthRunning(ModuleHealth{State: "healthy"}) {
		t.Fatal("running and healthy must count as running")
	}
	for _, state := range []string{"missing", "exited", "dead", "unhealthy", "failed"} {
		if !healthFailed(ModuleHealth{State: state}) {
			t.Fatalf("%s must count as failed", state)
		}
	}
	if healthFailed(ModuleHealth{State: "starting"}) || healthRunning(ModuleHealth{State: "starting"}) {
		t.Fatal("starting is neither running nor failed")
	}
}

func TestStartFailureRecognizesContainerErrors(t *testing.T) {
	if !startFailure("phone didn't start: no container") || !startFailure("container: portal image pull failed") {
		t.Fatal("start failures must be recognized")
	}
	if startFailure("help: validation: covers: a module page covers only the module's own widgets, tabs and screens") {
		t.Fatal("a help bring-up error is not a container start failure")
	}
}
