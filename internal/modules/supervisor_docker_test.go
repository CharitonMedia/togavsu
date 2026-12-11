package modules_test

import (
	"context"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/modules"
	"github.com/CharitonMedia/togavsu/internal/supervisor"
)

// TestModuleContainerOnDocker is the shipped module path end to end on a real Docker
// engine: the core's supervisor client (modules.Supervisor, what core.Open wires in the
// Compose stack) calls the real supervisor API (supervisor.NewMux), whose DockerRuntime
// pulls the Matter Clock image by digest, creates togavsu-mod-matter-clock with the
// secrets as files, and starts, stops, replaces and removes it. The sample module exits
// at start if it cannot read its secret files, so a /healthz answer over the stack
// network alias proves the files are there and readable by the module user.
// scripts/ci/test-module-container.sh builds and publishes the image and sets the env.
func TestModuleContainerOnDocker(t *testing.T) {
	image, digest, network := os.Getenv("TOGAVSU_MODULE_IT_IMAGE"), os.Getenv("TOGAVSU_MODULE_IT_DIGEST"), os.Getenv("TOGAVSU_MODULE_IT_NETWORK")
	if image == "" || digest == "" || network == "" {
		t.Skip("TOGAVSU_MODULE_IT_IMAGE, _DIGEST and _NETWORK are unset; run scripts/ci/test-module-container.sh")
	}
	socket := os.Getenv("DOCKER_SOCKET")
	if socket == "" {
		socket = "/var/run/docker.sock"
	}
	rt := &supervisor.DockerRuntime{Client: supervisor.DockerSocketClient(socket), Network: network, ModuleNetwork: network}
	sup := httptest.NewServer(supervisor.NewMux("synthetic-supervisor-token", &supervisor.Operations{Runtime: rt}, nil))
	defer sup.Close()
	client := &modules.Supervisor{URL: sup.URL, Secret: "synthetic-supervisor-token", ModuleURL: "http://togavsu-mod-%s:%d", Ports: func(string) int { return 8080 }}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	const name = "togavsu-mod-matter-clock"
	t.Cleanup(func() { _ = client.Remove(context.Background(), "matter-clock") })

	dep := func(token string) modules.Deployment {
		return modules.Deployment{Egress: "proxy", Module: "matter-clock", Version: "1.0.0", Image: image, Digest: digest, Port: 8080,
			Secrets: map[string]string{"togavsu_api_token": token, "togavsu_webhook_secret": "synthetic-webhook", "togavsu_db_role": "mod_matter_clock_it",
				"togavsu_db_password": "synthetic-db-password", "togavsu_db_schema": "mod_matter_clock"}}
	}

	// Refusal first: an unknown digest creates nothing.
	bad := dep("synthetic-token-0")
	bad.Digest = "sha256:" + strings.Repeat("0", 64)
	if err := client.Deploy(ctx, bad); err == nil {
		t.Fatal("deployed an image digest the registry does not have")
	}
	if out := docker(t, "ps", "-aq", "--filter", "label=togavsu.module=matter-clock"); out != "" {
		t.Fatalf("failed deploy left a container: %s", out)
	}

	if err := client.Deploy(ctx, dep("synthetic-token-1")); err != nil {
		t.Fatal(err)
	}
	if got := client.BaseURL("matter-clock"); got != "http://"+name+":8080" {
		t.Fatal(got)
	}
	probe(t, network, client.BaseURL("matter-clock")+"/healthz")
	spec := docker(t, "inspect", "--format", "{{.Config.Image}} {{.Config.User}} {{json .Config.Env}} {{json .NetworkSettings.Networks}}", name)
	for _, want := range []string{image + "@" + digest, "65532:65532", name} {
		if !strings.Contains(spec, want) {
			t.Fatalf("container spec lacks %s: %s", want, spec)
		}
	}
	if strings.Contains(spec, "synthetic-token-1") || strings.Contains(spec, "synthetic-db-password") {
		t.Fatalf("secret in the container spec: %s", spec)
	}
	if got := docker(t, "cp", name+":/run/secrets/togavsu_api_token", "-"); !strings.Contains(got, "synthetic-token-1") {
		t.Fatalf("token file: %q", got)
	}

	// A token rotation or update replaces the container: one container, new secret, running.
	if err := client.Deploy(ctx, dep("synthetic-token-2")); err != nil {
		t.Fatal(err)
	}
	if ids := strings.Fields(docker(t, "ps", "-aq", "--filter", "label=togavsu.module=matter-clock")); len(ids) != 1 {
		t.Fatalf("containers after redeploy: %v", ids)
	}
	if got := docker(t, "cp", name+":/run/secrets/togavsu_api_token", "-"); !strings.Contains(got, "synthetic-token-2") {
		t.Fatal("redeploy kept the old token")
	}
	probe(t, network, client.BaseURL("matter-clock")+"/healthz")

	if err := client.Stop(ctx, "matter-clock"); err != nil {
		t.Fatal(err)
	}
	if st := docker(t, "inspect", "--format", "{{.State.Running}}", name); st != "false" {
		t.Fatalf("running after stop: %s", st)
	}
	if err := client.Stop(ctx, "matter-clock"); err != nil {
		t.Fatalf("second stop: %v", err)
	}
	if err := client.Remove(ctx, "matter-clock"); err != nil {
		t.Fatal(err)
	}
	if out := docker(t, "ps", "-aq", "--filter", "label=togavsu.module=matter-clock"); out != "" {
		t.Fatalf("container left after remove: %s", out)
	}
	if err := client.Remove(ctx, "matter-clock"); err != nil {
		t.Fatalf("second remove: %v", err)
	}
}

