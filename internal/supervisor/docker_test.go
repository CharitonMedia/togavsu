package supervisor

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestDockerStartAndMissingHealth(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/v1.44/containers/json", func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Query().Get("filters"), "togavsu.helper.module=clock") {
			_, _ = io.WriteString(w, "[]")
			return
		}
		if !strings.Contains(r.URL.Query().Get("filters"), "togavsu.module=clock") {
			http.Error(w, "filter", 400)
			return
		}
		_ = json.NewEncoder(w).Encode([]map[string]any{{
			"Id": "mod1", "Names": []string{"/clock"}, "Image": "clock:1", "State": "exited",
			"NetworkSettings": map[string]any{"Networks": map[string]any{"togavsu_default": map[string]any{}}},
		}})
	})
	started := false
	mux.HandleFunc("/v1.44/containers/mod1/start", func(w http.ResponseWriter, r *http.Request) {
		started = true
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/v1.44/containers/mod1/json", func(w http.ResponseWriter, r *http.Request) {
		state := "exited"
		if started {
			state = "running"
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"State":  map[string]any{"Status": state},
			"Config": map[string]any{"Labels": map[string]string{"togavsu.module": "clock"}},
		})
	})
	mux.HandleFunc("/v1.44/containers/create", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("name") != "togavsu-core-next" {
			http.Error(w, "name", 400)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"Id": "new"})
	})
	mux.HandleFunc("/v1.44/containers/new/start", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(204)
	})
	mux.HandleFunc("/v1.44/containers/new/json", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"State": map[string]any{"Status": "running", "Health": map[string]any{"Status": "none"}}})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	rt := &DockerRuntime{Client: srv.Client(), BaseURL: srv.URL, Network: "togavsu_default", ModuleNetwork: "togavsu_modules"}
	if err := rt.StartModule(context.Background(), "clock"); err != nil {
		t.Fatal(err)
	}
	if err := rt.StartModule(context.Background(), "Not_Valid"); err == nil {
		t.Fatal("accepted module name")
	}
	info, err := rt.StartCore(context.Background(), "togavsu-core:1.2.0", "togavsu-core-next")
	if err != nil {
		t.Fatal(err)
	}
	err = rt.WaitHealthy(context.Background(), info.ID, time.Second)
	if err == nil || !strings.Contains(err.Error(), "no health check") {
		t.Fatalf("got %v", err)
	}
}

func TestReadDockerLog(t *testing.T) {
	frame := make([]byte, 8+4)
	binary.BigEndian.PutUint32(frame[4:8], 4)
	copy(frame[8:], []byte("true"))
	got, err := ReadDockerLog(bytes.NewReader(frame))
	if err != nil || got != "true" {
		t.Fatalf("%q %v", got, err)
	}
}

func TestStartCoreReproducesComposeSpec(t *testing.T) {
	var created map[string]any
	var pulled string
	mux := http.NewServeMux()
	mux.HandleFunc("/v1.44/images/create", func(w http.ResponseWriter, r *http.Request) {
		pulled = r.URL.Query().Get("fromImage")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("{\"status\":\"Status: downloaded\"}\n"))
	})
	mux.HandleFunc("/v1.44/containers/create", func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&created); err != nil {
			t.Fatal(err)
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"Id": "created"})
	})
	mux.HandleFunc("/v1.44/containers/created/start", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	image := testReleaseImage
	t.Setenv("TOGAVSU_DOMAIN", "firm.example")
	rt := &DockerRuntime{Client: srv.Client(), BaseURL: srv.URL, Network: "togavsu_default", ModuleNetwork: "togavsu_modules", CategoryModelNetwork: "togavsu_decision_private"}
	if err := rt.Pull(context.Background(), image); err != nil {
		t.Fatal(err)
	}
	if pulled != image {
		t.Fatalf("pulled %q", pulled)
	}
	if _, err := rt.StartCore(context.Background(), image, "togavsu-core-abc"); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(created)
	if err != nil {
		t.Fatal(err)
	}
	body := string(raw)
	endpoints := created["NetworkingConfig"].(map[string]any)["EndpointsConfig"].(map[string]any)
	if _, ok := endpoints["togavsu_decision_private"]; !ok || len(endpoints) != 3 {
		t.Fatalf("replacement core networks: %v", endpoints)
	}
	for _, want := range []string{
		"TOGAVSU_DOMAIN=firm.example",
		"SUPERVISOR_URL=http://supervisor:8081",
		"togavsu_appsecrets:/appsecrets:ro",
		"togavsu_backupkey:/backupkey",
		"65532:65532",
		"unless-stopped",
		`"togavsu_modules":{"Aliases":["core","togavsu-core-modules"]}`,
		`"togavsu_default":{}`,
		image,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("create body missing %s: %s", want, body)
		}
	}
	// A replacement core never mounts the superuser URL (PRD section 6, AC-006).
	for _, banned := range []string{"FIELD_KEY_FILE", "DATABASE_URL_FILE", "SUPERVISOR_TOKEN_FILE", "postgres://", "adminsecrets", "ADMIN_DATABASE"} {
		if strings.Contains(body, banned) {
			t.Fatalf("create body carried %s: %s", banned, body)
		}
	}
}

