package supervisor

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/moduleproxy"
)

const dockerAPI = "/v1.44"

// dockerWaitLimit bounds an engine call whose caller did not set a deadline.
// Scheduled updates use the process lifetime context, so a stalled inspect,
// wait, or pull would otherwise hold the operation gate until shutdown.
var dockerWaitLimit = 2 * time.Minute

// boundDocker keeps a caller deadline that is already set. A context with no
// deadline gets one, so the HTTP request itself stops waiting.
func boundDocker(ctx context.Context, limit time.Duration) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	if _, ok := ctx.Deadline(); ok {
		return ctx, func() {}
	}
	if limit <= 0 {
		limit = dockerWaitLimit
	}
	return context.WithTimeout(ctx, limit)
}

var errDockerNotModified = errors.New("container already running")

// DockerRuntime talks to the engine over the socket. The core container does
// not get this client.
type DockerRuntime struct {
	Client               *http.Client
	BaseURL              string
	ModuleNetwork        string
	CategoryModelNetwork string
	Network              string
	// Project is this installation's Compose project. Empty reads TOGAVSU_PROJECT,
	// then COMPOSE_PROJECT_NAME, then the project encoded in the stack network names.
	Project string
	// Volumes are the installer volumes a replacement core and the update migrator
	// mount (CoreBinds, MigrateBinds); empty names take the togavsu project defaults.
	Volumes CoreVolumes
	Env     []string
	// Binds, when set, replaces CoreBinds(Volumes) on a replacement core only.
	Binds []string
	// LogDir is the supervisor's log folder (Config.LogDir). When set, a core or module
	// container's logs are saved there before the supervisor removes it.
	LogDir string
	// ModuleVolumePrefix starts each module data volume's name; empty reads
	// TOGAVSU_MODULE_VOLUME_PREFIX, then {project}_mod_ (togavsu_mod_ for the
	// default installation).
	ModuleVolumePrefix string
	// HelperImage runs the short-lived containers that copy module data; empty
	// reads TOGAVSU_HELPER_IMAGE, then uses the supervisor's own image.
	HelperImage string

	helperMu       sync.Mutex
	helperResolved string
	// lifecycle keeps module installs, removals, starts and stops apart from a
	// backup's or restore's work on module volumes (ShareModules).
	lifecycle sync.RWMutex
}

// CoreEnv is the process environment shared by Compose and by containers
// this supervisor creates. Secrets stay in the mounted files. The core image
// entrypoint reads those files into the bootstrap contract. TOGAVSU_DOMAIN,
// when the supervisor has it, is passed through so the replacement matches
// the installed domain file.
func CoreEnv() []string {
	env := []string{"SUPERVISOR_URL=http://supervisor:8081"}
	if domain := strings.TrimSpace(os.Getenv("TOGAVSU_DOMAIN")); domain != "" {
		env = append(env, "TOGAVSU_DOMAIN="+domain)
	}
	if port := strings.TrimSpace(os.Getenv("TOGAVSU_HTTPS_PORT")); port != "" {
		env = append(env, "TOGAVSU_HTTPS_PORT="+port)
	}
	return env
}

// CoreDataDir is where the core image keeps its data volume (core.DataDir).
const CoreDataDir = "/var/lib/togavsu-core"

// SupervisorDataDir is the supervisor data volume path (Config.DataDir default).
// The core never mounts this volume; it holds the supervisor ledger, journals and
// sealed backup destinations.
const SupervisorDataDir = "/var/lib/togavsu"

// MailOutboxDir is the shared volume path for mail-outbox.jsonl only (CORE-05).
// Supervisor and core both mount it; nothing else from SupervisorDataDir is shared.
const MailOutboxDir = "/var/lib/togavsu-mail"

// MailOutboxFile is the supervisor notice file under MailOutboxDir.
const MailOutboxFile = "mail-outbox.jsonl"

// CoreUID and CoreGID are the unprivileged identity compose.yaml assigns to the
// core service and every module container (user: "65532:65532"). The root
// supervisor chowns MailOutboxDir and mail-outbox.jsonl to these so the core can
// Take/rename notices (CORE-05); umask alone leaves a named volume root:root 0755.
const (
	CoreUID = 65532
	CoreGID = 65532
)

// BackupKeyDir is where the core writes the backup passphrase (core.PassphraseFile).
const BackupKeyDir = "/backupkey"

// AdminSecretsDir holds admin_database_url, the Postgres superuser URL. Only the
// migrate one-shot and this supervisor mount it; a serving core never does, and the
// core image entrypoint refuses to serve when it can read it (PRD section 6).
const AdminSecretsDir = "/adminsecrets"

// CoreVolumes names the installer volumes (compose.yaml). The defaults match the
// Compose project name togavsu.
type CoreVolumes struct {
	// AppSecrets holds database_url, field_key, supervisor_token and domain. Every
	// core mounts it read-only.
	AppSecrets string
	// AdminSecrets holds admin_database_url; only the migrator mounts it.
	AdminSecrets string
	// BackupKey holds backup_passphrase, the one secret the core writes.
	BackupKey string
	// Data is upload staging and the default local-disk file store.
	Data string
	// MailOutbox holds only mail-outbox.jsonl so DeliverMail can drain supervisor
	// notices (CORE-05). It is not the supervisor data volume.
	MailOutbox string
}

func (v CoreVolumes) withDefaults() CoreVolumes {
	def := func(s, d string) string {
		if s == "" {
			return d
		}
		return s
	}
	mailOutbox := v.MailOutbox
	if mailOutbox == "" {
		mailOutbox = strings.TrimSpace(os.Getenv("TOGAVSU_MAIL_OUTBOX_VOLUME"))
	}
	return CoreVolumes{
		AppSecrets:   def(v.AppSecrets, "togavsu_appsecrets"),
		AdminSecrets: def(v.AdminSecrets, "togavsu_adminsecrets"),
		BackupKey:    def(v.BackupKey, "togavsu_backupkey"),
		Data:         def(v.Data, "togavsu_core_data"),
		MailOutbox:   def(mailOutbox, "togavsu_mail_outbox"),
	}
}

// CoreBinds are the Compose core service's mounts: the secrets read-only, the backup
// passphrase volume, the core's data volume, and the mail-outbox volume only.
// Without the data volume a replacement core would start on an empty local-disk
// file store. The superuser volume and the supervisor data volume are never among them.
func CoreBinds(v CoreVolumes) []string {
	v = v.withDefaults()
	return []string{
		v.AppSecrets + ":/appsecrets:ro",
		v.BackupKey + ":" + BackupKeyDir,
		v.Data + ":" + CoreDataDir,
		v.MailOutbox + ":" + MailOutboxDir,
	}
}

