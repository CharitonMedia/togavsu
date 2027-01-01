package pasuconnect_test

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pasuconnect"
	"github.com/CharitonMedia/togavsu/internal/settings"
	"github.com/CharitonMedia/togavsu/internal/testkit"
)

// memory is a settings store for a test.
type memory struct {
	mu   sync.Mutex
	rows map[string]string
}

func (m *memory) Get(_ context.Context, k string) (string, bool, error) {
	v, ok := m.rows[k]
	return v, ok, nil
}

func (m *memory) Put(_ context.Context, k, v string, _ time.Time, _ domain.ID) error {
	m.rows[k] = v
	return nil
}
func (m *memory) Delete(_ context.Context, k string) error { delete(m.rows, k); return nil }
func (m *memory) Transact(_ context.Context, fn func(settings.Store) error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return fn(m)
}

const me = domain.ID("me")

func setup(t *testing.T) (*pasuconnect.Service, *testkit.Services, *memory) {
	t.Helper()
	out := testkit.NewServices(t)
	rows := &memory{rows: map[string]string{}}
	sealed, err := settings.NewSealingStore(rows, []byte(strings.Repeat("k", 32)), pasuconnect.Secret)
	if err != nil {
		t.Fatal(err)
	}
	return &pasuconnect.Service{Rows: func(context.Context) (*settings.SealingStore, error) { return sealed, nil }, Now: time.Now,
		Wire: pasuconnect.Wire{Loopback: true}, Pacer: pasuconnect.PacerURLs{Login: out.URL + "/pacer/login", Search: out.URL + "/pacer/search"}}, out, rows
}

func list(v ...string) *[]string { return &v }

// Both kinds of MCP server work, nothing of a firm's own server starts on, and a tool that
// doesn't say that it only reads counts as one that changes something.
func TestOwnServer(t *testing.T) {
	for _, path := range []string{"/old/mcp", "/new/mcp"} {
		s, out, rows := setup(t)
		in := pasuconnect.New{Name: "Office library", Address: out.URL + path, Auth: pasuconnect.AuthKey, Key: out.Key}
		c, err := s.Add(t.Context(), me, in)
		if err != nil {
			t.Fatal(path, err)
		}
		if len(c.Tools) != 3 || c.For(me) || c.Tools[0].On || !c.Tools[0].Reads() || c.Tools[2].Reads() {
			t.Fatalf("%s: %+v", path, c)
		}
		if _, err := s.Run(t.Context(), me, "chat", c.ID, "search_opinions", map[string]any{"query": "trees"}); err == nil {
			t.Fatal("a tool that is off ran")
		}
		if _, err := s.Edit(t.Context(), me, c.ID, pasuconnect.Change{On: list("search_opinions")}); err != nil {
			t.Fatal(err)
		}
		back, err := s.Run(t.Context(), me, "chat", c.ID, "search_opinions", map[string]any{"query": "trees"})
		if err != nil || !strings.Contains(back.Text, "PERSIMMON") {
			t.Fatalf("%s: %q %v", path, back.Text, err)
		}
		uses, err := s.Uses(t.Context(), c.ID)
		if err != nil || len(uses) != 1 || uses[0].Sent != `{"query":"trees"}` || uses[0].User != me {
			t.Fatalf("what was sent: %+v %v", uses, err)
		}
		for k, v := range rows.rows {
			if strings.Contains(v, out.Key) || strings.Contains(v, "trees") || !strings.HasPrefix(v, "enc:") {
				t.Errorf("%s is not sealed", k)
			}
		}
		if err := s.Remove(t.Context(), me, c.ID); err != nil || strings.Contains(strings.Join(keys(rows.rows), " "), c.ID) {
			t.Errorf("something of a removed connection is left: %v %v", keys(rows.rows), err)
		}
	}
}

func keys(m map[string]string) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

