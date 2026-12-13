package core

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"testing"
)

// Each OpenAPI 3.1 query style and explode sends arrays, objects and plain values
// exactly as the specification writes them, with the style's own separator used
// both to join and to refuse an item that holds it. An object's fields go sorted.
func TestAddQueryFollowsEveryStyle(t *testing.T) {
	on, off := true, false
	arr := []any{"a", "b"}
	obj := map[string]any{"k2": "v2", "k1": "v1"}
	prim := "p"
	cases := []struct {
		name    string
		style   string
		explode *bool
		value   any
		want    string // the query string sent; "" when the call is refused
		refuse  string // the separator named in the refusal
	}{
		// form, explode on (the default)
		{"form default array", "", nil, arr, "f=a&f=b", ""},
		{"form default object", "", nil, obj, "k1=v1&k2=v2", ""},
		{"form default primitive", "", nil, prim, "f=p", ""},
		{"form explode array", "form", &on, arr, "f=a&f=b", ""},
		{"form explode object", "form", &on, obj, "k1=v1&k2=v2", ""},
		{"form explode primitive", "form", &on, prim, "f=p", ""},
		{"form explode array item with comma", "form", &on, []any{"a,b", "c"}, "f=a%2Cb&f=c", ""},
		// form, explode off
		{"form joined array", "form", &off, arr, "f=a,b", ""},
		{"form joined object", "form", &off, obj, "f=k1,v1,k2,v2", ""},
		{"form joined primitive", "form", &off, prim, "f=p", ""},
		{"form joined array item with comma", "form", &off, []any{"a,b", "c"}, "", ","},
		{"form joined object value with comma", "form", &off, map[string]any{"k": "a,b"}, "", ","},
		{"form joined object key with comma", "form", &off, map[string]any{"a,b": "c"}, "", ","},
		{"form joined array item with pipe", "form", &off, []any{"a|b", "c"}, "f=a%7Cb,c", ""},
		// spaceDelimited, explode off (its default)
		{"space default array", "spaceDelimited", nil, arr, "f=a%20b", ""},
		{"space default object", "spaceDelimited", nil, obj, "f=k1%20v1%20k2%20v2", ""},
		{"space default primitive", "spaceDelimited", nil, prim, "f=p", ""},
		{"space joined array", "spaceDelimited", &off, arr, "f=a%20b", ""},
		{"space joined object", "spaceDelimited", &off, obj, "f=k1%20v1%20k2%20v2", ""},
		{"space joined array item with space", "spaceDelimited", &off, []any{"a b", "c"}, "", " "},
		{"space joined object value with space", "spaceDelimited", &off, map[string]any{"k": "a b"}, "", " "},
		{"space joined array item with comma", "spaceDelimited", &off, []any{"a,b", "c"}, "f=a%2Cb%20c", ""},
		{"space joined object value with comma", "spaceDelimited", &off, map[string]any{"k": "a,b"}, "f=k%20a%2Cb", ""},
		// spaceDelimited, explode on: as form with explode on
		{"space explode array", "spaceDelimited", &on, arr, "f=a&f=b", ""},
		{"space explode object", "spaceDelimited", &on, obj, "k1=v1&k2=v2", ""},
		{"space explode primitive", "spaceDelimited", &on, prim, "f=p", ""},
		{"space explode array item with space", "spaceDelimited", &on, []any{"a b", "c"}, "f=a%20b&f=c", ""},
		// pipeDelimited, explode off (its default)
		{"pipe default array", "pipeDelimited", nil, arr, "f=a%7Cb", ""},
		{"pipe default object", "pipeDelimited", nil, obj, "f=k1%7Cv1%7Ck2%7Cv2", ""},
		{"pipe default primitive", "pipeDelimited", nil, prim, "f=p", ""},
		{"pipe joined array", "pipeDelimited", &off, arr, "f=a%7Cb", ""},
		{"pipe joined object", "pipeDelimited", &off, obj, "f=k1%7Cv1%7Ck2%7Cv2", ""},
		{"pipe joined status filter", "pipeDelimited", &off, map[string]any{"status": "open"}, "f=status%7Copen", ""},
		{"pipe joined array item with pipe", "pipeDelimited", &off, []any{"a|b", "c"}, "", "|"},
		{"pipe joined object value with pipe", "pipeDelimited", &off, map[string]any{"k": "a|b"}, "", "|"},
		{"pipe joined object key with pipe", "pipeDelimited", &off, map[string]any{"a|b": "c"}, "", "|"},
		{"pipe joined array item with comma", "pipeDelimited", &off, []any{"a,b", "c"}, "f=a%2Cb%7Cc", ""},
		{"pipe joined object value with comma", "pipeDelimited", &off, map[string]any{"k": "a,b"}, "f=k%7Ca%2Cb", ""},
		{"pipe joined array item with space", "pipeDelimited", &off, []any{"a b", "c"}, "f=a%20b%7Cc", ""},
		// pipeDelimited, explode on: as form with explode on
		{"pipe explode array", "pipeDelimited", &on, arr, "f=a&f=b", ""},
		{"pipe explode object", "pipeDelimited", &on, obj, "k1=v1&k2=v2", ""},
		{"pipe explode primitive", "pipeDelimited", &on, prim, "f=p", ""},
		{"pipe explode array item with pipe", "pipeDelimited", &on, []any{"a|b", "c"}, "f=a%7Cb&f=c", ""},
		// deepObject: an object's fields as f[field]; no array
		{"deepObject default object", "deepObject", nil, obj, "f%5Bk1%5D=v1&f%5Bk2%5D=v2", ""},
		{"deepObject explode object", "deepObject", &on, obj, "f%5Bk1%5D=v1&f%5Bk2%5D=v2", ""},
		{"deepObject explode primitive", "deepObject", &on, prim, "f=p", ""},
		{"deepObject explode array", "deepObject", &on, arr, "", "deepObject"},
		// plain values: spaces go as %20, a literal plus as %2B
		{"form primitive with space and plus", "", nil, "x y+z", "f=x%20y%2Bz", ""},
		{"form primitive number", "", nil, float64(2), "f=2", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			q := url.Values{}
			param := toolParam{Name: "f", Style: c.style, Explode: c.explode}
			err := addQuery(q, param, c.value)
			style, explode := param.serialization()
			joined := map[string]bool{}
			if style == "form" && !explode {
				switch c.value.(type) {
				case []any, map[string]any:
					joined["f"] = true
				}
			}
			if c.refuse != "" {
				want := strconv.Quote(c.refuse)
				if c.refuse == "deepObject" {
					want = c.refuse
				}
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Fatalf("got %q, %v; want a refusal naming %s", encodeQuery(q, joined), err, want)
				}
				return
			}
			if err != nil {
				t.Fatalf("refused: %v", err)
			}
			if got := encodeQuery(q, joined); got != c.want {
				t.Fatalf("sent %q, want %q", got, c.want)
			}
		})
	}
}