// MigrateBinds are the Compose migrate service's mounts: the core's secrets and the
// superuser URL, both read-only, so core migrate can seal the ledgers.
func MigrateBinds(v CoreVolumes) []string {
	v = v.withDefaults()
	return []string{v.AppSecrets + ":/appsecrets:ro", v.AdminSecrets + ":" + AdminSecretsDir + ":ro"}
}

func (d *DockerRuntime) coreEnv() []string {
	if len(d.Env) == 0 {
		return CoreEnv()
	}
	return d.Env
}

func (d *DockerRuntime) coreBinds() []string {
	if len(d.Binds) == 0 {
		return CoreBinds(d.Volumes)
	}
	return d.Binds
}

func DockerSocketClient(socketPath string) *http.Client {
	return &http.Client{
		Timeout: dockerWaitLimit,
		Transport: &http.Transport{
			ResponseHeaderTimeout: dockerWaitLimit,
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", socketPath)
			},
		},
	}
}

func dockerHTTPClient(client *http.Client) *http.Client {
	if client != nil {
		return client
	}
	return &http.Client{
		Timeout:   dockerWaitLimit,
		Transport: &http.Transport{ResponseHeaderTimeout: dockerWaitLimit},
	}
}

func (d *DockerRuntime) base() string {
	if d.BaseURL != "" {
		return strings.TrimRight(d.BaseURL, "/")
	}
	return "http://docker"
}

func (d *DockerRuntime) ListCores(ctx context.Context) ([]ContainerInfo, error) {
	cores, err := d.list(ctx, map[string][]string{"label": {"togavsu.role=core"}}, true)
	if err != nil {
		return nil, err
	}
	return d.withAliases(ctx, cores)
}

func (d *DockerRuntime) ListAllCores(ctx context.Context) ([]ContainerInfo, error) {
	cores, err := d.list(ctx, map[string][]string{"label": {"togavsu.role=core"}}, false)
	if err != nil {
		return nil, err
	}
	return d.withAliases(ctx, cores)
}

// withAliases fills network aliases from inspect. Docker's container list leaves
// them null; without them the Compose core's "core" alias, which Caddy dials,
// matches no container and every update is refused as proxy_unknown. A core
// gone since the list is dropped; any other inspect error fails the list.
func (d *DockerRuntime) withAliases(ctx context.Context, cores []ContainerInfo) ([]ContainerInfo, error) {
	out := cores[:0]
	for _, c := range cores {
		if len(c.Aliases) == 0 {
			found, err := d.Inspect(ctx, c.ID)
			if errors.Is(err, ErrNotFound) {
				continue
			}
			if err != nil {
				return nil, err
			}
			c.Aliases = found.Aliases
		}
		out = append(out, c)
	}
	return out, nil
}

func (d *DockerRuntime) list(ctx context.Context, filters map[string][]string, runningOnly bool) ([]ContainerInfo, error) {
	network := strings.TrimSpace(d.Network)
	module := false
	for _, label := range filters["label"] {
		if strings.HasPrefix(label, "togavsu.module=") {
			module = true
			network = strings.TrimSpace(d.ModuleNetwork)
		}
	}
	found, err := d.listOnNetwork(ctx, filters, runningOnly, network)
	if err != nil {
		return nil, err
	}
	if module && network != strings.TrimSpace(d.Network) {
		// Pre-upgrade modules ran only on default. Keep them manageable until the
		// next deployment replaces them on modules; both lookups remain project-scoped.
		legacy, err := d.listOnNetwork(ctx, filters, runningOnly, strings.TrimSpace(d.Network))
		if err != nil {
			return nil, err
		}
		seen := map[string]bool{}
		for _, c := range found {
			seen[c.ID] = true
		}
		for _, c := range legacy {
			if !seen[c.ID] {
				found = append(found, c)
			}
		}
	}
	if !module {
		return found, nil
	}
	moduleName := moduleFilterName(filters)
	found = d.filterOwnedModules(found, moduleName)
	if moduleName != "" {
		extra, err := d.namedModuleContainers(ctx, moduleName, found)
		if err != nil {
			return nil, err
		}
		found = append(found, extra...)
	}
	return found, nil
}

func (d *DockerRuntime) listOnNetwork(ctx context.Context, filters map[string][]string, runningOnly bool, network string) ([]ContainerInfo, error) {
	if network == "" {
		return nil, errors.New("docker network is not configured")
	}
	if filters == nil {
		filters = map[string][]string{}
	}
	filters["network"] = []string{network}
	raw, err := json.Marshal(filters)
	if err != nil {
		return nil, err
	}
	q := url.Values{}
	q.Set("all", "1")
	q.Set("filters", string(raw))
	var listed []struct {
		ID              string            `json:"Id"`
		Names           []string          `json:"Names"`
		Image           string            `json:"Image"`
		Labels          map[string]string `json:"Labels"`
		State           string            `json:"State"`
		NetworkSettings struct {
			Networks map[string]struct {
				Aliases  []string `json:"Aliases"`
				DNSNames []string `json:"DNSNames"`
			} `json:"Networks"`
		} `json:"NetworkSettings"`
	}
	if err := d.call(ctx, http.MethodGet, dockerAPI+"/containers/json?"+q.Encode(), nil, &listed); err != nil {
		return nil, err
	}
	var out []ContainerInfo
	for _, item := range listed {
		if runningOnly && item.State != "" && item.State != "running" {
			continue
		}
		if _, ours := item.NetworkSettings.Networks[network]; !ours {
			continue
		}
		name := ""
		if len(item.Names) > 0 {
			name = strings.TrimPrefix(item.Names[0], "/")
		}
		state := item.State
		running := state == "running"
		ours := map[string]struct {
			Aliases  []string `json:"Aliases"`
			DNSNames []string `json:"DNSNames"`
		}{network: item.NetworkSettings.Networks[network]}
		out = append(out, ContainerInfo{ID: item.ID, Name: name, Image: item.Image, Labels: item.Labels, Aliases: networkAliases(item.Names, ours), State: state, Running: running})
	}
	return out, nil
}

// Pull downloads an image without a login; core and supervisor updates use it.
func (d *DockerRuntime) Pull(ctx context.Context, image string) error {
	return d.pull(ctx, image, nil)
}

// errPullRefused marks a pull Docker answered and couldn't finish.
var errPullRefused = errors.New("pull failed")

