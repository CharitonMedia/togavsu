package core

import (
	"encoding/json"
	"fmt"
	"math"
	"mime"
	"net/http"
	"net/mail"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/CharitonMedia/togavsu/api"
)

// The Go shards have no Python dependencies. Check the response keywords used by
// these operations here. The API suite also runs Draft 2020-12 validation.
type f08Object = map[string]any

var f08Spec = sync.OnceValues(func() (f08Object, error) {
	var doc f08Object
	err := json.Unmarshal(api.OpenAPI, &doc)
	return doc, err
})

func f08At(obj f08Object, keys ...string) f08Object {
	for _, key := range keys {
		obj, _ = obj[key].(f08Object)
	}
	return obj
}

func assertOpenAPIBody(t *testing.T, method, path string, status int, contentType string, body []byte) {
	t.Helper()
	assertOpenAPIResponse(t, method, path, status, http.Header{"Content-Type": {contentType}}, body)
}

func assertOpenAPIResponse(t *testing.T, method, path string, status int, headers http.Header, body []byte) {
	t.Helper()
	doc, err := f08Spec()
	if err != nil {
		t.Fatal(err)
	}
	if err := f08Response(doc, method, path, status, headers, body); err != nil {
		t.Fatalf("OpenAPI %s %s %d: %v body=%s", method, path, status, err, body)
	}
}

func f08Resolve(doc, node f08Object, group string) (f08Object, error) {
	seen := map[string]bool{}
	for {
		ref, ok := node["$ref"].(string)
		if !ok {
			return node, nil
		}
		name, local := strings.CutPrefix(ref, "#/components/"+group+"/")
		node = f08At(doc, "components", group, name)
		if !local || node == nil || seen[name] {
			return nil, fmt.Errorf("invalid %s reference %q", group, ref)
		}
		seen[name] = true
	}
}

func f08Response(doc f08Object, method, path string, status int, headers http.Header, body []byte) error {
	item := f08At(doc, "paths", path)
	op := f08At(item, strings.ToLower(method))
	// ServeMux rejects an unmounted method before dispatch. The path's
	// mounted operations publish the common 405 response.
	if op == nil && status == http.StatusMethodNotAllowed {
		for _, candidate := range []string{"get", "post", "put", "patch", "delete", "head"} {
			if op = f08At(item, candidate); op != nil {
				break
			}
		}
	}
	responses := f08At(op, "responses")
	raw := f08At(responses, strconv.Itoa(status))
	if raw == nil {
		raw = f08At(responses, "default")
	}
	if raw == nil {
		return fmt.Errorf("no response for %s %s %d", method, path, status)
	}
	response, err := f08Resolve(doc, raw, "responses")
	if err != nil {
		return err
	}
	declared := f08At(response, "headers")
	if status == http.StatusMethodNotAllowed && (declared["Allow"] == nil || strings.TrimSpace(headers.Get("Allow")) == "") {
		return fmt.Errorf("405 requires a declared Allow header and a value")
	}
	for name := range declared {
		header, err := f08Resolve(doc, f08At(declared, name), "headers")
		if err != nil {
			return err
		}
		if headers.Get(name) == "" {
			if header["required"] == true {
				return fmt.Errorf("missing header %s", name)
			}
			continue
		}
		var value any = headers.Get(name)
		schema := f08At(header, "schema")
		if schema["type"] == "integer" {
			if err := json.Unmarshal([]byte(headers.Get(name)), &value); err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
		}
		if err := f08Validate(doc, schema, value); err != nil {
			return fmt.Errorf("header %s: %w", name, err)
		}
	}
	media, _, err := mime.ParseMediaType(headers.Get("Content-Type"))
	if err != nil {
		return err
	}
	schema := f08At(response, "content", media, "schema")
	if schema == nil {
		return fmt.Errorf("no schema for %s", media)
	}
	var value any = string(body)
	if media == "application/json" || strings.HasSuffix(media, "+json") {
		if err := json.Unmarshal(body, &value); err != nil {
			return err
		}
	}
	return f08Validate(doc, schema, value)
}

