package core

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/demo"
	"github.com/CharitonMedia/togavsu/internal/doctender"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/harness"
	"github.com/CharitonMedia/togavsu/internal/pasu/inference"
)

// aiCard is one tile on the AI screen: a provider and the ways to connect it.
type aiCard struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	About string `json:"about"`
	// SignIn is the harness service to sign in with; empty when there is none.
	SignIn harness.Service `json:"sign_in"`
	// Through names the provider's program that does the sign-in.
	Through string `json:"through"`
	// Key means a pasted API key works; KeyPage is where the provider makes one.
	Key     bool   `json:"key"`
	KeyPage string `json:"key_page"`
	// Address means the person gives the server's address.
	Address bool `json:"address"`
	// Import means an OpenCode settings file brings in its models.
	Import bool `json:"import"`

	provider inference.Provider
	base     string
}

func aiCards() []aiCard {
	cards := []aiCard{
		{ID: "gemini", Name: "Gemini", About: "Google's Gemini models", SignIn: harness.Gemini, Key: true, KeyPage: "https://aistudio.google.com/apikey",
			provider: inference.Compatible, base: "https://generativelanguage.googleapis.com/v1beta/openai"},
		{ID: "claude", Name: "Claude", About: "Anthropic's Claude models", SignIn: harness.Claude, Key: true, KeyPage: "https://platform.claude.com/settings/keys",
			provider: inference.Anthropic, base: "https://api.anthropic.com/v1"},
		{ID: "chatgpt", Name: "ChatGPT", About: "OpenAI's models, through Codex or a key", SignIn: harness.ChatGPT, Key: true, KeyPage: "https://platform.openai.com/api-keys",
			provider: inference.OpenAI, base: "https://api.openai.com/v1"},
		{ID: "grok", Name: "Grok", About: "xAI's Grok models", SignIn: harness.Grok, Key: true, KeyPage: "https://console.x.ai",
			provider: inference.Compatible, base: "https://api.x.ai/v1"},
		{ID: "opencode", Name: "OpenCode", About: "Your OpenCode setup, its local models, and OpenCode's own", SignIn: harness.OpenCode, Key: true, KeyPage: "https://opencode.ai/auth", Import: true,
			provider: inference.Compatible, base: "https://opencode.ai/inference/openai/v1"},
		{ID: "openrouter", Name: "OpenRouter", About: "Hundreds of models on one account", SignIn: harness.OpenRouter, Key: true, KeyPage: "https://openrouter.ai/settings/keys",
			provider: inference.Compatible, base: "https://openrouter.ai/api/v1"},
		{ID: "nvidia", Name: "NVIDIA", About: "NVIDIA's hosted open models", Key: true, KeyPage: "https://build.nvidia.com/settings/api-keys",
			provider: inference.Compatible, base: "https://integrate.api.nvidia.com/v1"},
		{ID: "copilot", Name: "GitHub Copilot", About: "The models in your Copilot plan", SignIn: harness.Copilot},
		{ID: "local", Name: "Your own server", About: "A model server on your network", Address: true, provider: inference.Local},
		{ID: "other", Name: "Another provider", About: "Any OpenAI-compatible service", Key: true, Address: true, provider: inference.Compatible},
	}
	for i := range cards {
		if info, ok := harness.Lookup(cards[i].SignIn); ok {
			cards[i].Through = info.Through
		}
	}
	return cards
}

func aiCardOf(id string) (aiCard, error) {
	for _, c := range aiCards() {
		if c.ID == id {
			return c, nil
		}
	}
	return aiCard{}, domain.NotFound("provider")
}

// aiJobInfo is one row under "Which model does what".
type aiJobInfo struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	About string `json:"about"`
	// Follows is the job whose model this one uses while it has none of its own.
	Follows string `json:"follows"`
	// ClientFiles means the job reads client files.
	ClientFiles bool `json:"client_files"`
}

const (
	aiJobChat      = "chat"
	aiJobAssistant = "assistant"
)

func aiJobs() []aiJobInfo {
	jobs := []aiJobInfo{
		{ID: doctender.JobEveryday, Name: "Everyday work", About: "Reads and files documents, and does any job below that has no model of its own.", ClientFiles: true},
		{ID: doctender.JobCheck, Name: "Second opinion", About: "Checks the everyday model's reading. A different model catches more.", Follows: doctender.JobEveryday, ClientFiles: true},
		{ID: doctender.JobBackup, Name: "Backup", About: "Takes over when the everyday model doesn't answer.", ClientFiles: true},
		{ID: aiJobChat, Name: "AI Chat", About: "The model a new chat starts with. Each person can pick another."},
		{ID: aiJobAssistant, Name: "Assistants and workers", About: "The model a new assistant starts with."},
		{ID: doctender.TaskOCR, Name: "Reading scans", About: "Reads scanned pages. Needs a model that sees pictures.", Follows: doctender.JobEveryday, ClientFiles: true},
		{ID: doctender.TaskPhoto, Name: "Describing photos", About: "Needs a model that sees pictures.", Follows: doctender.JobEveryday, ClientFiles: true},
		{ID: doctender.TaskGrouping, Name: "Grouping photos", About: "Puts photos of one thing together.", Follows: doctender.JobEveryday, ClientFiles: true},
		{ID: doctender.TaskLabeling, Name: "Naming documents", About: "Also reads court notices for dates.", Follows: doctender.JobEveryday, ClientFiles: true},
		{ID: doctender.TaskCategorizing, Name: "Sorting documents", About: "Picks the folder a document belongs in.", Follows: doctender.JobEveryday, ClientFiles: true},
		{ID: doctender.JobSpeech, Name: "Recordings", About: "Turns recordings and the sound of videos into text, with who spoke and when.", ClientFiles: true},
		{ID: doctender.JobSpeechAgain, Name: "Recordings, second listen", About: "Hears a recording again when the first transcript has a gap. A different model catches more.", ClientFiles: true},
		{ID: doctender.JobVoice, Name: "Voice typing", About: "Types what people say into the microphone in AI Chat. Each person reads and fixes the words before sending them."},
		{ID: doctender.JobMeeting, Name: "Staff meetings", About: "Finds the assignments in what is said in a staff meeting. The model for recordings hears it.", Follows: doctender.JobEveryday, ClientFiles: true},
		{ID: doctender.JobDecision, Name: "Decision model", About: "Picks a document's folder first. When it isn't sure enough, the model for sorting documents decides.", ClientFiles: true},
		{ID: doctender.MakePicture, Name: "Pictures", About: "Makes the pictures that someone asks for in AI Chat."},
		{ID: doctender.MakeVideo, Name: "Videos", About: "Makes the short videos, with sound, that someone asks for in AI Chat."},
		{ID: doctender.JobModules, Name: "Modules", About: "Work that your modules ask for.", Follows: doctender.JobEveryday, ClientFiles: true},
	}
	for _, job := range slices.Clone(jobs) {
		if job.ID != doctender.TaskTranscription && slices.Contains(doctender.Tasks(), job.ID) {
			jobs = append(jobs, aiJobInfo{ID: doctender.CheckJob(job.ID), Name: "Second opinion: " + strings.ToLower(job.Name),
				About: "Checks this job instead of the usual second opinion.", Follows: doctender.JobCheck, ClientFiles: true})
		}
	}
	return jobs
}

type aiModelView struct {
	ID      string   `json:"id"`
	Name    string   `json:"name"`
	Efforts []string `json:"efforts"`
	// Speech marks a model for recordings alone, and Decision one that only picks a choice.
	Speech   bool `json:"speech"`
	Decision bool `json:"decision"`
	// Voice marks a model that can type what a person says, with times or without.
	Voice bool `json:"voice"`
	// Writes marks a model that can do the other jobs too.
	Writes bool `json:"writes"`
	// Picture and Video mark a model that makes those, for AI Chat.
	Picture bool `json:"picture"`
	Video   bool `json:"video"`
}

