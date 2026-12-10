package supervisor

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

const testModuleDigest = "sha256:1111111111111111111111111111111111111111111111111111111111111111"

// fakeEngine is a minimal Docker engine for module containers: image inspect and pull,
// create, archive upload, list by label, start, stop and remove.
type fakeEngine struct {
	mu         sync.Mutex
	images     map[string]bool
	pulled     []string
	containers map[string]*fakeContainer
	order      []string
	failPut    bool
	failLogs   bool
	next       int
	volumes    map[string]map[string]string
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
	// logs are the lines GET .../logs returns, as stdout frames, or as plain text
	// when tty is set.
	logs []string
	tty  bool
	// badLogs sends one good frame and then bytes that aren't a frame.
	badLogs bool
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
			if c.name == name {
				http.Error(w, "name in use", http.StatusConflict)
				return
			}
		}
		e.next++
		id := "c" + string(rune('0'+e.next))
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
				out = append(out, map[string]any{"Id": c.id, "Names": []string{"/" + c.name}, "Labels": c.labels, "State": c.state,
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
			http.Error(w, "no such container", http.StatusNotFound)
			return
		}
		switch {
		case r.Method == http.MethodDelete && action == "":
			delete(e.containers, id)
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPut && action == "archive":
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
			_ = json.NewEncoder(w).Encode(map[string]any{"Id": c.id, "Name": "/" + c.name,
				"State": map[string]any{"Status": c.state, "Running": c.state == "running"}, "Config": map[string]any{"Tty": c.tty},
				"NetworkSettings": map[string]any{"Networks": c.networks}})
		case r.Method == http.MethodPost && action == "pause":
			c.state = "paused"
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPost && action == "unpause":
			c.state = "running"
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPost && action == "wait":
			c.state = "exited"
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
			if c.state != "running" {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			c.state = "exited"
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
	docker := httptest.NewServer(engine)
	t.Cleanup(docker.Close)
	rt := &DockerRuntime{Client: docker.Client(), BaseURL: docker.URL, Network: "togavsu_default", ModuleNetwork: "togavsu_modules"}
	var logs bytes.Buffer
	log := slog.New(ScrubHandler{Next: slog.NewTextHandler(&logs, nil)})
	srv := httptest.NewServer(NewMux("local-token", &Operations{Runtime: rt}, log))
	t.Cleanup(srv.Close)
	return srv, &logs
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
		`"NetworkMode":"togavsu_modules"`, `"togavsu.role":"module"`, `"togavsu.module.version":"1.0.0"`, `"CapDrop":["ALL"]`, `"8080/tcp"`} {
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
	srv, _ := moduleAPI(t, engine)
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
	for i := 0; i < 2; i++ {
		if res, body := authJSON(t, srv.URL, http.MethodDelete, "/v1/modules/matter-clock/data", ""); res.StatusCode != http.StatusNoContent {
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
	engine := newFakeEngine()
	docker := httptest.NewServer(engine)
	t.Cleanup(docker.Close)
	rt := &DockerRuntime{Client: docker.Client(), BaseURL: docker.URL, Network: "togavsu_default", ModuleNetwork: "togavsu_modules", HelperImage: "helper:synthetic"}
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
		helperVolume: "togavsu_mod_matter-clock_data", helperRestart: "m1"},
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
	if err := rt.RecoverModuleData(context.Background()); err != nil {
		t.Fatal(err)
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
	if err := release(context.Background()); err != nil {
		t.Fatal(err)
	}
	if c.state != "running" {
		t.Fatalf("module %s after release", c.state)
	}
	if _, ok := engine.containers[marker.id]; ok {
		t.Fatal("marker left behind")
	}
}