func TestCoreEnvPassesHTTPSPort(t *testing.T) {
	t.Setenv("TOGAVSU_DOMAIN", "firm.example")
	t.Setenv("TOGAVSU_HTTPS_PORT", "8443")
	got := strings.Join(CoreEnv(), "\n")
	if !strings.Contains(got, "TOGAVSU_HTTPS_PORT=8443") {
		t.Fatalf("CoreEnv omitted the HTTPS host port: %s", got)
	}
}

func TestPullConsumesStream(t *testing.T) {
	image := testReleaseImage
	t.Run("delayed completion", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("{\"status\":\"Pulling fs layer\"}\n"))
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			time.Sleep(200 * time.Millisecond)
			_, _ = w.Write([]byte("{\"status\":\"Status: downloaded\"}\n"))
		}))
		defer srv.Close()
		start := time.Now()
		err := (&DockerRuntime{Client: srv.Client(), BaseURL: srv.URL}).Pull(context.Background(), image)
		if err != nil {
			t.Fatal(err)
		}
		if time.Since(start) < 200*time.Millisecond {
			t.Fatal("returned before the stream finished")
		}
	})
	t.Run("http 200 error", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("{\"error\":\"manifest unknown\"}\n"))
		}))
		defer srv.Close()
		err := (&DockerRuntime{Client: srv.Client(), BaseURL: srv.URL}).Pull(context.Background(), image)
		if err == nil || !strings.Contains(err.Error(), "manifest unknown") {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("truncated stream", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"status":"Pulling`))
		}))
		defer srv.Close()
		err := (&DockerRuntime{Client: srv.Client(), BaseURL: srv.URL}).Pull(context.Background(), image)
		if err == nil || !strings.Contains(err.Error(), "ended early") {
			t.Fatalf("got %v", err)
		}
	})
}

func TestStartIsIdempotentWhenDockerSaysAlreadyRunning(t *testing.T) {
	var starts int
	mux := http.NewServeMux()
	mux.HandleFunc("/v1.44/containers/core-1/start", func(w http.ResponseWriter, r *http.Request) {
		starts++
		w.WriteHeader(http.StatusNotModified)
	})
	mux.HandleFunc("/v1.44/containers/core-1/json", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"Id": "core-1", "Name": "/core",
			"State": map[string]any{"Status": "running", "Running": true},
		})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	rt := &DockerRuntime{Client: srv.Client(), BaseURL: srv.URL}
	if err := rt.Start(context.Background(), "core-1"); err != nil {
		t.Fatal(err)
	}
	if starts != 1 {
		t.Fatalf("starts %d", starts)
	}
	info, err := rt.Inspect(context.Background(), "core-1")
	if err != nil || !info.Running || info.State != "running" {
		t.Fatalf("%+v %v", info, err)
	}
}