type aiConnectionView struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Card     string `json:"card"`
	How      string `json:"how"`
	SignedIn bool   `json:"signed_in"`
	// Account is whose sign-in this is, when the provider says.
	Account string `json:"account"`
	// Replace lists the ways to put another account, key or file in its place.
	Replace []string `json:"replace"`
	// ClientFiles is the administrator's choice for the whole connection.
	ClientFiles bool          `json:"client_files"`
	Problem     string        `json:"problem"`
	Models      []aiModelView `json:"models"`
	// NoSpeech says why this connection can't take recordings; empty when it can.
	NoSpeech string   `json:"no_speech"`
	Jobs     []string `json:"jobs"`
}

type aiSetupView struct {
	Revision    uint64                   `json:"revision"`
	Cards       []aiCard                 `json:"cards"`
	Connections []aiConnectionView       `json:"connections"`
	Jobs        []aiJobInfo              `json:"jobs"`
	Choices     map[string]inference.Job `json:"choices"`
	// Waiting lists the jobs whose connection was removed. They go nowhere until someone
	// chooses again.
	Waiting  []string   `json:"waiting"`
	Decision aiDecision `json:"decision"`
	// Older is what still decides until an everyday model is chosen here.
	Older string `json:"older"`
	// Refreshing means that some model lists are still being read; look again shortly.
	Refreshing bool `json:"refreshing"`
}

func (a *App) aiSetupRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/v1/ai/setup", a.getAISetup)
	m.HandleFunc("PUT /api/v1/ai/setup/jobs", a.putAIJobs)
	m.HandleFunc("PUT /api/v1/ai/setup/decision", a.putAIDecision)
	m.HandleFunc("POST /api/v1/ai/setup/decision/try", a.tryAIDecision)
	m.HandleFunc("POST /api/v1/ai/setup/keys", a.addAIKey)
	m.HandleFunc("POST /api/v1/ai/setup/opencode", a.importOpenCode)
	m.HandleFunc("POST /api/v1/ai/setup/sign-ins", a.startAISignIn)
	m.HandleFunc("GET /api/v1/ai/setup/sign-ins/{sign_in_id}", a.getAISignIn)
	m.HandleFunc("POST /api/v1/ai/setup/sign-ins/{sign_in_id}/code", a.sendAISignInCode)
	m.HandleFunc("DELETE /api/v1/ai/setup/sign-ins/{sign_in_id}", a.cancelAISignIn)
	m.HandleFunc("PATCH /api/v1/ai/setup/connections/{connection_id}", a.changeAIConnection)
	m.HandleFunc("POST /api/v1/ai/setup/connections/{connection_id}/refresh", a.refreshAIConnection)
	m.HandleFunc("DELETE /api/v1/ai/setup/connections/{connection_id}", a.disconnectAI)
}

// harnessVault seals OpenCode's sign-ins in the firm's settings.
type harnessVault struct{ a *App }

func (v harnessVault) Load(ctx context.Context, mark string) ([]byte, error) {
	store, err := v.a.inferenceStore()
	if err != nil {
		return nil, err
	}
	return store.HarnessAccounts(audit.Detach(ctx), mark)
}

func (v harnessVault) Save(ctx context.Context, mark string, value []byte) error {
	store, err := v.a.inferenceStore()
	if err != nil {
		return err
	}
	return store.SaveHarnessAccounts(audit.Detach(ctx), mark, value)
}

// aiConnected reports whether any provider is connected.
func (a *App) aiConnected(ctx context.Context) (bool, error) {
	store, err := a.inferenceStoreForContext(ctx)
	if err != nil {
		return false, err
	}
	r, err := store.Current(ctx)
	return err == nil && slices.ContainsFunc(r.Connections, func(c inference.Connection) bool { return c.Enabled }), err
}

// noteConnection remembers a problem that only the administrator can fix, and forgets it
// when the connection answers again.
func (a *App) noteConnection(id string, err error) {
	var why doctender.Refusal
	switch {
	case err == nil:
		a.aiProblems.Delete(id)
	case errors.Is(err, doctender.ErrKeyRefused) && errors.As(err, &why):
		a.aiProblems.Store(id, why.Error())
	case errors.Is(err, harness.ErrSignedOut):
		a.aiProblems.Store(id, "Signed out. Use Switch account to sign in again.")
	case errors.Is(err, doctender.ErrKeyRefused):
		a.aiProblems.Store(id, "The provider refused the saved key. Replace it with a new one.")
	}
}

// aiServerOff is said of a model server on the firm's network that gives no answer.
const aiServerOff = "This server is off or can't be reached right now. It works again as soon as it answers."

func (a *App) aiProblem(id string) string {
	v, _ := a.aiProblems.Load(id)
	text, _ := v.(string)
	return text
}

func aiCardFor(c inference.Connection) (string, string) {
	if c.Provider == inference.Harness {
		if info, ok := harness.ForEndpoint(c.EndpointID); ok {
			return string(info.Service), "Signed in through " + info.Through
		}
		return "", "Signed in"
	}
	if c.Provider == inference.Local {
		u, _ := url.Parse(c.BaseURL)
		return "local", "On your network, " + u.Host
	}
	for _, card := range aiCards() {
		if card.base != "" && card.base == c.BaseURL {
			return card.ID, "API key"
		}
	}
	u, _ := url.Parse(c.BaseURL)
	return "other", "API key, " + u.Host
}

// How a connection's account, key or file can be replaced.
const (
	aiBySignIn = "sign_in"
	aiByKey    = "key"
	aiFirstKey = "add_key" // a server that has none yet
	aiByFile   = "file"
)

func aiReplace(c inference.Connection) []string {
	card, _ := aiCardFor(c)
	switch {
	case c.Provider == inference.Harness:
		return []string{aiBySignIn}
	case aiImported(c) && c.Provider == inference.Local:
		return []string{aiByFile}
	case aiImported(c):
		return []string{aiByFile, aiByKey}
	case card == string(harness.OpenRouter): // its sign-in makes a key
		return []string{aiBySignIn, aiByKey}
	case c.CredentialRef == "":
		return []string{aiFirstKey}
	}
	return []string{aiByKey}
}

// aiImported reports whether a connection came from an OpenCode settings file.
func aiImported(c inference.Connection) bool {
	card, _ := aiCardFor(c)
	return c.EndpointID == string(harness.OpenCode) && card != string(harness.OpenCode)
}