// pull downloads an image, signed in with login when there is one.
func (d *DockerRuntime) pull(ctx context.Context, image string, login *domain.RegistryLogin) error {
	if err := ImmutableImage(image); err != nil {
		return err
	}
	q := url.Values{}
	q.Set("fromImage", image)
	ctx, cancel := boundDocker(ctx, dockerWaitLimit)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.base()+dockerAPI+"/images/create?"+q.Encode(), nil)
	if err != nil {
		return err
	}
	if login != nil {
		auth, err := json.Marshal(map[string]string{"username": login.Username, "password": login.Password, "serveraddress": domain.ImageRegistryHost(image)})
		if err != nil {
			return err
		}
		req.Header.Set("X-Registry-Auth", base64.URLEncoding.EncodeToString(auth))
	}
	res, err := dockerHTTPClient(d.Client).Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(res.Body, 2048))
		return fmt.Errorf("docker %w %s: %s", errPullRefused, res.Status, strings.TrimSpace(string(msg)))
	}
	return readPullStream(res.Body)
}

func readPullStream(r io.Reader) error {
	dec := json.NewDecoder(r)
	saw := false
	for {
		var msg struct {
			Status string `json:"status"`
			Error  string `json:"error"`
		}
		err := dec.Decode(&msg)
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("pull stream ended early: %w", err)
		}
		if msg.Error != "" {
			return fmt.Errorf("%w: %s", errPullRefused, msg.Error)
		}
		if msg.Status == "" {
			return fmt.Errorf("pull stream ended early: empty progress")
		}
		saw = true
	}
	if !saw {
		return fmt.Errorf("pull stream ended early")
	}
	return nil
}

func (d *DockerRuntime) Start(ctx context.Context, id string) error {
	err := d.call(ctx, http.MethodPost, dockerAPI+"/containers/"+id+"/start", nil, nil)
	if errors.Is(err, errDockerNotModified) {
		return nil
	}
	return err
}

func (d *DockerRuntime) Inspect(ctx context.Context, id string) (ContainerInfo, error) {
	var inspected struct {
		ID    string `json:"Id"`
		Name  string `json:"Name"`
		State struct {
			Status  string `json:"Status"`
			Running bool   `json:"Running"`
		} `json:"State"`
		NetworkSettings struct {
			Networks map[string]struct {
				Aliases  []string `json:"Aliases"`
				DNSNames []string `json:"DNSNames"`
			} `json:"Networks"`
		} `json:"NetworkSettings"`
	}
	if err := d.call(ctx, http.MethodGet, dockerAPI+"/containers/"+id+"/json", nil, &inspected); err != nil {
		return ContainerInfo{}, err
	}
	state := inspected.State.Status
	running := inspected.State.Running || state == "running"
	gotID := inspected.ID
	if gotID == "" {
		gotID = id
	}
	if network := strings.TrimSpace(d.Network); network != "" {
		if _, ours := inspected.NetworkSettings.Networks[network]; !ours {
			return ContainerInfo{}, ErrNotFound
		}
	}
	name := strings.TrimPrefix(inspected.Name, "/")
	aliases := inspected.NetworkSettings.Networks
	if network := strings.TrimSpace(d.Network); network != "" {
		aliases = map[string]struct {
			Aliases  []string `json:"Aliases"`
			DNSNames []string `json:"DNSNames"`
		}{network: inspected.NetworkSettings.Networks[network]}
	}
	return ContainerInfo{ID: gotID, Name: name, Aliases: networkAliases([]string{"/" + name}, aliases), State: state, Running: running}, nil
}

func networkAliases(names []string, networks map[string]struct {
	Aliases  []string `json:"Aliases"`
	DNSNames []string `json:"DNSNames"`
}) []string {
	seen := map[string]struct{}{}
	var out []string
	add := func(alias string) {
		alias = strings.TrimPrefix(strings.TrimSpace(alias), "/")
		if alias == "" {
			return
		}
		if _, ok := seen[alias]; ok {
			return
		}
		seen[alias] = struct{}{}
		out = append(out, alias)
	}
	for i, name := range names {
		if i == 0 {
			continue
		}
		add(name)
	}
	for _, net := range networks {
		for _, alias := range net.Aliases {
			add(alias)
		}
		for _, alias := range net.DNSNames {
			add(alias)
		}
	}
	return out
}

func (d *DockerRuntime) CreateCore(ctx context.Context, image, name string) (ContainerInfo, error) {
	body := map[string]any{
		"Image": image,
		"User":  "65532:65532",
		"Labels": map[string]string{
			"togavsu.role":        "core",
			"togavsu.core.active": "0",
		},
		"Env": d.coreEnv(),
		"HostConfig": map[string]any{
			"NetworkMode": d.Network,
			"Binds":       d.coreBinds(),
			"RestartPolicy": map[string]any{
				"Name": "unless-stopped",
			},
		},
	}
	if d.ModuleNetwork != "" || d.CategoryModelNetwork != "" {
		endpoints := map[string]any{d.Network: map[string]any{}}
		if d.ModuleNetwork != "" {
			endpoints[d.ModuleNetwork] = map[string]any{"Aliases": []string{"core", moduleproxy.CoreAlias}}
		}
		if d.CategoryModelNetwork != "" {
			endpoints[d.CategoryModelNetwork] = map[string]any{}
		}
		body["NetworkingConfig"] = map[string]any{"EndpointsConfig": endpoints}
	}

	var created struct {
		ID string `json:"Id"`
	}
	path := dockerAPI + "/containers/create?name=" + url.QueryEscape(name)
	if err := d.call(ctx, http.MethodPost, path, body, &created); err != nil {
		info, ierr := d.Inspect(ctx, name)
		if ierr != nil || info.ID == "" {
			return ContainerInfo{}, err
		}
		return info, nil
	}
	return ContainerInfo{ID: created.ID, Name: name, Image: image}, nil
}

func (d *DockerRuntime) StartCore(ctx context.Context, image, name string) (ContainerInfo, error) {
	info, err := d.CreateCore(ctx, image, name)
	if err != nil {
		return ContainerInfo{}, err
	}
	if err := d.Start(ctx, info.ID); err != nil {
		found, ierr := d.Inspect(ctx, info.ID)
		if ierr != nil || !found.Running {
			return info, err
		}
	}
	return info, nil
}

// ConfirmAbsent stops and removes a container on a fresh bounded context, then
// inspects it. A missing container is success. A failed inspect stays pending.
func (d *DockerRuntime) ConfirmAbsent(ctx context.Context, id string) error {
	clean, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_ = ctx
	stopErr := d.Stop(clean, id)
	remErr := d.Remove(clean, id)
	_, err := d.Inspect(clean, id)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	return fmt.Errorf("container %s still present: %w", id, errors.Join(stopErr, remErr))
}