func TestDockerListReadsComposeNetworkAlias(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/v1.44/containers/json", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`[{"Id":"abc","Names":["/togavsu-core-1"],"Image":"togavsu-core:local","Labels":{"togavsu.role":"core"},"State":"running","NetworkSettings":{"Networks":{"togavsu_default":{"Aliases":["core","togavsu-core-1"],"DNSNames":["core"]}}}}]`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	cores, err := (&DockerRuntime{Client: srv.Client(), BaseURL: srv.URL, Network: "togavsu_default"}).ListCores(context.Background())
	if err != nil || len(cores) != 1 || cores[0].Name != "togavsu-core-1" || !containerMatchesHost(cores[0], "core") {
		t.Fatalf("%+v %v", cores, err)
	}
}

// The engine's container list (Docker 29 here) returns null Aliases and DNSNames; the
// alias Caddy dials is only in inspect. A failed inspect fails the list.
func TestDockerListInspectsWhenListOmitsAliases(t *testing.T) {
	inspectFails := false
	mux := http.NewServeMux()
	mux.HandleFunc("/v1.44/containers/json", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`[{"Id":"abc","Names":["/upd-load-core-1"],"Image":"upd-core:1.0.0","Labels":{"togavsu.role":"core","togavsu.version":"1.0.0"},"State":"running","NetworkSettings":{"Networks":{"upd-load_default":{"Aliases":null,"DNSNames":null}}}}]`))
	})
	mux.HandleFunc("/v1.44/containers/abc/json", func(w http.ResponseWriter, r *http.Request) {
		if inspectFails {
			http.Error(w, "engine down", http.StatusInternalServerError)
			return
		}
		_, _ = w.Write([]byte(`{"Id":"abc","Name":"/upd-load-core-1","State":{"Status":"running","Running":true},"NetworkSettings":{"Networks":{"upd-load_default":{"Aliases":["upd-load-core-1","core"],"DNSNames":["upd-load-core-1","core","abc"]}}}}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	rt := &DockerRuntime{Client: srv.Client(), BaseURL: srv.URL, Network: "upd-load_default"}
	cores, err := rt.ListCores(context.Background())
	if err != nil || len(cores) != 1 || !containerMatchesHost(cores[0], "core") || versionOf(cores[0]) != "1.0.0" {
		t.Fatalf("%+v %v", cores, err)
	}
	inspectFails = true
	if cores, err := rt.ListCores(context.Background()); err == nil {
		t.Fatalf("list without aliases succeeded on a failed inspect: %+v", cores)
	}
}

func TestStaleHealthDoesNotCountAsServing(t *testing.T) {
	for _, status := range []string{"exited", "paused", "dead"} {
		t.Run(status, func(t *testing.T) {
			mux := http.NewServeMux()
			mux.HandleFunc("/v1.44/containers/core-1/json", func(w http.ResponseWriter, r *http.Request) {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"Id": "core-1", "State": map[string]any{
						"Status": status, "Running": false,
						"Health": map[string]any{"Status": "healthy"},
					},
				})
			})
			srv := httptest.NewServer(mux)
			defer srv.Close()
			err := (&DockerRuntime{Client: srv.Client(), BaseURL: srv.URL, Network: "togavsu_default"}).WaitHealthy(context.Background(), "core-1", time.Second)
			if err == nil || !strings.Contains(err.Error(), status) {
				t.Fatalf("stale health was accepted: %v", err)
			}
		})
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/v1.44/containers/core-1/json", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"Id": "core-1", "State": map[string]any{
				"Status": "running", "Running": true,
				"Health": map[string]any{"Status": "healthy"},
			},
		})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	if err := (&DockerRuntime{Client: srv.Client(), BaseURL: srv.URL, Network: "togavsu_default"}).WaitHealthy(context.Background(), "core-1", time.Second); err != nil {
		t.Fatal(err)
	}
}

func TestListCoresStayOnTheInstallationNetwork(t *testing.T) {
	var filters string
	mux := http.NewServeMux()
	mux.HandleFunc("/v1.44/containers/json", func(w http.ResponseWriter, r *http.Request) {
		filters = r.URL.Query().Get("filters")
		_, _ = w.Write([]byte(`[
			{"Id":"ours","Names":["/togavsu-core-1"],"Labels":{"togavsu.role":"core"},"State":"running","NetworkSettings":{"Networks":{"firm-a":{"Aliases":["core"],"DNSNames":["core"]}}}},
			{"Id":"theirs","Names":["/other-core-1"],"Labels":{"togavsu.role":"core"},"State":"running","NetworkSettings":{"Networks":{"firm-b":{"Aliases":["core"],"DNSNames":["core"]}}}}
		]`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	rt := &DockerRuntime{Client: srv.Client(), BaseURL: srv.URL, Network: "firm-a"}
	cores, err := rt.ListCores(context.Background())
	if err != nil || len(cores) != 1 || cores[0].ID != "ours" {
		t.Fatalf("list %+v %v", cores, err)
	}
	all, err := rt.ListAllCores(context.Background())
	if err != nil || len(all) != 1 || all[0].ID != "ours" {
		t.Fatalf("all %+v %v", all, err)
	}
	if !strings.Contains(filters, "firm-a") || !strings.Contains(filters, "togavsu.role=core") {
		t.Fatalf("filters %s", filters)
	}
	if _, err := (&DockerRuntime{Client: srv.Client(), BaseURL: srv.URL}).ListCores(context.Background()); err == nil {
		t.Fatal("unscoped discovery was allowed")
	}
}

func TestMigratorPullsBeforeCreate(t *testing.T) {
	var order []string
	mux := http.NewServeMux()
	mux.HandleFunc("/v1.44/images/create", func(w http.ResponseWriter, r *http.Request) {
		order = append(order, "pull")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("{\"status\":\"Status: downloaded\"}\n"))
	})
	mux.HandleFunc("/v1.44/containers/create", func(w http.ResponseWriter, r *http.Request) {
		order = append(order, "create")
		if len(order) == 0 || order[0] != "pull" {
			t.Fatal("create ran before pull")
		}
		var body struct {
			Cmd []string `json:"Cmd"`
			Env []string `json:"Env"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if len(body.Cmd) != 1 || body.Cmd[0] != "migrate" {
			t.Fatalf("migrate command %v", body.Cmd)
		}
		// The entrypoint exports TOGAVSU_DATABASE_URL from the secret volume.
		// Neither URL name may be passed in the container environment.
		for _, kv := range body.Env {
			if strings.HasPrefix(kv, "DATABASE_URL=") || strings.HasPrefix(kv, "TOGAVSU_DATABASE_URL=") {
				t.Fatalf("database URL in migrate env: %q", kv)
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"Id": "mig"})
	})
	mux.HandleFunc("/v1.44/containers/mig/start", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/v1.44/containers/mig/wait", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]int{"StatusCode": 0})
	})
	mux.HandleFunc("/v1.44/containers/mig/logs", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("migrated=false"))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	ran, err := (DockerMigrator{Docker: &DockerRuntime{Client: srv.Client(), BaseURL: srv.URL}}).Apply(context.Background(), testReleaseImage)
	if err != nil || ran {
		t.Fatalf("ran %v err %v order %v", ran, err, order)
	}
	if len(order) < 2 || order[0] != "pull" || order[1] != "create" {
		t.Fatalf("order %v", order)
	}
}