func f08Type(value any) string {
	switch v := value.(type) {
	case nil:
		return "null"
	case bool:
		return "boolean"
	case string:
		return "string"
	case float64:
		if math.Trunc(v) == v {
			return "integer"
		}
		return "number"
	case []any:
		return "array"
	default:
		return "object"
	}
}

func f08Validate(doc f08Object, raw, value any) error {
	if allowed, ok := raw.(bool); ok {
		if allowed {
			return nil
		}
		return fmt.Errorf("value not allowed")
	}
	s, ok := raw.(f08Object)
	if !ok || s == nil {
		return fmt.Errorf("missing schema")
	}
	if ref, ok := s["$ref"].(string); ok {
		name, local := strings.CutPrefix(ref, "#/components/schemas/")
		target := f08At(doc, "components", "schemas", name)
		if !local || target == nil {
			return fmt.Errorf("unknown schema %q", ref)
		}
		if err := f08Validate(doc, target, value); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	if value == nil && s["nullable"] == true {
		return nil
	}
	if typ := s["type"]; typ != nil {
		types, array := typ.([]any)
		if !array {
			types = []any{typ}
		}
		got := f08Type(value)
		if !slices.Contains(types, any(got)) && !(got == "integer" && slices.Contains(types, any("number"))) {
			return fmt.Errorf("got %s, want %v", got, typ)
		}
	}
	if c, present := s["const"]; present && !reflect.DeepEqual(value, c) {
		return fmt.Errorf("want constant %v", c)
	}
	if enum, ok := s["enum"].([]any); ok && !slices.ContainsFunc(enum, func(v any) bool { return reflect.DeepEqual(value, v) }) {
		return fmt.Errorf("%v outside enum", value)
	}
	for _, key := range []string{"oneOf", "anyOf", "allOf"} {
		branches, ok := s[key].([]any)
		if !ok {
			continue
		}
		matches := 0
		for _, branch := range branches {
			if err := f08Validate(doc, branch, value); err == nil {
				matches++
			} else if key == "allOf" {
				return err
			}
		}
		if matches == 0 || key == "oneOf" && matches != 1 {
			return fmt.Errorf("%s matched %d alternatives", key, matches)
		}
	}
	if neg, ok := s["not"]; ok && f08Validate(doc, neg, value) == nil {
		return fmt.Errorf("matched excluded schema")
	}
	switch v := value.(type) {
	case f08Object:
		required, _ := s["required"].([]any)
		for _, name := range required {
			if _, exists := v[name.(string)]; !exists {
				return fmt.Errorf("missing %s", name)
			}
		}
		properties := f08At(s, "properties")
		for name, field := range v {
			child, found := properties[name]
			if !found {
				child, found = s["additionalProperties"]
			}
			if found {
				if err := f08Validate(doc, child, field); err != nil {
					return fmt.Errorf("%s: %w", name, err)
				}
			}
		}
	case []any:
		if err := f08Bounds(s, float64(len(v)), "minItems", "maxItems"); err != nil {
			return err
		}
		for i, item := range v {
			if s["uniqueItems"] == true && slices.ContainsFunc(v[:i], func(prev any) bool { return reflect.DeepEqual(prev, item) }) {
				return fmt.Errorf("duplicate item %d", i)
			}
			if child, ok := s["items"]; ok {
				if err := f08Validate(doc, child, item); err != nil {
					return fmt.Errorf("[%d]: %w", i, err)
				}
			}
		}
	case float64:
		return f08Bounds(s, v, "minimum", "maximum")
	case string:
		if err := f08Bounds(s, float64(utf8.RuneCountInString(v)), "minLength", "maxLength"); err != nil {
			return err
		}
		if pattern, ok := s["pattern"].(string); ok {
			if match, err := regexp.MatchString(pattern, v); err != nil || !match {
				return fmt.Errorf("expected pattern %q", pattern)
			}
		}
		if format, ok := s["format"].(string); ok && !f08Format(format, v) {
			return fmt.Errorf("invalid %s: %q", format, v)
		}
	}
	return nil
}

func f08Bounds(s f08Object, n float64, minKey, maxKey string) error {
	if low, ok := s[minKey].(float64); ok && n < low {
		return fmt.Errorf("%g below %s %g", n, minKey, low)
	}
	if high, ok := s[maxKey].(float64); ok && n > high {
		return fmt.Errorf("%g above %s %g", n, maxKey, high)
	}
	return nil
}

var f08UUID = regexp.MustCompile("(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$")

func f08Format(format, value string) bool {
	switch format {
	case "uuid":
		return f08UUID.MatchString(value)
	case "date-time":
		_, err := time.Parse(time.RFC3339Nano, value)
		return err == nil
	case "date":
		_, err := time.Parse(time.DateOnly, value)
		return err == nil
	case "email":
		a, err := mail.ParseAddress(value)
		return err == nil && a.Address == value
	case "uri":
		u, err := url.Parse(value)
		return err == nil && u.IsAbs()
	default:
		return false
	}
}

func TestF08RejectsUndeclaredResponses(t *testing.T) {
	doc, err := f08Spec()
	if err != nil {
		t.Fatal(err)
	}
	const types = "/api/v1/doc-tender/document-types"
	const page = `{"data":[],"page":{"limit":1,"next_cursor":null}}`
	const problem = `{"error":{"code":"internal","message":"try again"}}`
	for _, tc := range []struct {
		status      int
		media, body string
	}{
		{200, "application/problem+json", page},
		{500, "application/problem+json", problem},
		{500, "application/json", `{"error":{"code":"internal","message":""}}`},
		{500, "application/json", `{"error":{"code":"unknown","message":"try again"}}`},
		{200, "application/json", `{"data":[]}`},
		{200, "application/json", `{"data":[],"page":{"limit":0,"next_cursor":null}}`},
		{200, "application/json", `{"data":[],"page":{"limit":1,"next_cursor":2}}`},
		{200, "application/json", `{"data":[{}],"page":{"limit":1,"next_cursor":null}}`},
		{200, "application/json", `{"data":[],"page":{"limit":1,"next_cursor":null},"extra":1}`},
		{405, "text/plain", "Method Not Allowed\n"}, // Missing Allow.
	} {
		if err := f08Response(doc, "get", types, tc.status, http.Header{"Content-Type": {tc.media}}, []byte(tc.body)); err == nil {
			t.Errorf("accepted %d %s %s", tc.status, tc.media, tc.body)
		}
	}
}

func TestF08DefaultResponseSchema(t *testing.T) {
	var doc f08Object
	if err := json.Unmarshal([]byte(`{
		"paths":{"/test":{"get":{"responses":{"default":{"$ref":"#/components/responses/Result"}}}}},
		"components":{"responses":{"Result":{"content":{"application/json":{"schema":{
			"allOf":[{"type":["integer","string","null"]},{"oneOf":[
				{"type":"number","maximum":5},{"const":3},{"type":"string","format":"date"},{"type":"null"}
			]}]
		}}}}}}
	}`), &doc); err != nil {
		t.Fatal(err)
	}
	headers := http.Header{"Content-Type": {"application/json; charset=utf-8"}}
	for body, want := range map[string]bool{
		"null": true, "5": true, `"2024-02-29"`: true, `"2025-02-29"`: false,
		"1.5": false, "3": false, "6": false, "true": false,
	} {
		err := f08Response(doc, "get", "/test", 202, headers, []byte(body))
		if (err == nil) != want {
			t.Errorf("%s: want valid=%t, got %v", body, want, err)
		}
	}
}
