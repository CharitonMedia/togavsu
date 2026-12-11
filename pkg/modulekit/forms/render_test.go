package forms

import (
	"strings"
	"testing"
)

func TestRenderScreenAudiencesAndHTMX(t *testing.T) {
	screen := Screen{
		ID:    "s1",
		Title: "About you",
		Fields: []Field{
			{ID: "name", Type: TypeText, Label: "Name", AllowUnknown: true},
			{ID: "email", Type: TypeEmail, Label: "Email"},
			{ID: "secret", Type: TypeMasked, Label: "SSN", SecretKey: "k"},
			{ID: "role", Type: TypeSelect, Label: "Role", Options: []Option{{Value: "a", Label: "A"}}},
			{ID: "staff_note", Type: TypeTextarea, Audiences: []Audience{AudienceStaff}},
			{ID: "hidden", Type: TypeHidden, Value: "x"},
			{ID: "addr", Type: TypeAddress, Label: "Address"},
			{ID: "ok", Type: TypeBoolean, Label: "OK"},
			{ID: "pick", Type: TypeRadio, Options: []Option{{Value: "1", Label: "One"}}},
			{ID: "tags", Type: TypeMultiSelect, Options: []Option{{Value: "x"}}},
			{ID: "ro", Type: TypeReadOnly, Value: "fixed"},
			{ID: "kids", Type: TypeRepeating, Fields: []Field{{ID: "name", Type: TypeText, Label: "Child"}}},
		},
	}
	answers := Answers{
		"name":  {Unknown: true},
		"email": {Value: "a@example.com"},
		"kids":  {Value: []map[string]Answer{{"name": {Value: "Ada"}}}},
		"addr":  {Value: Address{Line1: "1 Main", City: "Town"}},
		"ok":    {Value: true},
		"pick":  {Value: "1"},
		"tags":  {Value: []string{"x"}},
	}
	var buf strings.Builder
	err := RenderScreen(&buf, screen, answers, AudiencePublic, RenderOptions{
		AutosaveURL:        "/m/intake/api/autosave",
		AutosaveID:         `response&"1":about`,
		AutosaveResponseID: `response&"1"`,
		FormAction:         "/m/intake/submit",
		CSRFToken:          "tok",
		Errors:             map[string]string{"email": "bad"},
	})
	if err != nil {
		t.Fatal(err)
	}
	html := buf.String()
	for _, want := range []string{
		`data-audience="public"`,
		`data-autosave="1"`,
		`hx-post="/m/intake/api/autosave"`,
		`data-autosave-id="response&amp;&#34;1&#34;:about"`,
		`data-autosave-response="response&amp;&#34;1&#34;"`,
		`name="csrf" value="tok"`,
		`hx-include="this"`,
		`hx-trigger="change delay:400ms, input delay:400ms"`,
		`X-CSRF-Token`,
		`I don't know`,
		`name="name.__unknown" value="0"`,
		`name="name.__unknown" value="1"`,
		`disabled`,
		`tv-field-error`,
		`type="hidden"`,
		`name="addr.line1"`,
		`tv-readonly`,
		`tv-repeat-row`,
		`name="kids[0].` + RowIDKey + `"`,
		`data-tv-row-id="1"`,
		`name="kids[0].name"`,
		`tv-repeat-add`,
		`tv-repeat-remove`,
		`tv-repeat-template`,
		`type="password"`,
		`data-autosave-masked="1"`,
		`name="ok" value="false"`,
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("render missing %q in:\n%s", want, html)
		}
	}
	if strings.Contains(html, `hx-include="closest .tv-field`) {
		t.Fatalf("must not use per-field hx-include:\n%s", html)
	}
	if !strings.Contains(RepeatingJS, "tv-repeat-add") {
		t.Fatal("RepeatingJS missing add handler")
	}
	if strings.Contains(html, "staff_note") {
		t.Fatal("public render should omit staff-only field")
	}

	buf.Reset()
	if err := RenderScreen(&buf, screen, answers, AudienceStaff, RenderOptions{}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "staff_note") {
		t.Fatal("staff render should include staff-only field")
	}

	buf.Reset()
	if err := RenderScreen(&buf, screen, answers, AudienceStaff, RenderOptions{FormAction: "/submit"}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(buf.String(), `data-autosave="1"`) {
		t.Fatal("full-submit form should not be marked for autosave")
	}
}

func TestRenderEscapes(t *testing.T) {
	screen := Screen{Fields: []Field{
		{ID: "n", Type: TypeText, Label: `<script>`, Placeholder: `"x"`},
	}}
	var buf strings.Builder
	if err := RenderScreen(&buf, screen, Answers{"n": {Value: `<img>`}}, AudienceClient, RenderOptions{}); err != nil {
		t.Fatal(err)
	}
	html := buf.String()
	if strings.Contains(html, `<script>`) || strings.Contains(html, `value="<img>"`) {
		t.Fatalf("unescaped HTML: %s", html)
	}
	if !strings.Contains(html, `&lt;script&gt;`) || !strings.Contains(html, `&lt;img&gt;`) {
		t.Fatalf("expected escaped values: %s", html)
	}
}