func TestStalledInspectRespectsHealthTimeout(t *testing.T) {
	stall := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hj, ok := w.(http.Hijacker)
		if !ok {
			http.Error(w, "no hijack", http.StatusInternalServerError)
			return
		}
		conn, buf, err := hj.Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		_, _ = io.Copy(io.Discard, buf)
		one := make([]byte, 1)
		_, _ = conn.Read(one)
	}))
	defer stall.Close()
	rt := &DockerRuntime{Client: &http.Client{}, BaseURL: stall.URL, Network: "togavsu_default"}
	start := time.Now()
	err := rt.WaitHealthy(context.Background(), "core-1", 200*time.Millisecond)
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("health wait held the caller for %s", elapsed)
	}
	if err == nil || !errors.Is(err, ErrHealth) || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("stalled inspect = %v", err)
	}
}

func TestStalledMigrationWaitFailsUncertain(t *testing.T) {
	old := dockerWaitLimit
	dockerWaitLimit = 200 * time.Millisecond
	t.Cleanup(func() { dockerWaitLimit = old })
	stallWait := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "/images/create"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte("{\"status\":\"Status: downloaded\"}\n"))
		case strings.HasSuffix(r.URL.Path, "/create"):
			_ = json.NewEncoder(w).Encode(map[string]string{"Id": "mig"})
		case strings.HasSuffix(r.URL.Path, "/start"), strings.HasSuffix(r.URL.Path, "/stop"), r.Method == http.MethodDelete:
			w.WriteHeader(http.StatusNoContent)
		case strings.HasSuffix(r.URL.Path, "/json"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Id": "mig", "State": map[string]any{"Status": "running", "Running": true},
			})
		case strings.HasSuffix(r.URL.Path, "/wait"):
			hj, ok := w.(http.Hijacker)
			if !ok {
				http.Error(w, "no hijack", http.StatusInternalServerError)
				return
			}
			conn, buf, err := hj.Hijack()
			if err != nil {
				return
			}
			defer conn.Close()
			_, _ = io.Copy(io.Discard, buf)
			one := make([]byte, 1)
			_, _ = conn.Read(one)
		default:
			http.NotFound(w, r)
		}
	}))
	defer stallWait.Close()
	start := time.Now()
	st, err := (DockerMigrator{Docker: &DockerRuntime{Client: &http.Client{}, BaseURL: stallWait.URL}}).RunMigration(context.Background(), testReleaseImage, "togavsu-migrate-once", nil)
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("migration wait held the caller for %s", elapsed)
	}
	if !st.CleanupPending || !errors.Is(err, ErrMigrationUnknown) {
		t.Fatalf("stalled wait %+v %v", st, err)
	}
}

