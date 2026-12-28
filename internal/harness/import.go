package harness

import (
	"cmp"
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"strings"
)

// Provider is one model provider in a person's own OpenCode settings.
type Provider struct {
	ID      string
	Name    string
	Kind    string // the card it belongs to when the file gives no address
	BaseURL string
	Key     string
	Models  []Model
	// Skip says why Togavsu cannot use it.
	Skip string
}

type openCodeProvider struct {
	Name     string                     `json:"name"`
	Package  string                     `json:"package"` // OpenCode 2
	NPM      string                     `json:"npm"`     // OpenCode 1
	Settings openCodeProviderSettings   `json:"settings"`
	Options  openCodeProviderSettings   `json:"options"`
	Models   map[string]json.RawMessage `json:"models"`
}

type openCodeProviderSettings struct {
	BaseURL string `json:"baseURL"`
	APIKey  string `json:"apiKey"`
}

// openCodeKinds are the providers that OpenCode knows by name.
var openCodeKinds = map[string]string{"google": "gemini", "anthropic": "claude", "openai": "chatgpt", "xai": "grok", "opencode": "opencode", "openrouter": "openrouter", "nvidia": "nvidia"}

// ParseOpenCode reads opencode.json or opencode.jsonc, from OpenCode 1 or 2.
func ParseOpenCode(raw []byte) ([]Provider, error) {
	var file struct {
		Providers map[string]openCodeProvider `json:"providers"`
		Provider  map[string]openCodeProvider `json:"provider"`
	}
	clean := plainJSON(raw)
	if len(clean) == 0 || clean[0] != '{' || json.Unmarshal(clean, &file) != nil {
		return nil, errors.New("That is not an OpenCode settings file. It is named opencode.json or opencode.jsonc.")
	}
	all := file.Providers
	if len(all) == 0 {
		all = file.Provider
	}
	if len(all) == 0 {
		return nil, errors.New("That file has no model servers of its own in it.")
	}
	out := make([]Provider, 0, len(all))
	for id, p := range all {
		out = append(out, readProvider(id, p))
	}
	slices.SortFunc(out, func(a, b Provider) int { return strings.Compare(a.ID, b.ID) })
	return out, nil
}

func readProvider(id string, p openCodeProvider) Provider {
	out := Provider{ID: id, Name: cmp.Or(p.Name, id), Kind: openCodeKinds[id], BaseURL: strings.TrimSuffix(cmp.Or(p.Settings.BaseURL, p.Options.BaseURL), "/"), Key: cmp.Or(p.Settings.APIKey, p.Options.APIKey)}
	for model, raw := range p.Models {
		var v struct {
			Name     string `json:"name"`
			ID       string `json:"id"`
			ModelID  string `json:"modelID"`
			Variants json.RawMessage
		}
		_ = json.Unmarshal(raw, &v)
		out.Models = append(out.Models, Model{ID: cmp.Or(v.ModelID, v.ID, model), Name: v.Name, Efforts: variants(v.Variants)})
	}
	slices.SortFunc(out.Models, func(a, b Model) int { return strings.Compare(a.ID, b.ID) })
	if strings.HasPrefix(out.Key, "{") { // {env:NAME} or {file:path} on the person's own computer
		out.Key = ""
	}
	driver := cmp.Or(p.Package, p.NPM)
	compatible := driver == "" || strings.Contains(driver, "openai-compatible") || strings.HasSuffix(driver, "/openai")
	u, err := url.Parse(out.BaseURL)
	switch {
	case out.BaseURL == "" && out.Kind == "":
		out.Skip = "The file does not say where this one runs."
	case out.BaseURL == "":
	case err != nil || u.Host == "" || strings.Contains(out.BaseURL, "{"):
		out.Skip = "Its address is not written out in the file."
	case !compatible:
		out.Skip = "It does not use the OpenAI format that Togavsu speaks."
	case slices.Contains([]string{"localhost", "127.0.0.1", "::1", "0.0.0.0"}, u.Hostname()):
		out.Skip = "Its address only works on the computer the file came from. Give that computer's network address in the file, then bring it in again."
	}
	return out
}

// variants reads the thinking levels, listed by name or as objects with an ID.
func variants(raw json.RawMessage) []string {
	var byName map[string]json.RawMessage
	var list []struct {
		ID string `json:"id"`
	}
	names := []string{}
	if json.Unmarshal(raw, &byName) == nil {
		for name := range byName {
			names = append(names, name)
		}
	} else if json.Unmarshal(raw, &list) == nil {
		for _, v := range list {
			names = append(names, v.ID)
		}
	}
	order := []string{"none", "minimal", "low", "medium", "high", "xhigh", "max"}
	out := efforts(names)
	slices.SortFunc(out, func(a, b string) int { return slices.Index(order, a) - slices.Index(order, b) })
	return out
}

// plainJSON drops comments and trailing commas outside strings.
func plainJSON(raw []byte) []byte {
	out := make([]byte, 0, len(raw))
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		switch {
		case c == '"':
			start := i
			for i++; i < len(raw) && raw[i] != '"'; i++ {
				if raw[i] == '\\' {
					i++
				}
			}
			out = append(out, raw[start:min(i+1, len(raw))]...)
		case c == '/' && i+1 < len(raw) && raw[i+1] == '/':
			for i < len(raw) && raw[i] != '\n' {
				i++
			}
		case c == '/' && i+1 < len(raw) && raw[i+1] == '*':
			for i += 2; i+1 < len(raw) && !(raw[i] == '*' && raw[i+1] == '/'); i++ {
			}
			i++
		case c == '}' || c == ']':
			for len(out) > 0 && strings.ContainsRune(" \t\r\n", rune(out[len(out)-1])) {
				out = out[:len(out)-1]
			}
			if len(out) > 0 && out[len(out)-1] == ',' {
				out = out[:len(out)-1]
			}
			out = append(out, c)
		default:
			out = append(out, c)
		}
	}
	return []byte(strings.TrimSpace(strings.TrimPrefix(string(out), "\ufeff")))
}
