package supervisor

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
)

const testModuleDigest = "sha256:1111111111111111111111111111111111111111111111111111111111111111"

// fakeEngine is a minimal Docker engine for module containers: image inspect and pull,
// create, archive upload, list by label, start, stop and remove.
type fakeEngine struct {
	mu     sync.Mutex
	images map[string]bool
	pulled []string
	// auths is the X-Registry-Auth header of each pull, "" when it had none.
	auths []string
	// failPull, when set, is the text the registry refuses each pull with: an error
	// answer, or with failPullStream an error inside a 200 progress stream.
	failPull       string
	failPullStream bool
	containers     map[string]*fakeContainer
	order          []string
	failPut        bool
	failLogs       bool
	// failStep makes a module data helper running this step of the swap script
	// exit 1; steps records each step a helper ran.
	failStep string
	// onCreate, when set, sees each new container's labels.
	onCreate func(labels map[string]string)
	// failCreate, when set, refuses a new container whose labels it reports.
	failCreate func(labels map[string]string) bool
	steps      []string
	next       int
	volumes    map[string]map[string]string
	// volDir, when set, is a real folder standing for the module volume: archive
	// uploads under ModuleDataMount land there, and each swap script step runs
	// against it with sh, with stepPath[step] put first on PATH.
	volDir   string
	stepPath map[string]string
}

type fakeContainer struct {
	id, name string
	body     map[string]any
	labels   map[string]string
	files    map[string]*tar.Header
	data     map[string]string
	state    string
	networks map[string]any
	// failStart makes start answer 500.
	failStart bool
	// lateStop makes stop stop the container and then answer 500, as when Docker's
	// answer is lost after it acted.
	lateStop bool
	// logs are the lines GET .../logs returns, as stdout frames, or as plain text
	// when tty is set.
	logs []string
	tty  bool
	// badLogs sends one good frame and then bytes that aren't a frame.
	badLogs bool
	// inspectMounts, when set, is the Mounts array Docker inspect returns.
	// Tests use it for anonymous volumes, bind mounts, and extra named volumes
	// that HostConfig.Binds cannot represent.
	inspectMounts []map[string]any
}

func newFakeEngine() *fakeEngine {
	return &fakeEngine{images: map[string]bool{}, containers: map[string]*fakeContainer{}}
}