func TestTwoComposeProjectsStaySeparate(t *testing.T) {
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("Docker is unavailable; project compose configuration requires Docker")
	}
	compose := filepath.Join("..", "..", "compose.yaml")
	if _, err := os.Stat(compose); err != nil {
		t.Fatal(err)
	}
	suffix := strings.ToLower(rand.Text())
	projects := []string{"togavsu-test-a-" + suffix, "togavsu-test-b-" + suffix}
	for _, project := range projects {
		out, err := exec.Command("sudo", "docker", "compose", "-p", project, "-f", compose, "config").CombinedOutput()
		if err != nil {
			t.Fatalf("%s config: %v %s", project, err, out)
		}
		text := string(out)
		for _, want := range []string{
			"TOGAVSU_PROJECT: " + project,
			"TOGAVSU_DOCKER_NETWORK: " + project + "_default",
			"TOGAVSU_MODULE_NETWORK: " + project + "_modules",
			"TOGAVSU_CATEGORY_MODEL_NETWORK: " + project + "_decision_private",
			"name: " + project + "_decision_private",
			"name: " + project + "_modules",
			"TOGAVSU_APPSECRETS_VOLUME: " + project + "_appsecrets",
			"name: " + project + "_appsecrets",
			"name: " + project + "_default",
		} {
			if !strings.Contains(text, want) {
				t.Fatalf("%s config missing %s", project, want)
			}
		}
		if strings.Contains(text, "togavsu_default") || strings.Contains(text, "togavsu_appsecrets") {
			t.Fatalf("%s config still names the default installation:\n%s", project, text)
		}
		cfg, err := LoadFrom(func(k string) string {
			switch k {
			case "SUPERVISOR_TOKEN":
				return "token"
			case "TOGAVSU_PROJECT":
				return project
			case "TOGAVSU_MODULE_NETWORK":
				return project + "_modules"
			case "TOGAVSU_CATEGORY_MODEL_NETWORK":
				return project + "_decision_private"
			case "TOGAVSU_DOCKER_NETWORK":
				return project + "_default"
			case "TOGAVSU_APPSECRETS_VOLUME":
				return project + "_appsecrets"
			case "TOGAVSU_CORE_DATA_VOLUME":
				return project + "_core_data"
			default:
				return ""
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Project != project || cfg.ModuleNetwork != project+"_modules" || cfg.CategoryModelNetwork != project+"_decision_private" || cfg.DockerNetwork != project+"_default" || cfg.AppSecretsVolume != project+"_appsecrets" {
			t.Fatalf("config %+v", cfg)
		}
		if got := CoreBinds(CoreVolumes{AppSecrets: cfg.AppSecretsVolume, Data: cfg.CoreDataVolume, MailOutbox: project + "_mail_outbox"}); len(got) != 4 || got[0] != project+"_appsecrets:/appsecrets:ro" ||
			got[2] != project+"_core_data:/var/lib/togavsu-core" || got[3] != project+"_mail_outbox:"+MailOutboxDir {
			t.Fatalf("binds %v", got)
		}
	}
	containers := make([]string, 0, len(projects))
	for _, project := range projects {
		network := project + "_default"
		if out, err := exec.Command("sudo", "docker", "network", "create", network).CombinedOutput(); err != nil {
			t.Fatalf("network %s: %v %s", project, err, out)
		}
		t.Cleanup(func() { _ = exec.Command("sudo", "docker", "network", "rm", network).Run() })

		volume := project + "_appsecrets"
		if err := exec.Command("sudo", "docker", "volume", "inspect", volume).Run(); err == nil {
			t.Fatalf("test volume already exists: %s", volume)
		}
		if out, err := exec.Command("sudo", "docker", "volume", "create", volume).CombinedOutput(); err != nil {
			t.Fatalf("volume %s: %v %s", project, err, out)
		}
		t.Cleanup(func() { _ = exec.Command("sudo", "docker", "volume", "rm", volume).Run() })

		var stderr bytes.Buffer
		cmd := exec.Command("sudo", "docker", "run", "-d", "--name", project+"-core", "--network", network, "--label", "togavsu.role=core", "--entrypoint", "/bin/sleep", "caddy:2-alpine", "90")
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("container %s: %v %s", project, err, stderr.String())
		}
		id := strings.TrimSpace(string(out))
		containers = append(containers, id)
		t.Cleanup(func() { _ = exec.Command("sudo", "docker", "rm", "-f", id).Run() })
	}
	if out, err := exec.Command("sudo", "docker", "stop", containers[0]).CombinedOutput(); err != nil {
		t.Fatalf("stop %s: %v %s", projects[0], err, out)
	}
	out, err := exec.Command("sudo", "docker", "inspect", "-f", "{{.State.Running}}", containers[1]).CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "true" {
		t.Fatalf("other firm's core was affected: %v %s", err, out)
	}
	out, err = exec.Command("sudo", "docker", "inspect", "-f", "{{.State.Running}}", containers[0]).CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "false" {
		t.Fatalf("this installation's core was not stopped: %v %s", err, out)
	}
}

func TestMigratorUnconfigured(t *testing.T) {
	_, err := (DockerMigrator{}).Apply(context.Background(), "image")
	code, _ := PublicCode(err)
	if err == nil || code != "not_configured" {
		t.Fatalf("%v", err)
	}
}

// TestCoreAndMigratorSecretMounts (PRD section 6, AC-006, AC-024): a replacement core
// mounts the core's secrets read-only and never the superuser volume; only the update
// migrator gets the superuser volume, read-only.
func TestCoreAndMigratorSecretMounts(t *testing.T) {
	v := CoreVolumes{AppSecrets: "p_appsecrets", AdminSecrets: "p_adminsecrets", BackupKey: "p_backupkey", Data: "p_core_data", MailOutbox: "p_mail_outbox"}
	core := strings.Join(CoreBinds(v), " ")
	if core != "p_appsecrets:/appsecrets:ro p_backupkey:/backupkey p_core_data:/var/lib/togavsu-core p_mail_outbox:"+MailOutboxDir {
		t.Fatalf("core binds %s", core)
	}
	if strings.Contains(core, "adminsecrets") {
		t.Fatalf("core mounts the superuser volume: %s", core)
	}
	if got := strings.Join(MigrateBinds(v), " "); got != "p_appsecrets:/appsecrets:ro p_adminsecrets:/adminsecrets:ro" {
		t.Fatalf("migrate binds %s", got)
	}
	var created []map[string]any
	mux := http.NewServeMux()
	mux.HandleFunc("/v1.44/containers/create", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		created = append(created, body)
		_ = json.NewEncoder(w).Encode(map[string]string{"Id": "c" + strconv.Itoa(len(created))})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	rt := &DockerRuntime{Client: srv.Client(), BaseURL: srv.URL, Network: "p_default", Volumes: v}
	if _, err := rt.CreateCore(context.Background(), testReleaseImage, "togavsu-core-next"); err != nil {
		t.Fatal(err)
	}
	if _, err := (DockerMigrator{Docker: rt}).createOrFind(context.Background(), testReleaseImage, "togavsu-migrate-x", []string{"migrate"}); err != nil {
		t.Fatal(err)
	}
	if len(created) != 2 {
		t.Fatalf("created %d containers", len(created))
	}
	binds := func(body map[string]any) string {
		raw, _ := json.Marshal(body["HostConfig"].(map[string]any)["Binds"])
		return string(raw)
	}
	if got := binds(created[0]); strings.Contains(got, "adminsecrets") || !strings.Contains(got, "p_appsecrets:/appsecrets:ro") {
		t.Fatalf("replacement core binds %s", got)
	}
	if got := binds(created[1]); !strings.Contains(got, "p_adminsecrets:/adminsecrets:ro") {
		t.Fatalf("migrator binds %s", got)
	}
}

// A state-shaped directory in a module-owned volume is not a recovery marker.
func TestBackupSettlementRejectsUnrecordedState(t *testing.T) {
	st := ".togavsu-restore-" + strings.Repeat("ab", moduleStateBytes)
	other := ".togavsu-restore-" + strings.Repeat("cd", moduleStateBytes)
	for _, scenario := range []string{"none", "wrong-state", "wrong-volume"} {
		t.Run(scenario, func(t *testing.T) {
			var rt *DockerRuntime
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1.44/containers/") && strings.HasSuffix(r.URL.Path, "/json") && r.URL.Path != "/v1.44/containers/json" {
					http.NotFound(w, r)
					return
				}
				if r.Method != http.MethodGet || r.URL.Path != "/v1.44/containers/json" {
					t.Errorf("unexpected mutating request: %s %s", r.Method, r.URL.Path)
					http.Error(w, "unexpected", 500)
					return
				}
				if scenario == "none" || !strings.Contains(r.URL.Query().Get("filters"), "togavsu.helper.module=docs") {
					_, _ = io.WriteString(w, "[]")
					return
				}
				state, volume := st, rt.ModuleVolumeName("docs")
				if scenario == "wrong-state" {
					state = other
				} else {
					volume = rt.ModuleVolumeName("other")
				}
				_ = json.NewEncoder(w).Encode([]map[string]any{{"Id": "synthetic-marker", "State": "exited", "Labels": map[string]string{"togavsu.role": "module-data-helper", helperVolume: volume, helperRestart: "", helperState: state}}})
			}))
			defer srv.Close()
			rt = &DockerRuntime{Client: srv.Client(), BaseURL: srv.URL, Network: "synthetic_default", ModuleNetwork: "synthetic_modules"}
			if err := rt.SettleModuleStates(context.Background(), "docs", []string{st}); err == nil || !strings.Contains(err.Error(), "unverified restore state") {
				t.Fatalf("unexpected result %v", err)
			}
		})
	}
}

