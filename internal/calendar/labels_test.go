package calendar

import (
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/net/html"
)

func TestAvailableDatesPartyLabels(t *testing.T) {
	f := newFixture(t)
	srv := f.server()
	code, body := send(t, srv.URL, f.staff, http.MethodGet, "/calendar/available-dates", "", nil)
	if code != http.StatusOK {
		t.Fatalf("form: %d %s", code, body)
	}
	doc, err := html.Parse(strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	labels := map[string]string{}
	var walk func(*html.Node, string)
	walk = func(n *html.Node, label string) {
		if n.Type == html.ElementNode && n.Data == "label" {
			var text func(*html.Node) string
			text = func(v *html.Node) string {
				if v.Type == html.ElementNode && (v.Data == "select" || v.Data == "input" || v.Data == "textarea") {
					return ""
				}
				out := ""
				if v.Type == html.TextNode {
					out = v.Data
				}
				for c := v.FirstChild; c != nil; c = c.NextSibling {
					out += text(c)
				}
				return out
			}
			label = strings.Join(strings.Fields(text(n)), " ")
		}
		if n.Type == html.ElementNode && n.Data == "select" {
			for _, a := range n.Attr {
				if a.Key == "name" {
					labels[a.Val] = label
				}
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c, label)
		}
	}
	walk(doc, "")
	for name, want := range map[string]string{"left_label": "First party label", "right_label": "Second party label"} {
		if labels[name] != want {
			t.Errorf("%s has label %q, want %q", name, labels[name], want)
		}
	}
	// A validation failure renders the same named controls with the user's choices.
	code, body = postForm(t, srv.URL, f.staff, "/calendar/available-dates", url.Values{
		"user_id": {string(f.attorney.UserID)}, "start_date": {"invalid"},
		"left_label": {"Petitioner"}, "right_label": {"Respondent"},
	})
	if code != http.StatusBadRequest {
		t.Fatalf("invalid date: %d %s", code, body)
	}
	for _, want := range []string{"First party label", "Second party label", "Petitioner", "Respondent"} {
		if !strings.Contains(body, want) {
			t.Errorf("invalid form lost %s", want)
		}
	}

}

func TestTemplateLabelsWrapOneControl(t *testing.T) {
	err := filepath.WalkDir("../../web/templates", func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".html") {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		doc, err := html.Parse(strings.NewReader(string(b)))
		if err != nil {
			return err
		}
		var walk func(*html.Node)
		walk = func(n *html.Node) {
			if n.Type == html.ElementNode && n.Data == "label" {
				count := 0
				var controls func(*html.Node)
				controls = func(c *html.Node) {
					if c.Type == html.ElementNode && (c.Data == "input" || c.Data == "select" || c.Data == "textarea" || c.Data == "button") {
						count++
					}
					for v := c.FirstChild; v != nil; v = v.NextSibling {
						controls(v)
					}
				}
				controls(n)
				if count > 1 {
					t.Errorf("%s: label wraps %d controls", path, count)
				}
			}
			for c := n.FirstChild; c != nil; c = c.NextSibling {
				walk(c)
			}
		}
		walk(doc)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