func (e *fakeEngine) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	e.mu.Lock()
	defer e.mu.Unlock()
	p := strings.TrimPrefix(r.URL.Path, "/v1.44")
	e.order = append(e.order, r.Method+" "+p)
	switch {
	case r.Method == http.MethodGet && strings.HasPrefix(p, "/images/") && strings.HasSuffix(p, "/json"):
		ref := strings.TrimSuffix(strings.TrimPrefix(p, "/images/"), "/json")
		if !e.images[ref] {
			http.Error(w, "no such image", http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(`{}`))
	case r.Method == http.MethodPost && p == "/images/create":
		ref := r.URL.Query().Get("fromImage")
		e.pulled = append(e.pulled, ref)
		e.auths = append(e.auths, r.Header.Get("X-Registry-Auth"))
		if e.failPull != "" {
			if e.failPullStream {
				_ = json.NewEncoder(w).Encode(map[string]string{"error": e.failPull})
				return
			}
			http.Error(w, e.failPull, http.StatusInternalServerError)
			return
		}
		e.images[ref] = true
		_, _ = w.Write([]byte("{\"status\":\"Status: downloaded\"}\n"))
	case r.Method == http.MethodPost && p == "/containers/create":
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		name := r.URL.Query().Get("name")
		for _, c := range e.containers {
			if name != "" && c.name == name {
				http.Error(w, "name in use", http.StatusConflict)
				return
			}
		}
		e.next++
		id := "c" + strconv.Itoa(e.next)
		labels := map[string]string{}
		if raw, ok := body["Labels"].(map[string]any); ok {
			for k, v := range raw {
				labels[k], _ = v.(string)
			}
		}
		networks := map[string]any{}
		if nc, ok := body["NetworkingConfig"].(map[string]any); ok {
			networks, _ = nc["EndpointsConfig"].(map[string]any)
		}
		if host, ok := body["HostConfig"].(map[string]any); ok {
			if mode, _ := host["NetworkMode"].(string); mode != "" && mode != "none" {
				if _, exists := networks[mode]; !exists {
					networks[mode] = map[string]any{}
				}
			}
		}
		if e.failCreate != nil && e.failCreate(labels) {
			http.Error(w, "create refused", http.StatusInternalServerError)
			return
		}
		if e.onCreate != nil {
			e.onCreate(labels)
		}
		e.containers[id] = &fakeContainer{id: id, name: name, body: body, labels: labels, files: map[string]*tar.Header{}, data: map[string]string{}, state: "created", networks: networks}
		_ = json.NewEncoder(w).Encode(map[string]string{"Id": id})
	case r.Method == http.MethodGet && p == "/containers/json":
		var filters map[string][]string
		_ = json.Unmarshal([]byte(r.URL.Query().Get("filters")), &filters)
		var out []map[string]any
		for _, c := range e.containers {
			match := true
			for _, l := range filters["label"] {
				k, v, hasValue := strings.Cut(l, "=")
				if got, ok := c.labels[k]; !ok || hasValue && got != v {
					match = false
				}
			}
			for _, network := range filters["network"] {
				if _, ok := c.networks[network]; !ok {
					match = false
				}
			}
			for _, status := range filters["status"] {
				if c.state != status {
					match = false
				}
			}
			if match {
				out = append(out, map[string]any{"Id": c.id, "Names": []string{"/" + c.name}, "Image": c.body["Image"], "Labels": c.labels, "State": c.state,
					"NetworkSettings": map[string]any{"Networks": c.networks}})
			}
		}
		_ = json.NewEncoder(w).Encode(out)
	case r.Method == http.MethodPost && p == "/volumes/create":
		var body struct {
			Name   string
			Labels map[string]string
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		if e.volumes == nil {
			e.volumes = map[string]map[string]string{}
		}
		if _, ok := e.volumes[body.Name]; !ok {
			e.volumes[body.Name] = body.Labels
		}
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]string{"Name": body.Name})
	case r.Method == http.MethodGet && p == "/volumes":
		var vols []map[string]any
		for name, labels := range e.volumes {
			vols = append(vols, map[string]any{"Name": name, "Labels": labels})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"Volumes": vols})
	case r.Method == http.MethodGet && strings.HasPrefix(p, "/volumes/"):
		name := strings.TrimPrefix(p, "/volumes/")
		labels, ok := e.volumes[name]
		if !ok {
			http.Error(w, "no such volume", http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"Name": name, "Labels": labels})
	case r.Method == http.MethodDelete && strings.HasPrefix(p, "/volumes/"):
		name := strings.TrimPrefix(p, "/volumes/")
		if _, ok := e.volumes[name]; !ok {
			http.Error(w, "no such volume", http.StatusNotFound)
			return
		}
		delete(e.volumes, name)
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodPost && strings.HasPrefix(p, "/networks/") && strings.HasSuffix(p, "/connect"):
		var body struct {
			Container      string
			EndpointConfig map[string]any
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		c := e.containers[body.Container]
		if c == nil {
			http.NotFound(w, r)
			return
		}
		network := strings.TrimSuffix(strings.TrimPrefix(p, "/networks/"), "/connect")
		c.networks[network] = body.EndpointConfig
		w.WriteHeader(http.StatusOK)
	case strings.HasPrefix(p, "/containers/"):
		rest := strings.TrimPrefix(p, "/containers/")
		id, action, _ := strings.Cut(rest, "/")
		c := e.containers[id]
		if c == nil {
			for _, candidate := range e.containers {
				if candidate.name == id {
					c = candidate
					id = candidate.id
					break
				}
			}
		}
		if c == nil {
			http.Error(w, "no such container", http.StatusNotFound)
			return
		}
		switch {
		case r.Method == http.MethodDelete && action == "":
			delete(e.containers, id)
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodGet && action == "archive":
			p := r.URL.Query().Get("path")
			h := c.files[p]
			if h == nil {
				http.NotFound(w, r)
				return
			}
			header := *h
			header.Name = filepath.Base(p)
			tw := tar.NewWriter(w)
			_ = tw.WriteHeader(&header)
			_, _ = io.WriteString(tw, c.data[p])
			_ = tw.Close()
		case r.Method == http.MethodPut && action == "archive":
			if c.labels["togavsu.role"] == "module-data-helper" {
				e.steps = append(e.steps, "put:"+r.URL.Query().Get("path"))
			}
			if e.failPut {
				http.Error(w, "read-only", http.StatusInternalServerError)
				return
			}
			tr := tar.NewReader(r.Body)
			for {
				h, err := tr.Next()
				if err == io.EOF {
					break
				}
				if err != nil {
					http.Error(w, err.Error(), 400)
					return
				}
				raw, _ := io.ReadAll(tr)
				if e.volDir != "" && h.Typeflag == tar.TypeReg {
					rel := strings.TrimPrefix(r.URL.Query().Get("path"), ModuleDataMount)
					dst := filepath.Join(e.volDir, rel, h.Name)
					if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
						http.Error(w, err.Error(), 500)
						return
					}
					if err := os.WriteFile(dst, raw, 0o644); err != nil {
						http.Error(w, err.Error(), 500)
						return
					}
				}
				c.files[r.URL.Query().Get("path")+h.Name] = h
				c.data[r.URL.Query().Get("path")+h.Name] = string(raw)
			}
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodGet && action == "logs":
			q := r.URL.Query()
			if e.failLogs || q.Get("stdout") != "1" || q.Get("stderr") != "1" || q.Get("timestamps") != "1" {
				http.Error(w, "logs", http.StatusInternalServerError)
				return
			}
			for _, line := range c.logs {
				if c.tty {
					_, _ = w.Write([]byte(line))
					continue
				}
				hdr := make([]byte, 8)
				hdr[0] = 1
				binary.BigEndian.PutUint32(hdr[4:], uint32(len(line)))
				_, _ = w.Write(append(hdr, line...))
			}
			if c.badLogs {
				_, _ = w.Write([]byte("plain text, not a frame\n"))
			}
		case r.Method == http.MethodGet && action == "json":
			mounts := []map[string]any{}
			if c.inspectMounts != nil {
				mounts = append(mounts, c.inspectMounts...)
			} else if hc, _ := c.body["HostConfig"].(map[string]any); hc != nil {
				if binds, _ := hc["Binds"].([]any); binds != nil {
					for _, raw := range binds {
						bind, _ := raw.(string)
						name, dest, _ := strings.Cut(bind, ":")
						if strings.HasPrefix(name, "/") {
							mounts = append(mounts, map[string]any{"Type": "bind", "Name": "", "Source": name, "Destination": dest})
							continue
						}
						mounts = append(mounts, map[string]any{"Type": "volume", "Name": name, "Source": name, "Destination": dest})
					}
				}
			}
			// Real Docker inspect puts the image ID in top-level Image and the
			// create-time reference in Config.Image.
			pinned, _ := c.body["Image"].(string)
			_ = json.NewEncoder(w).Encode(map[string]any{"Id": c.id, "Name": "/" + c.name,
				"Image":           "sha256:ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff",
				"State":           map[string]any{"Status": c.state, "Running": c.state == "running"},
				"Config":          map[string]any{"Tty": c.tty, "Labels": c.labels, "Image": pinned},
				"NetworkSettings": map[string]any{"Networks": c.networks},
				"Mounts":          mounts})
		case r.Method == http.MethodPost && action == "pause":
			c.state = "paused"
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPost && action == "unpause":
			c.state = "running"
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPost && action == "wait":
			c.state = "exited"
			if ep, ok := c.body["Entrypoint"].([]any); ok && len(ep) == 6 {
				step, _ := ep[4].(string)
				if st, _ := ep[5].(string); step == "settle" {
					e.steps = append(e.steps, step+":"+st)
				} else {
					e.steps = append(e.steps, step)
				}
				if step == e.failStep {
					_, _ = w.Write([]byte(`{"StatusCode":1}`))
					return
				}
				if e.volDir != "" {
					st, _ := ep[5].(string)
					cmd := exec.Command("/bin/sh", "-c", swapScriptAt(e.volDir), "module-data", step, st)
					if bin := e.stepPath[step]; bin != "" {
						cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"))
					}
					if err := cmd.Run(); err != nil {
						_, _ = w.Write([]byte(`{"StatusCode":1}`))
						return
					}
				}
			}
			_, _ = w.Write([]byte(`{"StatusCode":0}`))
		case r.Method == http.MethodPost && action == "start" && c.failStart:
			http.Error(w, "cannot start", http.StatusInternalServerError)
		case r.Method == http.MethodPost && action == "start":
			if c.state == "running" {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			c.state = "running"
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPost && action == "stop":
			if c.state != "running" && c.state != "restarting" {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			c.state = "exited"
			if c.lateStop {
				http.Error(w, "answer lost", http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			http.Error(w, "unexpected", http.StatusMethodNotAllowed)
		}
	default:
		http.Error(w, "unexpected "+r.Method+" "+p, http.StatusMethodNotAllowed)
	}
}

func (e *fakeEngine) only(t *testing.T, module string) *fakeContainer {
	t.Helper()
	e.mu.Lock()
	defer e.mu.Unlock()
	var found []*fakeContainer
	for _, c := range e.containers {
		if c.labels["togavsu.module"] == module {
			found = append(found, c)
		}
	}
	if len(found) != 1 {
		t.Fatalf("module %s has %d containers", module, len(found))
	}
	return found[0]
}

func moduleAPI(t *testing.T, engine *fakeEngine) (*httptest.Server, *bytes.Buffer) {
	t.Helper()
	srv, logs, _ := moduleAPIStore(t, engine)
	return srv, logs
}

// moduleAPIStore is moduleAPI with the folder of the supervisor's backups.
func moduleAPIStore(t *testing.T, engine *fakeEngine) (*httptest.Server, *bytes.Buffer, string) {
	t.Helper()
	docker := httptest.NewServer(engine)
	t.Cleanup(docker.Close)
	rt := &DockerRuntime{Client: docker.Client(), BaseURL: docker.URL, Network: "togavsu_default", ModuleNetwork: "togavsu_modules"}
	var logs bytes.Buffer
	log := slog.New(ScrubHandler{Next: slog.NewTextHandler(&logs, nil)})
	store := testStore(t)
	// As after a supervisor restart: the passphrase is in the secret file, and
	// nothing has cached it on Store yet.
	pass := store.Passphrase
	store.Passphrase = ""
	ops := &Operations{Runtime: rt, Store: store, Passphrase: func() (string, error) { return pass, nil }}
	srv := httptest.NewServer(NewMux("local-token", ops, log))
	t.Cleanup(srv.Close)
	return srv, &logs, store.Dir
}

// moduleBackup makes a real backup archive in the store at dir holding a copy of
// each named module's files, and returns its id.
func moduleBackup(t *testing.T, dir string, modules ...string) string {
	t.Helper()
	vols := map[string][]byte{}
	for _, m := range modules {
		vols[m] = dataTar(t, map[string]string{moduleDataRoot + "/notes.txt": m + " notes"})
	}
	s := testStore(t)
	s.Dir = dir
	s.ModuleData = &dataRuntime{vols: vols}
	meta, err := s.Create(context.Background(), reasonManual)
	if err != nil {
		t.Fatal(err)
	}
	return meta.ID
}

func clockDeployment(token string) string {
	raw, _ := json.Marshal(ModuleDeployment{Egress: "proxy", Module: "matter-clock", Version: "1.0.0", Image: "ghcr.io/example/matter-clock", Digest: testModuleDigest,
		Port: 8080, Secrets: map[string]string{"togavsu_api_token": token, "togavsu_db_password": "synthetic-db-pass", "togavsu_db_role": "togavsu_mod_matter_clock"}})
	return string(raw)
}

func TestModuleDeployCreatesPinnedContainerWithSecretFiles(t *testing.T) {
	engine := newFakeEngine()
	srv, logs := moduleAPI(t, engine)

	res, raw := authJSON(t, srv.URL, http.MethodPut, "/v1/modules/matter-clock", clockDeployment("tok-synthetic-one"))
	if res.StatusCode != http.StatusOK {
		t.Fatalf("put %d %s", res.StatusCode, raw)
	}
	ref := "ghcr.io/example/matter-clock@" + testModuleDigest
	if len(engine.pulled) != 1 || engine.pulled[0] != ref {
		t.Fatalf("pulled %v", engine.pulled)
	}
	c := engine.only(t, "matter-clock")
	if c.name != "togavsu-mod-matter-clock" || c.state != "created" {
		t.Fatalf("container %s %s", c.name, c.state)
	}
	body, _ := json.Marshal(c.body)
	for _, want := range []string{`"Image":"` + ref + `"`, `"User":"65532:65532"`, `"Aliases":["togavsu-mod-matter-clock"]`,
		`"NetworkMode":"togavsu_modules"`, `"togavsu.role":"module"`, `"togavsu.module.version":"1.0.0"`, `"CapDrop":["ALL"]`, `"8080/tcp"`,
		`"togavsu.module.deployment":"` + deploymentFingerprint(map[string]string{"togavsu_api_token": "tok-synthetic-one", "togavsu_db_password": "synthetic-db-pass", "togavsu_db_role": "togavsu_mod_matter_clock"}) + `"`} {
		if !strings.Contains(string(body), want) {
			t.Fatalf("create body lacks %s: %s", want, body)
		}
	}
	if strings.Contains(string(body), "tok-synthetic-one") || strings.Contains(string(body), "synthetic-db-pass") {
		t.Fatalf("secret in container spec: %s", body)
	}
	h := c.files["/run/secrets/togavsu_api_token"]
	if h == nil || h.Mode != 0o400 || h.Uid != 65532 || c.data["/run/secrets/togavsu_api_token"] != "tok-synthetic-one" {
		t.Fatalf("token file %+v %q", h, c.data["/run/secrets/togavsu_api_token"])
	}
	if c.data["/run/secrets/togavsu_db_role"] != "togavsu_mod_matter_clock" {
		t.Fatalf("files %v", c.data)
	}
	if strings.Contains(logs.String(), "tok-synthetic-one") || strings.Contains(string(raw), "tok-synthetic-one") {
		t.Fatal("secret leaked to log or response")
	}

	// Start, stop twice (idempotent), redeploy with a rotated token: one container, new secret.
	for _, step := range []string{"start", "start", "stop", "stop"} {
		if res, raw := authJSON(t, srv.URL, http.MethodPost, "/v1/modules/matter-clock/"+step, ""); res.StatusCode != http.StatusOK {
			t.Fatalf("%s %d %s", step, res.StatusCode, raw)
		}
	}
	if res, raw := authJSON(t, srv.URL, http.MethodPut, "/v1/modules/matter-clock", clockDeployment("tok-synthetic-two")); res.StatusCode != http.StatusOK {
		t.Fatalf("redeploy %d %s", res.StatusCode, raw)
	}
	c = engine.only(t, "matter-clock")
	if c.data["/run/secrets/togavsu_api_token"] != "tok-synthetic-two" {
		t.Fatal("redeploy kept the old token")
	}
	if len(engine.pulled) != 1 {
		t.Fatalf("pulled a present image again: %v", engine.pulled)
	}

	if res, raw := authJSON(t, srv.URL, http.MethodDelete, "/v1/modules/matter-clock", ""); res.StatusCode != http.StatusNoContent {
		t.Fatalf("delete %d %s", res.StatusCode, raw)
	}
	if len(engine.volumes) != 0 {
		t.Fatalf("a module without a data folder got a volume: %v", engine.volumes)
	}
	if len(engine.containers) != 0 {
		t.Fatalf("containers left %d", len(engine.containers))
	}
	if res, _ := authJSON(t, srv.URL, http.MethodDelete, "/v1/modules/matter-clock", ""); res.StatusCode != http.StatusNoContent {
		t.Fatalf("second delete %d", res.StatusCode)
	}
	if res, _ := authJSON(t, srv.URL, http.MethodPost, "/v1/modules/matter-clock/start", ""); res.StatusCode != http.StatusNotFound {
		t.Fatalf("start after delete %d", res.StatusCode)
	}
}

func TestModuleDeployRejectsUnsafeRequests(t *testing.T) {
	engine := newFakeEngine()
	srv, _ := moduleAPI(t, engine)
	valid := ModuleDeployment{Egress: "proxy", Module: "matter-clock", Version: "1.0.0", Image: "ghcr.io/example/matter-clock", Digest: testModuleDigest, Port: 8080,
		Secrets: map[string]string{"togavsu_api_token": "x"}}
	cases := map[string]func(d *ModuleDeployment){
		"name mismatch":   func(d *ModuleDeployment) { d.Module = "other" },
		"tag only":        func(d *ModuleDeployment) { d.Digest = "latest" },
		"short digest":    func(d *ModuleDeployment) { d.Digest = "sha256:abc" },
		"digest in image": func(d *ModuleDeployment) { d.Image = "ghcr.io/x@" + testModuleDigest },
		"no egress":       func(d *ModuleDeployment) { d.Egress = "" },
		"bad egress":      func(d *ModuleDeployment) { d.Egress = "internet" },
		"no port":         func(d *ModuleDeployment) { d.Port = 0 },
		"path secret":     func(d *ModuleDeployment) { d.Secrets = map[string]string{"../etc/passwd": "x"} },
		"slash secret":    func(d *ModuleDeployment) { d.Secrets = map[string]string{"a/b": "x"} },
		"huge secret": func(d *ModuleDeployment) {
			d.Secrets = map[string]string{"big": strings.Repeat("x", maxModuleSecretLen+1)}
		},
	}
	for name, mutate := range cases {
		d := valid
		mutate(&d)
		raw, _ := json.Marshal(d)
		if res, body := authJSON(t, srv.URL, http.MethodPut, "/v1/modules/matter-clock", string(raw)); res.StatusCode != http.StatusBadRequest {
			t.Fatalf("%s: %d %s", name, res.StatusCode, body)
		}
	}
	if res, _ := authJSON(t, srv.URL, http.MethodPut, "/v1/modules/Bad_Name", `{"module":"Bad_Name"}`); res.StatusCode != http.StatusBadRequest {
		t.Fatalf("bad name %d", res.StatusCode)
	}
	if res, _ := authJSON(t, srv.URL, http.MethodPut, "/v1/modules/matter-clock", `{"module":"matter-clock","env":["X=1"]}`); res.StatusCode != http.StatusBadRequest {
		t.Fatalf("unknown field %d", res.StatusCode)
	}
	if len(engine.order) != 0 {
		t.Fatalf("rejected requests reached docker: %v", engine.order)
	}
	// Unauthenticated callers never reach the handler.
	req, _ := http.NewRequest(http.MethodPut, srv.URL+"/v1/modules/matter-clock", strings.NewReader(clockDeployment("t")))
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusUnauthorized || len(engine.containers) != 0 {
		t.Fatalf("unauthenticated put %d", res.StatusCode)
	}
}

func TestModuleDeploySecretWriteFailureLeavesNoContainer(t *testing.T) {
	engine := newFakeEngine()
	engine.failPut = true
	srv, _ := moduleAPI(t, engine)
	res, raw := authJSON(t, srv.URL, http.MethodPut, "/v1/modules/matter-clock", clockDeployment("tok"))
	if res.StatusCode < 500 {
		t.Fatalf("put %d %s", res.StatusCode, raw)
	}
	if len(engine.containers) != 0 {
		t.Fatal("a container without its secrets was left behind")
	}
}

func TestModuleRoutesNeedAModuleRuntime(t *testing.T) {
	srv := httptest.NewServer(NewMux("local-token", &Operations{}, nil))
	defer srv.Close()
	if res, _ := authJSON(t, srv.URL, http.MethodPut, "/v1/modules/matter-clock", clockDeployment("t")); res.StatusCode != http.StatusNotFound {
		t.Fatalf("put %d", res.StatusCode)
	}
	if res, _ := authJSON(t, srv.URL, http.MethodDelete, "/v1/modules/matter-clock", ""); res.StatusCode != http.StatusNotFound {
		t.Fatalf("delete %d", res.StatusCode)
	}
}

func TestModuleEgressPlacement(t *testing.T) {
	for _, egress := range []string{"proxy", "direct"} {
		t.Run(egress, func(t *testing.T) {
			engine := newFakeEngine()
			srv, _ := moduleAPI(t, engine)
			var dep ModuleDeployment
			if err := json.Unmarshal([]byte(clockDeployment("token")), &dep); err != nil {
				t.Fatal(err)
			}
			dep.Egress = egress
			body, _ := json.Marshal(dep)
			res, raw := authJSON(t, srv.URL, http.MethodPut, "/v1/modules/matter-clock", string(body))
			if egress == "direct" {
				if res.StatusCode != http.StatusBadRequest || len(engine.containers) != 0 {
					t.Fatalf("direct placement was accepted: %d %s", res.StatusCode, raw)
				}
				return
			}
			if res.StatusCode != http.StatusOK {
				t.Fatalf("%d %s", res.StatusCode, raw)
			}
			c := engine.only(t, "matter-clock")
			_, isolated := c.networks["togavsu_modules"]
			_, direct := c.networks["togavsu_default"]
			if !isolated || direct {
				t.Fatalf("networks: %v", c.networks)
			}
			created, _ := json.Marshal(c.body)
			if egress == "proxy" {
				for _, want := range []string{"HTTPS_PROXY=http://core:3128", "HTTP_PROXY=http://core:3128", "NO_PROXY=core,postgres,localhost,127.0.0.1", "https_proxy=http://core:3128", "http_proxy=http://core:3128", "no_proxy=core,postgres,localhost,127.0.0.1"} {
					if !strings.Contains(string(created), want) {
						t.Errorf("missing %s", want)
					}
				}
			} else if strings.Contains(string(created), "PROXY") {
				t.Fatalf("proxy environment for direct egress: %s", created)
			}
		})
	}
}

func TestModuleDeploymentReplacesLegacyDefaultContainer(t *testing.T) {
	engine := newFakeEngine()
	engine.containers["legacy"] = &fakeContainer{id: "legacy", name: "togavsu-mod-matter-clock", labels: map[string]string{"togavsu.module": "matter-clock"}, state: "running", networks: map[string]any{"togavsu_default": map[string]any{}}}
	srv, _ := moduleAPI(t, engine)
	res, raw := authJSON(t, srv.URL, http.MethodPut, "/v1/modules/matter-clock", clockDeployment("new-token"))
	if res.StatusCode != http.StatusOK {
		t.Fatalf("upgrade: %d %s", res.StatusCode, raw)
	}
	c := engine.only(t, "matter-clock")
	if c.id == "legacy" || len(c.networks) != 1 || c.networks["togavsu_modules"] == nil {
		t.Fatalf("replacement networks: %v", c.networks)
	}
}

// A module that declares a data folder gets one named volume there, owned by the module
// user, and keeps it through a redeploy and a container removal; only the data delete
// route removes it.
func TestModuleDataFolderIsAVolumeThatOutlivesTheContainer(t *testing.T) {
	engine := newFakeEngine()
	srv, _, storeDir := moduleAPIStore(t, engine)
	var dep ModuleDeployment
	_ = json.Unmarshal([]byte(clockDeployment("tok-synthetic-one")), &dep)
	dep.DataDir = "/data"
	raw, _ := json.Marshal(dep)
	for i := 0; i < 2; i++ {
		if res, body := authJSON(t, srv.URL, http.MethodPut, "/v1/modules/matter-clock", string(raw)); res.StatusCode != http.StatusOK {
			t.Fatalf("put %d %s", res.StatusCode, body)
		}
	}
	labels, ok := engine.volumes["togavsu_mod_matter-clock_data"]
	if !ok || len(engine.volumes) != 1 || labels["togavsu.role"] != "module-data" || labels["togavsu.module"] != "matter-clock" {
		t.Fatalf("volumes %v", engine.volumes)
	}
	c := engine.only(t, "matter-clock")
	body, _ := json.Marshal(c.body)
	for _, want := range []string{`"Binds":["togavsu_mod_matter-clock_data:/data"]`, `"togavsu.module.data_dir":"/data"`} {
		if !strings.Contains(string(body), want) {
			t.Fatalf("create body lacks %s: %s", want, body)
		}
	}
	if h := c.files["/data/"]; h == nil || h.Uid != 65532 || h.Mode != 0o700 {
		t.Fatalf("data folder owner %+v", h)
	}
	if res, body := authJSON(t, srv.URL, http.MethodDelete, "/v1/modules/matter-clock", ""); res.StatusCode != http.StatusNoContent {
		t.Fatalf("delete %d %s", res.StatusCode, body)
	}
	if len(engine.volumes) != 1 {
		t.Fatal("removing the container removed the module's data")
	}
	// The delete names the backup it relies on, and that backup must hold the
	// module's files.
	if res, body := authJSON(t, srv.URL, http.MethodDelete, "/v1/modules/matter-clock/data", ""); res.StatusCode != http.StatusBadRequest {
		t.Fatalf("delete data without a backup %d %s", res.StatusCode, body)
	}
	other := moduleBackup(t, storeDir, "docs")
	// A record that lists the module is not enough: its archive must be there.
	gone := moduleBackup(t, storeDir, "matter-clock")
	if err := os.Remove(filepath.Join(storeDir, gone+".tgbk")); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"20261211T010203Z-fedcba9876543210", other, gone} {
		if res, body := authJSON(t, srv.URL, http.MethodGet, "/v1/modules/matter-clock/data?backup="+id, ""); res.StatusCode != http.StatusConflict || !strings.Contains(string(body), "backup_lacks_module_data") {
			t.Fatalf("check data against backup %s: %d %s", id, res.StatusCode, body)
		}
		if res, body := authJSON(t, srv.URL, http.MethodDelete, "/v1/modules/matter-clock/data?backup="+id, ""); res.StatusCode != http.StatusConflict || !strings.Contains(string(body), "backup_lacks_module_data") {
			t.Fatalf("delete data against backup %s: %d %s", id, res.StatusCode, body)
		}
	}
	if len(engine.volumes) != 1 {
		t.Fatal("the volume went against a backup without its files")
	}
	good := moduleBackup(t, storeDir, "matter-clock")
	if res, body := authJSON(t, srv.URL, http.MethodGet, "/v1/modules/matter-clock/data", ""); res.StatusCode != http.StatusBadRequest {
		t.Fatalf("check data without a backup %d %s", res.StatusCode, body)
	}
	// The check opens the archive with the passphrase from the secret file, though
	// this supervisor has run no backup or restore since it started.
	if res, body := authJSON(t, srv.URL, http.MethodGet, "/v1/modules/matter-clock/data?backup="+good, ""); res.StatusCode != http.StatusNoContent {
		t.Fatalf("check data %d %s", res.StatusCode, body)
	}
	for i := 0; i < 2; i++ {
		if res, body := authJSON(t, srv.URL, http.MethodDelete, "/v1/modules/matter-clock/data?backup="+good, ""); res.StatusCode != http.StatusNoContent {
			t.Fatalf("delete data %d %s", res.StatusCode, body)
		}
	}
	if len(engine.volumes) != 0 {
		t.Fatalf("volumes %v", engine.volumes)
	}
	dep.DataDir = "/run/secrets"
	raw, _ = json.Marshal(dep)
	if res, _ := authJSON(t, srv.URL, http.MethodPut, "/v1/modules/matter-clock", string(raw)); res.StatusCode != http.StatusBadRequest {
		t.Fatalf("a data folder over the secrets was accepted: %d", res.StatusCode)
	}
}

// moduleEngine is a DockerRuntime on a fake engine holding one running module
// container with a data volume.
func moduleEngine(t *testing.T) (*DockerRuntime, *fakeEngine, *fakeContainer) {
	t.Helper()
	rt, engine, c := fakeModuleEngine()
	docker := httptest.NewServer(engine)
	t.Cleanup(docker.Close)
	rt.Client, rt.BaseURL = docker.Client(), docker.URL
	return rt, engine, c
}

func fakeModuleEngine() (*DockerRuntime, *fakeEngine, *fakeContainer) {
	engine := newFakeEngine()
	rt := &DockerRuntime{Network: "togavsu_default", ModuleNetwork: "togavsu_modules", HelperImage: "helper:synthetic"}
	c := &fakeContainer{id: "m1", name: "togavsu-mod-matter-clock", labels: map[string]string{"togavsu.module": "matter-clock"},
		files: map[string]*tar.Header{}, data: map[string]string{}, state: "running", networks: map[string]any{"togavsu_modules": map[string]any{}}}
	engine.containers[c.id] = c
	return rt, engine, c
}

func TestModuleImportReportsAModuleThatWontStartAgain(t *testing.T) {
	rt, engine, c := moduleEngine(t)
	c.failStart = true
	err := rt.ImportModuleVolume(context.Background(), "matter-clock", bytes.NewReader(nil))
	if err == nil || !strings.Contains(err.Error(), "start module matter-clock") {
		t.Fatalf("a module left stopped was reported as put back: %v", err)
	}
	for id, h := range engine.containers {
		if h.labels["togavsu.role"] == "module-data-helper" {
			t.Fatalf("helper %s left behind", id)
		}
	}
}

func TestModuleImportNamesTheModulesItStopsOnItsHelper(t *testing.T) {
	rt, engine, c := moduleEngine(t)
	if err := rt.ImportModuleVolume(context.Background(), "matter-clock", bytes.NewReader(nil)); err != nil {
		t.Fatal(err)
	}
	if c.state != "running" {
		t.Fatalf("module state %s", c.state)
	}
	// The helper is made before the module stops and says which module to start.
	var createdAt, stoppedAt = -1, -1
	for i, op := range engine.order {
		switch op {
		case "POST /containers/create":
			if createdAt < 0 {
				createdAt = i
			}
		case "POST /containers/m1/stop":
			stoppedAt = i
		}
	}
	if createdAt < 0 || stoppedAt < 0 || createdAt > stoppedAt {
		t.Fatalf("order %v", engine.order)
	}
}

func TestFreezeModulesPausesUntilThaw(t *testing.T) {
	rt, _, c := moduleEngine(t)
	thaw, err := rt.FreezeModules(context.Background(), []string{"matter-clock"})
	if err != nil {
		t.Fatal(err)
	}
	if c.state != "paused" {
		t.Fatalf("state %s", c.state)
	}
	thaw()
	thaw()
	if c.state != "running" {
		t.Fatalf("state %s", c.state)
	}
}

func TestRecoverModuleDataUndoesAnInterruptedCopy(t *testing.T) {
	rt, engine, c := moduleEngine(t)
	c.state = "exited"
	engine.volumes = map[string]map[string]string{
		"togavsu_mod_matter-clock_data": {"togavsu.role": "module-data", "togavsu.module": "matter-clock"},
		"togavsu_mod_intake_data":       {"togavsu.role": "module-data", "togavsu.module": "intake"},
		"other_mod_intake_data":         {"togavsu.role": "module-data", "togavsu.module": "intake"},
	}
	engine.containers["h1"] = &fakeContainer{id: "h1", labels: map[string]string{"togavsu.role": "module-data-helper", "togavsu.helper.module": "matter-clock",
		helperVolume: "togavsu_mod_matter-clock_data", helperRestart: "m1", helperState: testState},
		files: map[string]*tar.Header{}, data: map[string]string{}, state: "created", networks: map[string]any{}}
	// A marker naming something other than a state folder the supervisor makes
	// settles nothing.
	engine.containers["h2"] = &fakeContainer{id: "h2", labels: map[string]string{"togavsu.role": "module-data-helper", "togavsu.helper.module": "matter-clock",
		helperVolume: "togavsu_mod_matter-clock_data", helperRestart: "", helperState: ".togavsu-restore-../../etc"},
		files: map[string]*tar.Header{}, data: map[string]string{}, state: "created", networks: map[string]any{}}
	engine.containers["m2"] = &fakeContainer{id: "m2", labels: map[string]string{"togavsu.module": "intake"},
		files: map[string]*tar.Header{}, data: map[string]string{}, state: "paused", networks: map[string]any{"togavsu_modules": map[string]any{}}}
	engine.containers["m3"] = &fakeContainer{id: "m3", labels: map[string]string{"togavsu.module": "wiki"},
		files: map[string]*tar.Header{}, data: map[string]string{}, state: "exited", networks: map[string]any{"togavsu_modules": map[string]any{}}}
	// Another stack on the same engine: its helper, the module it stopped, and its
	// paused module stay as they are.
	engine.containers["oh"] = &fakeContainer{id: "oh", labels: map[string]string{"togavsu.role": "module-data-helper", "togavsu.helper.module": "intake",
		helperVolume: "other_mod_intake_data", helperRestart: "om"},
		files: map[string]*tar.Header{}, data: map[string]string{}, state: "created", networks: map[string]any{}}
	engine.containers["om"] = &fakeContainer{id: "om", labels: map[string]string{"togavsu.module": "intake"},
		files: map[string]*tar.Header{}, data: map[string]string{}, state: "exited", networks: map[string]any{"other_modules": map[string]any{}}}
	engine.containers["op"] = &fakeContainer{id: "op", labels: map[string]string{"togavsu.module": "intake"},
		files: map[string]*tar.Header{}, data: map[string]string{}, state: "paused", networks: map[string]any{"other_modules": map[string]any{}}}
	if err := rt.RecoverModuleData(context.Background(), keepNone); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(engine.steps, ","); got != "settle:"+testState {
		t.Fatalf("steps %s; the state folder the marker records is settled first, and only it", got)
	}
	if c.state != "running" || engine.containers["m2"].state != "running" {
		t.Fatalf("stopped %s, paused %s", c.state, engine.containers["m2"].state)
	}
	if engine.containers["m3"].state != "exited" {
		t.Fatal("a module stopped on purpose was started")
	}
	if _, ok := engine.containers["h1"]; ok {
		t.Fatal("helper left behind")
	}
	if _, ok := engine.containers["oh"]; !ok || engine.containers["om"].state != "exited" || engine.containers["op"].state != "paused" {
		t.Fatal("recovery touched another stack's containers")
	}
}

func TestHoldModulesStopsUntilRelease(t *testing.T) {
	rt, engine, c := moduleEngine(t)
	release, err := rt.HoldModules(context.Background(), []string{"matter-clock", "intake"})
	if err != nil {
		t.Fatal(err)
	}
	if c.state == "running" {
		t.Fatal("module still running during the hold")
	}
	var marker *fakeContainer
	for _, h := range engine.containers {
		if h.labels["togavsu.role"] == "module-data-helper" {
			marker = h
		}
	}
	if marker == nil || marker.labels[helperRestart] != "m1" || marker.labels[helperVolume] != "togavsu_mod_matter-clock_data" {
		t.Fatalf("no crash marker naming the held module: %+v", marker)
	}
	if err := release(context.Background(), nil, HoldResume); err != nil {
		t.Fatal(err)
	}
	if c.state != "running" {
		t.Fatalf("module %s after release", c.state)
	}
	if _, ok := engine.containers[marker.id]; ok {
		t.Fatal("marker left behind")
	}
}

// A module with no data volume is held like the others, behind a marker that
// mounts nothing, and the hold makes no volume for it, whether it starts again or
// stays stopped.
func TestHoldModulesHoldsAModuleWithNoVolumeWithoutMakingOne(t *testing.T) {
	for _, out := range []HoldOutcome{HoldResume, HoldKeep} {
		rt, engine, c := moduleEngine(t)
		release, err := rt.HoldModules(context.Background(), []string{"matter-clock"})
		if err != nil {
			t.Fatal(err)
		}
		if c.state == "running" {
			t.Fatal("module still running during the hold")
		}
		markers := helpersOf(engine)
		if len(markers) != 1 || markers[0].labels[helperVolume] != "togavsu_mod_matter-clock_data" {
			t.Fatalf("markers %+v", markers)
		}
		if hc, _ := markers[0].body["HostConfig"].(map[string]any); hc["Binds"] != nil {
			t.Fatalf("the marker mounts %v", hc["Binds"])
		}
		if err := release(context.Background(), nil, out); err != nil {
			t.Fatal(err)
		}
		if len(engine.volumes) != 0 {
			t.Fatalf("outcome %d made volumes %v", out, engine.volumes)
		}
		held, err := rt.HeldModules(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if out == HoldResume && (c.state != "running" || len(helpersOf(engine)) != 0 || held["matter-clock"]) {
			t.Fatalf("resume: module %s markers %d held %v", c.state, len(helpersOf(engine)), held)
		}
		if out == HoldKeep && (c.state == "running" || !held["matter-clock"]) {
			t.Fatalf("keep: module %s held %v", c.state, held)
		}
	}
}

// RunningModules names each module with a container that runs, on either network,
// once, and leaves out stopped modules and other containers.
func TestRunningModulesListsEveryRunningModule(t *testing.T) {
	rt, engine, _ := moduleEngine(t)
	engine.containers["m2"] = &fakeContainer{id: "m2", name: "togavsu-mod-intake", labels: map[string]string{"togavsu.module": "intake"}, state: "running", networks: map[string]any{"togavsu_default": map[string]any{}}}
	engine.containers["m3"] = &fakeContainer{id: "m3", name: "togavsu-mod-intake-2", labels: map[string]string{"togavsu.module": "intake"}, state: "running", networks: map[string]any{"togavsu_modules": map[string]any{}}}
	engine.containers["m4"] = &fakeContainer{id: "m4", name: "togavsu-mod-docs", labels: map[string]string{"togavsu.module": "docs"}, state: "exited", networks: map[string]any{"togavsu_modules": map[string]any{}}}
	engine.containers["c1"] = &fakeContainer{id: "c1", name: "togavsu-core", labels: map[string]string{"togavsu.role": "core"}, state: "running", networks: map[string]any{"togavsu_default": map[string]any{}}}
	got, err := rt.RunningModules(context.Background())
	if err != nil || strings.Join(got, ",") != "intake,matter-clock" {
		t.Fatalf("running %v %v", got, err)
	}
}

// A stop Docker carried out but answered as failed still counts as this hold's: the
// failed hold starts the module again rather than leave it down with no marker.
func TestHoldModulesStartsAModuleWhoseStopAnsweredLate(t *testing.T) {
	rt, engine, c := moduleEngine(t)
	c.lateStop = true
	if _, err := rt.HoldModules(context.Background(), []string{"matter-clock"}); err == nil || !strings.Contains(err.Error(), "stop module matter-clock") {
		t.Fatalf("hold %v", err)
	}
	if c.state != "running" {
		t.Fatalf("module %s after the failed hold", c.state)
	}
	for id, h := range engine.containers {
		if h.labels["togavsu.role"] == "module-data-helper" {
			t.Fatalf("marker %s left behind", id)
		}
	}
}

// A write that fails partway leaves the module's files as they were: the copy goes
// to a stage first, which is discarded, and the module starts again.
func TestModuleImportKeepsTheFilesWhenTheWriteFails(t *testing.T) {
	rt, engine, c := moduleEngine(t)
	engine.failPut = true
	err := rt.ImportModuleVolume(context.Background(), "matter-clock", bytes.NewReader(nil))
	if err == nil || !strings.Contains(err.Error(), "write module matter-clock volume") {
		t.Fatalf("import %v", err)
	}
	if got := strings.Join(engine.steps, ","); !regexp.MustCompile(`^prepare,put:` + ModuleDataMount + `/\.togavsu-restore-[0-9a-f]{32}/new,discard$`).MatchString(got) {
		t.Fatalf("steps %s; the live files must not be touched", got)
	}
	if c.state != "running" {
		t.Fatalf("module %s; its files are untouched, so it runs again", c.state)
	}
	for id, h := range engine.containers {
		if h.labels["togavsu.role"] == "module-data-helper" {
			t.Fatalf("helper %s left behind", id)
		}
	}
}

// A swap that fails leaves the files uncertain, so the module stays stopped.
func TestModuleImportLeavesAModuleStoppedWhenTheSwapFails(t *testing.T) {
	rt, engine, c := moduleEngine(t)
	engine.failStep = "swap"
	err := rt.ImportModuleVolume(context.Background(), "matter-clock", bytes.NewReader(nil))
	if err == nil || !strings.Contains(err.Error(), "swap in module matter-clock files") {
		t.Fatalf("import %v", err)
	}
	if c.state == "running" {
		t.Fatal("module started on files a failed swap left uncertain")
	}
}

// A good import writes the copy to the stage and then swaps it in.
func TestModuleImportStagesTheCopyBeforeTheSwap(t *testing.T) {
	rt, engine, c := moduleEngine(t)
	if err := rt.ImportModuleVolume(context.Background(), "matter-clock", bytes.NewReader(dataTar(t, map[string]string{"togavsu-data/a": "a"}))); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(engine.steps, ","); !regexp.MustCompile(`^prepare,put:` + ModuleDataMount + `/\.togavsu-restore-[0-9a-f]{32}/new,swap$`).MatchString(got) {
		t.Fatalf("steps %s", got)
	}
	if c.state != "running" {
		t.Fatalf("module %s", c.state)
	}
}

// An import first puts back an earlier import a dead supervisor left half done, by
// the state folder that import's marker records, and records its own on its marker.
func TestModuleImportSettlesAnEarlierImportFirst(t *testing.T) {
	rt, engine, _ := moduleEngine(t)
	engine.containers["h1"] = restartMarker("h1", "matter-clock", "")
	var state string
	engine.onCreate = func(labels map[string]string) {
		if _, ok := labels[helperRestart]; ok && labels[helperState] != testState {
			state = labels[helperState]
		}
	}
	if err := rt.ImportModuleVolume(context.Background(), "matter-clock", bytes.NewReader(dataTar(t, map[string]string{"togavsu-data/a": "a"}))); err != nil {
		t.Fatal(err)
	}
	if !validModuleState(state) {
		t.Fatalf("the import's marker records state %q", state)
	}
	want := "settle:" + testState + ",prepare,put:" + ModuleDataMount + "/" + state + "/new,swap"
	if got := strings.Join(engine.steps, ","); got != want {
		t.Fatalf("steps %s, want %s", got, want)
	}
}

// A hold's release leaves the modules it is told to keep down stopped behind a held
// marker: the next supervisor start doesn't run them. A later hold that only
// resumes leaves them stopped, a later hold that decides nothing yet leaves them
// too, and only one whose restore put back matching files and rows starts them.
func TestHoldModulesKeepsTheNamedModulesStopped(t *testing.T) {
	rt, engine, c := moduleEngine(t)
	release, err := rt.HoldModules(context.Background(), []string{"matter-clock"})
	if err != nil {
		t.Fatal(err)
	}
	if err := release(context.Background(), map[string]HoldOutcome{"matter-clock": HoldKeep}, HoldResume); err != nil {
		t.Fatal(err)
	}
	if c.state == "running" {
		t.Fatal("a module kept down was started")
	}
	held := helpersOf(engine)
	if len(held) != 1 || held[0].labels[helperHeld] != "m1" || held[0].labels[helperRestart] != "" {
		t.Fatalf("markers %+v", held)
	}
	if h, err := rt.HeldModules(context.Background()); err != nil || !h["matter-clock"] {
		t.Fatalf("held modules %v %v", h, err)
	}
	if err := rt.RecoverModuleData(context.Background(), keepNone); err != nil {
		t.Fatal(err)
	}
	if c.state == "running" || len(helpersOf(engine)) != 1 {
		t.Fatal("recovery started a module the restore kept down")
	}
	// A restore that fails before its swap, or puts back nothing for this module,
	// resumes only what it stopped itself.
	again, err := rt.HoldModules(context.Background(), []string{"matter-clock"})
	if err != nil {
		t.Fatal(err)
	}
	if err := again(context.Background(), nil, HoldLeave); err != nil {
		t.Fatal(err)
	}
	if err := again(context.Background(), nil, HoldResume); err != nil {
		t.Fatal(err)
	}
	if c.state == "running" || len(helpersOf(engine)) != 1 {
		t.Fatal("a later restore started a module an earlier one kept down")
	}
	settled, err := rt.HoldModules(context.Background(), []string{"matter-clock"})
	if err != nil {
		t.Fatal(err)
	}
	if err := settled(context.Background(), map[string]HoldOutcome{"matter-clock": HoldSettled}, HoldResume); err != nil {
		t.Fatal(err)
	}
	if c.state != "running" {
		t.Fatalf("module %s after a restore put its files back", c.state)
	}
	if left := helpersOf(engine); len(left) != 0 {
		t.Fatalf("markers left behind: %+v", left)
	}
}

// A module whose held marker won't save stays stopped: nothing later in the hold
// starts it, and its restart marker names the restore, so the next start keeps it
// stopped when that restore put the backup's database in place.
func TestHoldModulesKeepsAModuleStoppedWhenItsMarkWontSave(t *testing.T) {
	rt, engine, c := moduleEngine(t)
	release, err := rt.HoldModules(WithHoldOwner(context.Background(), "r1"), []string{"matter-clock"})
	if err != nil {
		t.Fatal(err)
	}
	engine.failCreate = func(labels map[string]string) bool { return labels[helperHeld] != "" }
	if err := release(context.Background(), nil, HoldKeep); err == nil {
		t.Fatal("a mark that didn't save wasn't reported")
	}
	if err := release(context.Background(), nil, HoldResume); err != nil {
		t.Fatal(err)
	}
	if c.state == "running" {
		t.Fatal("a later release started a module the restore kept stopped")
	}
	left := helpersOf(engine)
	if len(left) != 1 || left[0].labels[helperRestart] != "m1" || left[0].labels[helperRestore] != "r1" {
		t.Fatalf("markers %+v", left)
	}
	engine.failCreate = nil
	if err := rt.RecoverModuleData(context.Background(), func(restore string) bool { return restore == "r1" }); err != nil {
		t.Fatal(err)
	}
	if c.state == "running" {
		t.Fatal("the next start ran a module the restore kept stopped")
	}
	left = helpersOf(engine)
	if len(left) != 1 || left[0].labels[helperHeld] != "m1" {
		t.Fatalf("markers %+v", left)
	}
}

// A module stopped by a restore that didn't take effect starts at the next start.
func TestRecoverModuleDataStartsAModuleARestoreLeftUntouched(t *testing.T) {
	rt, engine, c := moduleEngine(t)
	c.state = "exited"
	m := restartMarker("h1", "matter-clock", "m1")
	m.labels[helperRestore] = "r2"
	engine.containers["h1"] = m
	if err := rt.RecoverModuleData(context.Background(), func(restore string) bool { return restore == "r1" }); err != nil {
		t.Fatal(err)
	}
	if c.state != "running" || len(helpersOf(engine)) != 0 {
		t.Fatalf("module %s, markers %+v", c.state, helpersOf(engine))
	}
}

func helpersOf(engine *fakeEngine) []*fakeContainer {
	var out []*fakeContainer
	for _, h := range engine.containers {
		if h.labels["togavsu.role"] == "module-data-helper" {
			out = append(out, h)
		}
	}
	return out
}

// testState is a state folder name as newModuleState makes them.
const testState = ".togavsu-restore-00112233445566778899aabbccddeeff"

func restartMarker(id, module, ids string) *fakeContainer {
	return &fakeContainer{id: id, labels: map[string]string{"togavsu.role": "module-data-helper", "togavsu.helper.module": module,
		helperVolume: "togavsu_mod_" + module + "_data", helperRestart: ids, helperState: testState},
		files: map[string]*tar.Header{}, data: map[string]string{}, state: "created", networks: map[string]any{}}
}

// A restore the journal can't settle, or one whose files didn't go back, leaves the
// modules it stopped stopped, behind a held marker.
func TestRecoverModuleDataKeepsModulesDownWhileTheRestoreIsUnsettled(t *testing.T) {
	rt, engine, c := moduleEngine(t)
	c.state = "exited"
	engine.containers["h1"] = restartMarker("h1", "matter-clock", "m1")
	if err := rt.RecoverModuleData(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	if c.state == "running" {
		t.Fatal("module started against a database the restore left unsettled")
	}
	left := helpersOf(engine)
	if len(left) != 1 || left[0].labels[helperHeld] != "m1" {
		t.Fatalf("markers %+v", left)
	}
}

// A volume whose half-done swap can't be undone keeps its module stopped and the
// restart marker in place for the next start.
func TestRecoverModuleDataKeepsAModuleStoppedWhenItsFilesCantBeSettled(t *testing.T) {
	rt, engine, c := moduleEngine(t)
	c.state = "exited"
	engine.failStep = "settle"
	engine.containers["h1"] = restartMarker("h1", "matter-clock", "m1")
	if err := rt.RecoverModuleData(context.Background(), keepNone); err == nil {
		t.Fatal("unsettled files not reported")
	}
	if c.state == "running" {
		t.Fatal("module started on files a half-done swap left")
	}
	if _, ok := engine.containers["h1"]; !ok {
		t.Fatal("restart marker removed")
	}
}

// A module that won't start keeps its restart marker, so the next start tries again.
func TestRecoverModuleDataKeepsTheRestartIntentWhenAStartFails(t *testing.T) {
	rt, engine, c := moduleEngine(t)
	c.state = "exited"
	c.failStart = true
	engine.containers["h1"] = restartMarker("h1", "matter-clock", "m1")
	if err := rt.RecoverModuleData(context.Background(), keepNone); err == nil {
		t.Fatal("failed start not reported")
	}
	if _, ok := engine.containers["h1"]; !ok {
		t.Fatal("restart marker removed after a failed start")
	}
}

// Docker can't pause a container it is restarting, so a backup stops it for the
// copy and starts it with the thaw.
func TestFreezeModulesStopsARestartingModule(t *testing.T) {
	rt, engine, c := moduleEngine(t)
	c.state = "restarting"
	thaw, err := rt.FreezeModules(context.Background(), []string{"matter-clock"})
	if err != nil {
		t.Fatal(err)
	}
	if c.state != "exited" {
		t.Fatalf("state %s during the copy", c.state)
	}
	if hs := helpersOf(engine); len(hs) != 1 || hs[0].labels[helperRestart] != c.id {
		t.Fatalf("no restart marker names the stopped module: %d helpers", len(hs))
	}
	thaw()
	if c.state != "running" {
		t.Fatalf("state %s after the thaw", c.state)
	}
	if len(helpersOf(engine)) != 0 {
		t.Fatal("the restart marker stayed after the thaw")
	}
}

// A supervisor that dies while a backup has a restarting module stopped starts it
// again at its next start, from the restart marker.
func TestRecoverModuleDataStartsAModuleABackupStopped(t *testing.T) {
	rt, engine, c := moduleEngine(t)
	c.state = "restarting"
	if _, err := rt.FreezeModules(context.Background(), []string{"matter-clock"}); err != nil {
		t.Fatal(err)
	}
	if err := rt.RecoverModuleData(context.Background(), keepNone); err != nil {
		t.Fatal(err)
	}
	if c.state != "running" || len(helpersOf(engine)) != 0 {
		t.Fatalf("state %s helpers %d after recovery", c.state, len(helpersOf(engine)))
	}
}

// A copy of a volume that is gone fails instead of binding a new, empty one.
func TestExportModuleVolumeRefusesAMissingVolume(t *testing.T) {
	rt, engine, _ := moduleEngine(t)
	err := rt.ExportModuleVolume(context.Background(), ModuleVolume{Module: "matter-clock", Volume: "togavsu_mod_matter-clock_data"}, io.Discard)
	if err == nil {
		t.Fatal("copied a volume that isn't there")
	}
	if len(engine.volumes) != 0 || len(helpersOf(engine)) != 0 {
		t.Fatalf("volumes %v", engine.volumes)
	}
}

// A volume with the module's data volume name that this installation didn't make
// (no module data labels, or another module's) is never written, copied or deleted.
func TestModuleVolumeRefusesAVolumeItDidntMake(t *testing.T) {
	ctx := context.Background()
	for name, labels := range map[string]map[string]string{
		"unlabeled":      nil,
		"another module": {"togavsu.role": "module-data", "togavsu.module": "docs"},
	} {
		rt, engine, c := moduleEngine(t)
		vol := rt.ModuleVolumeName("matter-clock")
		engine.volumes = map[string]map[string]string{vol: labels}
		if err := rt.ImportModuleVolume(ctx, "matter-clock", bytes.NewReader(nil)); !errors.Is(err, errForeignVolume) {
			t.Fatalf("%s: import %v", name, err)
		}
		if err := rt.ExportModuleVolume(ctx, ModuleVolume{Module: "matter-clock", Volume: vol}, io.Discard); !errors.Is(err, errForeignVolume) {
			t.Fatalf("%s: export %v", name, err)
		}
		if err := rt.RemoveModuleVolume(ctx, "matter-clock"); !errors.Is(err, errForeignVolume) {
			t.Fatalf("%s: remove %v", name, err)
		}
		if _, ok := engine.volumes[vol]; !ok || c.state != "running" || len(helpersOf(engine)) != 0 {
			t.Fatalf("%s: volumes %v state %s helpers %d", name, engine.volumes, c.state, len(helpersOf(engine)))
		}
	}
}

// A copy names the volume it reads; one that isn't the module's data volume is refused.
func TestExportModuleVolumeRefusesAnotherVolumeName(t *testing.T) {
	rt, engine, _ := moduleEngine(t)
	engine.volumes = map[string]map[string]string{"pgdata": {"togavsu.role": "module-data", "togavsu.module": "matter-clock"}}
	if err := rt.ExportModuleVolume(context.Background(), ModuleVolume{Module: "matter-clock", Volume: "pgdata"}, io.Discard); err == nil {
		t.Fatal("copied a volume by another name")
	}
}

// Deleting the data volume of a module a restore left stopped removes its held
// marker first, since the marker mounts the volume.
func TestRemoveModuleVolumeRemovesHeldMarkers(t *testing.T) {
	rt, engine, _ := moduleEngine(t)
	release, err := rt.HoldModules(context.Background(), []string{"matter-clock"})
	if err != nil {
		t.Fatal(err)
	}
	if err := release(context.Background(), map[string]HoldOutcome{"matter-clock": HoldKeep}, HoldResume); err != nil {
		t.Fatal(err)
	}
	if len(helpersOf(engine)) != 1 {
		t.Fatalf("markers %d", len(helpersOf(engine)))
	}
	if err := rt.RemoveModuleVolume(context.Background(), "matter-clock"); err != nil {
		t.Fatal(err)
	}
	if len(helpersOf(engine)) != 0 || len(engine.volumes) != 0 {
		t.Fatalf("helpers %d volumes %v", len(helpersOf(engine)), engine.volumes)
	}
}

// Installs, removals, starts and stops are refused while a backup or restore shares
// the module lifecycle lock.
func TestModuleChangesWaitForABackupOrRestore(t *testing.T) {
	rt, _, _ := moduleEngine(t)
	done := rt.ShareModules()
	again := rt.ShareModules() // a safety backup inside a restore
	if _, ok := rt.TryChangeModules(); ok {
		t.Fatal("module change allowed during a backup")
	}
	again()
	done()
	change, ok := rt.TryChangeModules()
	if !ok {
		t.Fatal("module change refused after the backup")
	}
	change()
}

// The module routes refuse as busy while a backup or restore works on module
// volumes, and work again once it is done.
func TestModuleRoutesAreBusyDuringABackup(t *testing.T) {
	engine := newFakeEngine()
	docker := httptest.NewServer(engine)
	t.Cleanup(docker.Close)
	rt := &DockerRuntime{Client: docker.Client(), BaseURL: docker.URL, Network: "togavsu_default", ModuleNetwork: "togavsu_modules"}
	srv := httptest.NewServer(NewMux("local-token", &Operations{Runtime: rt}, slog.New(slog.NewTextHandler(io.Discard, nil))))
	t.Cleanup(srv.Close)
	done := rt.ShareModules()
	for _, r := range []struct{ method, path, body string }{
		{http.MethodPut, "/v1/modules/matter-clock", clockDeployment("synthetic-token")},
		{http.MethodDelete, "/v1/modules/matter-clock", ""},
		{http.MethodDelete, "/v1/modules/matter-clock/data?backup=20261211T010203Z-0123456789abcdef", ""},
		{http.MethodPost, "/v1/modules/matter-clock/start", ""},
		{http.MethodPost, "/v1/modules/matter-clock/stop", ""},
	} {
		if res, raw := authJSON(t, srv.URL, r.method, r.path, r.body); res.StatusCode != http.StatusConflict {
			t.Fatalf("%s %s during a backup: %d %s", r.method, r.path, res.StatusCode, raw)
		}
	}
	done()
	if res, raw := authJSON(t, srv.URL, http.MethodDelete, "/v1/modules/matter-clock", ""); res.StatusCode != http.StatusNoContent {
		t.Fatalf("delete after the backup %d %s", res.StatusCode, raw)
	}
}

// keepNone starts every module a restore stopped (RecoverModuleData).
func keepNone(string) bool { return false }

// swapEngine is moduleEngine with a real folder for the module's volume holding
// the module's current files, and a record of each step the import saves.
func swapEngine(t *testing.T) (*DockerRuntime, *fakeEngine, string, *[]ModuleStep, context.Context) {
	t.Helper()
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip("no /bin/sh")
	}
	rt, engine, _ := moduleEngine(t)
	vol := filepath.Join(t.TempDir(), "vol")
	writeTree(t, vol, swapOriginals)
	engine.volDir = vol
	engine.stepPath = map[string]string{}
	var saved []ModuleStep
	ctx := WithModuleProgress(context.Background(), func(module string, s ModuleStep) error {
		if module != "matter-clock" {
			t.Errorf("step saved for %s", module)
		}
		saved = append(saved, s)
		return nil
	})
	return rt, engine, vol, &saved, ctx
}

func stepNames(saved []ModuleStep) string {
	var out []string
	for _, s := range saved {
		out = append(out, s.Step)
	}
	return strings.Join(out, ",")
}

// A swap stopped after its first move puts the module's files back at once, and
// each step is saved before it runs.
func TestModuleImportPutsBackASwapStoppedAfterItsFirstMove(t *testing.T) {
	rt, engine, vol, saved, ctx := swapEngine(t)
	engine.stepPath["swap"] = fakeMV(t, 2, true)
	err := rt.ImportModuleVolume(ctx, "matter-clock", bytes.NewReader(dataTar(t, map[string]string{"togavsu-data/a.txt": "backup a"})))
	if err == nil || !strings.Contains(err.Error(), "swap in module matter-clock files") {
		t.Fatalf("import %v", err)
	}
	if got := readTree(t, vol); !sameTree(got, swapOriginals) {
		t.Fatalf("files %s", treeNames(got))
	}
	checkLeftovers(t, vol)
	if got := stepNames(*saved); got != "prepare,write,swap,settle,settled" {
		t.Fatalf("saved steps %s", got)
	}
	if left := helpersOf(engine); len(left) != 0 {
		t.Fatalf("helpers left %+v", left)
	}
}

// A swap stopped after its first move whose files can't be put back at once keeps
// the helper that names its state folder and leaves its step open, and the
// supervisor's next start puts the files back from the restore's record even
// when that helper is gone.
func TestStartupPutsBackAModuleSwapFromTheRestoreRecord(t *testing.T) {
	rt, engine, vol, saved, ctx := swapEngine(t)
	engine.stepPath["swap"] = fakeMV(t, 2, true)
	engine.stepPath["settle"] = fakeMV(t, 1, false)
	err := rt.ImportModuleVolume(WithHoldOwner(ctx, "r1"), "matter-clock", bytes.NewReader(dataTar(t, map[string]string{"togavsu-data/a.txt": "backup a"})))
	if err == nil || !strings.Contains(err.Error(), "put back module matter-clock files") {
		t.Fatalf("import %v", err)
	}
	last := (*saved)[len(*saved)-1]
	if last.Step != moduleStepSettle || !last.open() {
		t.Fatalf("last saved step %+v", last)
	}
	if got := readTree(t, vol); sameTree(withoutState(got), swapOriginals) {
		t.Fatal("the test's swap moved nothing aside")
	}
	left := helpersOf(engine)
	if len(left) != 1 || left[0].labels[helperState] != last.State || left[0].labels[helperRestore] != "r1" {
		t.Fatalf("markers %+v", left)
	}
	// The supervisor stops here. Its next start finds the step on the restore's
	// record, though the helper is gone.
	delete(engine.containers, left[0].id)
	delete(engine.stepPath, "settle")
	// The swap helper the dead supervisor started is still running; it ends
	// before settle moves anything.
	engine.containers["left-step"] = &fakeContainer{id: "left-step", state: "running", files: map[string]*tar.Header{}, data: map[string]string{},
		labels: map[string]string{"togavsu.role": "module-data-helper", "togavsu.helper.module": "matter-clock", helperVolume: rt.ModuleVolumeName("matter-clock")}}
	settledAfter := false
	engine.onCreate = func(map[string]string) {
		_, still := engine.containers["left-step"]
		settledAfter = !still
	}
	dir := t.TempDir()
	j := OpenJournal(filepath.Join(dir, "restore-journal.jsonl"))
	rec := journalRecord{Record: RestoreRecord{ID: "r1", Status: "completed"}, Phase: phaseCompleted,
		ModuleSteps: map[string]ModuleStep{"matter-clock": last}}
	if err := j.Put(rec); err != nil {
		t.Fatal(err)
	}
	o := &Operations{Runtime: rt, Journal: j}
	o.recoverModules(context.Background())
	if got := readTree(t, vol); !sameTree(got, swapOriginals) {
		t.Fatalf("files after the next start %s", treeNames(got))
	}
	if !settledAfter {
		t.Fatal("settle ran while the dead supervisor's swap helper was still there")
	}
	checkLeftovers(t, vol)
	got, _, err := j.Latest("r1")
	if err != nil {
		t.Fatal(err)
	}
	if s := got.ModuleSteps["matter-clock"]; s.Step != moduleStepSettled || s.open() {
		t.Fatalf("step after the next start %+v", s)
	}
	if open, err := j.OpenModuleSteps(); err != nil || len(open) != 0 {
		t.Fatalf("open steps %v %v", open, err)
	}
}

// A good import saves each step and ends at done.
func TestModuleImportSavesEachStepBeforeItRuns(t *testing.T) {
	rt, _, vol, saved, ctx := swapEngine(t)
	if err := rt.ImportModuleVolume(ctx, "matter-clock", bytes.NewReader(dataTar(t, map[string]string{"togavsu-data/a.txt": "backup a"}))); err != nil {
		t.Fatal(err)
	}
	if got := readTree(t, vol); !sameTree(got, map[string]string{"a.txt": "backup a"}) {
		t.Fatalf("files %s", treeNames(got))
	}
	if got := stepNames(*saved); got != "prepare,write,swap,done" {
		t.Fatalf("saved steps %s", got)
	}
	for _, s := range *saved {
		if s.State != (*saved)[0].State || !validModuleState(s.State) {
			t.Fatalf("steps name folders %+v", *saved)
		}
	}
}

// A step that can't be saved doesn't run: the module's files stay as they were.
func TestModuleImportStopsWhenAStepCantBeSaved(t *testing.T) {
	rt, engine, vol, _, _ := swapEngine(t)
	ctx := WithModuleProgress(context.Background(), func(_ string, s ModuleStep) error {
		if s.Step == moduleStepSwap {
			return errors.New("disk full")
		}
		return nil
	})
	err := rt.ImportModuleVolume(ctx, "matter-clock", bytes.NewReader(dataTar(t, map[string]string{"togavsu-data/a.txt": "backup a"})))
	if err == nil || !strings.Contains(err.Error(), "save module matter-clock restore step swap") {
		t.Fatalf("import %v", err)
	}
	if got := readTree(t, vol); !sameTree(got, swapOriginals) {
		t.Fatalf("files %s", treeNames(got))
	}
	checkLeftovers(t, vol)
	for _, s := range engine.steps {
		if s == "swap" {
			t.Fatal("swap ran without its step saved")
		}
	}
}

// The admin's start of a module a restore kept stopped ends the hold, so a later
// backup doesn't record the module as stopped on purpose.
func TestStartModuleEndsARestoreHold(t *testing.T) {
	rt, engine, c := moduleEngine(t)
	c.state = "exited"
	engine.containers["h1"] = &fakeContainer{id: "h1", labels: map[string]string{"togavsu.role": "module-data-helper", "togavsu.helper.module": "matter-clock",
		helperVolume: "togavsu_mod_matter-clock_data", helperHeld: "m1"}, files: map[string]*tar.Header{}, data: map[string]string{}, state: "created", networks: map[string]any{}}
	if held, err := rt.HeldModules(context.Background()); err != nil || !held["matter-clock"] {
		t.Fatalf("held %v %v", held, err)
	}
	if err := rt.StartModule(context.Background(), "matter-clock"); err != nil {
		t.Fatal(err)
	}
	if c.state != "running" {
		t.Fatalf("module %s", c.state)
	}
	if held, err := rt.HeldModules(context.Background()); err != nil || len(held) != 0 {
		t.Fatalf("held after the start %v %v", held, err)
	}
}

func TestStartModuleRefusesUnsettledVolumeSwap(t *testing.T) {
	rt, engine, c := moduleEngine(t)
	c.state = "exited"
	engine.containers["h1"] = restartMarker("h1", "matter-clock", "m1")
	if err := rt.StartModule(context.Background(), "matter-clock"); !errors.Is(err, ErrBusy) {
		t.Fatalf("start with unsettled volume: %v", err)
	}
	if c.state != "exited" || engine.containers["h1"] == nil {
		t.Fatal("start changed the container or its recovery marker")
	}
}

func TestRecoverPreparedModuleChecksIdentityAndHold(t *testing.T) {
	rt, engine, c := preparedModuleEngine()
	dep := ModuleDeployment{Module: "matter-clock", Version: "1", Image: "clock", Digest: "sha256:" + strings.Repeat("a", 64), Port: 8080, Egress: "proxy", DataDir: "/var/lib/clock"}
	c.body = map[string]any{"Image": ModuleImageRef(dep.Image, dep.Digest)}
	c.labels["togavsu.role"] = "module"
	c.labels["togavsu.module.version"] = dep.Version
	c.labels[moduleDeploymentLabel] = deploymentFingerprint(dep.Secrets)
	c.labels["togavsu.module.data_dir"] = dep.DataDir
	c.state = "exited"
	ctx := context.Background()
	other := dep
	other.Version = "2"
	if err := rt.RecoverPreparedModule(ctx, other); err == nil || c.state != "exited" {
		t.Fatal("recovered a mismatched deployment")
	}
	engine.containers["h1"] = &fakeContainer{id: "h1", labels: map[string]string{"togavsu.role": "module-data-helper", "togavsu.helper.module": dep.Module, helperVolume: "togavsu_mod_matter-clock_data", helperHeld: "m1"}, state: "created", networks: map[string]any{}}
	if err := rt.RecoverPreparedModule(ctx, dep); err == nil || c.state != "exited" {
		t.Fatal("recovered a restore-held deployment")
	}
	delete(engine.containers, "h1")
	if err := rt.RecoverPreparedModule(ctx, dep); err != nil || c.state != "running" {
		t.Fatalf("recovery: %v, %s", err, c.state)
	}
}

func TestRecoverPreparedModuleVerifiesLegacyCredentials(t *testing.T) {
	rt, engine, c := preparedModuleEngine()
	dep := ModuleDeployment{Module: "matter-clock", Version: "1", Image: "clock", Digest: "sha256:" + strings.Repeat("a", 64), Port: 8080, Egress: "proxy",
		Secrets: map[string]string{"togavsu_db_password": "synthetic-current"}}
	c.body = map[string]any{"Image": ModuleImageRef(dep.Image, dep.Digest)}
	c.labels["togavsu.role"] = "module"
	c.labels["togavsu.module.version"] = dep.Version
	c.state = "exited"
	p := ModuleSecretsDir + "/togavsu_db_password"
	ctx := context.Background()
	refuse := func() {
		t.Helper()
		if err := rt.RecoverPreparedModule(ctx, dep); !errors.Is(err, ErrBusy) || c.state != "exited" {
			t.Fatalf("recovery should leave container stopped: %v, %s", err, c.state)
		}
	}
	refuse() // missing credentials
	c.files[p] = &tar.Header{Typeflag: tar.TypeReg, Size: int64(len(dep.Secrets["togavsu_db_password"]))}
	c.data[p] = "synthetic-outdate"
	refuse()
	c.data[p] = dep.Secrets["togavsu_db_password"]
	c.labels[moduleDeploymentLabel] = "different-fingerprint"
	refuse()
	delete(c.labels, moduleDeploymentLabel)
	c.labels["togavsu.module.version"] = "different-version"
	refuse()
	c.labels["togavsu.module.version"] = dep.Version
	engine.containers["h1"] = &fakeContainer{id: "h1", labels: map[string]string{
		"togavsu.role": "module-data-helper", "togavsu.helper.module": dep.Module,
		helperVolume: rt.ModuleVolumeName(dep.Module), helperHeld: c.id,
	}, state: "created"}
	refuse()
	delete(engine.containers, "h1")
	if err := rt.RecoverPreparedModule(ctx, dep); err != nil || c.state != "running" {
		t.Fatalf("verified legacy deployment was not recovered: %v, %s", err, c.state)
	}
}

type fakeEngineTransport struct{ engine *fakeEngine }

func (f fakeEngineTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	w := httptest.NewRecorder()
	f.engine.ServeHTTP(w, r)
	return w.Result(), nil
}

func preparedModuleEngine() (*DockerRuntime, *fakeEngine, *fakeContainer) {
	rt, engine, c := fakeModuleEngine()
	rt.Client = &http.Client{Transport: fakeEngineTransport{engine}}
	rt.BaseURL = "http://docker.invalid"
	return rt, engine, c
}

type lostModuleStopReply struct {
	next http.RoundTripper
	lost bool
}

func (f *lostModuleStopReply) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := f.next.RoundTrip(r)
	if err == nil && !f.lost && r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/containers/m1/stop") {
		f.lost = true
		_ = resp.Body.Close()
		return nil, io.ErrUnexpectedEOF
	}
	return resp, err
}