// Each way to get it wrong is said in words that help.
func TestProblemsInWords(t *testing.T) {
	s, out, _ := setup(t)
	for name, c := range map[string]struct {
		in   pasuconnect.New
		want string
	}{
		"a wrong key":       {pasuconnect.New{Address: out.URL + "/old/mcp", Auth: "key", Key: "wrong"}, "refused the key"},
		"no key":            {pasuconnect.New{Address: out.URL + "/old/mcp", Auth: "none"}, "wants a key"},
		"a web page":        {pasuconnect.New{Address: out.URL + "/plain", Auth: "none"}, "neither an MCP server nor"},
		"nobody there":      {pasuconnect.New{Address: "http://127.0.0.1:9", Auth: "none"}, "Nothing answered"},
		"no address":        {pasuconnect.New{Auth: "none"}, "whole address"},
		"http in the open":  {pasuconnect.New{Address: "http://93.184.216.34/mcp", Auth: "none"}, "starts with https"},
		"cloud metadata":    {pasuconnect.New{Address: "http://169.254.169.254/", Auth: "none"}, "can't use that address"},
		"a policy in words": {pasuconnect.New{Address: out.URL + "/new/mcp", Auth: "none", PrivacyLink: "see our site"}, "privacy policy"},
	} {
		if _, err := s.Add(t.Context(), me, c.in); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	s.Wire.Loopback = false
	if _, err := s.Add(t.Context(), me, pasuconnect.New{Address: out.URL + "/new/mcp", Auth: "none"}); err == nil || !strings.Contains(err.Error(), "Togavsu itself") {
		t.Errorf("this machine: %v", err)
	}
}

// A tool that the service adds later, or that changes what it says of itself, is off.
func TestToolsStayAsChosen(t *testing.T) {
	s, out, _ := setup(t)
	c, err := s.Add(t.Context(), me, pasuconnect.New{Name: "Library", Address: out.URL + "/new/mcp", Auth: "none"})
	if err != nil {
		t.Fatal(err)
	}
	if c, err = s.Edit(t.Context(), me, c.ID, pasuconnect.Change{On: list("search_opinions", "save_alert"), Looks: list("save_alert")}); err != nil || !c.Tools[2].Reads() {
		t.Fatal(c, err)
	}
	if c, err = s.Look(t.Context(), me, c.ID); err != nil || !c.Tools[0].On || c.Tools[1].On || !c.Tools[2].On || !c.Tools[2].Looks {
		t.Fatalf("looking again changed what was chosen: %+v %v", c.Tools, err)
	}
}

func TestSignIn(t *testing.T) {
	s, out, _ := setup(t)
	c, err := s.Add(t.Context(), me, pasuconnect.New{Name: "Research", Address: out.URL + "/signed/mcp", Auth: pasuconnect.AuthSignIn})
	if err != nil || c.Ready {
		t.Fatal(c, err)
	}
	page, err := s.StartSignIn(t.Context(), me, c.ID, "https://firm.example/back")
	if err != nil {
		t.Fatal(err)
	}
	visit := func(page string) url.Values { return visit(t, page) }
	got := visit(page)
	if _, err := s.FinishSignIn(t.Context(), "someone else", got); err == nil {
		t.Fatal("somebody else finished the sign-in")
	}
	page, _ = s.StartSignIn(t.Context(), me, c.ID, "https://firm.example/back")
	got = visit(page)
	lie := url.Values{"code": got["code"], "state": got["state"], "iss": {"https://elsewhere.example"}}
	if _, err := s.FinishSignIn(t.Context(), me, lie); err == nil {
		t.Fatal("an answer from another place was taken")
	}
	page, _ = s.StartSignIn(t.Context(), me, c.ID, "https://firm.example/back")
	got = visit(page)
	if _, err := s.FinishSignIn(t.Context(), me, got); err != nil {
		t.Fatal(err)
	}
	if _, err := s.FinishSignIn(t.Context(), me, got); err == nil {
		t.Fatal("one answer was taken twice")
	}
	if c, err = s.Edit(t.Context(), me, c.ID, pasuconnect.Change{On: list("search_opinions")}); err != nil || !c.Ready {
		t.Fatal(c, err)
	}
	// The first token is about to run out, so it is renewed before it is used.
	if back, err := s.Run(t.Context(), me, "chat", c.ID, "search_opinions", map[string]any{"query": "trees"}); err != nil || !strings.Contains(back.Text, "PERSIMMON") {
		t.Fatal(back, err)
	}
	if calls := strings.Join(out.Calls(), "\n"); !strings.Contains(calls, "token renewed") {
		t.Fatal(calls)
	}
}

// visit opens the service's sign-in page and answers with what it sends back.
func visit(t *testing.T, page string) url.Values {
	t.Helper()
	stay := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := stay.Get(page)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	to, _ := url.Parse(res.Header.Get("Location"))
	return to.Query()
}

func TestPlainAPIWithSignIn(t *testing.T) {
	s, out, _ := setup(t)
	c, err := s.Add(t.Context(), me, pasuconnect.New{Name: "Statutes", Address: out.URL + "/api/openapi.json", Auth: pasuconnect.AuthSignIn})
	if err != nil {
		t.Fatal(err)
	}
	page, err := s.StartSignIn(t.Context(), me, c.ID, "https://firm.example/back")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.FinishSignIn(t.Context(), me, visit(t, page)); err != nil {
		t.Fatal(err)
	}
	if c, err = s.Edit(t.Context(), me, c.ID, pasuconnect.Change{On: list("getStatute")}); err != nil || c.Kind != pasuconnect.KindAPI || c.About != "Made-up statutes" {
		t.Fatalf("%+v %v", c, err)
	}
	if back, err := s.Run(t.Context(), me, "chat", c.ID, "getStatute", map[string]any{"number": "4"}); err != nil || !strings.Contains(back.Text, "orchards") {
		t.Fatal(back, err)
	}
}

func TestPlainAPI(t *testing.T) {
	s, out, _ := setup(t)
	c, err := s.Add(t.Context(), me, pasuconnect.New{Name: "Statutes", Address: out.URL + "/api/openapi.json", Auth: pasuconnect.AuthKey, Key: out.Key})
	if err != nil {
		t.Fatal(err)
	}
	if c.Kind != pasuconnect.KindAPI || len(c.Tools) != 3 || c.About != "Made-up statutes" {
		t.Fatalf("%+v", c)
	}
	for _, tool := range c.Tools {
		if tool.Reads() != (tool.Name == "getStatute") {
			t.Errorf("%s counts wrongly", tool.Name)
		}
	}
	if _, err := s.Edit(t.Context(), me, c.ID, pasuconnect.Change{On: list("getStatute")}); err != nil {
		t.Fatal(err)
	}
	back, err := s.Run(t.Context(), me, "chat", c.ID, "getStatute", map[string]any{"number": "4/1", "year": float64(2031), "odd": "left out"})
	if err != nil || !strings.Contains(back.Text, "orchards") || out.Calls()[0] != "api statute 4/1 year=2031" {
		t.Fatal(back, err, out.Calls())
	}
}

func TestPacer(t *testing.T) {
	s, out, rows := setup(t)
	if _, err := s.Add(t.Context(), me, pasuconnect.New{Card: "pacer", Login: &pasuconnect.Login{Name: "synthetic-firm", Password: "wrong"}}); err == nil || !strings.Contains(err.Error(), "username or password") {
		t.Fatal(err)
	}
	c, err := s.Add(t.Context(), me, pasuconnect.New{Card: "pacer", Login: &pasuconnect.Login{Name: "synthetic-firm", Password: out.Key}})
	if err != nil || !c.For(me) || c.Tools[0].Cents != 12 || c.Privacy.ReadOn == "" {
		t.Fatalf("%+v %v", c, err)
	}
	for range 2 {
		back, err := s.Run(t.Context(), me, "chat", c.ID, "find_cases", map[string]any{"case_title": "Orchard v.", "ssn": "never"})
		if err != nil || back.Cents != 12 || !strings.Contains(back.Text, "moedc 2:2031cv00041, Orchard v. Smith, filed 2031-02-03") {
			t.Fatalf("%+v %v", back, err)
		}
	}
	if got := out.Calls(); len(got) != 3 || got[1] != `pacer cases {"caseTitle":"Orchard v."} page 0` {
		t.Fatalf("one sign-in and two searches, and only known fields: %q", got)
	}
	if c, _ = s.Get(t.Context(), c.ID); c.Spent[pasuconnect.Quarter(time.Now())] != 24 {
		t.Fatalf("spent: %v", c.Spent)
	}
	for k, v := range rows.rows {
		if !strings.HasPrefix(v, "enc:") {
			t.Errorf("%s is not sealed", k)
		}
	}
}

// Every ready-made service says where its policy is, when it was read and where it is silent,
// and none of them tells a firm that it may use it.
func TestPrivacyOfCards(t *testing.T) {
	for _, c := range pasuconnect.Cards() {
		p := c.Privacy
		if !strings.HasPrefix(p.Link, "https://") || p.ReadOn == "" || p.Keeps == "" || p.Trains == "" || p.Shares == "" || p.Silent == "" {
			t.Errorf("%s: %+v", c.Name, p)
		}
		for _, word := range []string{"ethic", "complian", "safe for", "confidential"} {
			if strings.Contains(strings.ToLower(p.Keeps+p.Trains+p.Shares+p.Silent+c.About+c.Note), word) {
				t.Errorf("%s promises something: %s", c.Name, word)
			}
		}
	}
}
