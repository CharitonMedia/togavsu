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
	for _, state := range []string{"missing", "exited", "dead", "unhealthy", "failed", "created", "paused", "removing"} {
		if !healthFailed(ModuleHealth{State: state}) {
			t.Fatalf("%s must count as failed", state)
		}
	}
	if healthStarting(ModuleHealth{State: "created"}) {
		t.Fatal("created must not count as starting")
	}
	if healthFailed(ModuleHealth{State: "starting"}) || healthRunning(ModuleHealth{State: "starting"}) {
		t.Fatal("starting is neither running nor failed")
	}
}

func TestStartupFailureDependsOnFieldNotMessage(t *testing.T) {
	h := ModuleHealth{State: "running"}
	for _, message := range []string{
		"phone didn't start: no container",
		"container: portal image pull failed",
		"help: validation: covers: a module page covers only the module's own widgets, tabs and screens",
		"unknown runtime error",
	} {
		r := modRow{Status: StatusInstalled, Enabled: true, Version: "1.1.0", LastError: message}
		if startupOf(r) != StartupRunning || !versionMatches(h, r) || combinedLastError(r) != message {
			t.Fatalf("last_error changed startup or lost the alert: %+v", r)
		}
		r.LastError, r.StartupError = "widgets: invalid source", message
		if startupOf(r) != StartupFailed || versionMatches(h, r) || combinedLastError(r) != r.LastError+"; "+message {
			t.Fatalf("startup_error did not keep the failure separate: %+v", r)
		}
	}
}