func (a *App) aiSetup(ctx context.Context) (aiSetupView, error) {
	store, err := a.inferenceStoreForContext(ctx)
	if err != nil {
		return aiSetupView{}, err
	}
	r, err := store.Current(ctx)
	if err != nil {
		return aiSetupView{}, err
	}
	v := aiSetupView{Revision: r.Revision, Cards: aiCards(), Jobs: aiJobs(), Connections: []aiConnectionView{}, Choices: map[string]inference.Job{}, Waiting: []string{}}
	for _, job := range aiJobs() {
		if choice, ok := r.Jobs[job.ID]; ok && choice.Model == "" {
			v.Waiting = append(v.Waiting, job.ID)
		} else if ok {
			v.Choices[job.ID] = choice
		}
	}
	for _, c := range r.Connections {
		if !c.Enabled {
			continue
		}
		catalog, err := store.Catalog(ctx, c)
		if err != nil {
			return aiSetupView{}, err
		}
		row := aiConnectionView{ID: c.ID, Name: r.Name(c.ID), SignedIn: c.Provider == inference.Harness, ClientFiles: r.ClientFiles(c),
			Problem: a.aiProblem(c.ID), Models: make([]aiModelView, 0, len(catalog)), Jobs: aiJobsOf(r, c.ID)}
		row.Card, row.How = aiCardFor(c)
		row.Replace = aiReplace(c)
		if row.SignedIn && a.harness != nil {
			if row.Account = a.harness.Whose(ctx, c.EndpointID); row.Account == "" {
				late, at := audit.Detach(ctx), c.EndpointID
				go a.harness.AskWhose(late, at) // the next load shows it
			}
		}
		heard := c.Provider == inference.Local // a server's own names say too little
		for id, m := range catalog {
			levels := m.Efforts
			if levels == nil {
				levels = []string{}
			}
			row.Models = append(row.Models, aiModelView{ID: id, Name: cmp.Or(m.Name, id), Efforts: levels, Speech: m.Speech, Decision: m.Decision, Picture: m.Picture, Video: m.Video,
				Voice: doctender.HearsVoice(c.BaseURL, id, m.Speech), Writes: !m.Speech && !m.Picture && !m.Video && !doctender.OnlyHearsVoice(c.BaseURL, id) && (!m.Decision || doctender.DecidesAndWrites(id))})
			heard = heard || m.Speech
		}
		if !heard {
			row.NoSpeech = aiNoSpeech(c, row.Name)
		}
		slices.SortFunc(row.Models, func(a, b aiModelView) int {
			return cmp.Or(strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)), strings.Compare(a.ID, b.ID))
		})
		v.Connections = append(v.Connections, row)
	}
	slices.SortFunc(v.Connections, func(a, b aiConnectionView) int {
		return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
	})
	if v.Decision, err = a.aiDecisionModel(ctx); err != nil {
		return aiSetupView{}, err
	}
	if _, decided := r.Jobs[doctender.JobEveryday]; !decided {
		// The older settings, read the way processing reads them.
		if rt, err := (&doctender.Router{Settings: a.Settings, BaseURLs: a.providerURLs}).Route(ctx, doctender.TaskOCR, false); err == nil {
			v.Older = rt.String()
		}
	}
	return v, nil
}

// aiJobsOf names the jobs that a connection does.
func aiJobsOf(r inference.Registry, id string) []string {
	out := []string{}
	for _, job := range aiJobs() {
		if r.Jobs[job.ID].ConnectionID == id {
			out = append(out, job.Name)
		}
	}
	return out
}

// aiSetupErr words an error for the AI screen.
func aiSetupErr(err error) error {
	var known *domain.APIError
	if errors.As(err, &known) {
		return err
	}
	if text, ok := harness.Message(err); ok {
		return domain.Conflict(text)
	}
	var why doctender.Refusal
	switch {
	case errors.As(err, &why):
		return domain.Invalid("key", why.Error())
	case errors.Is(err, doctender.ErrKeyRefused):
		return domain.Invalid("key", "The provider refused that key. Check that you copied all of it.")
	case errors.Is(err, inference.ErrProvider):
		return domain.Conflict("The provider did not answer. Check the address and this server's internet connection, then try again.")
	}
	return pasuInferenceErr(err)
}

// aiAdmin admits a current administrator to a change. The public demo makes none.
func (a *App) aiAdmin(r *http.Request) (domain.Principal, error) {
	actor, err := a.admin(r)
	if err != nil {
		return actor, err
	}
	if demo.Enabled {
		return actor, domain.Forbidden(demo.Unavailable)
	}
	if err := a.pasuStillAdmin(r.Context(), actor); err != nil {
		return actor, pasuInferenceErr(err)
	}
	return actor, nil
}

func (a *App) writeAISetup(w http.ResponseWriter, r *http.Request, status int) {
	v, err := a.aiSetup(r.Context())
	if err != nil {
		writeErr(w, aiSetupErr(err))
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, status, v)
}

func (a *App) getAISetup(w http.ResponseWriter, r *http.Request) {
	actor, err := a.admin(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	refreshing, err := a.refreshOldLists(r.Context(), actor)
	if err != nil {
		writeErr(w, aiSetupErr(err))
		return
	}
	v, err := a.aiSetup(r.Context())
	if err != nil {
		writeErr(w, aiSetupErr(err))
		return
	}
	v.Refreshing = refreshing
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, v)
}

// refreshOldLists asks the connections whose model list is no longer current for a new one,
// so that a job never offers a model that the account can't use.
func (a *App) refreshOldLists(ctx context.Context, actor domain.Principal) (bool, error) {
	registry, err := a.pickerRegistry(ctx)
	if err != nil {
		return false, err
	}
	var asks []func(context.Context)
	for _, c := range registry.Connections {
		if check, ok := a.pasuModelCatalog.LastCheck(c.ID, c.Revision); !c.Enabled || ok && a.now().Sub(check.CheckedAt) < domain.HarnessCatalogAge {
			continue
		}
		asks = append(asks, func(ctx context.Context) {
			if err := a.refreshAI(ctx, actor, c.ID); err != nil {
				log.Printf("core: the model list of an AI connection was not refreshed: %v", err)
			}
		})
	}
	return a.meanwhile(ctx, domain.PickerRefreshWait, asks), nil
}

// changeAI applies one change to the newest registry, in one transaction with its event.
// It never works from a copy that a screen loaded earlier, so two administrators cannot
// undo each other.
func (a *App) changeAI(ctx context.Context, actor domain.Principal, summary string, change func(context.Context, *inference.Store, *inference.Registry) (map[string]string, error)) error {
	return audit.WithTx(ctx, a.Pool, func(ctx context.Context) error {
		store, err := a.inferenceStoreForContext(ctx)
		if err != nil {
			return err
		}
		old, err := store.Current(ctx)
		if err != nil {
			return err
		}
		if err := a.pasuStillAdmin(ctx, actor); err != nil {
			return err
		}
		next := inference.Registry{Revision: old.Revision + domain.PasuEmptyRegistryRevision, Connections: slices.Clone(old.Connections),
			Approvals: slices.Clone(old.Approvals), Names: maps.Clone(old.Names), Jobs: maps.Clone(old.Jobs)}
		if next.Names == nil {
			next.Names = map[string]string{}
		}
		if next.Jobs == nil {
			next.Jobs = map[string]inference.Job{}
		}
		keys, err := change(ctx, store, &next)
		if err != nil {
			return err
		}
		if err := store.Change(ctx, actor, old.Revision, next, keys); err != nil {
			return err
		}
		return a.publish(ctx, actor, "setting.updated", "setting", domain.ID("pasu.ai_connections"), summary)
	})
}

// aiOperations are what a connection can be used for once the administrator adds it.
var aiOperations = []inference.Operation{inference.Chat, inference.BotStage, inference.Automation}

// allowWhole opens a connection's current revision for every use and every model. files is
// the administrator's choice about client files.
func allowWhole(r *inference.Registry, c inference.Connection, files bool) {
	for _, op := range aiOperations {
		route := inference.Key{ConnectionID: c.ID, ConnectionRevision: c.Revision, Model: inference.AnyModel, Operation: op}
		at := slices.IndexFunc(r.Approvals, func(v inference.Approval) bool { return v.Route == route })
		switch {
		case at < none:
			r.Approvals = append(r.Approvals, inference.Approval{Route: route, Revision: domain.PasuEmptyRegistryRevision, Approved: true, AllowGeneral: true, AllowProtected: files})
		case files && !r.Approvals[at].AllowProtected:
			r.Approvals[at].AllowProtected = true
			r.Approvals[at].Revision += domain.PasuEmptyRegistryRevision
		}
	}
	if !files {
		keepClientFiles(r, c)
	}
}

// keepClientFiles stops everything on a connection from reading client files, approvals of
// single models included.
func keepClientFiles(r *inference.Registry, c inference.Connection) {
	for i, v := range r.Approvals {
		if v.Route.ConnectionID == c.ID && v.Route.ConnectionRevision == c.Revision && v.AllowProtected {
			r.Approvals[i].AllowProtected, r.Approvals[i].Revision = false, v.Revision+domain.PasuEmptyRegistryRevision
		}
	}
}

