//go:build demo

package main

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/core"
	"github.com/CharitonMedia/togavsu/internal/identity"
)

type fakeTestInstall struct {
	err    error
	closed bool
	input  identity.TestInstallInput
}

func (a *fakeTestInstall) SetupTestInstall(_ context.Context, in identity.TestInstallInput) error {
	a.input = in
	return a.err
}
func (a *fakeTestInstall) LoadSampleFirm(context.Context) (core.SampleSummary, error) {
	return core.SampleSummary{Users: 8, Clients: 8, Matters: 10, AttorneyEmails: []string{"avery.quill@example.test"}, StaffEmails: []string{"casey.paper@example.test"}}, a.err
}
func (a *fakeTestInstall) Close() error { a.closed = true; return nil }
func setupArgs() []string {
	return []string{"--firm-name", "Fictional Firm", "--time-zone", "America/Chicago", "--admin-name", "Fictional Admin", "--admin-email", "admin@example.test"}
}
func TestTestInstallCommandArguments(t *testing.T) {
	for _, tc := range []struct {
		command string
		args    []string
	}{
		{"setup-test-install", nil}, {"setup-test-install", []string{"--firm-name", "Fictional"}},
		{"setup-test-install", append(setupArgs(), "extra")},
		{"setup-test-install", append(setupArgs(), "--time-zone", "Mars/Olympus")},
		{"setup-test-install", append(setupArgs(), "--password", "invented")},
		{"load-sample-firm", []string{"extra"}}, {"load-sample-firm", []string{"--force"}},
	} {
		t.Run(tc.command+strings.Join(tc.args, " "), func(t *testing.T) {
			var out, errout bytes.Buffer
			opened := false
			status := testInstallCommand(context.Background(), tc.command, tc.args, &out, &errout, func(context.Context) (testInstallApp, error) {
				opened = true
				return nil, errors.New("should not open")
			})
			if status != 2 || opened || errout.Len() == 0 || out.Len() != 0 {
				t.Fatal(status, opened, out.String(), errout.String())
			}
		})
	}
}
func TestTestInstallCommandOutcomes(t *testing.T) {
	for _, command := range []string{"setup-test-install", "load-sample-firm"} {
		for _, message := range []string{"", "firm is already set up", "load-sample-firm requires a test install", "sample firm already loaded"} {
			t.Run(command+message, func(t *testing.T) {
				a := &fakeTestInstall{}
				if message != "" {
					a.err = errors.New(message)
				}
				var out, errout bytes.Buffer
				args := []string{}
				if command == "setup-test-install" {
					args = setupArgs()
				}
				status := testInstallCommand(context.Background(), command, args, &out, &errout, func(context.Context) (testInstallApp, error) { return a, nil })
				if !a.closed {
					t.Fatal("not closed")
				}
				if message != "" {
					if status != 1 || errout.String() != message+"\n" || out.Len() != 0 {
						t.Fatal(status, out.String(), errout.String())
					}
					return
				}
				if status != 0 || errout.Len() != 0 {
					t.Fatal(status, errout.String())
				}
				if command == "setup-test-install" {
					if !strings.Contains(out.String(), "Fictional Firm") || !strings.Contains(out.String(), "admin@example.test") || !strings.Contains(out.String(), "sign in with the demo role buttons") || !strings.Contains(out.String(), "backups.passphrase") {
						t.Fatal(out.String())
					}
				} else if !strings.Contains(out.String(), "avery.quill@example.test") || !strings.Contains(out.String(), "casey.paper@example.test") {
					t.Fatal(out.String())
				}
			})
		}
	}
}
func TestTestInstallCommandOpenFailure(t *testing.T) {
	var out, errout bytes.Buffer
	if status := testInstallCommand(context.Background(), "load-sample-firm", nil, &out, &errout, func(context.Context) (testInstallApp, error) { return nil, errors.New("database unavailable") }); status != 1 || errout.String() != "database unavailable\n" {
		t.Fatal(status, errout.String())
	}
}

func TestLocalCommandClientRefusesRedirectAndTransportErrors(t *testing.T) {
	ctx := context.Background()
	for _, status := range []int{http.StatusSeeOther, http.StatusUnauthorized, http.StatusServiceUnavailable} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer synthetic-host-secret" {
				t.Error("missing host authentication")
			}
			if r.URL.Path == "/setup" {
				t.Error("command followed a browser redirect")
				w.WriteHeader(http.StatusOK)
				return
			}
			w.Header().Set("Location", "/setup")
			w.WriteHeader(status)
		}))
		client := newLocalTestClient(server.URL, "synthetic-host-secret")
		if err := client.SetupTestInstall(ctx, identity.TestInstallInput{}); err == nil {
			t.Fatal("non-success response accepted", status)
		}
		server.Close()
		if _, err := client.LoadSampleFirm(ctx); err == nil {
			t.Fatal("unreachable core accepted")
		}
		client.Close()
	}
}