// A form body field that is an object goes, by OpenAPI's default (style form,
// explode true), as one field per property; with explode off it goes comma-joined.
// A property that would send the same name as another field is refused.
func TestFormBodyExplodesObjectFields(t *testing.T) {
	tool := moduleTool{Body: "form", FormJoined: []string{"joined"}}
	form, err := tool.formBody(map[string]any{
		"filter": map[string]any{"status": "open", "owner": "pat"},
		"joined": map[string]any{"b": "2", "a": "1"},
		"tags":   []any{"red", "blue"},
		"note":   "a b",
	})
	if err != nil {
		t.Fatalf("formBody: %v", err)
	}
	if got, want := form.Encode(), "joined=a%2C1%2Cb%2C2&note=a+b&owner=pat&status=open&tags=red&tags=blue"; got != want {
		t.Fatalf("form body %q, want %q", got, want)
	}
	if _, err := tool.formBody(map[string]any{"filter": map[string]any{"note": "x"}, "note": "y"}); err == nil ||
		err.Error() != `body fields filter and note would both send "note", so the module couldn't tell them apart` {
		t.Fatalf("an object property beside a field of its name: %v", err)
	}
	if _, err := tool.formBody(map[string]any{"a": map[string]any{"k": "1"}, "b": map[string]any{"k": "2"}}); err == nil || !strings.Contains(err.Error(), `would both send "k"`) {
		t.Fatalf("two objects with one property name: %v", err)
	}
	if _, err := tool.formBody(map[string]any{"joined": map[string]any{"a": "1,2"}}); err == nil || !strings.Contains(err.Error(), "body field joined can't hold") {
		t.Fatalf("a joined object value holding a comma: %v", err)
	}
}