func (d *DockerRuntime) WaitHealthy(ctx context.Context, id string, timeout time.Duration) error {
	if timeout <= 0 {
		timeout = time.Minute
	}
	if ctx == nil {
		ctx = context.Background()
	}
	deadline := time.Now().Add(timeout)
	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return fmt.Errorf("%w: timed out after %s", ErrHealth, timeout)
		}
		reqCtx, cancel := context.WithTimeout(ctx, remaining)
		var inspected struct {
			State struct {
				Status string `json:"Status"`
				Health *struct {
					Status string `json:"Status"`
				} `json:"Health"`
			} `json:"State"`
		}
		err := d.call(reqCtx, http.MethodGet, dockerAPI+"/containers/"+id+"/json", nil, &inspected)
		cancel()
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if errors.Is(err, context.DeadlineExceeded) {
				return fmt.Errorf("%w: timed out after %s", ErrHealth, timeout)
			}
			return err
		}
		health := ""
		if inspected.State.Health != nil {
			health = inspected.State.Health.Status
		}
		if health == "" || health == "none" {
			return fmt.Errorf("%w: core image has no health check", ErrHealth)
		}
		status := strings.ToLower(strings.TrimSpace(inspected.State.Status))
		switch health {
		case "healthy":
			if status == "running" {
				return nil
			}
			return fmt.Errorf("%w: container is %s", ErrHealth, status)
		case "unhealthy":
			return fmt.Errorf("%w: container reported unhealthy", ErrHealth)
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%w: timed out after %s", ErrHealth, timeout)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

func (d *DockerRuntime) Stop(ctx context.Context, id string) error {
	return d.call(ctx, http.MethodPost, dockerAPI+"/containers/"+id+"/stop?t=20", nil, nil)
}

func (d *DockerRuntime) Remove(ctx context.Context, id string) error {
	return d.call(ctx, http.MethodDelete, dockerAPI+"/containers/"+id+"?force=1", nil, nil)
}

// StartModule starts the module's container: the admin's start, which also ends
// any hold a restore left on the module, so a later backup doesn't record it as
// stopped on purpose. A mark that can't be removed now goes at the supervisor's
// next start, since nothing it names is stopped then.
func (d *DockerRuntime) StartModule(ctx context.Context, name string) error {
	if err := safeModule(name); err != nil {
		return err
	}
	states, err := d.recordedStates(ctx, name)
	if err != nil {
		return err
	}
	if len(states) > 0 {
		return fmt.Errorf("%w: module %s has an unsettled volume restore", ErrBusy, name)
	}
	if err := d.module(ctx, name, "start"); err != nil {
		return err
	}
	if err := d.clearHeld(ctx, name); err != nil {
		slog.Warn("module started; its stopped mark stays until the supervisor's next start", "module", name, "err", err)
	}
	h, err := d.ModuleHealth(ctx, name)
	if err != nil {
		return err
	}
	if h.State != "running" && h.State != "healthy" && h.State != "starting" {
		if h.Error != "" {
			return fmt.Errorf("%w: %s", ErrHealth, h.Error)
		}
		return fmt.Errorf("%w: module %s is %s", ErrHealth, name, h.State)
	}
	return nil
}

// ModuleHealth reports the owned container for name: missing, starting,
// running, healthy, unhealthy, failed, exited, or dead. A container Docker still
// lists as created has not been started and cannot become healthy on its own.
func (d *DockerRuntime) ModuleHealth(ctx context.Context, name string) (ModuleHealth, error) {
	if err := safeModule(name); err != nil {
		return ModuleHealth{}, err
	}
	found, err := d.list(ctx, map[string][]string{"label": {"togavsu.module=" + name}}, false)
	if err != nil {
		return ModuleHealth{}, err
	}
	// list already limits module lookups to this installation. An inspect
	// can race a removal after the list succeeded.
	if len(found) == 0 {
		return ModuleHealth{Module: name, State: "missing", Error: "no container"}, nil
	}
	if len(found) > 1 {
		return ModuleHealth{Module: name, State: "failed", Error: "multiple containers for this module"}, nil
	}
	inspected, err := d.inspectModuleHealth(ctx, found[0].ID)
	if errors.Is(err, ErrNotFound) {
		return ModuleHealth{Module: name, State: "missing", Error: "no container"}, nil
	}
	return inspected, err
}

func (d *DockerRuntime) inspectModuleHealth(ctx context.Context, id string) (ModuleHealth, error) {
	var inspected struct {
		State struct {
			Status string `json:"Status"`
			Health *struct {
				Status string `json:"Status"`
			} `json:"Health"`
		} `json:"State"`
		Config struct {
			Labels map[string]string `json:"Labels"`
		} `json:"Config"`
	}
	if err := d.call(ctx, http.MethodGet, dockerAPI+"/containers/"+url.PathEscape(id)+"/json", nil, &inspected); err != nil {
		return ModuleHealth{}, err
	}
	module := inspected.Config.Labels["togavsu.module"]
	state := strings.ToLower(strings.TrimSpace(inspected.State.Status))
	health := ""
	if inspected.State.Health != nil {
		health = strings.ToLower(strings.TrimSpace(inspected.State.Health.Status))
	}
	out := ModuleHealth{Module: module, State: state, Version: inspected.Config.Labels["togavsu.module.version"]}
	switch {
	case state == "running" && health == "unhealthy":
		out.State, out.Error = "unhealthy", "container reported unhealthy"
	case health == "starting" && state == "running":
		out.State = "starting"
	case health == "healthy" && state == "running":
		out.State = "healthy"
	case (health == "" || health == "none") && state == "running":
		out.State = "running"
	case state == "created":
		out.State, out.Error = "failed", "container was created but never started"
	case state == "restarting":
		out.State = "starting"
	case state == "paused":
		out.State, out.Error = "failed", "container is paused"
	case state == "removing":
		out.State, out.Error = "failed", "container is being removed"
	case state == "exited":
		out.State = "exited"
	case state == "dead":
		out.State, out.Error = "dead", "container is dead"
	case state == "":
		out.State, out.Error = "missing", "no container"
	default:
		out.State, out.Error = "failed", "container is "+state
	}
	return out, nil
}

func (d *DockerRuntime) StopModule(ctx context.Context, name string) error {
	if err := d.module(ctx, name, "stop"); err != nil {
		return err
	}
	// An intentional stop supersedes a pending restart from a failed backup.
	// Leave restore markers alone: they may also track unfinished file recovery.
	helpers, err := d.listByLabel(ctx, "togavsu.helper.module="+name, "")
	if err != nil {
		return err
	}
	for _, h := range helpers {
		if d.ourHelper(h) && h.Labels["togavsu.role"] == "module-data-helper" && h.Labels[helperVolume] == d.ModuleVolumeName(name) &&
			h.Labels[helperBackupStop] == "true" {
			if err := d.Remove(ctx, h.ID); err != nil && !errors.Is(err, ErrNotFound) {
				return err
			}
		}
	}
	return nil
}

func (d *DockerRuntime) module(ctx context.Context, name, action string) error {
	if err := safeModule(name); err != nil {
		return err
	}
	found, err := d.list(ctx, map[string][]string{"label": {"togavsu.module=" + name}}, false)
	if err != nil {
		return err
	}
	if len(found) == 0 {
		return ErrNotFound
	}
	err = d.call(ctx, http.MethodPost, dockerAPI+"/containers/"+found[0].ID+"/"+action, nil, nil)
	if errors.Is(err, errDockerNotModified) {
		// Already started or already stopped.
		return nil
	}
	return err
}

func safeModule(name string) error {
	if name == "" || len(name) > 63 {
		return ErrBadRequest
	}
	for i, c := range name {
		ok := c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || (c == '-' && i > 0)
		if !ok {
			return ErrBadRequest
		}
	}
	return nil
}

func (d *DockerRuntime) call(ctx context.Context, method, path string, body any, dest any) error {
	ctx, cancel := boundDocker(ctx, dockerWaitLimit)
	defer cancel()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, d.base()+path, reader)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := dockerHTTPClient(d.Client).Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusNotModified {
		_, _ = io.Copy(io.Discard, res.Body)
		return errDockerNotModified
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(res.Body, 2048))
		if res.StatusCode == http.StatusNotFound {
			return ErrNotFound
		}
		return fmt.Errorf("docker %s: %s", res.Status, strings.TrimSpace(string(msg)))
	}
	if dest == nil {
		return nil
	}
	return json.NewDecoder(res.Body).Decode(dest)
}

