package pasuconnect

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// A web service that isn't an MCP server can still publish what it does as an OpenAPI
// description. Each operation in it becomes a tool: one that only gets something looks it up,
// and every other one counts as a change.

type apiDoc struct {
	OpenAPI string `json:"openapi"`
	Info    struct {
		Title string `json:"title"`
	} `json:"info"`
	Servers []struct {
		URL string `json:"url"`
	} `json:"servers"`
	Paths map[string]map[string]json.RawMessage `json:"paths"`
}

type apiParam struct {
	Ref         string          `json:"$ref"`
	Name        string          `json:"name"`
	In          string          `json:"in"`
	Required    bool            `json:"required"`
	Description string          `json:"description"`
	Schema      json.RawMessage `json:"schema"`
}

type apiOperation struct {
	ID          string     `json:"operationId"`
	Summary     string     `json:"summary"`
	Description string     `json:"description"`
	Parameters  []apiParam `json:"parameters"`
	Body        struct {
		Ref      string `json:"$ref"`
		Required bool   `json:"required"`
		Content  map[string]struct {
			Schema json.RawMessage `json:"schema"`
		} `json:"content"`
	} `json:"requestBody"`
}

// readAPI turns a description into tools and the address that they are used at. from is where
// the description was.
func readAPI(raw []byte, from *url.URL) (string, *url.URL, []Tool, error) {
	no := func(text string) (string, *url.URL, []Tool, error) { return "", nil, nil, Problem{ProblemOther, text} }
	var doc apiDoc
	if json.Unmarshal(raw, &doc) != nil || doc.OpenAPI == "" {
		return no("Something answered there, but it is neither an MCP server nor an API description (OpenAPI 3, as JSON).")
	}
	base := from.ResolveReference(&url.URL{Path: "/"})
	if len(doc.Servers) > 0 {
		at, err := url.Parse(doc.Servers[0].URL)
		if err != nil || strings.Contains(doc.Servers[0].URL, "{") {
			return no("The description doesn't say plainly where the service is.")
		}
		base = from.ResolveReference(at)
	}
	if base.Scheme != "https" && base.Scheme != from.Scheme || base.Host == "" || base.User != nil {
		return no("The description sends Togavsu to an address that it can't use.")
	}
	base.RawQuery, base.Fragment = "", ""
	var whole any
	_ = json.Unmarshal(raw, &whole)
	tools := []Tool{}
	paths := make([]string, none, len(doc.Paths))
	for path := range doc.Paths {
		paths = append(paths, path)
	}
	slices.Sort(paths)
	for _, path := range paths {
		var shared []apiParam
		_ = json.Unmarshal(doc.Paths[path]["parameters"], &shared)
		for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
			one, ok := doc.Paths[path][strings.ToLower(method)]
			if !ok || len(tools) == domain.ConnectToolsMax {
				continue
			}
			var op apiOperation
			if json.Unmarshal(one, &op) != nil {
				continue
			}
			if t, ok := op.tool(whole, method, path, shared); ok {
				tools = append(tools, t)
			}
		}
	}
	if len(tools) == 0 {
		return no("The description has nothing in it that Togavsu can use.")
	}
	return cut(plain(doc.Info.Title), domain.ConnectNameChars), base, tools, nil
}

func (op apiOperation) tool(whole any, method, path string, shared []apiParam) (Tool, bool) {
	t := Tool{Name: op.ID, Title: cut(plain(op.Summary), domain.ConnectNameChars), About: cut(plain(cmp.Or(op.Description, op.Summary)), domain.ConnectAboutChars),
		Method: method, Path: path, SaysReads: method == http.MethodGet}
	if t.Name == "" || strings.ContainsAny(t.Name, " \t\n") {
		t.Name = strings.ToLower(method) + strings.Trim(strings.NewReplacer("/", "_", "{", "", "}", "").Replace("/"+strings.Trim(path, "/")), " ")
	}
	props, needed := map[string]any{}, []string{}
	for _, p := range append(slices.Clone(shared), op.Parameters...) {
		if p.Ref != "" {
			raw, _ := json.Marshal(apiAt(whole, p.Ref))
			if json.Unmarshal(raw, &p) != nil {
				return t, false
			}
		}
		if p.In == "cookie" || p.In == "header" {
			if p.Required && p.In == "cookie" {
				return t, false
			}
			if p.In == "header" && !headerName(p.Name) {
				return t, false
			}
		}
		schema := apiSchema(whole, p.Schema)
		if p.Description != "" {
			schema["description"] = cut(plain(p.Description), domain.ConnectFieldChars)
		}
		props[p.Name] = schema
		t.Params = slices.DeleteFunc(t.Params, func(x Param) bool { return x.Name == p.Name })
		t.Params = append(t.Params, Param{Name: p.Name, In: p.In})
		if (p.Required || p.In == "path") && !slices.Contains(needed, p.Name) {
			needed = append(needed, p.Name)
		}
	}
	if op.Body.Ref != "" {
		raw, _ := json.Marshal(apiAt(whole, op.Body.Ref))
		_ = json.Unmarshal(raw, &op.Body)
	}
	if len(op.Body.Content) > 0 {
		body, ok := op.Body.Content["application/json"]
		if !ok {
			return t, false // a form or a file, which Pasu doesn't send
		}
		props["body"] = apiSchema(whole, body.Schema)
		t.Params = append(t.Params, Param{Name: "body", In: "body"})
		if op.Body.Required {
			needed = append(needed, "body")
		}
	}
	t.Schema, _ = json.Marshal(map[string]any{"type": "object", "properties": props, "required": needed})
	return t, true
}