func moduleHealthInspectState(t *testing.T, status, health string, exitCode, restartCount int) ModuleHealth {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/v1.44/containers/json", func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Query().Get("filters"), "togavsu.helper.module=phone") {
			_, _ = w.Write([]byte("[]"))
			return
		}
		_ = json.NewEncoder(w).Encode([]map[string]any{{
			"Id": "mod1", "Names": []string{"/togavsu-mod-phone"}, "Image": "phone:1", "State": status,
			"Labels":          map[string]string{"togavsu.module": "phone", "togavsu.module.version": "1.0.0", "togavsu.role": "module"},
			"NetworkSettings": map[string]any{"Networks": map[string]any{"togavsu_modules": map[string]any{}}},
		}})
	})
	mux.HandleFunc("/v1.44/containers/mod1/json", func(w http.ResponseWriter, r *http.Request) {
		state := map[string]any{"Status": status, "ExitCode": exitCode}
		if health != "" {
			state["Health"] = map[string]any{"Status": health}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"State":        state,
			"RestartCount": restartCount,
			"Config":       map[string]any{"Labels": map[string]string{"togavsu.module": "phone", "togavsu.module.version": "1.0.0"}},
		})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	rt := &DockerRuntime{Client: srv.Client(), BaseURL: srv.URL, Network: "togavsu_default", ModuleNetwork: "togavsu_modules"}
	h, err := rt.ModuleHealth(context.Background(), "phone")
	if err != nil {
		t.Fatalf("inspect %s/%s: %v", status, health, err)
	}
	return h
}