// waitExit waits for the migrate-down container to exit and returns its exit
// status. The undo runs as long as the database work takes, and cutting it short
// would send the rollback on to restoring the backup, which loses later writes. So
// this wait has no time limit of its own: only the caller's context ends it.
func (d *DockerRuntime) waitExit(ctx context.Context, id string) (int, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.base()+dockerAPI+"/containers/"+id+"/wait", nil)
	if err != nil {
		return 0, err
	}
	client, done := unboundedClient(dockerHTTPClient(d.Client))
	defer done()
	res, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(res.Body, 2048))
		if res.StatusCode == http.StatusNotFound {
			return 0, ErrNotFound
		}
		return 0, fmt.Errorf("docker %s: %s", res.Status, strings.TrimSpace(string(msg)))
	}
	var waited struct {
		StatusCode int `json:"StatusCode"`
	}
	if err := json.NewDecoder(res.Body).Decode(&waited); err != nil {
		return 0, err
	}
	return waited.StatusCode, nil
}

// unboundedClient copies client without its overall and response-header time
// limits. The copy's transport is closed by done.
func unboundedClient(client *http.Client) (*http.Client, func()) {
	cp := *client
	cp.Timeout = 0
	t, ok := client.Transport.(*http.Transport)
	if !ok {
		return &cp, func() {}
	}
	nt := t.Clone()
	nt.ResponseHeaderTimeout = 0
	cp.Transport = nt
	return &cp, nt.CloseIdleConnections
}

// DockerMigrator runs `migrate` in a short-lived container of the new image.
// The image must print migrated=true when it applied a migration, with the
// applied versions and the closing migrate-report=done line. The
// container gets the database URL the same way the running core does: the
// image entrypoint reads /appsecrets/database_url and exports
// TOGAVSU_DATABASE_URL. The supervisor does not put the URL in the container
// environment.
type DockerMigrator struct {
	Docker *DockerRuntime
}

func (m DockerMigrator) Apply(ctx context.Context, image string) (bool, error) {
	name, err := nextMigrateName(time.Now())
	if err != nil {
		return false, err
	}
	st, err := m.RunMigration(ctx, image, name, func(string, migrationStatus) error { return nil })
	if !st.Known {
		if err == nil {
			err = ErrMigrationUnknown
		}
		return false, err
	}
	return st.Ran, err
}

func (m DockerMigrator) RunMigration(ctx context.Context, image, name string, before migrationStep) (migrationStatus, error) {
	if m.Docker == nil || m.Docker.Client == nil {
		return migrationStatus{Name: name}, ErrMigratorUnconfigured
	}
	if before == nil {
		before = func(string, migrationStatus) error { return nil }
	}
	if err := before("migration_intended", migrationStatus{Name: name}); err != nil {
		return migrationStatus{Name: name}, err
	}
	if err := m.Docker.Pull(ctx, image); err != nil {
		return migrationStatus{Name: name}, err
	}
	id, err := m.createOrFind(ctx, image, name, []string{"migrate"})
	if err != nil {
		pending, cerr := m.finishMigrationContainer(name)
		if pending || cerr != nil {
			return migrationStatus{Name: name, CleanupPending: true}, errors.Join(err, cerr)
		}
		return migrationStatus{Name: name}, errors.Join(err, cerr)
	}
	if err := before("migration_created", migrationStatus{Name: name, ID: id}); err != nil {
		pending, cerr := m.finishMigrationContainer(id)
		return migrationStatus{Name: name, ID: id, CleanupPending: pending}, errors.Join(err, cerr)
	}
	if err := before("migration_starting", migrationStatus{Name: name, ID: id}); err != nil {
		pending, cerr := m.finishMigrationContainer(id)
		return migrationStatus{Name: name, ID: id, CleanupPending: pending}, errors.Join(err, cerr)
	}
	if err := m.Docker.Start(ctx, id); err != nil && m.Docker.neverStarted(ctx, id) {
		pending, cerr := m.finishMigrationContainer(id)
		return migrationStatus{Name: name, ID: id, CleanupPending: pending}, errors.Join(err, cerr)
	}
	var waited struct {
		StatusCode int `json:"StatusCode"`
	}
	if err := m.Docker.call(ctx, http.MethodPost, dockerAPI+"/containers/"+id+"/wait", nil, &waited); err != nil {
		// Docker's reply was lost. Once the container is stopped its log is final, so
		// a complete report there still says which migrations committed.
		stop, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		_ = m.Docker.Stop(stop, id)
		cancel()
		logs, lerr := m.logs(context.Background(), id)
		if lerr != nil {
			// The log couldn't be read, so the container keeps the report for Recover.
			return migrationStatus{Name: name, ID: id, CleanupPending: true}, fmt.Errorf("%w: %v; reading its log failed: %v", ErrMigrationUnknown, err, lerr)
		}
		if completeMigrateReport(logs) {
			st := migrationReport(name, id, logs)
			if rerr := before("migration_reported", st); rerr != nil {
				// The container keeps the report until the update settles.
				return st, fmt.Errorf("%w: %v", ErrMigrationNotJournaled, rerr)
			}
			pending, cerr := m.finishMigrationContainer(id)
			st.CleanupPending = pending
			return st, errors.Join(fmt.Errorf("migrate's exit status was lost: %v", err), cerr)
		}
		pending, cerr := m.finishMigrationContainer(id)
		return migrationStatus{Name: name, ID: id, CleanupPending: pending}, errors.Join(fmt.Errorf("%w: %v", ErrMigrationUnknown, err), cerr)
	}
	logs, err := m.logs(ctx, id)
	st := migrationStatus{Name: name, ID: id}
	if err != nil {
		// The report is still in the container, so it stays for Recover to read.
		st.CleanupPending = true
		return st, fmt.Errorf("%w: reading migrate's log failed: %v", ErrMigrationUnknown, err)
	}
	// core migrate prints its report once its database work is over, also when it
	// fails. Without a complete report the process stopped partway (it was killed,
	// or the container died), and some migrations may have committed: the outcome is
	// unknown. Exit 2 is the exception: the image refused to start before touching
	// the database (missing admin URL or bad configuration).
	known := err == nil && (completeMigrateReport(logs) || waited.StatusCode == 2)
	var reportErr error
	if known {
		st = migrationReport(name, id, logs)
		// The report goes in the journal before the container that holds it is
		// removed.
		reportErr = before("migration_reported", st)
	}
	if reportErr != nil {
		// The container keeps the report until the update settles: the caller undoes
		// the changes from st, and a supervisor that stops first reads the report
		// from the log saved when the container is removed.
		return st, fmt.Errorf("%w: %v", ErrMigrationNotJournaled, reportErr)
	}
	pending, cerr := m.finishMigrationContainer(id)
	st.CleanupPending = pending
	if err != nil {
		return st, errors.Join(fmt.Errorf("%w: %v", ErrMigrationUnknown, err), cerr)
	}
	if !known {
		return st, errors.Join(fmt.Errorf("%w: migrate exited %d without reporting its migrations", ErrMigrationUnknown, waited.StatusCode), cerr)
	}
	if cerr != nil {
		return st, cerr
	}
	if waited.StatusCode != 0 {
		return st, fmt.Errorf("migrate exited %d", waited.StatusCode)
	}
	return st, nil
}