// aiNew is a connection to save: a provider that has already answered.
type aiNew struct {
	id, name string
	// replace reuses the connection with this ID, for a new key or a new sign-in.
	replace string
	conn    inference.Connection
	key     string
	// files is the first choice about client files; an existing connection keeps its own.
	files bool
	list  inference.Listing
	// keep, for a sign-in, runs before anything is saved and stops one that was cancelled.
	keep func() error
}

func (a *App) saveAIConnection(ctx context.Context, actor domain.Principal, n aiNew) (string, error) {
	if n.keep != nil {
		if err := n.keep(); err != nil {
			return "", err
		}
	}
	var saved inference.Connection
	err := a.changeAI(ctx, actor, "Connected "+n.name, func(ctx context.Context, _ *inference.Store, r *inference.Registry) (map[string]string, error) {
		used := map[string]int{}
		for i, c := range r.Connections {
			used[c.ID] = i
		}
		id := cmp.Or(n.replace, n.id)
		for try := 2; n.replace == ""; try++ {
			at, taken := used[id]
			// A disconnected connection of the same kind comes back under its own ID.
			if !taken || !r.Connections[at].Enabled {
				break
			}
			id = fmt.Sprintf("%s-%d", n.id, try)
		}
		c, files := n.conn, n.files
		c.ID, c.AccountID, c.Enabled, c.Revision = id, id, true, domain.PasuEmptyRegistryRevision
		at, exists := used[id]
		if exists {
			old := r.Connections[at]
			c.Revision = old.Revision + domain.PasuEmptyRegistryRevision
			// The choice about client files was made for this address.
			if old.Enabled && old.BaseURL == c.BaseURL {
				files = r.ClientFiles(old)
			}
			if old.Enabled && c.Provider == inference.Harness {
				c.Revision = old.Revision // a new sign-in keeps its routes, and with them its jobs
			}
		}
		if n.key != "" {
			c.CredentialRef = inference.CredentialReference(c)
		}
		if exists {
			r.Connections[at] = c
		} else {
			r.Connections = append(r.Connections, c)
		}
		// Approvals belong to one revision. Records with evidence stay as history.
		r.Approvals = slices.DeleteFunc(r.Approvals, func(v inference.Approval) bool {
			return v.Route.ConnectionID == id && v.Route.ConnectionRevision != c.Revision && v.Evidence == nil
		})
		for i, v := range r.Approvals {
			if v.Route.ConnectionID == id && v.Route.ConnectionRevision != c.Revision && (v.Approved || v.AllowGeneral || v.AllowProtected) {
				v.Approved, v.AllowGeneral, v.AllowProtected, v.Revision = false, false, false, v.Revision+domain.PasuEmptyRegistryRevision
				r.Approvals[i] = v
			}
		}
		allowWhole(r, c, files)
		if n.replace == "" || r.Names[id] == "" {
			r.Names[id] = aiFreeName(*r, id, n.name)
		}
		saved = c
		if n.key == "" {
			return nil, nil
		}
		return map[string]string{c.CredentialRef: n.key}, nil
	})
	if err != nil {
		return "", err
	}
	store, err := a.inferenceStore()
	if err != nil {
		return "", err
	}
	a.noteConnection(saved.ID, nil)
	_, err = store.RememberCatalogMetadata(ctx, actor, saved, n.list)
	return saved.ID, err
}

// aiFreeName keeps names apart: "Gemini", then "Gemini 2".
func aiFreeName(r inference.Registry, id, name string) string {
	want := name
	for try := 2; ; try++ {
		taken := false
		for _, c := range r.Connections {
			taken = taken || c.ID != id && c.Enabled && strings.EqualFold(r.Name(c.ID), want)
		}
		if !taken {
			return want
		}
		want = fmt.Sprintf("%s %d", name, try)
	}
}

// probeAI asks a new connection for its models before anything is saved, so a wrong key is
// found now and not at the first use.
func (a *App) probeAI(ctx context.Context, c inference.Connection, key string) (aiNew, error) {
	c.ID, c.AccountID, c.Enabled, c.Revision = "new", "new", true, domain.PasuEmptyRegistryRevision
	if key != "" {
		c.CredentialRef = "new"
	}
	n := aiNew{key: key}
	transport, err := a.pasuTransport(ctx)
	if err != nil {
		return n, err
	}
	give := func(context.Context) (string, error) { return key, nil }
	n.list, err = transport.DiscoverCatalogMetadata(ctx, c, give)
	if err != nil {
		return n, err
	}
	if len(n.list.IDs) > domain.PasuInferenceCatalogMaxModels {
		n.list.IDs, n.list.Complete = n.list.IDs[:domain.PasuInferenceCatalogMaxModels], false
	}
	c.CredentialRef = ""
	n.conn = c
	return n, nil
}

// aiAddress cleans the address a person types for a server.
func aiAddress(raw string, local bool) (string, bool, error) {
	raw = strings.TrimSpace(raw)
	if raw != "" && !strings.Contains(raw, "://") {
		raw = map[bool]string{true: "http://", false: "https://"}[local] + raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Scheme != "http" && u.Scheme != "https" {
		return "", false, domain.Invalid("address", "Enter the server's address, such as http://192.168.1.20:8000/v1.")
	}
	u.Path = strings.TrimSuffix(u.Path, "/")
	u.Path = strings.TrimSuffix(u.Path, "/chat/completions")
	if u.Path == "" {
		u.Path = "/v1"
	}
	return u.String(), u.Scheme == "http", nil
}

func (a *App) addAIKey(w http.ResponseWriter, r *http.Request) {
	actor, err := a.aiAdmin(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	var in struct {
		Card         string `json:"card"`
		Key          string `json:"key"`
		Address      string `json:"address"`
		Name         string `json:"name"`
		ConnectionID string `json:"connection_id"`
	}
	raw, err := strictPasuJSON(r, &in)
	if err != nil {
		writeErr(w, err)
		return
	}
	a.onceAI(w, r, actor, "addAiKey", raw, func(ctx context.Context) (any, error) {
		id, err := a.newAIKey(ctx, actor, in.Card, strings.TrimSpace(in.Key), in.Address, strings.TrimSpace(in.Name), in.ConnectionID, nil)
		return aiSaved(id), err
	})
}

// onceAI runs a change unless this request repeats one: then it sends the stored answer.
// The change asks providers questions, so no transaction is open meanwhile; two copies of
// one request sent at the same moment both run.
func (a *App) onceAI(w http.ResponseWriter, r *http.Request, actor domain.Principal, op string, raw []byte, change func(context.Context) (any, error)) {
	w.Header().Set("Cache-Control", "no-store")
	key, body := r.Header.Get("Idempotency-Key"), a.aiDigest(op, raw)
	res, _, err := a.idempotentTx(r.Context(), actor, op, key, body, func(context.Context) (idemResult, error) { return idemResult{}, errAINew })
	if errors.Is(err, errAINew) {
		var out any
		if out, err = change(r.Context()); err != nil {
			writeErr(w, aiSetupErr(err))
			return
		}
		res, _, err = a.idempotentTx(r.Context(), actor, op, key, body, func(context.Context) (idemResult, error) {
			return idemResult{Status: http.StatusOK, Body: out}, nil
		})
	}
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, res.Status, res.Body)
}

// errAINew says that no answer is stored for a request yet.
var errAINew = errors.New("a new request")

func aiSaved(id string) map[string]any { return map[string]any{"connection_id": id} }

// aiDigest stands in for a request body that may hold a key.
func (a *App) aiDigest(op string, raw []byte) []byte {
	h := hmac.New(sha256.New, a.setupKey)
	_, _ = h.Write([]byte("ai.setup:" + op + ":"))
	_, _ = h.Write(raw)
	return h.Sum(nil)
}

func (a *App) newAIKey(ctx context.Context, actor domain.Principal, cardID, key, address, name, replace string, keep func() error) (string, error) {
	card, err := aiCardOf(cardID)
	if err != nil {
		return "", err
	}
	if !card.Key && !card.Address {
		return "", domain.Invalid("card", card.Name+" uses a sign-in, not a key.")
	}
	if key == "" && !card.Address {
		return "", domain.Invalid("key", "Paste the API key.")
	}
	if strings.ContainsAny(key, " \t\r\n") {
		return "", domain.Invalid("key", "An API key has no spaces. Copy it again.")
	}
	if name != "" && !inference.ValidName(name) {
		return "", domain.Invalid("name", "Use a shorter name.")
	}
	c := inference.Connection{Provider: card.provider, BaseURL: card.base, Mode: "api_key", EndpointID: card.ID}
	id, shown := card.ID+"-key", card.Name+" key"
	if card.Address && replace == "" {
		var plain bool
		if c.BaseURL, plain, err = aiAddress(address, card.ID == "local"); err != nil {
			return "", err
		}
		u, _ := url.Parse(c.BaseURL)
		id, shown = aiID(u.Hostname()), u.Host
		// Either address card takes either kind of server, so a wrong card is no error.
		own := inference.Connection{Provider: inference.Local, BaseURL: c.BaseURL, Mode: "local", EndpointID: "local", AllowPrivateHTTP: plain}
		switch {
		case own.LocalAddress():
			c = own
		case plain:
			return "", domain.Invalid("address", "A service on the internet needs an https address, and a server on your own network its local address.")
		case key == "":
			return "", domain.Invalid("key", "Paste the API key.")
		default:
			c.Provider, c.EndpointID = inference.Compatible, "other"
		}
	}
	if replace != "" {
		// The connection keeps its address and its name; only the key is new.
		store, err := a.inferenceStore()
		if err != nil {
			return "", err
		}
		r, err := store.Current(ctx)
		if err != nil {
			return "", err
		}
		at := slices.IndexFunc(r.Connections, func(v inference.Connection) bool { return v.ID == replace && v.Enabled })
		if at < none || r.Connections[at].Provider == inference.Harness {
			return "", domain.NotFound("connection")
		}
		old := r.Connections[at]
		c.Provider, c.BaseURL, c.Mode, c.EndpointID, c.AllowPrivateHTTP = old.Provider, old.BaseURL, old.Mode, old.EndpointID, old.AllowPrivateHTTP
	}
	n, err := a.probeAI(ctx, c, key)
	if err != nil {
		return "", err
	}
	n.id, n.name, n.replace, n.files, n.keep = id, cmp.Or(name, shown), replace, card.ID == "local", keep
	return a.saveAIConnection(ctx, actor, n)
}

// aiID makes a connection's ID from words a person chose elsewhere.
func aiID(from string) string {
	id := strings.Trim(strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			return r
		}
		return '-'
	}, strings.ToLower(from)), "-")
	if len(id) > 60 {
		id = strings.Trim(id[:60], "-")
	}
	return cmp.Or(id, "connection")
}