// apiAt follows a pointer inside the description, such as #/components/schemas/Case.
func apiAt(whole any, ref string) any {
	at := whole
	path, ok := strings.CutPrefix(ref, "#/")
	if !ok {
		return nil
	}
	for _, step := range strings.Split(path, "/") {
		step = strings.NewReplacer("~1", "/", "~0", "~").Replace(step)
		m, _ := at.(map[string]any)
		at = m[step]
	}
	return at
}

// apiSchema writes a schema out with its pointers followed, as deep as a person would read.
func apiSchema(whole any, raw json.RawMessage) map[string]any {
	var open func(v any, deep int) any
	open = func(v any, deep int) any {
		switch v := v.(type) {
		case map[string]any:
			if ref, ok := v["$ref"].(string); ok {
				if deep == domain.ConnectRefDepth {
					return map[string]any{}
				}
				return open(apiAt(whole, ref), deep+1)
			}
			out := map[string]any{}
			for k, x := range v {
				if k != "example" && k != "examples" && k != "xml" && k != "externalDocs" {
					out[k] = open(x, deep)
				}
			}
			return out
		case []any:
			out := make([]any, len(v))
			for i := range v {
				out[i] = open(v[i], deep)
			}
			return out
		}
		return v
	}
	var v any
	_ = json.Unmarshal(raw, &v)
	out, _ := open(v, none).(map[string]any)
	if out == nil {
		out = map[string]any{}
	}
	return out
}

// useAPI makes one call. Only values that the description names are sent, each in its place.
func useAPI(ctx context.Context, w Wire, c Connection, key string, t Tool, with map[string]any) (Back, error) {
	base, err := url.Parse(c.Base)
	if err != nil {
		return Back{}, Problem{ProblemAddress, "Togavsu can't use that address."}
	}
	path, query, h := t.Path, url.Values{}, http.Header{"Accept": {"application/json"}}
	var body []byte
	for _, p := range t.Params {
		v, ok := with[p.Name]
		if !ok || v == nil {
			if p.In == "path" {
				return Back{}, Problem{ProblemAnswer, "The look-up left out " + p.Name + "."}
			}
			continue
		}
		switch p.In {
		case "path":
			one := apiText(v)
			if one == "" || one == "." || one == ".." {
				return Back{}, Problem{ProblemAnswer, "The look-up left out " + p.Name + "."}
			}
			path = strings.ReplaceAll(path, "{"+p.Name+"}", url.PathEscape(one))
		case "query":
			if many, ok := v.([]any); ok {
				for _, x := range many {
					query.Add(p.Name, apiText(x))
				}
				continue
			}
			query.Set(p.Name, apiText(v))
		case "header":
			if !strings.EqualFold(p.Name, c.Header) && !strings.ContainsAny(apiText(v), "\r\n") {
				h.Set(p.Name, apiText(v))
			}
		case "body":
			if body, err = json.Marshal(v); err != nil {
				return Back{}, err
			}
			h.Set("Content-Type", "application/json")
		}
	}
	at, err := url.Parse(strings.TrimRight(base.String(), "/") + "/" + strings.TrimLeft(path, "/"))
	if err != nil || at.Host != base.Host {
		return Back{}, Problem{ProblemAnswer, "Togavsu can't make an address of that look-up."}
	}
	at.RawQuery = query.Encode()
	if key != "" {
		h.Set(c.Header, key)
	}
	res, err := w.send(ctx, t.Method, at, c.Private, domain.ConnectWait, h, body, nil)
	if err != nil {
		return Back{}, err
	}
	switch {
	case res.status == http.StatusUnauthorized || res.status == http.StatusForbidden:
		return Back{}, Problem{ProblemKey, "It refused the key, or the key may not do this."}
	case res.status == http.StatusTooManyRequests:
		return Back{}, Problem{ProblemAmount, "It has had enough requests for now. Try again later."}
	case res.status >= http.StatusMultipleChoices:
		return Back{}, Problem{ProblemAnswer, fmt.Sprintf("It answered with error %d. %s", res.status, cut(plain(string(res.body)), domain.ConnectFieldChars))}
	}
	var tidy bytes.Buffer
	if json.Compact(&tidy, res.body) == nil {
		return Back{Text: tidy.String()}, nil
	}
	return Back{Text: strings.ToValidUTF8(string(res.body), "")}, nil
}

func apiText(v any) string {
	switch v := v.(type) {
	case string:
		return v
	case map[string]any, []any:
		raw, _ := json.Marshal(v)
		return string(raw)
	}
	return fmt.Sprint(v)
}
