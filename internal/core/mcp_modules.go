package core

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"maps"
	"mime"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/identity"
	"github.com/CharitonMedia/togavsu/internal/modules"
	"github.com/CharitonMedia/togavsu/internal/settings"
)

// moduleTool is one operation an enabled module lists in its /api/openapi.json for a
// context token. /mcp lists it as "{module}__{operationId}" and runs it the way a
// person's screen does: the core issues a context token for the caller (role, client
// scope and module access checked there), and the module checks that token.
type moduleTool struct {
	Module     string
	ModuleName string
	Name       string
	Method     string
	Path       string // under /m/{module}
	Summary    string
	// PathParams are the route's path parameters, sorted by name, each with its
	// schema and its OpenAPI style and explode. Only style simple is listed, for a
	// value that is one string, number or boolean.
	PathParams []toolParam
	Body       string // "json", "form" or "" for none
	// BodyMedia is the Content-Type a JSON body goes as when the module's document
	// declares no application/json for it, only another JSON type such as
	// application/merge-patch+json; "" means application/json.
	BodyMedia string
	// FormJoined are the form body's fields that the module's document reads as one
	// comma-joined value (encoding style form, explode false), sorted. Every other
	// field takes OpenAPI's default, style form with explode true: each array item
	// as its own name=value, and each object property as its own property=value.
	FormJoined []string
	// BodyRequired is true when the module's document marks the request body required.
	BodyRequired bool
	// Query lists the query parameters the module documents, with their schemas.
	Query []toolParam
	// BodySchema is the request body's JSON schema; nil when the module gave none.
	BodySchema map[string]any
	// Defs holds the module's shared schemas that the body and query schemas point
	// at as "#/$defs/{name}". It goes at the root of the tool's inputSchema, where
	// those references resolve.
	Defs map[string]any
	// Idempotent is true when the operation takes an Idempotency-Key header.
	Idempotent bool
	// IdempotencyRequired is true when the operation's document marks that header
	// required, so a call without a key is refused before the module.
	IdempotencyRequired bool
	// Headers are the other request headers the operation declares that a call can
	// send: the conditional headers forwardableHeader allows, sorted by name.
	Headers []toolParam
	// Accept is the Accept header a call sends: the media types the operation's
	// success responses declare, or application/json when it declares none.
	Accept string
	// Revision is the SHA-256 of the tool's route and input. The list gives it, and
	// a call must send it back, so a call made from an older list is refused when
	// an update changed the route or the input under the same name. A call whose
	// revision still matches goes on after an update, since the tool it calls is
	// the same.
	Revision string
}

// toolParam is one path, query or header parameter of a module tool.
type toolParam struct {
	Name     string
	Required bool
	// Schema carries the parameter's description, added when the list is read.
	Schema map[string]any
	// Style and Explode say how the module reads an array or object value, as in
	// OpenAPI; empty Style is the default for where the parameter goes ("form" in
	// the query, "simple" in the path) and nil Explode is OpenAPI's default for it.
	Style   string
	Explode *bool
	// Content is the JSON media type of a parameter the module declares with
	// content instead of a schema, such as application/json; "" otherwise. The
	// value then goes as one query value holding its compact JSON, and Style and
	// Explode don't apply.
	Content string
}

type moduleToolEntry struct {
	version string
	deploys uint64
	tools   []moduleTool
	size    int // the tools' listing in bytes, with the comma before each tool
}

// moduleToolCache keeps each module's tools until its installed version changes, its
// container is deployed again, or it is disabled or removed; each tools/list drops the
// entries of modules that are no longer enabled at the revision cached. A module
// revision being read is read once: lists that ask for it meanwhile wait for that
// read instead of starting their own.
type moduleToolCache struct {
	mu       sync.Mutex
	byModule map[string]moduleToolEntry
	reading  map[moduleRevision]*moduleRead
}

// keepOnly drops every cached module whose tools aren't the current revision of an
// enabled module: a module disabled or removed, or one updated or deployed again.
func (c *moduleToolCache) keepOnly(current map[string]moduleRevision) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for id, e := range c.byModule {
		if rev, ok := current[id]; !ok || rev.version != e.version || rev.deploys != e.deploys {
			delete(c.byModule, id)
		}
	}
}

// forget drops one module's cached tools.
func (c *moduleToolCache) forget(module string) {
	c.mu.Lock()
	delete(c.byModule, module)
	c.mu.Unlock()
}

// moduleRevision is one module's installed version and container deploy.
type moduleRevision struct {
	module, version string
	deploys         uint64
}

// moduleRead is one read of a module's document; done closes when entry is set.
type moduleRead struct {
	done  chan struct{}
	entry moduleToolEntry
}

const moduleToolSep = "__"

// moduleToolLimit is the most bytes one module tool call returns, as for core files.
const moduleToolLimit = 16 << 20

var unsafeToolChars = regexp.MustCompile(`[^A-Za-z0-9_-]`)

var errModuleAnswerTooLarge = errors.New("mcp: module answer is over the limit")

// moduleRecorder records a module's answer and stops taking bytes past the limit.
type moduleRecorder struct {
	*httptest.ResponseRecorder
	over    bool
	aborted bool // the module proxy gave up partway through the answer
}

func (m *moduleRecorder) Write(p []byte) (int, error) {
	if m.over || m.Body.Len()+len(p) > moduleToolLimit {
		m.over = true
		return 0, errModuleAnswerTooLarge
	}
	return m.ResponseRecorder.Write(p)
}

func (m *moduleRecorder) WriteString(s string) (int, error) { return m.Write([]byte(s)) }

// WriteHeader keeps the module's final status. The proxy passes on a 1xx
// informational answer, such as 103 Early Hints, before the final one; recording it
// would report the call as 103 whatever the module answered after it.
func (m *moduleRecorder) WriteHeader(code int) {
	if code >= http.StatusContinue && code < http.StatusOK && code != http.StatusSwitchingProtocols {
		return
	}
	m.ResponseRecorder.WriteHeader(code)
}

// serveModule runs one request into rec. The module proxy aborts with
// http.ErrAbortHandler when the limit stops its copy, or when the module stops
// or stalls partway through its answer; either abort ends here, as rec.over or
// rec.aborted, so a caller off the request goroutine can't crash the core.
func (a *App) serveModule(rec *moduleRecorder, r *http.Request) {
	defer func() {
		if v := recover(); v != nil {
			if v == http.ErrAbortHandler {
				rec.aborted = !rec.over
				return
			}
			panic(v)
		}
	}()
	a.Handler().ServeHTTP(rec, r)
}

// moduleTools lists the MCP tools of every enabled module.
func (a *App) moduleTools(ctx context.Context) []moduleTool {
	ids, lists := a.moduleToolLists(ctx)
	return joinModuleTools(ids, lists, moduleToolLimit)
}

// moduleToolLists reads the tools of every enabled module: ids[i] is the module whose
// tools are lists[i].
func (a *App) moduleToolLists(ctx context.Context) (ids []string, lists []moduleToolEntry) {
	if a.ext == nil || a.ext.Modules == nil {
		return nil, nil
	}
	enabled, err := a.ext.Modules.Enabled(ctx)
	if err != nil {
		return nil, nil
	}
	// A module disabled, removed or deployed again since the last list drops its old
	// tools here, so its schemas don't stay in memory until a restart.
	current := make(map[string]moduleRevision, len(enabled))
	for _, in := range enabled {
		current[in.ID] = moduleRevision{module: in.ID, version: in.Version, deploys: a.ext.Modules.Deploys(in.ID)}
	}
	a.modTools.keepOnly(current)
	wait := a.moduleToolWait(ctx)
	lists = make([]moduleToolEntry, len(enabled))
	var wg sync.WaitGroup
	for i, in := range enabled {
		wg.Go(func() {
			// A panic here is off the request goroutine, where nothing would
			// recover it; that module is left out of this list instead.
			defer func() {
				if v := recover(); v != nil {
					log.Printf("mcp: tool list for module %s: %v", in.ID, v)
					lists[i] = moduleToolEntry{}
				}
			}()
			c, cancel := context.WithTimeout(ctx, wait)
			defer cancel()
			lists[i] = a.toolsOf(c, in)
		})
	}
	wg.Wait()
	ids = make([]string, len(enabled))
	for i, in := range enabled {
		ids[i] = in.ID
	}
	return ids, lists
}

// listingSize is how many bytes tools add to a tools/list answer: each one's listing
// and the comma before it.
func listingSize(tools []moduleTool) int {
	var size int
	for _, t := range tools {
		b, _ := json.Marshal(t.listEntry())
		size += len(b) + len(",")
	}
	return size
}

// joinModuleTools joins the modules' tools into one list whose listing, commas
// included, keeps within limit bytes: a module whose tools would pass it is left out
// of this list.
func joinModuleTools(ids []string, lists []moduleToolEntry, limit int) []moduleTool {
	var out []moduleTool
	var listed int
	for i, l := range lists {
		if listed+l.size > limit {
			log.Printf("mcp: tool list for module %s left out: the list would pass its size limit", ids[i])
			continue
		}
		listed += l.size
		out = append(out, l.tools...)
	}
	return out
}

