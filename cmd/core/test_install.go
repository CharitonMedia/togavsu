//go:build demo

package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/CharitonMedia/togavsu/internal/bootstrap"
	"github.com/CharitonMedia/togavsu/internal/core"
	"github.com/CharitonMedia/togavsu/internal/identity"
)

type testInstallApp interface {
	SetupTestInstall(context.Context, identity.TestInstallInput) error
	LoadSampleFirm(context.Context) (core.SampleSummary, error)
	LoadDemoModule(context.Context, []byte) (core.DemoModuleResult, error)
	Close() error
}

type testInstallOpener func(context.Context) (testInstallApp, error)

func openTestInstall(ctx context.Context) (testInstallApp, error) {
	cfg, err := bootstrap.Load()
	if err != nil {
		return nil, err
	}
	return newLocalTestClient(localTestInstallURL, cfg.SupervisorSecret), nil
}

func testInstallCommand(ctx context.Context, command string, args []string, stdout, stderr io.Writer, open testInstallOpener) int {
	fs := flag.NewFlagSet(command, flag.ContinueOnError)
	fs.SetOutput(stderr)
	var in identity.TestInstallInput
	if command == "setup-test-install" {
		fs.StringVar(&in.FirmName, "firm-name", "", "fictional firm name")
		fs.StringVar(&in.TimeZone, "time-zone", "", "firm time zone")
		fs.StringVar(&in.AdminName, "admin-name", "", "first admin name")
		fs.StringVar(&in.AdminEmail, "admin-email", "", "first admin email")
	}
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(stderr, command+": unexpected arguments")
		return 2
	}
	if command == "setup-test-install" {
		if err := identity.ValidateTestInstall(in); err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
	}
	app, err := open(ctx)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	defer app.Close()
	if command == "setup-test-install" {
		if err := app.SetupTestInstall(ctx, in); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		fmt.Fprintf(stdout, "Demo install ready: %s; admin %s; sign in with the demo role buttons.\n", in.FirmName, in.AdminEmail)
		fmt.Fprintln(stdout, "The demo takes no backups, so nobody needs its backup passphrase. Setup made a random one that's never shown.")
	} else {
		summary, err := app.LoadSampleFirm(ctx)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		fmt.Fprintln(stdout, summary.String())
	}
	return 0
}

// demoModuleCommand installs and turns on one of the demo's preloaded modules from a signed
// package file: --package PATH, or --package - to read it from standard input.
func demoModuleCommand(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer, open testInstallOpener) int {
	fs := flag.NewFlagSet("load-demo-module", flag.ContinueOnError)
	fs.SetOutput(stderr)
	path := fs.String("package", "", "signed module package file (.signed.json), or - for standard input")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 || *path == "" {
		fmt.Fprintln(stderr, "load-demo-module: name the signed package file with --package")
		return 2
	}
	var file []byte
	var err error
	if *path == "-" {
		file, err = io.ReadAll(stdin)
	} else {
		file, err = os.ReadFile(*path)
	}
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if len(file) == 0 {
		fmt.Fprintln(stderr, "load-demo-module: the package file is empty")
		return 2
	}
	app, err := open(ctx)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	defer app.Close()
	out, err := app.LoadDemoModule(ctx, file)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	fmt.Fprintf(stdout, "Demo module ready: %s %s (%s, enabled %t).\n", out.ID, out.Version, out.Status, out.Enabled)
	return 0
}

// demoCommand runs the demo-only host commands. Release builds have no such commands.
func demoCommand(name string, args []string) (int, bool) {
	switch name {
	case "setup-test-install", "load-sample-firm":
		return testInstallCommand(context.Background(), name, args, os.Stdout, os.Stderr, openTestInstall), true
	case "load-demo-module":
		return demoModuleCommand(context.Background(), args, os.Stdin, os.Stdout, os.Stderr, openTestInstall), true
	}
	return 0, false
}
