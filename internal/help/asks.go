package help

import (
	"embed"
	"fmt"
	"io/fs"
	"strings"
)

// asks holds the ways people really ask for each section of the guide. The help desk is a
// word search, and "where do i type in my hours" shares no word with "Add a time entry".
// Nobody reads these lines: they only steer the search, and a section without a line is
// still found by its own words.
//
// A line is: topic-id | section heading | question ; question ; question
//
//go:embed asks/*.txt
var asksFS embed.FS

// addAsks reads the lines into the topics. A line for a section that isn't in the guide is
// kept out of the search; TestAsksMatchTheGuide names it.
func (g *Guide) addAsks(fsys fs.FS, dir string) error {
	entries, err := fs.ReadDir(fsys, dir)
	if err != nil {
		return err
	}
	asks := map[string]map[string][]string{}
	for _, e := range entries {
		raw, err := fs.ReadFile(fsys, dir+"/"+e.Name())
		if err != nil {
			return err
		}
		for i, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
			id, rest, _ := strings.Cut(line, "|")
			heading, questions, ok := strings.Cut(rest, "|")
			if !ok {
				return fmt.Errorf("help: %s:%d: want topic | heading | questions", e.Name(), i+1)
			}
			id, heading = strings.TrimSpace(id), strings.TrimSpace(heading)
			if asks[id] == nil {
				asks[id] = map[string][]string{}
			}
			for _, q := range strings.Split(questions, ";") {
				if q = strings.TrimSpace(q); q != "" {
					asks[id][heading] = append(asks[id][heading], q)
				}
			}
		}
	}
	for c := range g.Chapters {
		for i := range g.Chapters[c].Topics {
			t := &g.Chapters[c].Topics[i]
			t.asks = asks[t.ID]
			g.byID[t.ID] = *t
		}
	}
	return nil
}