// moduleToolWait is modules.tool_list_seconds: how long tools/list waits for one
// module's openapi.json. A module that doesn't answer in time is left out of that list
// and read again on the next one, so one stalled module can't hide every other tool.
func (a *App) moduleToolWait(ctx context.Context) time.Duration {
	return a.settingSeconds(ctx, "modules.tool_list_seconds")
}

// moduleCallWait is how long a tools/call waits for the module: modules.tool_call_seconds
// when the firm turns on modules.tool_call_limit. ok is false, no limit, otherwise.
func (a *App) moduleCallWait(ctx context.Context) (wait time.Duration, ok bool) {
	if on, _ := a.Settings.Get(ctx, "modules.tool_call_limit"); on != "true" {
		return wait, false
	}
	return a.settingSeconds(ctx, "modules.tool_call_seconds"), true
}

// settingSeconds reads a whole-seconds setting, falling back to its registry default.
func (a *App) settingSeconds(ctx context.Context, key string) time.Duration {
	v, _ := a.Settings.Get(ctx, key)
	d, err := time.ParseDuration(v + "s")
	if err == nil { // the registry keeps it at 1 or more
		return d
	}
	for _, def := range settings.Definitions() {
		if def.Key == key {
			d, _ = time.ParseDuration(def.Default + "s")
		}
	}
	return d
}

func (a *App) toolsOf(ctx context.Context, in *modules.Installed) moduleToolEntry {
	c := &a.modTools
	// The count is read before the document, so a document an old container serves
	// while an update brings up the new one is kept under the old count and read
	// again once the new container is up.
	deploys := a.ext.Modules.Deploys(in.ID)
	rev := moduleRevision{module: in.ID, version: in.Version, deploys: deploys}
	c.mu.Lock()
	if e, ok := c.byModule[in.ID]; ok && e.version == in.Version && e.deploys == deploys {
		c.mu.Unlock()
		return e
	}
	if read, ok := c.reading[rev]; ok {
		c.mu.Unlock()
		select {
		case <-read.done:
			return read.entry
		case <-ctx.Done():
			return moduleToolEntry{}
		}
	}
	read := &moduleRead{done: make(chan struct{})}
	if c.reading == nil {
		c.reading = map[moduleRevision]*moduleRead{}
	}
	c.reading[rev] = read
	c.mu.Unlock()
	go func() {
		defer func() {
			if v := recover(); v != nil {
				log.Printf("mcp: tool list for module %s: %v", in.ID, v)
			}
			c.mu.Lock()
			delete(c.reading, rev)
			c.mu.Unlock()
			close(read.done)
		}()
		read.entry = a.readToolsOf(ctx, in, deploys)
	}()
	select {
	case <-read.done:
		return read.entry
	case <-ctx.Done():
		return moduleToolEntry{}
	}
}

// noViewer gives a request the core makes to a module on a bot's behalf no sign-in
// of its own. It would otherwise share the /mcp request's, and the frame proxy would
// mint the viewer's frame CSRF token or a viewer context token for the module from it.
// A tool call carries only the context token the core issued for it.
func noViewer(ctx context.Context) context.Context {
	return context.WithValue(ctx, callerKey{}, &callerMemo{done: true, err: domain.Unauthenticated("a module tool request carries no sign-in")})
}

// readToolsOf reads a module's document and caches its tools.
func (a *App) readToolsOf(ctx context.Context, in *modules.Installed, deploys uint64) moduleToolEntry {
	c := &a.modTools
	req, err := http.NewRequestWithContext(noViewer(ctx), http.MethodGet, "/m/"+in.ID+"/api/openapi.json", nil)
	if err != nil {
		return moduleToolEntry{}
	}
	req.Header.Set("Accept", "application/json")
	rec := &moduleRecorder{ResponseRecorder: httptest.NewRecorder()}
	a.serveModule(rec, req)
	if rec.over || rec.aborted || rec.Code != http.StatusOK || ctx.Err() != nil {
		return moduleToolEntry{} // not cached: a module that is starting is read again on the next list
	}
	name := in.Manifest.Name
	if name == "" {
		name = in.ID
	}
	tools, ok := parseModuleToolsContext(ctx, in.ID, name, rec.Body.Bytes())
	if !ok || ctx.Err() != nil {
		return moduleToolEntry{} // not cached: a document that doesn't parse is read again next time
	}
	entry := moduleToolEntry{version: in.Version, deploys: deploys, tools: tools, size: listingSize(tools)}
	if ctx.Err() != nil {
		return moduleToolEntry{}
	}
	c.mu.Lock()
	if c.byModule == nil {
		c.byModule = map[string]moduleToolEntry{}
	}
	c.byModule[in.ID] = entry
	c.mu.Unlock()
	return entry
}

type openapiParam struct {
	Ref         string         `json:"$ref"`
	Name        string         `json:"name"`
	In          string         `json:"in"`
	Required    bool           `json:"required"`
	Description string         `json:"description"`
	Schema      map[string]any `json:"schema"`
	Style       string         `json:"style"`
	Explode     *bool          `json:"explode"`
	// Content is set when the parameter is declared by media type instead of by
	// schema, style and explode.
	Content map[string]struct {
		Schema map[string]any `json:"schema"`
	} `json:"content"`
}

// jsonContent reads a parameter declared with content. ok is true only for a single
// JSON media type (application/json, or one ending in +json) with no schema beside
// it, the one kind a call can send as the module reads it; media is that type
// without its parameters.
func (p openapiParam) jsonContent() (media string, schema map[string]any, ok bool) {
	if p.Schema != nil {
		return "", nil, false
	}
	for declared, c := range p.Content {
		essence, _, err := mime.ParseMediaType(declared)
		if ok || err != nil || !isJSONMedia(essence) {
			return "", nil, false
		}
		media, schema, ok = essence, c.Schema, true
	}
	return media, schema, ok
}

// jsonMedia is the JSON media type a JSON body goes as unless the module's document
// declares only another JSON type.
const jsonMedia = "application/json"

// isJSONMedia reports whether essence, a media type without its parameters, is JSON:
// application/json, or a type ending in +json such as application/merge-patch+json.
func isJSONMedia(essence string) bool {
	return essence == jsonMedia || strings.HasSuffix(essence, "+json")
}

// jsonBodyType picks the JSON media type a request body is sent as. declared is the
// key of b.Content it came from, and media is the normalized type with parameters.
// Plain application/json wins, then parameterized application/json, then the first
// other JSON type in sorted order. isJSON is false when b declares no JSON type.
func jsonBodyType(b *openapiBodySpec) (declared, media string, isJSON bool) {
	var preferred bool
	for _, key := range slices.Sorted(maps.Keys(b.Content)) {
		essence, params, err := mime.ParseMediaType(key)
		if err != nil || !isJSONMedia(essence) {
			continue
		}
		candidate := mime.FormatMediaType(essence, params)
		if candidate == "" {
			continue
		}
		plain := essence == jsonMedia
		if !isJSON || (plain && !preferred) || (candidate == jsonMedia && media != jsonMedia) {
			declared, media, isJSON, preferred = key, candidate, true, plain
		}
	}
	return
}

// openapiComponents is the part of a module's document that $refs point into.
type openapiComponents struct {
	Schemas       map[string]any             `json:"schemas"`
	Parameters    map[string]openapiParam    `json:"parameters"`
	RequestBodies map[string]openapiBodySpec `json:"requestBodies"`
	Responses     map[string]openapiResponse `json:"responses"`
	// SecuritySchemes is read so a module may name its context token scheme
	// anything, as OpenAPI allows.
	SecuritySchemes map[string]struct {
		Type string `json:"type"`
		In   string `json:"in"`
		Name string `json:"name"`
	} `json:"securitySchemes"`
}

// contextScheme reports whether a security scheme name means the context token:
// an API key in the X-Togavsu-Context-Token header, or the name contextToken when
// the document declares no scheme by that name.
func (c openapiComponents) contextScheme(name string) bool {
	scheme, declared := c.SecuritySchemes[name]
	if !declared {
		return name == "contextToken"
	}
	return strings.EqualFold(scheme.Type, "apiKey") && strings.EqualFold(scheme.In, "header") &&
		strings.EqualFold(scheme.Name, "X-Togavsu-Context-Token")
}

// openapiBodySpec is an operation's requestBody, or a "#/components/requestBodies"
// reference to one.
type openapiBodySpec struct {
	Ref      string `json:"$ref"`
	Required bool   `json:"required"`
	Content  map[string]struct {
		Schema map[string]any `json:"schema"`
		// Encoding says how each field of a form body is sent.
		Encoding map[string]openapiEncoding `json:"encoding"`
	} `json:"content"`
}

// openapiEncoding is how one field of a form body is sent, as in OpenAPI.
type openapiEncoding struct {
	ContentType   string                     `json:"contentType"`
	Headers       map[string]json.RawMessage `json:"headers"`
	Style         string                     `json:"style"`
	Explode       *bool                      `json:"explode"`
	AllowReserved bool                       `json:"allowReserved"`
}