func TestModuleHealthRestartingIgnoresStaleUnhealthy(t *testing.T) {
	h := moduleHealthInspectState(t, "restarting", "unhealthy", 42, 30)
	if h.State != "starting" {
		t.Fatalf("restarting with stale unhealthy health: %+v, want starting", h)
	}
	if h.Error != "" {
		t.Fatalf("restarting with stale unhealthy health left error %q", h.Error)
	}
}

func TestModuleHealthRunningUnhealthyReportsUnhealthy(t *testing.T) {
	h := moduleHealthInspectState(t, "running", "unhealthy", 0, 0)
	if h.State != "unhealthy" || h.Error != "container reported unhealthy" {
		t.Fatalf("running unhealthy: %+v", h)
	}
}

func TestModuleHealthRunningHealthBranches(t *testing.T) {
	starting := moduleHealthInspectState(t, "running", "starting", 0, 0)
	if starting.State != "starting" {
		t.Fatalf("running health starting: %+v", starting)
	}
	healthy := moduleHealthInspectState(t, "running", "healthy", 0, 0)
	if healthy.State != "healthy" {
		t.Fatalf("running health healthy: %+v", healthy)
	}
	none := moduleHealthInspectState(t, "running", "none", 0, 0)
	if none.State != "running" {
		t.Fatalf("running health none: %+v", none)
	}
	empty := moduleHealthInspectState(t, "running", "", 0, 0)
	if empty.State != "running" {
		t.Fatalf("running without health: %+v", empty)
	}
}

func TestModuleHealthNonRunningIgnoresStaleUnhealthy(t *testing.T) {
	cases := []struct {
		status    string
		wantState string
		wantError string
	}{
		{status: "created", wantState: "failed", wantError: "container was created but never started"},
		{status: "paused", wantState: "failed", wantError: "container is paused"},
		{status: "removing", wantState: "failed", wantError: "container is being removed"},
		{status: "exited", wantState: "exited"},
		{status: "dead", wantState: "dead", wantError: "container is dead"},
	}
	for _, tc := range cases {
		h := moduleHealthInspectState(t, tc.status, "unhealthy", 42, 30)
		if h.State != tc.wantState {
			t.Fatalf("%s with stale unhealthy health: %+v, want state %s", tc.status, h, tc.wantState)
		}
		if h.Error != tc.wantError {
			t.Fatalf("%s with stale unhealthy health: %+v, want error %q", tc.status, h, tc.wantError)
		}
		if h.State == "unhealthy" {
			t.Fatalf("%s with stale unhealthy health reported unhealthy: %+v", tc.status, h)
		}
	}
}