// completeMigrateReport reports whether logs hold all of what core migrate prints
// once its database work is over: migrated=false, or migrated=true with the applied
// versions and the closing migrate-report=done line. A run stopped between those
// writes left part of a report, which says nothing certain about what committed.
func completeMigrateReport(logs string) bool {
	if strings.Contains(logs, "migrated=false") {
		return true
	}
	return strings.Contains(logs, "migrated=true") && (len(appliedVersions(logs)) > 0 || renumberedLedger(logs)) && strings.Contains(logs, "migrate-report=done")
}

// migrationReport reads what core migrate printed once its database work was
// over.
func migrationReport(name, id, logs string) migrationStatus {
	return migrationStatus{Name: name, ID: id, Known: true, Ran: strings.Contains(logs, "migrated=true"), Applied: undoableVersions(logs)}
}

// renumberedLedger reports whether core migrate printed renumbered=true: it moved a
// migration this install ran under an old number to its new one in the ledger.
func renumberedLedger(logs string) bool {
	for _, line := range strings.Split(logs, "\n") {
		for _, field := range strings.Fields(line) {
			if field == "renumbered=true" {
				return true
			}
		}
	}
	return false
}

// undoableVersions is the versions a rollback can undo in place. Undoing them
// doesn't put back a renumbered ledger, so a run that renumbered gives nil and a
// rollback restores the backup.
func undoableVersions(logs string) []int {
	if renumberedLedger(logs) {
		return nil
	}
	return appliedVersions(logs)
}

// appliedVersions reads the applied=<v1,v2,...> line core migrate prints when its
// migrations committed. A missing or unreadable line gives nil: the versions are
// unknown, so a rollback restores the backup instead of undoing them in place.
func appliedVersions(logs string) []int {
	for _, line := range strings.Split(logs, "\n") {
		var raw string
		for _, field := range strings.Fields(line) {
			if v, ok := strings.CutPrefix(field, "applied="); ok {
				raw = v
			}
		}
		if raw == "" {
			continue
		}
		var out []int
		for _, part := range strings.Split(raw, ",") {
			v, err := strconv.Atoi(strings.TrimSpace(part))
			if err != nil || v < 1 {
				return nil
			}
			out = append(out, v)
		}
		return out
	}
	return nil
}

// Revert runs `core migrate-down` in a one-shot container of image, which undoes
// versions with that image's down sections in one transaction. Exit status 3 means
// one of them has no down section and nothing changed (ErrMigrationNotReversible).
// The container's output is saved to the log folder like a migration's.
func (m DockerMigrator) Revert(ctx context.Context, image, name string, versions []int) error {
	return m.RunRevert(ctx, image, name, versions, nil)
}