// formJoined reads a form body's per-field encoding: the fields sent as one
// comma-joined value, sorted. ok is false when a field's encoding is one a call can't
// send as the module reads it: a style other than form, or a contentType, headers or
// allowReserved.
func formJoined(encoding map[string]openapiEncoding) (joined []string, ok bool) {
	for name, e := range encoding {
		if (e.Style != "" && e.Style != "form") || e.ContentType != "" || len(e.Headers) > len("") || e.AllowReserved {
			return nil, false
		}
		if e.Explode != nil && !*e.Explode {
			joined = append(joined, name)
		}
	}
	sort.Strings(joined)
	return joined, true
}

// joinFormField is a form field the module reads as one value (style form, explode
// false): an array's items, or an object's fields and values in turn, joined by
// commas. An item that holds a comma is refused, because the module couldn't tell it
// from two items.
func joinFormField(name string, v any) (string, error) {
	var parts []string
	switch x := v.(type) {
	case []any:
		for _, item := range x {
			parts = append(parts, argString(item))
		}
	case map[string]any:
		keys := slices.Sorted(maps.Keys(x))
		for _, k := range keys {
			parts = append(parts, k, argString(x[k]))
		}
	default:
		return argString(v), nil
	}
	for _, part := range parts {
		if strings.Contains(part, formSep) {
			return "", errors.New("body field " + name + " can't hold " + strconv.Quote(formSep) + " in a value, because the module reads it as the separator between values")
		}
	}
	return strings.Join(parts, formSep), nil
}

// formBody is a form body's fields as the module's document says it reads them. A
// field read as one value (encoding style form, explode false) goes joined, as
// joinFormField says. Every other field takes OpenAPI's default, style form with
// explode true: each item of an array as its own name=value, and each property of an
// object as its own property=value, in sorted order. Two fields that would send the
// same name, such as an object's "note" property beside a "note" field, are
// refused, because the module would read them as one value. One array's repeated
// items still go.
func (t moduleTool) formBody(fields map[string]any) (url.Values, error) {
	form := url.Values{}
	sentBy := map[string]string{}
	for _, k := range slices.Sorted(maps.Keys(fields)) {
		v := fields[k]
		part := url.Values{}
		list, isList := v.([]any)
		obj, isObject := v.(map[string]any)
		switch {
		case slices.Contains(t.FormJoined, k):
			joined, err := joinFormField(k, v)
			if err != nil {
				return nil, err
			}
			part.Set(k, joined)
		case isList:
			for _, item := range list {
				part.Add(k, argString(item))
			}
		case isObject:
			for _, prop := range slices.Sorted(maps.Keys(obj)) {
				part.Add(prop, argString(obj[prop]))
			}
		default:
			part.Set(k, argString(v))
		}
		for name, vals := range part {
			if other, taken := sentBy[name]; taken {
				return nil, errors.New("body fields " + other + " and " + k + " would both send " + strconv.Quote(name) + ", so the module couldn't tell them apart")
			}
			sentBy[name] = k
			form[name] = vals
		}
	}
	return form, nil
}

// formSep is what a form field read as one value (style form, explode false) puts
// between its items.
const formSep = ","

// openapiResponse is one response of an operation. Only its media types are read,
// so a call asks for what the module says it sends.
type openapiResponse struct {
	Ref     string                     `json:"$ref"`
	Content map[string]json.RawMessage `json:"content"`
}

// acceptFor is the Accept header for an operation: every media type its success
// (2xx) responses declare, sorted, or application/json when they declare none. A
// response given as "#/components/responses/{name}" is followed once.
func (c openapiComponents) acceptFor(ctx context.Context, responses map[string]openapiResponse) string {
	types := map[string]bool{}
	for code, r := range responses {
		if ctx.Err() != nil {
			return ""
		}
		if !strings.HasPrefix(code, "2") {
			continue
		}
		if name, ok := strings.CutPrefix(r.Ref, "#/components/responses/"); ok {
			r = c.Responses[name]
		}
		for media := range r.Content {
			if ctx.Err() != nil {
				return ""
			}
			if media = strings.TrimSpace(media); media != "" {
				types[media] = true
			}
		}
	}
	if len(types) == 0 {
		return "application/json"
	}
	return strings.Join(slices.Sorted(maps.Keys(types)), ", ")
}

// resolveBody follows one "#/components/requestBodies/{name}" reference.
func (c openapiComponents) resolveBody(b *openapiBodySpec) (*openapiBodySpec, bool) {
	if b == nil || b.Ref == "" {
		return b, true
	}
	name, ok := strings.CutPrefix(b.Ref, "#/components/requestBodies/")
	if !ok {
		return nil, false
	}
	got, ok := c.RequestBodies[name]
	if !ok || got.Ref != "" {
		return nil, false
	}
	return &got, true
}

// walkedDef is one shared schema rewritten for an inputSchema, with the names of the
// shared schemas it points at. One module's tools share each walkedDef, so a schema
// many operations use is copied once, not once per operation.
type walkedDef struct {
	schema any
	refs   []string
}

// resolveParam follows one "#/components/parameters/{name}" reference.
func (c openapiComponents) resolveParam(p openapiParam) (openapiParam, bool) {
	if p.Ref == "" {
		return p, true
	}
	name, ok := strings.CutPrefix(p.Ref, "#/components/parameters/")
	if !ok {
		return p, false
	}
	got, ok := c.Parameters[name]
	return got, ok && got.Ref == ""
}

const componentSchemaRef = "#/components/schemas/"

// unescapePointer turns one JSON Pointer segment back into the name it stands for.
func unescapePointer(segment string) string {
	return strings.ReplaceAll(strings.ReplaceAll(segment, "~1", "/"), "~0", "~")
}

