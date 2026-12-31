package help

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

func TestZZLive(t *testing.T) {
	in, out := os.Getenv("DUMP_IN"), os.Getenv("LIVE_OUT")
	if in == "" || out == "" {
		t.Skip()
	}
	ctx := context.Background()
	svc := newSvc(t, fakeSettings{})
	if os.Getenv("MODS") != "" {
		files, _ := filepath.Glob("../../zz/mh/*.json")
		for _, f := range files {
			raw, _ := os.ReadFile(f)
			var ps []struct {
				ID, Title, Body, Markdown string
				Keywords                  []string
			}
			if err := json.Unmarshal(raw, &ps); err != nil {
				t.Fatal(f, err)
			}
			mod := strings.TrimSuffix(filepath.Base(f), ".json")
			var pages []Page
			for _, p := range ps {
				pages = append(pages, Page{ModuleID: mod, Keywords: p.Keywords, ID: p.ID, Title: p.Title, Markdown: p.Body + p.Markdown})
			}
			if err := svc.d.Store.ReplacePages(ctx, mod, pages, time.Now()); err != nil {
				t.Fatal(err)
			}
			_ = svc.d.Store.SetModuleEnabled(ctx, mod, true, time.Now())
		}
	}
	sys, _ := os.ReadFile("../../zz/system.txt")
	offers, _ := os.ReadFile("../../zz/offers.txt")
	raw, err := os.ReadFile(in)
	if err != nil {
		t.Fatal(err)
	}
	type row struct {
		Role, Q, A  string
		Found       []string
		Asked       [][]string
		Rounds      int
		In, Out     int
		Prompt      int
		Secs, First float64
	}
	var rows []*row
	for _, line := range strings.Split(string(raw), "\n") {
		role, q, ok := strings.Cut(line, "|")
		if ok && !strings.HasPrefix(line, "#") {
			q, _, _ = strings.Cut(strings.TrimSpace(q), " | ")
			rows = append(rows, &row{Role: strings.TrimSpace(role), Q: q})
		}
	}
	jobs := make(chan *row, len(rows))
	for _, r := range rows {
		jobs <- r
	}
	close(jobs)
	var wg sync.WaitGroup
	for i, port := range []string{"19091", "19092"} {
		wg.Go(func() {
			for r := range jobs {
				who := staff
				as := r.Role
				if as == "other" {
					as = "staff"
				}
				who.Roles = []domain.Role{domain.Role(as)}
				b, err := svc.Brief(ctx, who, Question{Text: r.Q, Offers: true, Firm: true})
				if err != nil {
					r.A = "ERROR " + err.Error()
					continue
				}
				for _, p := range b.Passages {
					r.Found = append(r.Found, p.TopicID+"/"+p.Heading)
				}
				r.Prompt = len(b.Prompt)
				var parts []map[string]string
				for _, p := range []string{string(offers), b.Prompt, r.Q} {
					if p != "" {
						parts = append(parts, map[string]string{"type": "text", "text": p})
					}
				}
				at := time.Now()
				for {
					body, _ := json.Marshal(map[string]any{"model": fmt.Sprintf("qwen4-xenithium-b70-%d", i+1), "messages": []map[string]any{{"role": "system", "content": string(sys)}, {"role": "user", "content": parts}}})
					resp, err := http.Post("http://127.0.0.1:"+port+"/v1/chat/completions", "application/json", bytes.NewReader(body))
					if err != nil {
						r.A = "ERROR " + err.Error()
						break
					}
					var d struct {
						Choices []struct{ Message struct{ Content string } }
						Usage   struct {
							In  int `json:"prompt_tokens"`
							Out int `json:"completion_tokens"`
						}
					}
					_ = json.NewDecoder(resp.Body).Decode(&d)
					resp.Body.Close()
					if len(d.Choices) == 0 {
						r.A = "ERROR no choices"
						break
					}
					r.In += d.Usage.In
					r.Out += d.Usage.Out
					r.Rounds++
					rest, pages := b.Wants(d.Choices[0].Message.Content)
					if len(pages) > 0 {
						r.Asked = append(r.Asked, pages)
					}
					more := b.Open(pages)
					if more == "" {
						r.A = b.Clean(rest)
						break
					}
					parts = append(parts, map[string]string{"type": "text", "text": more})
				}
				r.Secs = time.Since(at).Seconds()
			}
		})
	}
	wg.Wait()
	j, _ := json.MarshalIndent(rows, "", " ")
	if err := os.WriteFile(out, j, 0o666); err != nil {
		t.Fatal(err)
	}
}