// RunRevert is Revert, calling created with the container's ID once it exists and
// before it starts, so the caller can journal the ID its saved log is kept under.
// A failed created removes the container unstarted: nothing changed.
func (m DockerMigrator) RunRevert(ctx context.Context, image, name string, versions []int, created func(id string) error) error {
	if m.Docker == nil || m.Docker.Client == nil {
		return ErrMigratorUnconfigured
	}
	if len(versions) == 0 {
		return nil
	}
	list := make([]string, len(versions))
	for i, v := range versions {
		list[i] = strconv.Itoa(v)
	}
	// left marks a container that may still be there, so the caller keeps its name
	// for Recover to remove, whatever the undo did.
	left := func(cerr error) error {
		if cerr == nil {
			return nil
		}
		return fmt.Errorf("%w: %v", ErrRevertCleanup, cerr)
	}
	id, err := m.createOrFind(ctx, image, name, []string{"migrate-down", strings.Join(list, ",")})
	if err != nil {
		_, cerr := m.finishMigrationContainer(name)
		return errors.Join(fmt.Errorf("%w: %v", ErrRevertFailed, err), left(cerr))
	}
	if created != nil {
		if err := created(id); err != nil {
			_, cerr := m.finishMigrationContainer(id)
			return errors.Join(fmt.Errorf("%w: journal the undo container: %v", ErrRevertFailed, err), left(cerr))
		}
	}
	if err := m.Docker.Start(ctx, id); err != nil && m.Docker.neverStarted(ctx, id) {
		_, cerr := m.finishMigrationContainer(id)
		return errors.Join(fmt.Errorf("%w: %v", ErrRevertFailed, err), left(cerr))
	}
	code, werr := m.Docker.waitExit(ctx, id)
	if werr != nil && !errors.Is(werr, ErrNotFound) && ctx.Err() == nil {
		// Docker may have lost only its reply while the undo runs on, so ask again.
		code, werr = m.Docker.waitExit(ctx, id)
	}
	if werr != nil {
		// The exit status is lost. Once the container is stopped its log is final, and
		// the report in it still says whether the undo committed.
		stop, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		_ = m.Docker.Stop(stop, id)
		cancel()
		logs, lerr, cerr := m.finishRevertReport(id, created != nil)
		if lerr != nil {
			return errors.Join(fmt.Errorf("%w: migrate-down's exit status was lost (%v) and reading its log failed: %v", ErrMigrationUnknown, werr, lerr), left(cerr))
		}
		switch reverted := revertedValue(logs); {
		case reverted != "" && reverted != "none":
			return left(cerr)
		case reverted == "none":
			return errors.Join(fmt.Errorf("%w: migrate-down's exit status was lost (%v), and its report says it changed nothing", ErrRevertFailed, werr), left(cerr))
		default:
			return errors.Join(fmt.Errorf("%w: migrate-down's exit status was lost (%v), and it didn't report whether its undo committed", ErrMigrationUnknown, werr), left(cerr))
		}
	}
	logs, werr, cerr := m.finishRevertReport(id, created != nil)
	if werr != nil {
		return errors.Join(fmt.Errorf("%w: %v", ErrMigrationUnknown, werr), left(cerr))
	}
	// core migrate-down prints reverted=<versions> the moment its undo commits and
	// reverted=none when it surely changed nothing. Only those, exit 3 (no down
	// section) and exit 2 (refused before touching the database) are definite.
	switch reverted := revertedValue(logs); {
	case reverted != "" && reverted != "none":
		// The undo committed. A later error, or a cleanup failure, must not send the
		// update on to restoring the backup and losing later writes.
		if code != 0 {
			return errors.Join(fmt.Errorf("%w: exited %d", ErrRevertAfterCommit, code), left(cerr))
		}
		return left(cerr)
	case code == exitNotReversible:
		return errors.Join(ErrMigrationNotReversible, left(cerr))
	case code == 2 || (reverted == "none" && code != 0):
		return errors.Join(fmt.Errorf("%w: exited %d", ErrRevertFailed, code), left(cerr))
	default:
		return errors.Join(fmt.Errorf("%w: migrate-down exited %d without reporting whether its undo committed", ErrMigrationUnknown, code), left(cerr))
	}
}

// finishRevertReport reads the final undo report before discarding its container.
// A failed Docker log request is not evidence that a committed undo failed. Use
// the saved report too, and keep the container when a known commit could not be
// saved for restart recovery. Only after bounded read attempts can the result
// be treated as unknown under the existing rollback policy.
func (m DockerMigrator) finishRevertReport(id string, journaled bool) (string, error, error) {
	ctx := context.Background()
	// Wait has completed, or the caller has attempted a stop after a lost reply.
	// Confirm the one-shot is stopped before trusting its final report.
	info, ierr := m.Docker.Inspect(ctx, id)
	if ierr == nil && info.Running {
		return "", fmt.Errorf("undo container still running"), fmt.Errorf("undo container still running")
	}
	if ierr != nil && !errors.Is(ierr, ErrNotFound) {
		return "", ierr, ierr
	}
	var logs string
	var readErr error
	for i := 0; i < unreadableReportTries; i++ {
		logs, readErr = m.logs(ctx, id)
		if readErr == nil || errors.Is(readErr, ErrNotFound) {
			break
		}
	}
	// Saving logs is another independent Docker read. It can recover the report
	// even if reading the live log failed, and preserves it for Recover.
	var saved string
	var saveErr error
	if m.Docker.LogDir != "" {
		if ierr == nil {
			_, saveErr = m.Docker.saveLogs(ctx, id, logLabelMigrate)
		}
		saved, _ = m.Docker.SavedLog(id, logLabelMigrate)
		if revertedValue(saved) != "" && (readErr != nil || revertedValue(logs) == "") {
			logs, readErr = saved, nil
		}
	}
	if journaled && revertedValue(logs) != "" && revertedValue(logs) != "none" && revertedValue(saved) != revertedValue(logs) {
		// The supervisor has the commit result, but until it journals it the
		// container is the only recoverable evidence. Report cleanup separately.
		return logs, nil, fmt.Errorf("retain committed undo report: %v", saveErr)
	}
	return logs, readErr, m.Docker.ConfirmAbsent(ctx, id)
}

// neverStarted reports, after Docker answered a start with an error, whether the
// one-shot surely never ran: only a container still in the created state. Docker
// may have started it and lost the reply, so any other state, or a failed inspect,
// is read like a normal run: wait for its exit and read its report.
func (d *DockerRuntime) neverStarted(ctx context.Context, id string) bool {
	info, err := d.Inspect(ctx, id)
	return err == nil && info.State == "created"
}

// revertedValue reads the reverted= line core migrate-down prints: the versions it
// undid, "none", or "" when there is no such line.
func revertedValue(logs string) string {
	value := ""
	for _, line := range strings.Split(logs, "\n") {
		for _, field := range strings.Fields(line) {
			if v, ok := strings.CutPrefix(field, "reverted="); ok && v != "" {
				value = v
			}
		}
	}
	return value
}

// exitNotReversible is core migrate-down's exit status when a migration has no down
// section.
const exitNotReversible = 3

func (m DockerMigrator) createOrFind(ctx context.Context, image, name string, cmd []string) (string, error) {
	env := append([]string{}, m.Docker.coreEnv()...)
	body := map[string]any{
		"Image": image,
		"User":  "65532:65532",
		"Cmd":   cmd,
		"Env":   env,
		"Tty":   true,
		// The core image carries togavsu.role=core. A one-shot keeps that label
		// unless it's replaced, and a restore stops and restarts every container
		// with it, which could run a leftover migrate or migrate-down again.
		"Labels": map[string]string{"togavsu.role": "migrate"},
		"HostConfig": map[string]any{
			"NetworkMode": m.Docker.Network,
			"Binds":       MigrateBinds(m.Docker.Volumes),
		},
	}
	var created struct {
		ID string `json:"Id"`
	}
	err := m.Docker.call(ctx, http.MethodPost, dockerAPI+"/containers/create?name="+url.QueryEscape(name), body, &created)
	if err == nil && created.ID != "" {
		return created.ID, nil
	}
	info, ierr := m.Docker.Inspect(ctx, name)
	if ierr == nil && info.ID != "" {
		return info.ID, nil
	}
	if err != nil {
		return "", err
	}
	return "", ierr
}