// contractRevision is the SHA-256 of what a call to t depends on: its method, its
// route, how it takes a body and, for a JSON body sent as another JSON type than
// application/json, that type, how each path and query value and form field is sent,
// whether it needs an idempotency key, and its inputSchema, which holds the path and
// query values' schemas. A new summary alone keeps it. A path or query parameter's style and
// explode count with OpenAPI's defaults filled in, so leaving one out and writing
// its default agree. A query parameter declared with content counts as its media
// type instead, so moving a parameter between the two changes the revision.
func (t moduleTool) contractRevision() string {
	t.Revision = ""
	pathStyles := make(map[string]string, len(t.PathParams))
	for _, p := range t.PathParams {
		style, explode := p.pathSerialization()
		pathStyles[p.Name] = style + " explode=" + strconv.FormatBool(explode)
	}
	idempotency := ""
	switch {
	case t.IdempotencyRequired:
		idempotency = "required"
	case t.Idempotent:
		idempotency = "optional"
	}
	query := make(map[string]string, len(t.Query))
	for _, p := range t.Query {
		if p.Content != "" {
			query[p.Name] = "content " + p.Content
			continue
		}
		style, explode := p.serialization()
		query[p.Name] = style + " explode=" + strconv.FormatBool(explode)
	}
	// A form field counts only when the module reads it as one joined value, so a
	// document that writes the default encoding agrees with one that leaves it out,
	// and a tool with no such field keeps the revision it had before fields counted.
	form := make(map[string]string, len(t.FormJoined))
	for _, name := range t.FormJoined {
		form[name] = "form explode=" + strconv.FormatBool(false)
	}
	b, _ := json.Marshal(struct {
		Method, Path, Body string
		BodyMedia          string `json:",omitempty"`
		PathStyles         map[string]string
		Query              map[string]string
		Form               map[string]string `json:",omitempty"`
		Idempotency        string
		Input              any
	}{t.Method, t.Path, t.Body, t.BodyMedia, pathStyles, query, form, idempotency, t.listEntry()["inputSchema"]})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// toolSchema copies a schema for an MCP inputSchema. References to the module's
// shared schemas point at "#/$defs/{name}" instead, and every schema they reach goes
// into defs, which the caller puts at the root of the inputSchema, so a client sees
// the whole shape without the module's document. cache holds each shared schema
// already rewritten for this module; the copies in defs are cache's, shared by the
// module's tools, so nothing changes them once they are made.
func (c openapiComponents) toolSchema(schema, defs map[string]any, cache map[string]*walkedDef) map[string]any {
	if schema == nil {
		return nil
	}
	var walk func(v any, refs *[]string) any
	walk = func(v any, refs *[]string) any {
		switch x := v.(type) {
		case map[string]any:
			out := make(map[string]any, len(x))
			for k, val := range x {
				if ref, ok := val.(string); k == "$ref" && ok {
					if pointer, found := strings.CutPrefix(ref, componentSchemaRef); found {
						// The first segment names the shared schema. The rest, if any,
						// points inside it and is kept as it is.
						segment, rest, nested := strings.Cut(pointer, "/")
						*refs = append(*refs, unescapePointer(segment))
						out[k] = "#/$defs/" + segment
						if nested {
							out[k] = "#/$defs/" + segment + "/" + rest
						}
						continue
					}
				}
				out[k] = walk(val, refs)
			}
			return out
		case []any:
			out := make([]any, len(x))
			for i, val := range x {
				out[i] = walk(val, refs)
			}
			return out
		default:
			return v
		}
	}
	var refs []string
	root, _ := walk(schema, &refs).(map[string]any)
	// add puts a shared schema and everything it reaches into defs; a name already in
	// defs stops the walk, so a schema that points back at itself ends.
	var add func(name string)
	add = func(name string) {
		if _, have := defs[name]; have {
			return
		}
		d, ok := cache[name]
		if !ok {
			def, found := c.Schemas[name]
			if !found || def == nil {
				def = map[string]any{}
			}
			d = &walkedDef{}
			d.schema = walk(def, &d.refs)
			cache[name] = d
		}
		defs[name] = d.schema
		for _, next := range d.refs {
			add(next)
		}
	}
	for _, name := range refs {
		add(name)
	}
	return root
}

// parseModuleTools reads a module's OpenAPI document. An operation is a tool when it
// has an operationId and takes the context token: a webhook, a device grant or an
// unauthenticated route is not something a person does on a screen.
//
// ok is false when the document isn't an OpenAPI object, so a module that answers
// with something broken is read again later instead of listing no tools for good.
func parseModuleTools(module, moduleName string, raw []byte) ([]moduleTool, bool) {
	return parseModuleToolsContext(context.Background(), module, moduleName, raw)
}

func parseModuleToolsContext(ctx context.Context, module, moduleName string, raw []byte) (tools []moduleTool, ok bool) {
	if ctx.Err() != nil || len(raw) > moduleToolLimit {
		return nil, false
	}
	var doc struct {
		OpenAPI    string                                `json:"openapi"`
		Security   []map[string][]string                 `json:"security"`
		Paths      map[string]map[string]json.RawMessage `json:"paths"`
		Components openapiComponents                     `json:"components"`
	}
	// Numbers are kept as written, so a bound or enum value too big for a float64 is
	// listed, and counts toward the tool's revision, digit for digit.
	if decodeNumbers(raw, &doc) != nil || doc.OpenAPI == "" || ctx.Err() != nil {
		return nil, false
	}
	var out []moduleTool
	seen, clash := map[string]bool{}, map[string]bool{}
	cache := map[string]*walkedDef{}
	// Each tool's listing carries the shared schemas it uses, so a document that
	// reuses a big schema in many operations lists far more than it is. The
	// listing is counted as each tool is built, and a module whose listing would
	// pass the same limit as its document lists no tools.
	var listed int
	for path, item := range doc.Paths {
		if ctx.Err() != nil {
			return nil, false
		}
		if !strings.HasPrefix(path, "/") || strings.HasSuffix(path, "/openapi.json") {
			continue
		}
		var shared []openapiParam
		if p, ok := item["parameters"]; ok {
			_ = decodeNumbers(p, &shared)
		}
		for method, rawOp := range item {
			if ctx.Err() != nil {
				return nil, false
			}
			switch method {
			case "get", "post", "put", "patch", "delete":
			default:
				continue
			}
			var op struct {
				OperationID string                     `json:"operationId"`
				Summary     string                     `json:"summary"`
				Description string                     `json:"description"`
				Security    *[]map[string][]string     `json:"security"`
				Parameters  []openapiParam             `json:"parameters"`
				RequestBody *openapiBodySpec           `json:"requestBody"`
				Responses   map[string]openapiResponse `json:"responses"`
			}
			if decodeNumbers(rawOp, &op) != nil || op.OperationID == "" {
				continue
			}
			security := doc.Security
			if op.Security != nil {
				security = *op.Security
			}
			if !takesContextToken(security, doc.Components.contextScheme) {
				continue
			}
			t := moduleTool{Module: module, ModuleName: moduleName, Method: strings.ToUpper(method), Path: path, Summary: op.Summary}
			t.Accept = doc.Components.acceptFor(ctx, op.Responses)
			if ctx.Err() != nil {
				return nil, false
			}
			if t.Summary == "" {
				t.Summary = op.Description
			}
			defs := map[string]any{}
			reqBody, found := doc.Components.resolveBody(op.RequestBody)
			if !found {
				continue // a body this core can't read; listing it without one would mislead
			}
			if reqBody != nil {
				t.BodyRequired = reqBody.Required
				if declared, media, isJSON := jsonBodyType(reqBody); isJSON {
					t.Body, t.BodySchema = "json", doc.Components.toolSchema(reqBody.Content[declared].Schema, defs, cache)
					if media != jsonMedia {
						t.BodyMedia = media
					}
				} else if c, has := reqBody.Content["application/x-www-form-urlencoded"]; has {
					joined, sendable := formJoined(c.Encoding)
					if !sendable {
						continue // a field the module reads some way a call can't send
					}
					t.Body, t.BodySchema, t.FormJoined = "form", doc.Components.toolSchema(c.Schema, defs, cache), joined
				} else {
					continue // a file upload form; the module's JSON routes cover the rest
				}
			}
			// Operation parameters override shared ones with the same name and place.
			params := map[string]openapiParam{}
			var order []string
			for _, raw := range append(append([]openapiParam{}, shared...), op.Parameters...) {
				p, found := doc.Components.resolveParam(raw)
				if !found || p.Name == "" {
					continue
				}
				key := p.In + "\x00" + p.Name
				if _, dup := params[key]; !dup {
					order = append(order, key)
				}
				params[key] = p
			}
			// unsendable is set by a parameter a call couldn't send the way the module
			// reads it; listing the operation anyway would mislead.
			unsendable := false
			for _, key := range order {
				if ctx.Err() != nil {
					return nil, false
				}
				p := params[key]
				header := http.CanonicalHeaderKey(p.Name)
				switch {
				case p.In == "path":
					param, sendable := doc.Components.pathParam(p, defs, cache)
					if !sendable {
						unsendable = true // a path value sent some other way than style simple
						continue
					}
					t.PathParams = append(t.PathParams, param)
				case p.In == "query":
					source, media := p.Schema, ""
					if p.Content != nil {
						var readable bool
						if media, source, readable = p.jsonContent(); !readable {
							unsendable = true // another media type, or more than one
							continue
						}
					}
					// The copy is this tool's own, so the description goes on it here,
					// before the tool is cached and shared by every list.
					schema := doc.Components.toolSchema(source, defs, cache)
					switch {
					case schema == nil && media != "":
						schema = map[string]any{} // any JSON value
					case schema == nil:
						schema = map[string]any{"type": "string"}
					}
					if _, has := schema["description"]; !has && p.Description != "" {
						schema["description"] = p.Description
					}
					param := toolParam{Name: p.Name, Required: p.Required, Schema: schema, Style: p.Style, Explode: p.Explode, Content: media}
					if media != "" {
						param.Style, param.Explode = "", nil
					}
					t.Query = append(t.Query, param)
				case p.In == "header" && header == "Idempotency-Key":
					t.Idempotent, t.IdempotencyRequired = true, p.Required
				case p.In == "header" && forwardableHeader(t.Method, header):
					if !slices.ContainsFunc(t.Headers, func(h toolParam) bool { return h.Name == header }) {
						schema := map[string]any{"type": "string"}
						if p.Description != "" {
							schema["description"] = p.Description
						}
						t.Headers = append(t.Headers, toolParam{Name: header, Required: p.Required, Schema: schema})
					}
				case p.In == "header" && p.Required && !coreSetsHeader(header):
					// A call can't send this header, so it could never run.
					unsendable = true
				}
			}
			if unsendable {
				continue
			}
			sort.Slice(t.Headers, func(i, j int) bool { return t.Headers[i].Name < t.Headers[j].Name })
			// A path value the route names but the document doesn't declare is a string.
			for _, seg := range strings.Split(path, "/") {
				name := strings.Trim(seg, "{}")
				if strings.HasPrefix(seg, "{") && strings.HasSuffix(seg, "}") && !slices.ContainsFunc(t.PathParams, func(p toolParam) bool { return p.Name == name }) {
					t.PathParams = append(t.PathParams, toolParam{Name: name, Required: true, Schema: map[string]any{"type": "string"}})
				}
			}
			if len(defs) > 0 {
				t.Defs = defs
			}
			sort.Slice(t.PathParams, func(i, j int) bool { return t.PathParams[i].Name < t.PathParams[j].Name })
			t.Name = module + moduleToolSep + unsafeToolChars.ReplaceAllString(op.OperationID, "_")
			if ctx.Err() != nil {
				return nil, false
			}
			t.Revision = t.contractRevision()
			if ctx.Err() != nil {
				return nil, false
			}
			if seen[t.Name] {
				clash[t.Name] = true
			}
			seen[t.Name] = true
			b, err := json.Marshal(t.listEntry())
			if err != nil {
				return nil, true
			}
			listed += len(b)
			if listed > moduleToolLimit {
				return nil, true
			}
			out = append(out, t)
		}
	}
	// Two operation IDs that come out as the same tool name would make the name
	// call whichever was read first. Neither is listed.
	var kept []moduleTool
	for _, t := range out {
		if !clash[t.Name] {
			kept = append(kept, t)
		}
	}
	sort.Slice(kept, func(i, j int) bool { return kept[i].Name < kept[j].Name })
	if ctx.Err() != nil {
		return nil, false
	}
	return kept, true
}

// takesContextToken reports whether one of the security requirements is the
// context token alone.
func takesContextToken(security []map[string][]string, isContext func(string) bool) bool {
	for _, req := range security {
		only, any := true, false
		for scheme := range req {
			if isContext(scheme) {
				any = true
			} else {
				only = false
			}
		}
		if any && only {
			return true
		}
	}
	return false
}

// forwardableHeader reports whether a tool call may send the request header name
// (in canonical form) to an operation of method. Only conditional headers are
// sent, never a credential or routing header. On a GET the module proxy drops
// If-None-Match and If-Modified-Since, as it does for a screen, so a GET doesn't
// take them.
func forwardableHeader(method, name string) bool {
	switch name {
	case "If-Match", "If-Unmodified-Since":
		return true
	case "If-None-Match", "If-Modified-Since":
		return method != http.MethodGet
	}
	return false
}

// coreSetsHeader reports whether the core sets the header name on every module tool
// call itself, or OpenAPI says a header parameter by that name is ignored, so a
// document that marks it required doesn't keep the operation from being a tool.
func coreSetsHeader(name string) bool {
	switch name {
	case "Accept", "Content-Type", "Authorization", http.CanonicalHeaderKey(modules.ContextHeader):
		return true
	}
	return false
}

// listModuleTools adds the module tools to core, the core tools of the tools/list
// answer to id. Each enabled module's tools go on only while the whole answer, as
// rpcReply writes it, keeps within moduleToolLimit bytes; a module whose tools would
// pass that is left out.
func (a *App) listModuleTools(ctx context.Context, id json.RawMessage, core []map[string]any) []map[string]any {
	ids, lists := a.moduleToolLists(ctx)
	return appendModuleTools(id, core, ids, lists, moduleToolLimit)
}

// appendModuleTools adds the tools of each module in lists to core while the tools/list
// answer to id, envelope and commas included, keeps within limit bytes.
func appendModuleTools(id json.RawMessage, core []map[string]any, ids []string, lists []moduleToolEntry, limit int) []map[string]any {
	out := slices.Clip(core)
	room := limit - rpcAnswerSize(id, map[string]any{"tools": core})
	for _, t := range joinModuleTools(ids, lists, room) {
		out = append(out, t.listEntry())
	}
	return out
}

// listEntry is the tool as tools/list shows it.
func (t moduleTool) listEntry() map[string]any {
	pathProps := map[string]any{}
	pathRequired := []string{}
	for _, p := range t.PathParams {
		pathProps[p.Name] = p.Schema
		pathRequired = append(pathRequired, p.Name)
	}
	properties := map[string]any{
		"path": map[string]any{"type": "object", "properties": pathProps, "required": pathRequired, "additionalProperties": false},
		"matter_id": map[string]any{"type": "string",
			"description": "The matter this call is about, when the module's screen is opened from a matter. You must be able to see the matter."},
	}
	var required []string
	if len(t.PathParams) > 0 {
		required = append(required, "path")
	}
	queryProps := map[string]any{}
	var queryRequired []string
	// The cached schemas are shared by every list running at once, so they are
	// only read here, never changed.
	for _, q := range t.Query {
		queryProps[q.Name] = q.Schema
		if q.Required {
			queryRequired = append(queryRequired, q.Name)
		}
	}
	query := map[string]any{"type": "object", "properties": queryProps}
	if len(queryRequired) > 0 {
		query["required"] = queryRequired
		required = append(required, "query")
	}
	properties["query"] = query
	if t.Body != "" {
		body := t.BodySchema
		if body == nil {
			body = map[string]any{"type": "object"}
		}
		properties["body"] = body
		if t.BodyRequired {
			required = append(required, "body")
		}
	}
	if t.Revision != "" {
		properties["tool_revision"] = map[string]any{"type": "string", "const": t.Revision,
			"description": "Send this value as it is. If the module changes this tool, a call with the old value is refused until you list the tools again."}
		required = append(required, "tool_revision")
	}
	if len(t.Headers) > 0 {
		headerProps := map[string]any{}
		var headerRequired []string
		for _, h := range t.Headers {
			headerProps[h.Name] = h.Schema
			if h.Required {
				headerRequired = append(headerRequired, h.Name)
			}
		}
		headers := map[string]any{"type": "object", "properties": headerProps, "additionalProperties": false}
		if len(headerRequired) > 0 {
			headers["required"] = headerRequired
			required = append(required, "headers")
		}
		properties["headers"] = headers
	}
	if t.Idempotent {
		properties["idempotency_key"] = map[string]any{"type": "string", "maxLength": domain.IdempotencyKeyMaxChars,
			"description": "Send the same key when you repeat this call, so the module does the work only once."}
		if t.IdempotencyRequired {
			required = append(required, "idempotency_key")
		}
	}
	description := t.ModuleName + ": " + t.Summary
	if t.Summary == "" {
		description = t.ModuleName + ": " + t.Method + " /m/" + t.Module + t.Path
	}
	schema := map[string]any{"type": "object", "properties": properties}
	if t.Defs != nil {
		schema["$defs"] = t.Defs
	}
	if len(required) > 0 {
		schema["required"] = required
	}
	return map[string]any{
		"name":        t.Name,
		"description": description,
		"inputSchema": schema,
	}
}

// findModuleTool finds a module tool by name, reading only that module's document.
// deploys is the count of the container deployment the tool was read from.
func (a *App) findModuleTool(ctx context.Context, name string) (t moduleTool, deploys uint64, ok bool) {
	module, _, ok := strings.Cut(name, moduleToolSep)
	if !ok || a.ext == nil || a.ext.Modules == nil {
		return moduleTool{}, 0, false
	}
	in, err := a.ext.Modules.Installed(ctx, module)
	if err != nil || !in.Enabled {
		a.modTools.forget(module) // removed or disabled: its old tools go too
		return moduleTool{}, 0, false
	}
	c, cancel := context.WithTimeout(ctx, a.moduleToolWait(ctx))
	defer cancel()
	entry := a.toolsOf(c, in)
	for _, t := range entry.tools {
		if t.Name == name {
			return t, entry.deploys, true
		}
	}
	return moduleTool{}, 0, false
}

type moduleArgs struct {
	Path           map[string]any    `json:"path"`
	Query          map[string]any    `json:"query"`
	Body           json.RawMessage   `json:"body"`
	MatterID       string            `json:"matter_id"`
	IdempotencyKey string            `json:"idempotency_key"`
	Headers        map[string]string `json:"headers"`
	ToolRevision   string            `json:"tool_revision"`
}

// safePathArg reports whether v can stand as one path segment all the way to the
// module. The module proxy hands the module the decoded path, so an escaped slash or
// a dot segment would land on a different route than the one the tool names.
func safePathArg(v string) bool {
	return v != "" && v != "." && v != ".." && !strings.ContainsAny(v, "/\\?#")
}

// callModuleTool runs a module tool for the /mcp caller: a context token issued
// through the core's own route with the caller's credentials, then the module's route
// under /m/{module} with that token.
func (a *App) callModuleTool(w http.ResponseWriter, r *http.Request, req rpcReq, t moduleTool, deploys uint64, rawArgs json.RawMessage) {
	var args moduleArgs
	if len(rawArgs) > 0 && decodeNumbers(rawArgs, &args) != nil {
		req.invalidParams(w, "invalid tool arguments")
		return
	}
	// The call must be for the tool as the caller's list showed it.
	if args.ToolRevision == "" {
		req.invalidParams(w, "missing tool_revision; copy it from tools/list")
		return
	}
	if args.ToolRevision != t.Revision {
		rpcReply(w, req.ID, toolResult(http.StatusConflict, "application/json", []byte(moduleUpdatedAnswer)), nil)
		return
	}
	path := t.Path
	for _, p := range t.PathParams {
		// Style simple, the only one listed, sends a single value as it is.
		var v string
		switch x := args.Path[p.Name].(type) {
		case string:
			v = x
		case json.Number:
			v = x.String()
		case bool:
			v = strconv.FormatBool(x)
		case nil:
		default:
			req.invalidParams(w, "path argument {"+p.Name+"} must be one string, number or boolean")
			return
		}
		if v == "" {
			req.invalidParams(w, "missing path argument {"+p.Name+"}")
			return
		}
		if !safePathArg(v) {
			req.invalidParams(w, "path argument {"+p.Name+"} can't hold a slash, a backslash, ? or #, or be . or ..")
			return
		}
		path = strings.ReplaceAll(path, "{"+p.Name+"}", url.PathEscape(v))
	}
	// A key reaches the module only when its document says the operation takes one;
	// an /mcp request's own Idempotency-Key header is not passed to any other.
	// A blank or whitespace-only key counts as no key: HTTP trims it to nothing
	// for the module, yet a header that is present lets the transport replay the
	// write, so it would promise protection the module never gets.
	idemKey := strings.TrimSpace(args.IdempotencyKey)
	if idemKey != "" && !t.Idempotent {
		req.invalidParams(w, "idempotency_key is not allowed for this operation")
		return
	}
	if idemKey == "" && t.Idempotent {
		idemKey = strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	}
	if idemKey == "" && t.IdempotencyRequired {
		req.invalidParams(w, "missing idempotency_key; this operation needs one, as the argument or an Idempotency-Key header")
		return
	}
	if len(idemKey) > domain.IdempotencyKeyMaxChars {
		req.invalidParams(w, "idempotency_key is too long")
		return
	}
	// Only the conditional headers the operation declares are sent, each once. A
	// value is trimmed first, as HTTP trims it for the module, so a blank or
	// whitespace-only value counts as no header: it is not sent, and a required one
	// is missing.
	sendHeaders := http.Header{}
	givenHeaders := map[string]bool{}
	for key, value := range args.Headers {
		name := http.CanonicalHeaderKey(key)
		if !slices.ContainsFunc(t.Headers, func(h toolParam) bool { return h.Name == name }) {
			req.invalidParams(w, "header "+key+" is not allowed for this operation")
			return
		}
		if givenHeaders[name] {
			req.invalidParams(w, "header "+name+" is given more than once")
			return
		}
		givenHeaders[name] = true
		if strings.ContainsFunc(value, unicode.IsControl) {
			req.invalidParams(w, "header "+name+" can't hold a line break or other control character")
			return
		}
		if value = strings.TrimSpace(value); value != "" {
			sendHeaders.Set(name, value)
		}
	}
	for _, h := range t.Headers {
		if h.Required && sendHeaders.Get(h.Name) == "" {
			req.invalidParams(w, "missing header "+h.Name)
			return
		}
	}
	for _, qp := range t.Query {
		// A JSON content value may be null on purpose, as a JSON body may; only a
		// missing key is missing there.
		if v, has := args.Query[qp.Name]; qp.Required && (!has || (v == nil && qp.Content == "")) {
			req.invalidParams(w, "missing query argument "+qp.Name)
			return
		}
	}
	// Each argument goes on its own first, so two arguments that would send the
	// same key (an exploded object's field and a parameter of that name) are
	// refused: the module would read them as one. One array's repeated items stay.
	q := url.Values{}
	joinedQuery := map[string]bool{}
	sentBy := map[string]string{}
	for k, v := range args.Query {
		part := url.Values{}
		param := t.queryParam(k)
		style, explode := param.serialization()
		if param.Content == "" && (style == "" || style == "form") && !explode {
			switch v.(type) {
			case []any, map[string]any:
				joinedQuery[k] = true
			}
		}
		if err := addQuery(part, param, v); err != nil {
			req.invalidParams(w, err.Error())
			return
		}
		for key, vals := range part {
			if other, taken := sentBy[key]; taken {
				names := []string{other, k}
				sort.Strings(names)
				req.invalidParams(w, "query arguments "+strings.Join(names, " and ")+" would both send "+strconv.Quote(key)+", so the module couldn't tell them apart")
				return
			}
			sentBy[key] = k
			q[key] = vals
		}
	}
	var body []byte
	ctype := ""
	// A JSON body may be null on purpose. Only a missing argument is no body.
	hasBody := len(args.Body) > 0 && (t.Body == "json" || string(args.Body) != "null")
	if t.BodyRequired && !hasBody {
		req.invalidParams(w, "missing body")
		return
	}
	if t.Body != "" && hasBody {
		switch t.Body {
		case "json":
			body, ctype = args.Body, jsonMedia
			if t.BodyMedia != "" {
				ctype = t.BodyMedia
			}
		case "form":
			var fields map[string]any
			if decodeNumbers(args.Body, &fields) != nil {
				req.invalidParams(w, "body must be an object of form fields")
				return
			}
			form, err := t.formBody(fields)
			if err != nil {
				req.invalidParams(w, err.Error())
				return
			}
			body, ctype = []byte(form.Encode()), "application/x-www-form-urlencoded"
		}
	}

	// The context token: the core's route, so its scope, role, CSRF and client checks apply.
	tokenBody := map[string]any{}
	if args.MatterID != "" {
		tokenBody["matter_id"] = args.MatterID
	}
	raw, _ := json.Marshal(tokenBody)
	memo := &callerMemo{}
	issue, err := http.NewRequestWithContext(context.WithValue(r.Context(), callerKey{}, memo), http.MethodPost,
		"/api/v1/modules/"+url.PathEscape(t.Module)+"/context-tokens", bytes.NewReader(raw))
	if err != nil {
		req.invalidParams(w, "invalid tool arguments")
		return
	}
	// The /mcp request's sign-in is already checked and counted toward
	// api_rate_per_minute; the route's own scope, role and client checks still run.
	if c, ok := verifiedCaller(r); ok {
		memo.done, memo.c = true, c
		if r.Header.Get("Authorization") != "" {
			if err := a.bearerRoute(issue, c); err != nil {
				memo.c, memo.err = identity.Caller{}, err
			}
		}
	}
	for _, h := range []string{"Authorization", "Cookie", "X-CSRF-Token"} {
		if v := r.Header.Get(h); v != "" {
			issue.Header.Set(h, v)
		}
	}
	issue.Header.Set("Content-Type", "application/json")
	got := httptest.NewRecorder()
	a.Handler().ServeHTTP(got, issue)
	if got.Code != http.StatusCreated {
		rpcReply(w, req.ID, toolResult(got.Code, got.Header().Get("Content-Type"), got.Body.Bytes()), nil)
		return
	}
	var tok struct {
		Token string `json:"token"`
	}
	if json.Unmarshal(got.Body.Bytes(), &tok) != nil || tok.Token == "" {
		rpcReply(w, req.ID, toolResult(http.StatusBadGateway, "", []byte(`{"code":"bad_gateway","message":"the core issued no context token"}`)), nil)
		return
	}

	target := "/m/" + t.Module + path
	if len(q) > 0 {
		target += "?" + encodeQuery(q, joinedQuery)
	}
	// The operation was read from one container deployment; it is sent only to that
	// one. An update that started since is refused here. One that starts before the
	// module answers doesn't wait for it: it cuts this call off through callCtx before
	// the container moves, so the call can't reach the new one.
	callCtx, release, held := a.ext.Modules.HoldDeploy(noViewer(r.Context()), t.Module, deploys)
	if !held {
		rpcReply(w, req.ID, toolResult(http.StatusConflict, "application/json", []byte(moduleUpdatedAnswer)), nil)
		return
	}
	defer release()
	callCtx, proxyErr := modules.WithProxyError(callCtx)
	// The module's ETag and Last-Modified come back in the result, so a bot can send
	// them as If-Match or If-Unmodified-Since on a later write.
	callCtx = modules.WithValidators(callCtx)
	// The call stays bound until the module starts to answer. A transport may send a
	// request again on a new connection until then, so it must not outlive the
	// deployment it was read from. wrote tells a call that never reached the module
	// from one the module may have acted on. sent is set once any try wrote the whole
	// request: the transport sends a request with an Idempotency-Key again on a new
	// connection when a reused one drops before the answer, and if that redial is
	// refused the last error is a dial error though the module may have the first try.
	// resent is set when a try starts writing after an earlier one was written whole:
	// the answer then is to the later try, and says nothing of what the first did.
	var wrote, sent, resent atomic.Bool
	callCtx = httptrace.WithClientTrace(callCtx, &httptrace.ClientTrace{
		WroteHeaders: func() {
			if sent.Load() {
				resent.Store(true)
			}
			wrote.Store(true)
		},
		WroteRequest: func(info httptrace.WroteRequestInfo) {
			if info.Err == nil {
				sent.Store(true)
			}
		},
		GotFirstResponseByte: release,
	})
	if wait, limited := a.moduleCallWait(callCtx); limited {
		var cancel context.CancelFunc
		callCtx, cancel = context.WithTimeout(callCtx, wait)
		defer cancel()
	}
	call, err := http.NewRequestWithContext(callCtx, t.Method, target, bytes.NewReader(body))
	if err != nil {
		req.invalidParams(w, "invalid tool arguments")
		return
	}
	call.Header.Set(modules.ContextHeader, tok.Token)
	call.Header.Set("Accept", t.Accept)
	if t.Accept == "" {
		call.Header.Set("Accept", "application/json")
	}
	if ctype != "" {
		call.Header.Set("Content-Type", ctype)
	}
	if idemKey != "" {
		call.Header.Set("Idempotency-Key", idemKey)
	}
	for name, values := range sendHeaders {
		call.Header[name] = values
	}
	rec := &moduleRecorder{ResponseRecorder: httptest.NewRecorder()}
	a.serveModule(rec, call)
	// The module was updated or turned off before it answered: the call was cut off.
	if errors.Is(context.Cause(callCtx), modules.ErrRedeployed) && r.Context().Err() == nil {
		if !wrote.Load() {
			rpcReply(w, req.ID, toolResult(http.StatusConflict, "application/json", []byte(moduleChangedAnswer)), nil)
			return
		}
		msg := `{"code":"module_answer_cut_off","status":502,"outcome":"unknown","message":"The module was updated or turned off before it answered, so this call may or may not have done its work. Check before you call it again."}`
		if idemKey != "" {
			msg = `{"code":"module_answer_cut_off","status":502,"outcome":"unknown","message":"The module was updated or turned off before it answered, so this call may or may not have done its work. This operation takes an idempotency key, so calling again with the same key should not do the work twice."}`
		}
		rpcReply(w, req.ID, toolResult(http.StatusBadGateway, "application/json", []byte(msg)), nil)
		return
	}
	// The firm's call limit ran out: before the module answered, the proxy answers
	// 502 itself; partway through, it aborts. Either way the work may be done or not.
	if errors.Is(callCtx.Err(), context.DeadlineExceeded) && r.Context().Err() == nil {
		rpcReply(w, req.ID, toolResult(http.StatusBadGateway, "application/json",
			[]byte(`{"code":"module_answer_cut_off","status":502,"outcome":"unknown","message":"The module didn't answer within the firm's bot call wait (modules.tool_call_seconds), so this call may or may not have done its work. Check before you call it again."}`)), nil)
		return
	}
	// The connection dropped after the module may have taken the request: the work
	// may be done even though no answer came. A module that refused the connection
	// never got it, and keeps the proxy's plain "not answering" reply, unless an
	// earlier try of the same call was written whole to the module.
	if proxyErr.Err != nil && (sent.Load() || !requestNeverSent(proxyErr.Err)) {
		rec.aborted = true
	}
	if rec.aborted {
		msg := `{"code":"module_answer_cut_off","status":502,"outcome":"unknown","message":"The module stopped partway through its answer, so this call may or may not have done its work. Check before you call it again."}`
		if idemKey != "" { // only set where the module's document takes a key
			msg = `{"code":"module_answer_cut_off","status":502,"outcome":"unknown","message":"The module stopped partway through its answer, so this call may or may not have done its work. This operation takes an idempotency key, so calling again with the same key should not do the work twice."}`
		}
		rpcReply(w, req.ID, toolResult(http.StatusBadGateway, "application/json", []byte(msg)), nil)
		return
	}
	if rec.over {
		msg := `{"code":"response_too_large","status":413,"message":"The module's answer is over 16 MiB, more than /mcp returns in one call."}`
		if t.Method != http.MethodGet {
			// The module took the call and started answering, so the work may be done.
			msg = `{"code":"response_too_large","status":413,"outcome":"unknown","message":"The module's answer is over 16 MiB, more than /mcp returns in one call. The module took the call, so it may have done its work. Check before you call it again."}`
			if idemKey != "" {
				msg = `{"code":"response_too_large","status":413,"outcome":"unknown","message":"The module's answer is over 16 MiB, more than /mcp returns in one call. The module took the call, so it may have done its work. This operation takes an idempotency key, so calling again with the same key should not do the work twice."}`
			}
		}
		rpcReply(w, req.ID, toolResult(http.StatusRequestEntityTooLarge, "application/json", []byte(msg)), nil)
		return
	}
	// The transport sent a write again on a new connection after the first try was
	// written whole, and the module refused the later try. The refusal may come from
	// what the first try did, such as a 412 once the first write changed the ETag, so
	// it can't tell whether the work was done.
	refused := rec.Code < http.StatusOK || rec.Code >= http.StatusMultipleChoices
	if resent.Load() && t.Method != http.MethodGet && refused {
		msg := `{"code":"module_answer_cut_off","status":502,"outcome":"unknown","message":"The connection to the module dropped after it got this call, and the module refused the call when it was sent again, so this call may or may not have done its work. Check before you call it again."}`
		if idemKey != "" {
			msg = `{"code":"module_answer_cut_off","status":502,"outcome":"unknown","message":"The connection to the module dropped after it got this call, and the module refused the call when it was sent again, so this call may or may not have done its work. This operation takes an idempotency key, so calling again with the same key should not do the work twice."}`
		}
		rpcReply(w, req.ID, toolResult(http.StatusBadGateway, "application/json", []byte(msg)), nil)
		return
	}
	rpcReply(w, req.ID, moduleResult(t.Method, rec.Code, rec.Header(), rec.Body.Bytes()), nil)
}

// moduleUpdatedAnswer refuses a call made from a list read before a module update.
const moduleUpdatedAnswer = `{"code":"module_updated","status":409,"message":"The module was updated after its tools were read, so this call wasn't sent. List the tools again and call again."}`

// moduleChangedAnswer refuses a call that a module update or disable cut off before
// any of it reached the module.
const moduleChangedAnswer = `{"code":"module_updated","status":409,"message":"The module was updated or turned off before this call reached it, so this call wasn't sent. List the tools again and call again."}`

// bareMuxAnswer reports a plain ServeMux 404 or 405, the unmatched-route answers
// that carry no problem+json code.
func bareMuxAnswer(code int, body []byte) bool {
	if code != http.StatusNotFound && code != http.StatusMethodNotAllowed {
		return false
	}
	trim := strings.TrimSpace(string(body))
	if trim == "" || strings.HasPrefix(trim, "{") {
		return false
	}
	switch trim {
	case "404 page not found", "Not Found", "Method Not Allowed", "405 method not allowed":
		return true
	}
	return false
}

// handlerNotFound reports a mounted handler's http.NotFound answer. That body is
// the same text a ServeMux miss writes, so it is not evidence of a routing miss.
func handlerNotFound(code int, body []byte) bool {
	if code != http.StatusNotFound {
		return false
	}
	switch strings.TrimSpace(string(body)) {
	case "404 page not found", "Not Found":
		return true
	}
	return false
}

// missingRecordAnswer is the structured missing-record result for a mounted
// handler that answered http.NotFound.
func missingRecordAnswer() []byte {
	b, _ := json.Marshal(map[string]any{"code": "not_found", "status": http.StatusNotFound, "message": "The module answered that the record was not found."})
	return b
}

// unsupportedOperationAnswer is the structured replacement for a listed module
// route the module did not serve.
func unsupportedOperationAnswer(code int) []byte {
	msg := "The module listed this operation but did not serve its route."
	if code == http.StatusMethodNotAllowed {
		msg = "The module listed this operation but did not serve that method on its route."
	}
	b, _ := json.Marshal(map[string]any{"code": "unsupported_operation", "status": code, "message": msg})
	return b
}

// moduleResult is the module's answer as a tool result. It keeps the HTTP status.
// A redirect is never reported as success: a screen that sends a write to its
// sign-in page has not done the work, so the caller gets where it was sent.
// A routing miss is JSON whose code is unsupported_operation. A mounted handler
// that answers http.NotFound is a missing record, not a routing miss.
func moduleResult(method string, code int, h http.Header, body []byte) map[string]any {
	if handlerNotFound(code, body) {
		body = missingRecordAnswer()
		if h == nil {
			h = http.Header{}
		} else {
			h = h.Clone()
		}
		h.Set("Content-Type", "application/json")
	} else if code == http.StatusMethodNotAllowed && bareMuxAnswer(code, body) {
		body = unsupportedOperationAnswer(code)
		if h == nil {
			h = http.Header{}
		} else {
			h = h.Clone()
		}
		h.Set("Content-Type", "application/json")
	}
	if code >= http.StatusMultipleChoices && code < http.StatusBadRequest {
		problem := map[string]any{"code": "module_redirect", "status": code, "location": h.Get("Location"),
			"message": "The module answered with a redirect instead of a result. Open the location to see where it sent the call."}
		if method != http.MethodGet {
			problem["outcome"] = "unknown"
			problem["message"] = "The module answered with a redirect instead of a result, so it may or may not have done the work. Check before you call it again."
		}
		text, _ := json.Marshal(problem)
		return map[string]any{
			"content":           []map[string]any{{"type": "text", "text": string(text)}},
			"isError":           true,
			"structuredContent": problem,
		}
	}
	res := toolResult(code, h.Get("Content-Type"), body)
	meta := map[string]any{"http_status": code}
	if validators := moduleValidators(h); validators != nil {
		meta["headers"] = validators
		// Some clients don't show _meta to the model, so the validators are also a
		// text item, where a bot reading the answer finds them.
		if content, ok := res["content"].([]map[string]any); ok {
			line, _ := json.Marshal(map[string]any{"headers": validators})
			res["content"] = append(content, map[string]any{"type": "text", "text": string(line)})
		}
	}
	res["_meta"] = meta
	if _, has := res["structuredContent"]; !has {
		res["structuredContent"] = map[string]any{"status": code, "text": string(body)}
	}
	return res
}

// moduleValidators is the module's ETag and Last-Modified, the validators a later
// call sends back as If-Match or If-Unmodified-Since. Only those two are returned,
// and nil when the module sent neither.
func moduleValidators(h http.Header) map[string]string {
	var out map[string]string
	for _, name := range []string{"ETag", "Last-Modified"} {
		if v := h.Get(name); v != "" {
			if out == nil {
				out = map[string]string{}
			}
			out[name] = v
		}
	}
	return out
}

// requestNeverSent reports whether a proxy failure happened before the module could
// have read the request: the connection to it was never made.
func requestNeverSent(err error) bool {
	var op *net.OpError
	return errors.As(err, &op) && op.Op == "dial"
}

// queryParam is the tool's documented query parameter called name, or a plain one.
func (t moduleTool) queryParam(name string) toolParam {
	for _, p := range t.Query {
		if p.Name == name {
			return p
		}
	}
	return toolParam{Name: name}
}

// serialization is how the module reads p's value, with OpenAPI's defaults for a
// query parameter filled in: style "form", and explode on for form style only.
func (p toolParam) serialization() (style string, explode bool) {
	style = p.Style
	if style == "" {
		style = "form"
	}
	explode = style == "form"
	if p.Explode != nil {
		explode = *p.Explode
	}
	return style, explode
}

// pathSerialization is how the module reads a path value, with OpenAPI's defaults
// for a path parameter filled in: style "simple", and explode off.
func (p toolParam) pathSerialization() (style string, explode bool) {
	style = p.Style
	if style == "" {
		style = "simple"
	}
	if p.Explode != nil {
		explode = *p.Explode
	}
	return style, explode
}

// pathParam reads a path parameter for a tool. ok is false when a call couldn't send
// its value the way the module reads it: a value declared by content, a style other
// than simple, or a schema that may be an array or an object.
func (c openapiComponents) pathParam(p openapiParam, defs map[string]any, cache map[string]*walkedDef) (param toolParam, ok bool) {
	if p.Content != nil || (p.Style != "" && p.Style != "simple") || c.compositeSchema(p.Schema, map[string]bool{}) {
		return toolParam{}, false
	}
	// The copy is this tool's own, so the description goes on it here, before the
	// tool is cached and shared by every list.
	schema := c.toolSchema(p.Schema, defs, cache)
	if schema == nil {
		schema = map[string]any{"type": "string"}
	}
	if _, has := schema["description"]; !has && p.Description != "" {
		schema["description"] = p.Description
	}
	return toolParam{Name: p.Name, Required: true, Schema: schema, Style: p.Style, Explode: p.Explode}, true
}

// compositeSchema reports whether a value of schema may be an array or an object, or
// can't be told, following references to the module's shared schemas and the
// branches of allOf, anyOf and oneOf. A reference to a part of a shared schema, or
// one outside the shared schemas, can't be told. seen stops a schema that points
// back at itself.
func (c openapiComponents) compositeSchema(schema map[string]any, seen map[string]bool) bool {
	if schema == nil {
		return false
	}
	types := []any{schema["type"]}
	if list, isList := schema["type"].([]any); isList {
		types = list
	}
	for _, ty := range types {
		if ty == "array" || ty == "object" {
			return true
		}
	}
	for _, key := range []string{"properties", "items", "prefixItems", "additionalProperties", "patternProperties"} {
		if _, has := schema[key]; has {
			return true
		}
	}
	if ref, isRef := schema["$ref"].(string); isRef {
		pointer, found := strings.CutPrefix(ref, componentSchemaRef)
		if !found || strings.Contains(pointer, "/") {
			return true
		}
		name := unescapePointer(pointer)
		if !seen[name] {
			seen[name] = true
			def, _ := c.Schemas[name].(map[string]any)
			if c.compositeSchema(def, seen) {
				return true
			}
		}
	}
	for _, key := range []string{"allOf", "anyOf", "oneOf"} {
		branches, _ := schema[key].([]any)
		for _, branch := range branches {
			if b, isMap := branch.(map[string]any); isMap && c.compositeSchema(b, seen) {
				return true
			}
		}
	}
	return false
}

// querySep is the separator a query style puts between the values it joins in one
// query value, as OpenAPI 3.1 has it: a space for spaceDelimited, a pipe for
// pipeDelimited, and a comma for form. Both joining and the check that refuses an
// item holding the separator use it, so the two never disagree.
func querySep(style string) string {
	switch style {
	case "spaceDelimited":
		return " "
	case "pipeDelimited":
		return "|"
	}
	return formSep
}

// addQuery puts one query argument on q the way the module's document says it reads
// it (OpenAPI 3.1 style and explode). With explode on, form (the default),
// spaceDelimited and pipeDelimited all send each item of an array as its own
// name=value and each field of an object as field=value, since a separator is never
// used. With explode off an array's items, or an object's fields and values in turn,
// go in one value, joined by the style's separator: a comma for form, a space for
// spaceDelimited and a pipe for pipeDelimited. deepObject sends an object's fields as
// name[field]=value and takes no array. A joined value whose item holds the
// separator is refused: the module couldn't tell that item from two, so the call
// would mean something else. An object's fields go in sorted order. A parameter
// declared with JSON content goes as one value: the compact JSON of what the call
// sent, numbers as written.
func addQuery(q url.Values, p toolParam, v any) error {
	if p.Content != "" {
		var b bytes.Buffer
		enc := json.NewEncoder(&b)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(v); err != nil {
			return errors.New("query argument " + p.Name + " can't be sent as JSON")
		}
		q.Add(p.Name, strings.TrimSuffix(b.String(), "\n"))
		return nil
	}
	style, explode := p.serialization()
	sep := querySep(style)
	join := func(parts []string) (string, error) {
		for _, part := range parts {
			if strings.Contains(part, sep) {
				return "", errors.New("query argument " + p.Name + " can't hold " + strconv.Quote(sep) + " in a value, because the module reads it as the separator between values")
			}
		}
		return strings.Join(parts, sep), nil
	}
	switch x := v.(type) {
	case []any:
		if style == "deepObject" {
			return errors.New("query argument " + p.Name + " can't be an array, because the module reads it as an object (style deepObject)")
		}
		if explode {
			for _, item := range x {
				q.Add(p.Name, argString(item))
			}
			return nil
		}
		var parts []string
		for _, item := range x {
			parts = append(parts, argString(item))
		}
		joined, err := join(parts)
		if err != nil {
			return err
		}
		q.Add(p.Name, joined)
	case map[string]any:
		keys := slices.Sorted(maps.Keys(x))
		switch {
		case style == "deepObject":
			for _, k := range keys {
				q.Add(p.Name+"["+k+"]", argString(x[k]))
			}
		case explode:
			for _, k := range keys {
				q.Add(k, argString(x[k]))
			}
		default:
			var parts []string
			for _, k := range keys {
				parts = append(parts, k, argString(x[k]))
			}
			joined, err := join(parts)
			if err != nil {
				return err
			}
			q.Add(p.Name, joined)
		}
	default:
		q.Add(p.Name, argString(v))
	}
	return nil
}

// encodeQuery is q as the query string a module call sends: keys sorted, as
// url.Values.Encode does, with every space as %20 rather than +. A literal + in a
// value is already %2B, so each + Encode writes stands for a space, and %20 is what
// OpenAPI's spaceDelimited style and any query parser read as one.
func encodeQuery(q url.Values, joined ...map[string]bool) string {
	var out []string
	for _, key := range slices.Sorted(maps.Keys(q)) {
		for _, value := range q[key] {
			encoded := strings.ReplaceAll(url.QueryEscape(value), "+", "%20")
			if len(joined) > 0 && joined[0][key] {
				// addQuery refuses commas in each item, so these commas are delimiters only.
				encoded = strings.ReplaceAll(encoded, "%2C", ",")
			}
			out = append(out, strings.ReplaceAll(url.QueryEscape(key), "+", "%20")+"="+encoded)
		}
	}
	return strings.Join(out, "&")
}

// decodeNumbers reads JSON into v keeping each number as written (json.Number), so
// an id or amount too big for a float64 reaches the module, and comes back from it,
// digit for digit.
func decodeNumbers(raw []byte, v any) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	if err := d.Decode(v); err != nil {
		return err
	}
	if _, err := d.Token(); err != io.EOF {
		return errors.New("mcp: more than one JSON value")
	}
	return nil
}

