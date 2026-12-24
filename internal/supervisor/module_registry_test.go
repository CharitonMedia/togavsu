package supervisor

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

const (
	testRegistryUser = "synthetic-registry-user"
	testRegistryPass = "synthetic-registry-pass"
)

func registryDeployment(image string, login *domain.RegistryLogin) string {
	raw, _ := json.Marshal(ModuleDeployment{Egress: "proxy", Module: "matter-clock", Version: "1.0.0", Image: image, Digest: testModuleDigest,
		Port: 8080, Secrets: map[string]string{"togavsu_api_token": "synthetic-token"}, RegistryLogin: login})
	return string(raw)
}

func ghcrLogin() *domain.RegistryLogin {
	return &domain.RegistryLogin{Host: "ghcr.io", Username: testRegistryUser, Password: testRegistryPass}
}

func TestModulePullSignsInOnlyToTheSavedRegistry(t *testing.T) {
	for _, tc := range []struct {
		name, image string
		login       *domain.RegistryLogin
		signedIn    bool
	}{
		{"matching host", "ghcr.io/firm/clock", ghcrLogin(), true},
		{"matching host, other case", "GHCR.io/firm/clock", ghcrLogin(), true},
		{"other host", "registry.example.com/firm/clock", ghcrLogin(), false},
		{"longer host with the same start", "ghcr.io.evil.example/firm/clock", ghcrLogin(), false},
		{"no host is docker.io", "firm/clock", ghcrLogin(), false},
		{"no login saved", "ghcr.io/firm/clock", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			engine := newFakeEngine()
			srv, logs := moduleAPI(t, engine)
			res, raw := authJSON(t, srv.URL, http.MethodPut, "/v1/modules/matter-clock", registryDeployment(tc.image, tc.login))
			if res.StatusCode != http.StatusOK {
				t.Fatalf("put %d %s", res.StatusCode, raw)
			}
			if len(engine.auths) != 1 {
				t.Fatalf("pulls %v", engine.pulled)
			}
			if !tc.signedIn && engine.auths[0] != "" {
				t.Fatal("the login went to a registry it isn't for")
			}
			if tc.signedIn {
				plain, err := base64.URLEncoding.DecodeString(engine.auths[0])
				if err != nil {
					t.Fatal(err)
				}
				var sent map[string]string
				if err := json.Unmarshal(plain, &sent); err != nil {
					t.Fatal(err)
				}
				if sent["username"] != testRegistryUser || sent["password"] != testRegistryPass || !strings.EqualFold(sent["serveraddress"], "ghcr.io") {
					t.Fatalf("header %v", sent)
				}
			}
			c := engine.only(t, "matter-clock")
			body, _ := json.Marshal(c.body)
			for where, text := range map[string]string{"log": logs.String(), "response": string(raw), "container": string(body)} {
				if strings.Contains(text, testRegistryPass) || strings.Contains(text, testRegistryUser) {
					t.Fatalf("the login is in the %s", where)
				}
			}
			for file, text := range c.data {
				if strings.Contains(file+text, "registry") {
					t.Fatalf("the module got %s", file)
				}
			}
			if got, want := c.labels[moduleDeploymentLabel], deploymentFingerprint(map[string]string{"togavsu_api_token": "synthetic-token"}); got != want {
				t.Fatal("the login changed the deployment fingerprint")
			}
		})
	}
}

func TestModuleImageOnTheServerNeedsNoPull(t *testing.T) {
	engine := newFakeEngine()
	engine.images["ghcr.io/firm/clock@"+testModuleDigest] = true
	srv, _ := moduleAPI(t, engine)
	if res, raw := authJSON(t, srv.URL, http.MethodPut, "/v1/modules/matter-clock", registryDeployment("ghcr.io/firm/clock", ghcrLogin())); res.StatusCode != http.StatusOK {
		t.Fatalf("put %d %s", res.StatusCode, raw)
	}
	if len(engine.pulled) != 0 {
		t.Fatalf("pulled %v", engine.pulled)
	}
}

func TestRefusedModulePullKeepsTheRunningContainer(t *testing.T) {
	for _, stream := range []bool{false, true} {
		engine := newFakeEngine()
		srv, logs := moduleAPI(t, engine)
		if res, raw := authJSON(t, srv.URL, http.MethodPut, "/v1/modules/matter-clock", registryDeployment("ghcr.io/firm/clock", nil)); res.StatusCode != http.StatusOK {
			t.Fatalf("put %d %s", res.StatusCode, raw)
		}
		before := engine.only(t, "matter-clock").id
		// A registry that repeats what it was sent.
		engine.failPull, engine.failPullStream = "unauthorized: "+testRegistryUser+" "+testRegistryPass, stream
		res, raw := authJSON(t, srv.URL, http.MethodPut, "/v1/modules/matter-clock", registryDeployment("ghcr.io/firm/clock-next", ghcrLogin()))
		var got struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(raw, &got)
		if res.StatusCode != http.StatusBadGateway || got.Error != "module_image_unavailable" {
			t.Fatalf("refused pull: %d %s", res.StatusCode, raw)
		}
		if strings.Contains(string(raw)+logs.String(), testRegistryPass) || strings.Contains(string(raw)+logs.String(), testRegistryUser) {
			t.Fatal("the login is in the answer or the log")
		}
		if engine.only(t, "matter-clock").id != before {
			t.Fatal("a refused pull replaced the running container")
		}
	}
}

func TestSupervisorPullsItsOwnUpdatesWithoutALogin(t *testing.T) {
	engine := newFakeEngine()
	docker := httptest.NewServer(engine)
	defer docker.Close()
	rt := &DockerRuntime{Client: docker.Client(), BaseURL: docker.URL}
	if err := rt.Pull(context.Background(), "ghcr.io/example/core@"+testModuleDigest); err != nil {
		t.Fatal(err)
	}
	if len(engine.auths) != 1 || engine.auths[0] != "" {
		t.Fatal("an update pull carried a login")
	}
}

func TestSupervisorAdvertisesRegistryLogin(t *testing.T) {
	srv, _ := moduleAPI(t, newFakeEngine())
	res, raw := authJSON(t, srv.URL, http.MethodGet, "/v1/modules/capabilities", "")
	var caps map[string]bool
	if err := json.Unmarshal(raw, &caps); err != nil || res.StatusCode != http.StatusOK || !caps["registry_login"] || !caps["data_dir"] {
		t.Fatalf("capabilities %d %s", res.StatusCode, raw)
	}
}