// TestModuleDataBackupRestoreOnDocker is a module's rows and files through one real
// backup and restore on a real Docker engine and a real Postgres 17: the module
// declares a data folder, the module user writes files there and the module schema
// holds a row, a backup takes pg_dump and copies the files into the encrypted archive,
// the rows and files change, and the restore puts the database back through the
// clean-database swap and the folder back exactly (hidden files, folders, links and
// owner included). The module stays stopped until the admin starts it, then answers
// with the restored rows and files in place. Deleting the data removes the volume.
// scripts/ci/test-module-container.sh sets the env.
func TestModuleDataBackupRestoreOnDocker(t *testing.T) {
	image, digest, network := os.Getenv("TOGAVSU_MODULE_IT_IMAGE"), os.Getenv("TOGAVSU_MODULE_IT_DIGEST"), os.Getenv("TOGAVSU_MODULE_IT_NETWORK")
	pg := os.Getenv("TOGAVSU_MODULE_IT_POSTGRES")
	if image == "" || digest == "" || network == "" || pg == "" {
		t.Skip("TOGAVSU_MODULE_IT_IMAGE, _DIGEST, _NETWORK and _POSTGRES are unset; run scripts/ci/test-module-container.sh")
	}
	socket := os.Getenv("DOCKER_SOCKET")
	if socket == "" {
		socket = "/var/run/docker.sock"
	}
	prefix := "togavsu-it-" + strconv.Itoa(os.Getpid()) + "_mod_"
	rt := &supervisor.DockerRuntime{Client: supervisor.DockerSocketClient(socket), Network: network, ModuleNetwork: network,
		ModuleVolumePrefix: prefix, HelperImage: "busybox:1.36"}
	vol := rt.ModuleVolumeName("matter-clock")
	sup := httptest.NewServer(supervisor.NewMux("synthetic-supervisor-token", &supervisor.Operations{Runtime: rt}, nil))
	defer sup.Close()
	client := &modules.Supervisor{URL: sup.URL, Secret: "synthetic-supervisor-token", ModuleURL: "http://togavsu-mod-%s:%d", Ports: func(string) int { return 8080 }}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	const name = "togavsu-mod-matter-clock"
	t.Cleanup(func() {
		_ = client.Remove(context.Background(), "matter-clock")
		if out, err := exec.Command("docker", "ps", "-aq", "--filter", "label=togavsu.helper.volume="+vol).Output(); err == nil {
			for _, id := range strings.Fields(string(out)) {
				_ = exec.Command("docker", "rm", "-f", id).Run()
			}
		}
		_ = exec.Command("docker", "volume", "rm", "-f", vol).Run()
	})
	dep := modules.Deployment{Egress: "proxy", Module: "matter-clock", Version: "1.0.0", Image: image, Digest: digest, Port: 8080, DataDir: "/data",
		Secrets: map[string]string{"togavsu_api_token": "synthetic-token", "togavsu_webhook_secret": "synthetic-webhook", "togavsu_db_role": "mod_matter_clock_it",
			"togavsu_db_password": "synthetic-db-password", "togavsu_db_schema": "mod_matter_clock"}}
	if err := client.Deploy(ctx, dep); err != nil {
		t.Fatal(err)
	}
	probe(t, network, client.BaseURL("matter-clock")+"/healthz")
	if got := docker(t, "inspect", "--format", "{{range .Mounts}}{{.Name}}:{{.Destination}}{{end}}", name); got != vol+":/data" {
		t.Fatalf("module mounts %q", got)
	}
	// The module user owns the folder, so it can write there.
	asModule := func(script string) string {
		return docker(t, "run", "--rm", "--network", "none", "--user", supervisor.ModuleUser, "-v", vol+":/data", "busybox:1.36", "sh", "-c", script)
	}
	asModule("echo backed-up > /data/note.txt && mkdir /data/sub && echo hidden > /data/sub/.secret && ln -s note.txt /data/link")

	// pg_dump and psql run inside the Postgres container, which the URLs name from
	// the inside; the supervisor runs them as it runs the installed binaries.
	state := t.TempDir()
	pgDump, psql := pgTool(t, state, pg, "pg_dump"), pgTool(t, state, pg, "psql")
	const url = "postgres://togavsu:synthetic-postgres-password@127.0.0.1:5432/togavsu?sslmode=disable"
	const admin = "postgres://togavsu:synthetic-postgres-password@127.0.0.1:5432/postgres?sslmode=disable"
	sql := func(q string) string {
		out, err := exec.Command(psql, "-X", "-q", "-A", "-t", "-v", "ON_ERROR_STOP=1", "--dbname", url, "--command", q).CombinedOutput()
		if err != nil {
			t.Fatalf("psql %q: %v %s", q, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	sql("DROP SCHEMA IF EXISTS mod_matter_clock CASCADE; CREATE SCHEMA mod_matter_clock; " +
		"CREATE TABLE mod_matter_clock.notes (id integer PRIMARY KEY, body text); " +
		"INSERT INTO mod_matter_clock.notes VALUES (1, 'backed-up')")
	store := &supervisor.Store{Dir: filepath.Join(state, "backups"), Passphrase: "synthetic-passphrase", ModuleData: rt,
		Dump: supervisor.DumpCommand(pgDump, url)}
	meta, err := store.Create(ctx, "manual")
	if err != nil {
		t.Fatal(err)
	}
	if st := docker(t, "inspect", "--format", "{{.State.Status}}", name); st != "running" {
		t.Fatalf("module %s after the backup copy", st)
	}

	// After the backup the module changes its rows and files.
	asModule("echo changed > /data/note.txt && rm -r /data/sub && echo new > /data/after.txt")
	sql("UPDATE mod_matter_clock.notes SET body = 'changed' WHERE id = 1; INSERT INTO mod_matter_clock.notes VALUES (2, 'after')")

	ops := &supervisor.Operations{Store: store, Gate: &supervisor.Gate{}, Runtime: rt,
		Passphrase: func() (string, error) { return store.Passphrase, nil },
		ApplyRestore: func(ctx context.Context, payload supervisor.RestorePayload) error {
			return supervisor.RestoreIntoCleanDatabase(ctx, psql, admin, url, payload.Dump, payload.Manifest.RecordCounts)
		},
		Journal: supervisor.OpenJournal(filepath.Join(state, "journal.jsonl")),
		Ledger:  supervisor.OpenLedger(filepath.Join(state, "ledger.jsonl")),
		Outbox:  supervisor.OpenOutbox(filepath.Join(state, "outbox.jsonl"))}
	rec, err := ops.Restore(ctx, meta.ID)
	if err != nil || rec.Status != "completed" {
		t.Fatalf("restore %+v %v", rec, err)
	}
	if strings.Join(rec.ModuleData, "|") != "matter-clock: put back from the backup" {
		t.Fatalf("module data lines %q", rec.ModuleData)
	}
	got := asModule("cat /data/note.txt /data/sub/.secret; readlink /data/link; stat -c %u:%g /data /data/note.txt; ls /data/after.txt 2>&1 || true")
	want := "backed-up\nhidden\nnote.txt\n65532:65532\n65532:65532\nls: /data/after.txt: No such file or directory"
	if got != want {
		t.Fatalf("restored folder:\n%s\nwant:\n%s", got, want)
	}
	if rows := sql("SELECT id || ':' || body FROM mod_matter_clock.notes ORDER BY id"); rows != "1:backed-up" {
		t.Fatalf("restored module rows %q", rows)
	}
	// The module the restore touched stays stopped until the admin starts it,
	// behind one held marker and no copy helpers.
	if st := docker(t, "inspect", "--format", "{{.State.Status}}", name); st != "exited" {
		t.Fatalf("module %s after the restore", st)
	}
	if strings.Join(rec.ModulesStopped, ",") != "matter-clock" {
		t.Fatalf("modules stopped %q", rec.ModulesStopped)
	}
	marks := docker(t, "ps", "-aq", "--filter", "label=togavsu.helper.volume="+vol)
	if held := docker(t, "ps", "-aq", "--filter", "label=togavsu.helper.volume="+vol, "--filter", "label=togavsu.helper.held"); marks == "" || held != marks || strings.Contains(marks, "\n") {
		t.Fatalf("helpers after the restore %q, held markers %q", marks, held)
	}
	// The admin starts it again (disable, then enable: deploy and start).
	if err := client.Deploy(ctx, dep); err != nil {
		t.Fatal(err)
	}
	if st := docker(t, "inspect", "--format", "{{.State.Status}}", name); st != "running" {
		t.Fatalf("module %s after the admin started it", st)
	}
	probe(t, network, client.BaseURL("matter-clock")+"/healthz")
	if got := asModule("cat /data/note.txt"); got != "backed-up" {
		t.Fatalf("restored file after the start %q", got)
	}
	if rows := sql("SELECT id || ':' || body FROM mod_matter_clock.notes ORDER BY id"); rows != "1:backed-up" {
		t.Fatalf("module rows after the start %q", rows)
	}
	if out := docker(t, "ps", "-aq", "--filter", "label=togavsu.helper.volume="+vol); out != "" {
		t.Fatalf("helpers left after the admin started the module: %s", out)
	}

	// Uninstall with data delete: container first, then the volume.
	if err := client.Remove(ctx, "matter-clock"); err != nil {
		t.Fatal(err)
	}
	if out := docker(t, "volume", "ls", "-q", "--filter", "name="+vol); out != vol {
		t.Fatalf("removing the container removed the data: %q", out)
	}
	// The supervisor deletes the volume only against a backup that holds a copy of it.
	withStore := httptest.NewServer(supervisor.NewMux("synthetic-supervisor-token", ops, nil))
	defer withStore.Close()
	client.URL = withStore.URL
	if err := client.RemoveData(ctx, "matter-clock", "no-such-backup"); err == nil {
		t.Fatal("deleted the module's files against a backup that isn't there")
	}
	if out := docker(t, "volume", "ls", "-q", "--filter", "name="+vol); out != vol {
		t.Fatalf("a refused delete removed the data: %q", out)
	}
	if err := client.RemoveData(ctx, "matter-clock", meta.ID); err != nil {
		t.Fatal(err)
	}
	if out := docker(t, "volume", "ls", "-q", "--filter", "name="+vol); out != "" {
		t.Fatalf("volume left after the data delete: %q", out)
	}
	if err := client.RemoveData(ctx, "matter-clock", meta.ID); err != nil {
		t.Fatalf("second data delete: %v", err)
	}
}

// pgTool writes a script in dir that runs name inside the Postgres container pg.
func pgTool(t *testing.T, dir, pg, name string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	script := "#!/bin/sh\nexec docker exec -i " + pg + " " + name + " \"$@\"\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func docker(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command("docker", args...).CombinedOutput()
	if err != nil && args[0] != "ps" {
		t.Fatalf("docker %v: %v %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// probe fetches target from a throwaway container on the stack network, as the core would.
func probe(t *testing.T, network, target string) {
	t.Helper()
	var out []byte
	var err error
	for i := 0; i < 30; i++ {
		out, err = exec.Command("docker", "run", "--rm", "--network", network, "busybox:1.36", "wget", "-qO-", "-T", "3", target).CombinedOutput()
		if err == nil && strings.TrimSpace(string(out)) == "ok" {
			return
		}
		time.Sleep(time.Second)
	}
	t.Fatalf("module did not answer %s: %v %s", target, err, out)
}

// recordingModules is a supervisor runtime that records module calls; the embedded
// interface is nil because the core update methods are not exercised here.
type recordingModules struct {
	supervisor.Runtime
	calls []string
	dep   supervisor.ModuleDeployment
}

func (r *recordingModules) DeployModule(_ context.Context, d supervisor.ModuleDeployment) error {
	r.calls, r.dep = append(r.calls, "deploy "+d.Module), d
	return nil
}
func (r *recordingModules) RemoveModule(_ context.Context, name string) error {
	r.calls = append(r.calls, "remove "+name)
	return nil
}
func (r *recordingModules) StartModule(_ context.Context, name string) error {
	r.calls = append(r.calls, "start "+name)
	return nil
}
func (r *recordingModules) StopModule(_ context.Context, name string) error {
	r.calls = append(r.calls, "stop "+name)
	return nil
}

// TestSupervisorClientMatchesSupervisorAPI runs the core's client against the real
// supervisor routes, so a route or body the supervisor does not serve fails here.
func TestSupervisorClientMatchesSupervisorAPI(t *testing.T) {
	rec := &recordingModules{}
	sup := httptest.NewServer(supervisor.NewMux("synthetic-supervisor-token", &supervisor.Operations{Runtime: rec}, nil))
	defer sup.Close()
	client := &modules.Supervisor{URL: sup.URL, Secret: "synthetic-supervisor-token"}
	ctx := context.Background()
	d := modules.Deployment{Egress: "proxy", Module: "matter-clock", Version: "1.0.0", Image: "ghcr.io/example/matter-clock", Digest: "sha256:" + strings.Repeat("a", 64),
		Port: 8080, DataDir: "/data", Secrets: map[string]string{"togavsu_api_token": "synthetic", "togavsu_db_schema": "mod_matter_clock"}}
	if err := client.Deploy(ctx, d); err != nil {
		t.Fatal(err)
	}
	if err := client.Stop(ctx, "matter-clock"); err != nil {
		t.Fatal(err)
	}
	if err := client.Remove(ctx, "matter-clock"); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(rec.calls, ","); got != "deploy matter-clock,start matter-clock,stop matter-clock,remove matter-clock" {
		t.Fatal(got)
	}
	if rec.dep.Image != d.Image || rec.dep.Digest != d.Digest || rec.dep.Port != 8080 || rec.dep.DataDir != "/data" || rec.dep.Secrets["togavsu_api_token"] != "synthetic" {
		t.Fatalf("deployment %+v", rec.dep)
	}
	// A tag instead of a digest is refused before the runtime.
	d.Digest = "latest"
	if err := client.Deploy(ctx, d); err == nil || !strings.Contains(err.Error(), "400") {
		t.Fatalf("unpinned image: %v", err)
	}
	if len(rec.calls) != 4 {
		t.Fatalf("refused deploy reached the runtime: %v", rec.calls)
	}
	wrong := &modules.Supervisor{URL: sup.URL, Secret: "wrong"}
	if err := wrong.Remove(ctx, "matter-clock"); err == nil {
		t.Fatal("wrong supervisor secret accepted")
	}
}