func argString(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	b, _ := json.Marshal(v)
	return string(b)
}

// toolResult is a tools/call result: JSON and text as text, anything else as base64.
func toolResult(code int, contentType string, body []byte) map[string]any {
	media, _, _ := strings.Cut(contentType, ";")
	media = strings.ToLower(strings.TrimSpace(media))
	isErr := code >= http.StatusBadRequest
	textual := media == "" || strings.HasPrefix(media, "text/") || media == "application/json" || strings.HasSuffix(media, "+json") || media == "application/xml"
	if !textual {
		encoded := base64.StdEncoding.EncodeToString(body)
		return map[string]any{
			"content":           []map[string]any{{"type": "text", "text": encoded}},
			"isError":           isErr,
			"structuredContent": map[string]any{"body_base64": encoded, "media_type": media, "bytes": len(body), "status": code},
		}
	}
	result := map[string]any{
		"content": []map[string]any{{"type": "text", "text": string(body)}},
		"isError": isErr,
	}
	var structured any
	if decodeNumbers(body, &structured) == nil {
		if obj, ok := structured.(map[string]any); ok {
			result["structuredContent"] = obj
		} else {
			result["structuredContent"] = map[string]any{"result": structured}
		}
	}
	return result
}

// seesModuleTools reports whether the /mcp caller can run module tools, so only
// they see the installed modules and their routes. A module tool runs as a person
// through a context token, so the caller is a signed-in person or a person's API
// token with modules:read. A module's own token and a public page step are not.
func seesModuleTools(p domain.Principal) bool {
	switch {
	case p.UserID == "":
		return false
	case modules.ClientOnly(p):
		// Module tools reach staff routes, so a client sees and runs none of them,
		// whether signed in or through a token.
		return false
	case p.Source == domain.SourceUI:
		return true
	case p.Source == domain.SourceAPIToken:
		return slices.Contains(p.Scopes, "modules:read")
	default:
		return false
	}
}