// finishMigrationContainer removes the migrate one-shot. Docker deletes a container's
// logs with it, so the output is saved to the log folder first, after a stop so its
// last lines are in. That record of what the update did to the database then follows
// log retention like the core's.
func (m DockerMigrator) finishMigrationContainer(id string) (bool, error) {
	stop, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	_ = m.Docker.Stop(stop, id)
	cancel()
	m.Docker.SaveLogs(context.Background(), id, logLabelMigrate)
	if err := m.Docker.ConfirmAbsent(context.Background(), id); err != nil {
		return true, err
	}
	return false, nil
}

func (m DockerMigrator) logs(ctx context.Context, id string) (string, error) {
	return m.Docker.ContainerLog(ctx, id)
}

// ContainerLog reads the output of a one-shot made with a TTY, like core migrate's,
// straight from Docker: up to 1 MB of plain text. A container Docker doesn't have
// is ErrNotFound.
func (d *DockerRuntime) ContainerLog(ctx context.Context, id string) (string, error) {
	ctx, cancel := boundDocker(ctx, dockerWaitLimit)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, d.base()+dockerAPI+"/containers/"+url.PathEscape(id)+"/logs?stdout=1&stderr=1", nil)
	if err != nil {
		return "", err
	}
	res, err := dockerHTTPClient(d.Client).Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusNotFound {
		return "", ErrNotFound
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return "", err
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return "", fmt.Errorf("docker logs %s", res.Status)
	}
	return string(raw), nil
}

// ReadDockerLog demuxes the non-TTY docker log stream.
func ReadDockerLog(r io.Reader) (string, error) {
	var out strings.Builder
	if err := copyDockerLog(&out, r); err != nil {
		return "", err
	}
	return out.String(), nil
}

// copyDockerLog demuxes the non-TTY docker log stream into w, one frame at a time.
func copyDockerLog(w io.Writer, r io.Reader) error {
	for {
		var hdr [8]byte
		_, err := io.ReadFull(r, hdr[:])
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		n := binary.BigEndian.Uint32(hdr[4:])
		if n > 1<<20 {
			return fmt.Errorf("docker log frame too large")
		}
		buf := make([]byte, n)
		if _, err := io.ReadFull(r, buf); err != nil {
			return err
		}
		if _, err := w.Write(buf); err != nil {
			return err
		}
	}
}

// logSaveLimit bounds one log save, so a slow engine can't hold up the removal
// and the cleanup that follows it.
var logSaveLimit = 10 * time.Second

// errLogSaveCutOff marks a save that ran past logSaveLimit.
var errLogSaveCutOff = errors.New("log save cut off")

// SaveLogs copies a container's logs, stdout and stderr with timestamps, into a dated
// file in LogDir, so log retention governs them after Docker removes the container.
// label names the file. It does nothing without a LogDir. A failure is logged as a
// warning, leaves no file and never stops the removal that follows.
func (d *DockerRuntime) SaveLogs(ctx context.Context, id, label string) {
	if strings.TrimSpace(d.LogDir) == "" || id == "" {
		return
	}
	_, err := d.saveLogs(ctx, id, label)
	switch {
	case err == nil, errors.Is(err, ErrNotFound):
	case errors.Is(err, errLogSaveCutOff):
		slog.Warn("container logs were not saved before removal: the save was cut off", "container", id, "limit", logSaveLimit, "err", err)
	default:
		slog.Warn("container logs were not saved before removal", "container", id, "err", err)
	}
}

func (d *DockerRuntime) saveLogs(ctx context.Context, id, label string) (string, error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), logSaveLimit)
	defer cancel()
	path, err := d.writeLogFile(ctx, id, label)
	if err != nil && ctx.Err() != nil {
		err = fmt.Errorf("%w after %s: %v", errLogSaveCutOff, logSaveLimit, err)
	}
	return path, err
}

func (d *DockerRuntime) writeLogFile(ctx context.Context, id, label string) (string, error) {
	// A container made with a TTY, like the migrate one-shot, sends plain text,
	// not the stdout and stderr frames of the others.
	var inspected struct {
		Config struct {
			Tty bool `json:"Tty"`
		} `json:"Config"`
	}
	if err := d.call(ctx, http.MethodGet, dockerAPI+"/containers/"+url.PathEscape(id)+"/json", nil, &inspected); err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, d.base()+dockerAPI+"/containers/"+url.PathEscape(id)+"/logs?stdout=1&stderr=1&timestamps=1", nil)
	if err != nil {
		return "", err
	}
	res, err := dockerHTTPClient(d.Client).Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusNotFound {
		return "", ErrNotFound
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return "", fmt.Errorf("docker logs %s", res.Status)
	}
	if err := os.MkdirAll(d.LogDir, 0o700); err != nil {
		return "", err
	}
	short := id
	if len(short) > 12 {
		short = short[:12]
	}
	path := filepath.Join(d.LogDir, logFileLabel(label)+"-"+time.Now().UTC().Format("20060102T150405Z")+"-"+logFileLabel(short)+".log")
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", err
	}
	var copyErr error
	if inspected.Config.Tty {
		_, copyErr = io.Copy(f, res.Body)
	} else {
		copyErr = copyDockerLog(f, res.Body)
	}
	closeErr := f.Close()
	if err := errors.Join(copyErr, closeErr); err != nil {
		// A part-copied file would read as the whole log, so none is kept.
		return "", errors.Join(err, os.Remove(path))
	}
	if info, err := os.Stat(path); err != nil || info.Size() == 0 {
		// A container that never wrote a line leaves no file.
		return "", errors.Join(err, os.Remove(path))
	}
	return path, nil
}

// SavedLog returns the newest log SaveLogs kept for container id under label.
func (d *DockerRuntime) SavedLog(id, label string) (string, error) {
	if strings.TrimSpace(d.LogDir) == "" || id == "" {
		return "", ErrNotFound
	}
	short := id
	if len(short) > 12 {
		short = short[:12]
	}
	files, err := filepath.Glob(filepath.Join(d.LogDir, logFileLabel(label)+"-*-"+logFileLabel(short)+".log"))
	if err != nil {
		return "", err
	}
	if len(files) == 0 {
		return "", ErrNotFound
	}
	sort.Strings(files)
	raw, err := os.ReadFile(files[len(files)-1])
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

// logFileLabel keeps a container name safe as part of a file name.
func logFileLabel(name string) string {
	name = strings.TrimPrefix(strings.TrimSpace(name), "/")
	var b strings.Builder
	for _, c := range name {
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.' {
			b.WriteRune(c)
		} else {
			b.WriteRune('_')
		}
	}
	if b.Len() == 0 || strings.Trim(b.String(), ".") == "" {
		return "container"
	}
	return b.String()
}