// importOpenCode adds every model server in a person's own OpenCode settings.
func (a *App) importOpenCode(w http.ResponseWriter, r *http.Request) {
	actor, err := a.aiAdmin(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	var in struct {
		Settings string `json:"settings"`
		// ConnectionID is the connection that the new file replaces.
		ConnectionID string `json:"connection_id"`
	}
	raw, err := strictPasuJSON(r, &in)
	if err != nil {
		writeErr(w, err)
		return
	}
	found, err := harness.ParseOpenCode([]byte(in.Settings))
	if err != nil {
		writeErr(w, domain.Invalid("settings", err.Error()))
		return
	}
	type result struct {
		Name         string `json:"name"`
		ConnectionID string `json:"connection_id"`
		Models       int    `json:"models"`
		Note         string `json:"note"`
	}
	a.onceAI(w, r, actor, "importOpenCodeSettings", raw, func(ctx context.Context) (any, error) {
		results := make([]result, 0, len(found))
		ids := map[string]bool{}
		for _, p := range found {
			ids[aiID(p.ID)] = true
		}
		for _, p := range found {
			id, note, err := a.addOpenCodeProvider(ctx, actor, p, ids, in.ConnectionID)
			if err != nil {
				// One server that can't be added doesn't stop the others.
				var shown *domain.APIError
				if err = aiSetupErr(err); !errors.As(err, &shown) {
					return nil, err
				}
				note = shown.Message
			}
			if id != "" && note == aiServerOff {
				a.aiProblems.Store(id, note)
			}
			results = append(results, result{Name: p.Name, ConnectionID: id, Models: len(p.Models), Note: note})
		}
		return map[string]any{"results": results}, nil
	})
}

// addOpenCodeProvider connects one model server. ids are those of every server in the same
// file: two of them can share an address. replace is a connection from an earlier file whose
// place the server with the same ID takes, wherever it runs now.
func (a *App) addOpenCodeProvider(ctx context.Context, actor domain.Principal, p harness.Provider, ids map[string]bool, replace string) (string, string, error) {
	if p.Skip != "" {
		return "", p.Skip, nil
	}
	c := inference.Connection{Provider: inference.Compatible, BaseURL: p.BaseURL, Mode: "api_key", EndpointID: "opencode"}
	if p.Kind == "anthropic" {
		c.Provider, c.BaseURL, c.EndpointID = inference.Anthropic, "https://api.anthropic.com/v1", "claude"
	}
	for _, card := range aiCards() {
		if c.BaseURL == "" && card.base != "" && card.ID == p.Kind {
			c.Provider, c.BaseURL, c.EndpointID = card.provider, card.base, card.ID
		}
		if card.base == c.BaseURL && card.base != "" {
			c.Provider, c.EndpointID = card.provider, card.ID
		}
	}
	u, err := url.Parse(c.BaseURL)
	if err != nil || u.Host == "" {
		return "", "Togavsu could not tell where this one runs.", nil
	}
	local := c
	local.Provider, local.Mode, local.AllowPrivateHTTP = inference.Local, "local", u.Scheme == "http"
	if own := local.LocalAddress(); own {
		c = local
	} else if p.Key == "" {
		return "", "Its key is not in this file. Connect it with a key instead.", nil
	}
	n, err := a.probeAI(ctx, c, p.Key)
	note := ""
	if err != nil {
		if c.Provider != inference.Local || errors.Is(err, doctender.ErrKeyRefused) {
			return "", "", err
		}
		// The file already names the models, so a server that is off can be added.
		c.ID, c.AccountID, c.Revision = "new", "new", domain.PasuEmptyRegistryRevision
		n = aiNew{key: p.Key, conn: c, list: inference.Listing{Names: map[string]string{}, Efforts: map[string][]string{}}}
		note = aiServerOff
	}
	for _, m := range p.Models {
		if !inference.ValidModelID(m.ID) {
			continue
		}
		if !slices.Contains(n.list.IDs, m.ID) {
			n.list.IDs = append(n.list.IDs, m.ID)
		}
		n.list.Names[m.ID] = cmp.Or(m.Name, n.list.Names[m.ID])
		if len(m.Efforts) > 0 {
			n.list.Efforts[m.ID] = m.Efforts
		}
	}
	n.list.Complete = false
	n.id, n.name, n.files = aiID(p.ID), p.Name, c.Provider == inference.Local
	// Bringing in the same file again refreshes the connection it made before, whatever it is
	// called by now, and so does a server that someone added by hand.
	store, err := a.inferenceStore()
	if err != nil {
		return "", "", err
	}
	r, err := store.Current(ctx)
	if err != nil {
		return "", "", err
	}
	for _, old := range r.Connections {
		if old.Enabled && old.ID == n.id && old.ID == replace && aiImported(old) && old.BaseURL != c.BaseURL {
			n.replace = old.ID
		}
		if old.Enabled && old.Provider == c.Provider && old.BaseURL == c.BaseURL && (old.ID == n.id || !ids[old.ID]) {
			if n.key == "" {
				_, err := store.RememberCatalogMetadata(ctx, actor, old, n.list)
				return old.ID, note, err
			}
			n.replace = old.ID
		}
	}
	id, err := a.saveAIConnection(ctx, actor, n)
	return id, note, err
}

func (a *App) startAISignIn(w http.ResponseWriter, r *http.Request) {
	actor, err := a.aiAdmin(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	var in struct {
		Service harness.Service `json:"service"`
		// ConnectionID is the connection that gets another account. Without it the account
		// is added beside those that are there.
		ConnectionID string `json:"connection_id"`
	}
	if _, err := strictPasuJSON(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	info, ok := harness.Lookup(in.Service)
	if !ok || a.harness == nil {
		writeErr(w, domain.NotFound("sign-in"))
		return
	}
	endpoint, err := a.aiAccount(r.Context(), info, in.ConnectionID)
	if err != nil {
		writeErr(w, aiSetupErr(err))
		return
	}
	flow, err := a.harness.SignIn(audit.Detach(r.Context()), in.Service, endpoint, string(actor.UserID), func(ctx context.Context, info harness.Info, secret string, keep func() error) (string, error) {
		return a.finishAISignIn(ctx, actor, info, in.ConnectionID, secret, keep)
	})
	if err != nil {
		writeErr(w, aiSetupErr(err))
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusAccepted, flow)
}

// aiAccount picks the account that a sign-in is for: the one a connection already has, or
// the service's first free one.
func (a *App) aiAccount(ctx context.Context, info harness.Info, id string) (string, error) {
	store, err := a.inferenceStore()
	if err != nil {
		return "", err
	}
	r, err := store.Current(ctx)
	if err != nil {
		return "", err
	}
	if id != "" {
		at, err := aiConnection(r, id)
		if err != nil {
			return "", err
		}
		c := r.Connections[at]
		if card, _ := aiCardFor(c); card != string(info.Service) || !slices.Contains(aiReplace(c), aiBySignIn) {
			return "", domain.Invalid("connection_id", "That connection belongs to another provider.")
		}
		if info.Endpoint == "" {
			return "", nil
		}
		return c.EndpointID, nil
	}
	if info.Endpoint == "" { // each sign-in makes a key of its own
		return "", nil
	}
	for n := domain.HarnessFirstAccount; ; n++ {
		at := info.Account(n)
		if !slices.ContainsFunc(r.Connections, func(c inference.Connection) bool {
			return c.Enabled && c.Provider == inference.Harness && c.EndpointID == at
		}) {
			return at, nil
		}
	}
}

// finishAISignIn saves the connection once the account has shown its models. A connection
// that already has this account's place gets the new account and keeps its name and jobs.
func (a *App) finishAISignIn(ctx context.Context, actor domain.Principal, info harness.Info, replace, secret string, keep func() error) (string, error) {
	if err := a.pasuStillAdmin(ctx, actor); err != nil {
		return "", err
	}
	store, err := a.inferenceStore()
	if err != nil {
		return "", err
	}
	r, err := store.Current(ctx)
	if err != nil {
		return "", err
	}
	if info.Endpoint == "" { // the provider made a key for Togavsu
		return a.newAIKey(ctx, actor, string(info.Service), secret, "", info.Name, replace, keep)
	}
	n, err := a.probeAI(ctx, inference.Connection{Provider: inference.Harness, Mode: "sign_in", EndpointID: info.Endpoint}, "")
	if err != nil {
		return "", err
	}
	n.id, n.name, n.keep = string(info.Service), info.Name, keep
	for _, old := range r.Connections {
		if old.Enabled && old.Provider == inference.Harness && old.EndpointID == info.Endpoint {
			n.replace = old.ID
		}
	}
	return a.saveAIConnection(ctx, actor, n)
}

func (a *App) aiSignIn(w http.ResponseWriter, r *http.Request, do func(owner, id string) (harness.Flow, error)) {
	actor, err := a.aiAdmin(r)
	if err == nil && a.harness == nil {
		err = domain.NotFound("sign-in")
	}
	if err != nil {
		writeErr(w, err)
		return
	}
	flow, err := do(string(actor.UserID), r.PathValue("sign_in_id"))
	if err != nil {
		writeErr(w, aiSetupErr(err))
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, flow)
}

func (a *App) getAISignIn(w http.ResponseWriter, r *http.Request) {
	a.aiSignIn(w, r, func(owner, id string) (harness.Flow, error) { return a.harness.SignInStatus(id, owner) })
}

func (a *App) sendAISignInCode(w http.ResponseWriter, r *http.Request) {
	a.aiSignIn(w, r, func(owner, id string) (harness.Flow, error) {
		var in struct {
			Code string `json:"code"`
		}
		if _, err := strictPasuJSON(r, &in); err != nil {
			return harness.Flow{}, err
		}
		return a.harness.SubmitCode(id, owner, in.Code)
	})
}

func (a *App) cancelAISignIn(w http.ResponseWriter, r *http.Request) {
	a.aiSignIn(w, r, func(owner, id string) (harness.Flow, error) {
		if err := a.harness.CancelSignIn(id, owner); err != nil {
			return harness.Flow{}, err
		}
		return a.harness.SignInStatus(id, owner)
	})
}

// aiConnection finds a connection that is in use.
func aiConnection(r inference.Registry, id string) (int, error) {
	at := slices.IndexFunc(r.Connections, func(c inference.Connection) bool { return c.ID == id && c.Enabled })
	if at < none {
		return at, domain.NotFound("connection")
	}
	return at, nil
}

func (a *App) changeAIConnection(w http.ResponseWriter, r *http.Request) {
	actor, err := a.aiAdmin(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	var in struct {
		Name        *string `json:"name"`
		ClientFiles *bool   `json:"client_files"`
	}
	raw, err := strictPasuJSON(r, &in)
	if err != nil {
		writeErr(w, err)
		return
	}
	id := r.PathValue("connection_id")
	a.onceAI(w, r, actor, "updateAiConnection/"+id, raw, func(ctx context.Context) (any, error) {
		err := a.changeAI(ctx, actor, "Changed an AI connection", func(_ context.Context, _ *inference.Store, reg *inference.Registry) (map[string]string, error) {
			at, err := aiConnection(*reg, id)
			if err != nil {
				return nil, err
			}
			if in.Name != nil {
				name := strings.TrimSpace(*in.Name)
				if !inference.ValidName(name) || aiFreeName(*reg, id, name) != name {
					return nil, domain.Invalid("name", "Use a short name that no other connection has.")
				}
				reg.Names[id] = name
			}
			if in.ClientFiles != nil {
				if !*in.ClientFiles {
					if jobs := aiClientFileJobs(*reg, id); len(jobs) > none {
						return nil, domain.Conflict("Choose another model first for: " + strings.Join(jobs, ", ") + ". These read client files.")
					}
				}
				if *in.ClientFiles {
					allowWhole(reg, reg.Connections[at], true)
				} else {
					keepClientFiles(reg, reg.Connections[at])
				}
			}
			return nil, nil
		})
		return aiSaved(id), err
	})
}

func aiClientFileJobs(r inference.Registry, id string) []string {
	out := []string{}
	for _, job := range aiJobs() {
		if job.ClientFiles && r.Jobs[job.ID].ConnectionID == id {
			out = append(out, job.Name)
		}
	}
	return out
}

func (a *App) refreshAIConnection(w http.ResponseWriter, r *http.Request) {
	actor, err := a.aiAdmin(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	id := r.PathValue("connection_id")
	a.onceAI(w, r, actor, "refreshAiConnection/"+id, nil, func(ctx context.Context) (any, error) {
		return aiSaved(id), a.refreshAI(ctx, actor, id)
	})
}

func (a *App) refreshAI(ctx context.Context, actor domain.Principal, id string) error {
	store, err := a.inferenceStore()
	if err != nil {
		return err
	}
	reg, err := store.Current(ctx)
	if err != nil {
		return err
	}
	at, err := aiConnection(reg, id)
	if err != nil {
		return err
	}
	c := reg.Connections[at]
	transport, err := a.pasuTransport(ctx)
	if err != nil {
		return err
	}
	_, err = a.refreshPasuInventory(ctx, transport, c, actor, nil, func(ctx context.Context, locked *inference.Store, use func(string) error) error {
		return locked.CheckConnection(ctx, actor, c.ID, c.Revision, func(v inference.Connection, key string) error {
			if v != c {
				return inference.ErrDenied
			}
			if err := a.pasuStillAdmin(ctx, actor); err != nil {
				return err
			}
			return use(key)
		})
	})
	a.noteConnection(id, err)
	if c.Provider == inference.Local && errors.Is(err, inference.ErrProvider) && !errors.Is(err, doctender.ErrKeyRefused) {
		a.aiProblems.Store(id, aiServerOff)
	}
	return err
}

func (a *App) signOutAI(ctx context.Context, id string, leave []string) error {
	store, err := a.inferenceStore()
	if err != nil {
		return err
	}
	r, err := store.Current(ctx)
	if err != nil {
		return err
	}
	at, err := aiConnection(r, id)
	if err != nil {
		return err
	}
	c := r.Connections[at]
	if c.Provider != inference.Harness || a.harness == nil {
		return nil
	}
	if err := aiMayLeave(r, id, leave); err != nil {
		return err
	}
	if err := a.harness.SignOut(audit.Detach(ctx), c.EndpointID); err != nil {
		log.Printf("core: sign out of AI connection %s: %v", id, err)
		return domain.Conflict("The account could not be signed out here. Try again.")
	}
	return nil
}

func aiStillWorks(jobs []string) error {
	return domain.Conflict("Choose another model first for: " + strings.Join(jobs, ", ") + ".")
}

// aiMayLeave stops a removal that would leave a job without a model when the person was
// not told about that job.
func aiMayLeave(r inference.Registry, id string, leave []string) error {
	untold := []string{}
	for _, job := range aiJobs() {
		if r.Jobs[job.ID].ConnectionID == id && !slices.Contains(leave, job.ID) {
			untold = append(untold, job.Name)
		}
	}
	if len(untold) > none {
		return aiStillWorks(untold)
	}
	return nil
}

// aiLeave takes a job's model away. A job that would otherwise go on with Everyday work's
// model, or with the older settings, waits instead: nothing moves to another provider
// without a new choice.
func aiLeave(r *inference.Registry, job aiJobInfo) {
	if job.ID == doctender.JobEveryday || job.Follows != "" {
		r.Jobs[job.ID] = inference.Job{}
		return
	}
	delete(r.Jobs, job.ID)
}

func (a *App) disconnectAI(w http.ResponseWriter, r *http.Request) {
	actor, err := a.aiAdmin(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	id := r.PathValue("connection_id")
	leave := strings.Split(r.URL.Query().Get("leave_jobs"), ",")
	a.onceAI(w, r, actor, "disconnectAi/"+id, []byte(strings.Join(leave, ",")), func(ctx context.Context) (any, error) {
		// Sign out first: a sign-out that fails can then be tried again.
		if err := a.signOutAI(ctx, id, leave); err != nil {
			return nil, err
		}
		err := a.changeAI(ctx, actor, "Removed an AI connection", func(_ context.Context, _ *inference.Store, reg *inference.Registry) (map[string]string, error) {
			at, err := aiConnection(*reg, id)
			if err != nil {
				return nil, err
			}
			if err := aiMayLeave(*reg, id, leave); err != nil {
				return nil, err
			}
			for _, job := range aiJobs() {
				if reg.Jobs[job.ID].ConnectionID == id {
					aiLeave(reg, job)
				}
			}
			reg.Connections[at].Enabled, reg.Connections[at].CredentialRef = false, ""
			reg.Connections[at].Revision += domain.PasuEmptyRegistryRevision
			reg.Approvals = slices.DeleteFunc(reg.Approvals, func(v inference.Approval) bool { return v.Route.ConnectionID == id && v.Evidence == nil })
			for i, v := range reg.Approvals {
				if v.Route.ConnectionID == id && (v.Approved || v.AllowGeneral || v.AllowProtected) {
					v.Approved, v.AllowGeneral, v.AllowProtected, v.Revision = false, false, false, v.Revision+domain.PasuEmptyRegistryRevision
					reg.Approvals[i] = v
				}
			}
			delete(reg.Names, id)
			return nil, nil
		})
		a.aiProblems.Delete(id)
		return aiSaved(id), err
	})
}

func (a *App) putAIJobs(w http.ResponseWriter, r *http.Request) {
	actor, err := a.aiAdmin(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	var in struct {
		Choices map[string]*inference.Job `json:"choices"`
		// AllowClientFiles lists connections that the person has just let read client files,
		// because a job here needs it.
		AllowClientFiles []string `json:"allow_client_files"`
	}
	raw, err := strictPasuJSON(r, &in)
	if err != nil {
		writeErr(w, err)
		return
	}
	a.onceAI(w, r, actor, "chooseAiModels", raw, func(ctx context.Context) (any, error) {
		err := a.changeAI(ctx, actor, "Chose which AI model does which job", func(ctx context.Context, store *inference.Store, reg *inference.Registry) (map[string]string, error) {
			known := map[string]aiJobInfo{}
			for _, job := range aiJobs() {
				known[job.ID] = job
			}
			for id := range in.Choices {
				if known[id].ID == "" {
					return nil, domain.Invalid("choices", "There is no such job.")
				}
			}
			for _, job := range aiJobs() {
				pick, sent := in.Choices[job.ID]
				if !sent {
					continue
				}
				if pick == nil {
					if _, had := reg.Jobs[job.ID]; had && job.ID == doctender.JobEveryday {
						aiLeave(reg, job) // the older settings don't come back
					} else {
						delete(reg.Jobs, job.ID)
					}
					continue
				}
				at, err := aiConnection(*reg, pick.ConnectionID)
				if err != nil {
					return nil, domain.Conflict(job.Name + ": that connection is not there any more. Reload the page.")
				}
				c := reg.Connections[at]
				catalog, err := store.Catalog(ctx, c)
				if err != nil {
					return nil, err
				}
				model, listed := catalog[pick.Model]
				if !listed {
					return nil, domain.Conflict(job.Name + ": " + reg.Name(c.ID) + " no longer lists that model. Pick another.")
				}
				if pick.Effort != "" && !slices.Contains(model.Efforts, pick.Effort) {
					return nil, domain.Conflict(job.Name + ": that model has no such thinking level.")
				}
				if why := aiMisfit(job.ID, c, pick.Model, model); why != "" {
					return nil, domain.Conflict(job.Name + ": " + why)
				}
				files := reg.ClientFiles(c)
				if job.ClientFiles && !files {
					if !slices.Contains(in.AllowClientFiles, c.ID) {
						return nil, domain.Conflict(job.Name + " reads client files. Allow " + reg.Name(c.ID) + " to read them first.")
					}
					files = true
				}
				allowWhole(reg, c, files)
				reg.Jobs[job.ID] = *pick
			}
			_, decided := reg.Jobs[doctender.JobEveryday]
			for id := range reg.Jobs {
				if !decided && known[id].ClientFiles {
					return nil, domain.Invalid("choices", "Choose a model for Everyday work first.")
				}
			}
			return nil, nil
		})
		return aiSaved(""), err
	})
}

// aiMisfit says why a model can't do a job that it wasn't made for. Any model that writes can
// make decisions too. A model on the firm's own server may have any name, so a recording can
// go to each of those.
func aiMisfit(job string, c inference.Connection, id string, m inference.CatalogModelMeta) string {
	if job == doctender.MakePicture || job == doctender.MakeVideo {
		if !aiMakes(job, m) {
			return "that model doesn't make " + pasuMakeWord(job) + ". Pick one that does, from a Gemini API key."
		}
		return ""
	}
	if m.Picture || m.Video {
		return "that model only makes pictures or videos. Pick another."
	}
	voice := doctender.OnlyHearsVoice(c.BaseURL, id)
	hears, picks := job == doctender.JobSpeech || job == doctender.JobSpeechAgain, job == doctender.JobDecision
	switch {
	case !picks && m.Decision && !doctender.DecidesAndWrites(id):
		return "that is a decision model, which writes nothing. Pick another."
	case c.Provider == inference.Local:
		return ""
	case job == doctender.JobVoice:
		if !voice && !m.Speech {
			return "that model doesn't turn speech into words. Pick one that does."
		}
	case hears && voice:
		return "that model doesn't say when each thing was said, which a transcript needs. Pick another."
	case hears && !m.Speech:
		return "that model doesn't transcribe. Pick one that does."
	case !hears && (m.Speech || voice):
		return "that model only transcribes recordings. Pick another."
	}
	return ""
}

// aiConnections serves Doc Tender, court notices, speech and modules from the AI screen.
type aiConnections struct{ a *App }

func (c aiConnections) Jobs(ctx context.Context) (map[string]doctender.Assigned, error) {
	store, err := c.a.inferenceStoreForContext(ctx)
	if err != nil {
		return nil, err
	}
	r, err := store.Current(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[string]doctender.Assigned, len(r.Jobs))
	for job, v := range r.Jobs {
		out[job] = doctender.Assigned{Route: doctender.Route{Provider: doctender.ConnectionRoute(v.ConnectionID), Model: v.Model}, Effort: v.Effort}
	}
	return out, nil
}

func (c aiConnections) find(ctx context.Context, id string) (inference.Connection, string, error) {
	store, err := c.a.inferenceStore()
	if err != nil {
		return inference.Connection{}, "", err
	}
	r, err := store.Current(ctx)
	if err != nil {
		return inference.Connection{}, "", err
	}
	at, err := aiConnection(r, id)
	if err != nil {
		return inference.Connection{}, "", errors.New("the AI connection " + id + " is not there any more")
	}
	return r.Connections[at], r.Name(id), nil
}

// writes reports whether a model makes a decision in words, because it wasn't made for them.
// One that its provider has stopped listing is asked as a decision model, as before.
func (c aiConnections) writes(ctx context.Context, conn inference.Connection, model string) (bool, error) {
	store, err := c.a.inferenceStore()
	if err != nil {
		return false, err
	}
	catalog, err := store.Catalog(ctx, conn)
	if err != nil {
		return false, err
	}
	m, listed := catalog[model]
	return listed && !m.Decision, nil
}

// Address is where a connection sends recordings.
func (c aiConnections) Address(ctx context.Context, id string) string {
	conn, _, err := c.find(audit.Detach(ctx), id)
	switch {
	case err != nil:
		return ""
	case conn.Provider == inference.Harness:
		if own, _ := harness.ForEndpoint(conn.EndpointID); own.Service == harness.Grok {
			return harness.GrokSpeechBase
		}
		return "" // OpenCode's service, with the usual limits
	}
	return conn.BaseURL
}

// Health asks a connection for its model list, as the older providers are asked.
func (c aiConnections) Health(ctx context.Context, id string) error {
	ctx = audit.Detach(ctx)
	conn, name, err := c.find(ctx, id)
	if err != nil {
		return err
	}
	if conn.Provider == inference.Harness {
		// Its program would have to start for this; the call itself tells soon enough.
		if text := c.a.aiProblem(id); text != "" {
			return errors.New(name + ": " + text)
		}
		return nil
	}
	store, err := c.a.inferenceStore()
	if err != nil {
		return err
	}
	transport, err := c.a.pasuTransport(ctx)
	if err != nil {
		return err
	}
	_, _, err = transport.DiscoverCatalog(ctx, conn, func(ctx context.Context) (string, error) {
		key := ""
		return key, store.Credential(ctx, conn, func(v string) { key = v })
	})
	c.a.noteConnection(id, err)
	if err != nil {
		return errors.New(name + " does not answer")
	}
	return nil
}

func (c aiConnections) Call(ctx context.Context, to doctender.Assigned, req doctender.Request) (doctender.Response, error) {
	id, _ := doctender.ConnectionID(to.Provider)
	ctx = audit.Detach(ctx)
	conn, name, err := c.find(ctx, id)
	if err != nil {
		return doctender.Response{}, err
	}
	key := inference.Key{ConnectionID: id, ConnectionRevision: conn.Revision, Model: to.Model, Operation: inference.Automation}
	req.Effort = to.Effort
	if len(req.Choices) > 0 {
		words, err := c.writes(ctx, conn, to.Model)
		if err != nil {
			return doctender.Response{}, err
		}
		if words {
			req = req.InWords()
		}
	}
	// Every job here can hold client files, so each one needs the administrator's choice.
	resp, _, err := c.a.callPasuInference(ctx, systemPrincipal(), inference.Request{Primary: key, Class: inference.Protected}, req,
		func(_ context.Context, k inference.Key, _ inference.DataClass) error {
			if k != key {
				return inference.ErrDenied
			}
			return nil
		})
	switch {
	case errors.Is(err, inference.ErrDenied):
		return resp, errors.New(name + " may not read client files, or no longer offers " + to.Model + "; see the AI screen")
	case errors.Is(err, inference.ErrProvider):
		log.Printf("core: %s did not answer with %s: %s", name, to.Model, strings.ReplaceAll(err.Error(), "\n", "; "))
		var why doctender.Refusal
		if errors.As(err, &why) {
			return resp, fmt.Errorf("%s did not answer. %w", name, why)
		}
		return resp, errors.New(cmp.Or(c.a.aiProblem(id), name+" did not answer"))
	}
	return resp, err
}

// aiSelection resolves a saved model choice against the AI screen. An empty choice takes
// the administrator's model for the job. A choice on a connection that has since had a new
// key moves to its current revision, when the administrator opened the whole connection and
// it still offers the model. Every other choice comes back as it was, and the exact check
// before a call still decides.
func (a *App) aiSelection(ctx context.Context, job string, saved pasuBotPickerSelection) pasuBotPickerSelection {
	store, err := a.inferenceStoreForContext(ctx)
	if err != nil {
		return saved
	}
	r, err := store.Current(ctx)
	if err != nil {
		return saved
	}
	next := saved
	if saved.ConnectionID == "" && saved.Model == "" {
		pick := r.Jobs[job]
		next = pasuBotPickerSelection{ConnectionID: pick.ConnectionID, Model: pick.Model, Effort: pick.Effort}
	}
	at, err := aiConnection(r, next.ConnectionID)
	if err != nil {
		return saved
	}
	c := r.Connections[at]
	whole := inference.Key{ConnectionID: c.ID, ConnectionRevision: c.Revision, Model: inference.AnyModel, Operation: inference.Chat}
	if !slices.ContainsFunc(r.Approvals, func(v inference.Approval) bool { return v.Route == whole && v.Approved }) {
		return saved
	}
	catalog, err := store.Catalog(ctx, c)
	if err != nil || catalog[next.Model].Availability != inference.ModelAvailable {
		return saved
	}
	next.ConnectionRevision = int64(c.Revision)
	return next
}

// aiNames is how a person reads a saved choice: the connection's name and the model's.
func (a *App) aiNames(ctx context.Context, connection, model string) (string, string) {
	if connection == "" {
		return "", ""
	}
	store, err := a.inferenceStoreForContext(ctx)
	if err != nil {
		return "", ""
	}
	r, err := store.Current(ctx)
	if err != nil {
		return "", ""
	}
	at, err := aiConnection(r, connection)
	if err != nil {
		return "", model
	}
	catalog, err := store.Catalog(ctx, r.Connections[at])
	if err != nil {
		return r.Name(connection), model
	}
	return r.Name(connection), cmp.Or(catalog[model].Name, model)
}
