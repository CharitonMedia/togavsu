package static

import (
	"regexp"
	"strings"
	"testing"
)

// Long matter options must shrink with their label in Time Entries, Expenses,
// Timers, Invoices and New event, without imposing a width on desktop controls.
func TestFormControlsFitContainers(t *testing.T) {
	css, err := FS.ReadFile("app.css")
	if err != nil {
		t.Fatal(err)
	}
	src := regexp.MustCompile(`(?s)/\*.*?\*/`).ReplaceAllString(string(css), "")
	rules := regexp.MustCompile(`([^{}]+)\{([^{}]*)\}`).FindAllStringSubmatch(src, -1)
	for _, selector := range []string{"input", "select", "textarea", "form label"} {
		props := ""
		for _, rule := range rules {
			for _, sel := range strings.Split(rule[1], ",") {
				if strings.TrimSpace(sel) == selector {
					props += rule[2] + ";"
				}
			}
		}
		for _, want := range []string{"max-width:100%", "min-width:0"} {
			if !strings.Contains(props, want) {
				t.Errorf("%s needs %s so long matter names cannot overflow", selector, want)
			}
		}
	}
}

// A signed-in client tab uses the bare module-embed wrapper, not the staff
// shell. Its viewport rule must override the shared staff frame's subtraction.
func TestClientPortalFrameUsesViewport(t *testing.T) {
	css, err := FS.ReadFile("app.css")
	if err != nil {
		t.Fatal(err)
	}
	src := string(css)
	rule := regexp.MustCompile(`\.module-embed \.module-frame\{([^}]*)\}`).FindStringSubmatch(src)
	if rule == nil || !strings.Contains(rule[1], "height:100vh;") || !strings.Contains(rule[1], "border:0;") {
		t.Fatal("bare client frame must fill the viewport without a staff-header subtraction")
	}
	if !strings.Contains(src, ".module-embed{margin:0}") {
		t.Fatal("bare client wrapper must not add body margins")
	}
}