// A request body declared only as another JSON type, such as merge-patch+json, is a
// JSON body sent as that type; application/json wins when it is declared too.
func TestJSONBodyTypePicksTheDeclaredType(t *testing.T) {
	body := func(types ...string) *openapiBodySpec {
		b := &openapiBodySpec{Content: map[string]struct {
			Schema   map[string]any             `json:"schema"`
			Encoding map[string]openapiEncoding `json:"encoding"`
		}{}}
		for _, ty := range types {
			b.Content[ty] = b.Content[""]
		}
		return b
	}
	cases := []struct {
		types        []string
		declared, mt string
		isJSON       bool
	}{
		{[]string{"application/json"}, "application/json", "application/json", true},
		{[]string{"application/merge-patch+json"}, "application/merge-patch+json", "application/merge-patch+json", true},
		{[]string{"application/merge-patch+json", "application/json"}, "application/json", "application/json", true},
		{[]string{"application/merge-patch+json", "application/json-patch+json"}, "application/json-patch+json", "application/json-patch+json", true},
		{[]string{"application/x-www-form-urlencoded", "application/merge-patch+json; charset=utf-8"}, "application/merge-patch+json; charset=utf-8", "application/merge-patch+json; charset=utf-8", true},
		{[]string{"application/x-www-form-urlencoded"}, "", "", false},
		{[]string{"text/plain", "application/jsonx"}, "", "", false},
	}
	for _, c := range cases {
		declared, mt, isJSON := jsonBodyType(body(c.types...))
		if declared != c.declared || mt != c.mt || isJSON != c.isJSON {
			t.Fatalf("%v: got %q %q %v, want %q %q %v", c.types, declared, mt, isJSON, c.declared, c.mt, c.isJSON)
		}
	}
}

// An operation whose body is declared only as another JSON type is listed as a JSON
// body carrying that type, and the type is part of its revision; one declared as
// application/json keeps the revision it had before the type counted.
func TestModuleToolListsOtherJSONBodyTypes(t *testing.T) {
	parse := func(content string) moduleTool {
		t.Helper()
		doc := `{"openapi":"3.1.0","security":[{"contextToken":[]}],"paths":{"/notes":{"patch":{"operationId":"patchNote",
		  "requestBody":{"content":{` + content + `}}}}}}`
		tools, ok := parseModuleTools("m", "M", []byte(doc))
		if !ok || len(tools) != len("x") {
			t.Fatalf("content %s: tools %+v", content, tools)
		}
		return tools[0]
	}
	const schema = `{"schema":{"type":"object"}}`
	plain := parse(`"application/json":` + schema)
	patch := parse(`"application/merge-patch+json":` + schema)
	profiled := parse(`"application/json; profile=one":` + schema)
	changed := parse(`"application/json; profile=two":` + schema)
	if profiled.BodyMedia != "application/json; profile=one" || profiled.Revision == changed.Revision || profiled.Revision == plain.Revision {
		t.Fatal("media parameters lost from request or revision")
	}
	both := parse(`"application/merge-patch+json":` + schema + `,"application/json":` + schema)
	if plain.Body != "json" || plain.BodyMedia != "" || patch.Body != "json" || patch.BodyMedia != "application/merge-patch+json" {
		t.Fatalf("plain %q %q, merge patch %q %q", plain.Body, plain.BodyMedia, patch.Body, patch.BodyMedia)
	}
	if patch.Revision == plain.Revision {
		t.Fatal("a merge-patch body kept the revision of an application/json one")
	}
	if both.BodyMedia != "" || both.Revision != plain.Revision {
		t.Fatalf("a body declaring application/json beside merge patch: %q, revision kept %v", both.BodyMedia, both.Revision == plain.Revision)
	}
	// The revision of a tool with an application/json body is what it was before
	// the body's type counted, so a bot's saved tool_revision still matches.
	const before = "7e63ccc98523edfe13137c2e06f925e21c9c2bcf4d0c59d5c2b3f75f7375ea0d"
	if plain.Revision != before {
		t.Fatalf("an application/json body's revision changed to %s from %s", plain.Revision, before)
	}
}

func TestModuleToolDiscoveryCancellationAndAcceptDedup(t *testing.T) {
	content := map[string]json.RawMessage{}
	for i := 0; i < 20000; i++ {
		content[fmt.Sprintf("application/vnd.fixture%d+json", i)] = json.RawMessage(`{}`)
	}
	c := openapiComponents{Responses: map[string]openapiResponse{"shared": {Content: content}}}
	responses := map[string]openapiResponse{"200": {Ref: "#/components/responses/shared"}, "201": {Ref: "#/components/responses/shared"}}
	accept := c.acceptFor(context.Background(), responses)
	if strings.Count(accept, ", ") != 19999 {
		t.Fatal("accept media types not deduplicated")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got := c.acceptFor(ctx, responses); got != "" {
		t.Fatal("cancelled accept traversal returned data")
	}
	if tools, ok := parseModuleToolsContext(ctx, "m", "M", []byte(`{"openapi":"3.1.0","paths":{}}`)); ok || tools != nil {
		t.Fatal("cancelled discovery returned a cacheable result")
	}
}