func TestFreezeModulesReconcilesALostStopAcknowledgement(t *testing.T) {
	for _, failStart := range []bool{false, true} {
		name := "starts immediately"
		if failStart {
			name = "restarts from durable marker"
		}
		t.Run(name, func(t *testing.T) {
			rt, engine, c := preparedModuleEngine()
			c.state, c.failStart = "restarting", failStart
			rt.Client.Transport = &lostModuleStopReply{next: rt.Client.Transport}
			if _, err := rt.FreezeModules(t.Context(), []string{"matter-clock"}); !errors.Is(err, io.ErrUnexpectedEOF) {
				t.Fatalf("backup did not report the lost stop reply: %v", err)
			}
			if failStart {
				helpers := helpersOf(engine)
				if c.state != "exited" || len(helpers) != 1 || helpers[0].labels[helperRestart] != c.id {
					t.Fatalf("lost restart intent: state=%s markers=%v", c.state, helpers)
				}
				c.failStart = false
				if err := rt.RecoverModuleData(t.Context(), keepNone); err != nil {
					t.Fatal(err)
				}
			}
			if c.state != "running" || len(helpersOf(engine)) != 0 {
				t.Fatalf("state=%s markers=%d", c.state, len(helpersOf(engine)))
			}
		})
	}
}

func TestIntentionalStopRetiresBackupRestartMarker(t *testing.T) {
	rt, engine, c := preparedModuleEngine()
	c.state, c.lateStop, c.failStart = "restarting", true, true
	if _, err := rt.FreezeModules(t.Context(), []string{"matter-clock"}); err == nil || len(helpersOf(engine)) != 1 {
		t.Fatalf("ambiguous freeze stop: %v", err)
	}
	c.failStart = false
	if err := rt.StopModule(t.Context(), "matter-clock"); err != nil {
		t.Fatal(err)
	}
	if err := rt.RecoverModuleData(t.Context(), keepNone); err != nil {
		t.Fatal(err)
	}
	if c.state != "exited" || len(helpersOf(engine)) != 0 {
		t.Fatalf("intentional stop was lost: state=%s markers=%d", c.state, len(helpersOf(engine)))
	}
}
