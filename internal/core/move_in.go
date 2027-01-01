package core

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/CharitonMedia/togavsu/internal/doctender"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/movein"
	"github.com/CharitonMedia/togavsu/internal/storage"
)

// Moving a firm in from its old program. An administrator hands over whatever that
// program exports, and their Pasu bot walks them through it: what was found, the few
// things it can't tell, a practice copy whose totals sit beside the old program's, one
// yes for people, cases, documents and dates and another for money, and a read-back of
// every record. internal/movein reads the files and does the arithmetic. The AI, when one
// is connected, is only asked which of a question's answers looks right, from the kinds
// of things in a list and never from what is in it (move_in_hint.go).

// moveIn is the one move a firm has going.
type moveIn struct {
	app      *App
	dir      string
	dsn      string // the real database, whose name the practice copy's is made from
	key      []byte
	files    *storage.Sealed
	mu       sync.Mutex
	st       *moveState
	read     *moveRead
	thinking bool // the AI is looking at the questions
	job      *moveJob
	stop     context.CancelFunc
	working  sync.WaitGroup
	shut     bool
	practice func(context.Context) (*App, func(), error)
}

// moveState is everything the page needs to pick up where it was left. It names files and
// clients, so it is stored sealed beside the files it is about.
type moveState struct {
	Seq   int64          `json:"seq"`
	From  string         `json:"from,omitempty"` // the program, as the firm named it
	Files []*moveFile    `json:"files,omitempty"`
	Ready bool           `json:"ready,omitempty"` // that is everything
	Said  movein.Answers `json:"said,omitempty"`
	Hints movein.Answers `json:"hints,omitempty"`
	Asked []string       `json:"asked,omitempty"` // the questions the AI was asked about
	Bank  moveBank       `json:"bank"`

	Practice *moveResult `json:"practice,omitempty"`
	People   *moveResult `json:"people,omitempty"`
	Money    *moveResult `json:"money,omitempty"`
	// Run names the load. The same name is in the database it loaded into, so a restore
	// that took the load away is seen.
	Run    string `json:"run,omitempty"`
	Backup string `json:"backup,omitempty"` // the one made just before it
	Job    string `json:"job,omitempty"`    // what was going on when this was saved
	By     string `json:"by,omitempty"`     // the administrator who started it
	Failed string `json:"failed,omitempty"`
	Tender string `json:"tender,omitempty"` // Doc Tender's switch, to put back after a load
}

type moveFile struct {
	ID    string `json:"id"`
	Name  string `json:"name"` // with its folders
	Size  int64  `json:"size"`
	Got   int64  `json:"got"`
	Parts int    `json:"parts"`
}

func (f *moveFile) whole() bool { return f.Got == f.Size }

// moveBank is the account the trust money sits in, which no export is sure to name.
type moveBank struct {
	Account  string `json:"account,omitempty"` // one Togavsu has already
	Bank     string `json:"bank,omitempty"`
	Name     string `json:"name,omitempty"`
	LastFour string `json:"last_four,omitempty"`
	AsOf     string `json:"as_of,omitempty"`
}

// moveResult is a load as it was read back.
type moveResult struct {
	At    time.Time  `json:"at"`
	Lines []moveLine `json:"lines"`
	Wrong []string   `json:"wrong,omitempty"` // records that read back differently
	// Left is what didn't fit, kept with the result so it outlasts the export.
	Left []movein.Problem `json:"left,omitempty"`
	// Of is a fingerprint of the files and answers it was made from.
	Of string `json:"of"`
}

// Same reports whether every figure read back as the old program has it.
func (r *moveResult) same() bool {
	return len(r.Wrong) == none && !slices.ContainsFunc(r.Lines, func(l moveLine) bool { return l.Old != l.New })
}

type moveLine struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Old   int64  `json:"old"`
	New   int64  `json:"new"`
	Money bool   `json:"money,omitempty"`
}

// moveJob is the work going on now.
type moveJob struct {
	Kind  string `json:"kind"` // practice, people, money or out
	Step  string `json:"step"`
	Done  int    `json:"done"`
	Total int    `json:"total"`
}

// moveRead is the last reading of the files, kept while neither they nor the answers change.
type moveRead struct {
	filesOf string
	tables  []*movein.Table
	docs    []movein.Doc
	open    map[string]func() (io.ReadCloser, error)
	bad     []string
	foundOf string
	found   *movein.Found
}

const (
	moveDir       = "move-in"
	movePractice  = "practice"
	movePeople    = "people"
	moveMoney     = "money"
	moveOut       = "out"
	moveDBSuffix  = "_movein"
	moveStateKeys = "state-a state-b"
)

func newMoveIn(app *App, cfg Config, dataDir string, key []byte) (*moveIn, error) {
	dir, err := filepath.Abs(filepath.Join(dataDir, moveDir))
	if err != nil {
		return nil, err
	}
	disk, err := storage.NewDisk(dir)
	if err != nil {
		return nil, err
	}
	sealed, err := storage.NewSealed(disk, key)
	if err != nil {
		return nil, err
	}
	m := &moveIn{app: app, dir: dir, dsn: cfg.DatabaseURL, key: key, files: sealed}
	m.practice = func(ctx context.Context) (*App, func(), error) { return m.openPractice(ctx, cfg) }
	return m, nil
}

func (m *moveIn) close() {
	m.mu.Lock()
	m.shut = true
	if m.stop != nil {
		m.stop()
	}
	m.mu.Unlock()
	m.working.Wait()
}

// state loads the record, newest of its two copies. Each save writes over the older one,
// so a save that is cut off leaves the one before it. Callers hold mu.
func (m *moveIn) state(ctx context.Context) (*moveState, error) {
	if m.st != nil {
		return m.st, nil
	}
	best := &moveState{}
	for _, key := range strings.Fields(moveStateKeys) {
		raw, err := m.get(ctx, key)
		if errors.Is(err, storage.ErrNotFound) {
			continue
		}
		st := &moveState{}
		if err == nil {
			err = json.Unmarshal(raw, st)
		}
		if err != nil {
			log.Printf("core: move in: a saved copy of the move can't be read: %v", err)
			continue
		}
		if st.Seq > best.Seq {
			best = st
		}
	}
	// A backup from before the load was restored, here or on the Backups page: what it
	// loaded is gone, so the move is back to where it was before.
	if best.Run != "" {
		in, err := m.app.Settings.MoveIn(ctx)
		if err != nil {
			return nil, err
		}
		if in != best.Run {
			best.People, best.Money, best.Run, best.Backup, best.Job, best.Failed, best.Tender = nil, nil, "", "", "", "", ""
		}
	}
	m.st = best
	return best, nil
}

func (m *moveIn) save(ctx context.Context) error {
	m.st.Seq++
	raw, err := json.Marshal(m.st)
	if err != nil {
		return err
	}
	key := strings.Fields(moveStateKeys)[m.st.Seq%2]
	if err := m.files.Delete(ctx, key); err != nil && !errors.Is(err, storage.ErrNotFound) {
		return err
	}
	return m.files.Put(ctx, key, bytes.NewReader(raw), int64(len(raw)))
}

func (m *moveIn) get(ctx context.Context, key string) ([]byte, error) {
	r, err := m.files.Get(ctx, key, 0, -1)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	return io.ReadAll(r)
}

func movePart(id string, n int) string { return fmt.Sprintf("f-%s-%06d", id, n) }

// add starts a file, or finds the same one again so a stopped upload goes on.
func (m *moveIn) add(ctx context.Context, name string, size int64) (*moveFile, error) {
	name = strings.TrimPrefix(path.Clean("/"+strings.ReplaceAll(name, `\`, "/")), "/")
	if name == "" || size < int64(none) || len(name) > domain.MoveNameMax {
		return nil, domain.Invalid("name", "That file has no name Togavsu can use.")
	}
	if movein.Junk(name) {
		return nil, nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	st, err := m.state(ctx)
	if err != nil {
		return nil, err
	}
	if err := m.idle(st); err != nil {
		return nil, err
	}
	for _, f := range st.Files {
		if f.Name == name {
			if f.Size == size && !f.whole() {
				return f, nil
			}
			m.drop(ctx, f) // a newer copy of the same file
			st.Files = slices.DeleteFunc(st.Files, func(o *moveFile) bool { return o == f })
			break
		}
	}
	if len(st.Files) >= domain.MoveFilesMax {
		return nil, domain.Conflict("That's more files than one move can hold. Put the documents in a ZIP file instead.")
	}
	id, err := domain.NewID()
	if err != nil {
		return nil, err
	}
	f := &moveFile{ID: strings.ReplaceAll(string(id), "-", ""), Name: name, Size: size}
	st.Files = append(st.Files, f)
	st.Ready, st.Practice = false, nil
	return f, m.save(ctx)
}

// idle refuses a change to what is being loaded, or has been.
func (m *moveIn) idle(st *moveState) error {
	if m.job != nil || st.Job != "" && st.Failed == "" {
		return domain.Conflict("Togavsu is still working on the last step. Wait for it to finish.")
	}
	if st.Run != "" {
		return domain.Conflict("These records are already in. Take them out first to start again.")
	}
	return nil
}

func (m *moveIn) drop(ctx context.Context, f *moveFile) {
	for n := range f.Parts {
		if err := m.files.Delete(ctx, movePart(f.ID, n)); err != nil && !errors.Is(err, storage.ErrNotFound) {
			log.Printf("core: move in: delete a part: %v", err)
		}
	}
}

// part takes the next piece of a file.
func (m *moveIn) part(ctx context.Context, id string, at int64, body []byte) (*moveFile, error) {
	m.mu.Lock()
	st, err := m.state(ctx)
	if err != nil {
		m.mu.Unlock()
		return nil, err
	}
	i := slices.IndexFunc(st.Files, func(f *moveFile) bool { return f.ID == id })
	if i < none {
		m.mu.Unlock()
		return nil, domain.NotFound("file")
	}
	f := st.Files[i]
	n, got := f.Parts, f.Got
	m.mu.Unlock()
	if at != got { // the answer to an earlier piece was lost: say where to go on from
		return f, nil
	}
	if got+int64(len(body)) > f.Size {
		return nil, domain.Invalid("size", "That file changed while it was being sent. Add it again.")
	}
	if len(body) > none {
		key := movePart(id, n)
		if err := m.files.Put(ctx, key, bytes.NewReader(body), int64(len(body))); errors.Is(err, storage.ErrExists) {
			if err = m.files.Delete(ctx, key); err == nil {
				err = m.files.Put(ctx, key, bytes.NewReader(body), int64(len(body)))
			}
			if err != nil {
				return nil, err
			}
		} else if err != nil {
			return nil, err
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if f.Got == got && len(body) > none {
		f.Got += int64(len(body))
		f.Parts++
	}
	if !f.whole() && f.Parts%16 != none {
		return f, nil // a file of many pieces isn't recorded at every one
	}
	return f, m.save(ctx)
}

// moveReader reads a staged file as one piece, which is what a ZIP needs.
type moveReader struct {
	m     *moveIn
	f     *moveFile
	sizes []int64
}

func (m *moveIn) reader(ctx context.Context, f *moveFile) (*moveReader, error) {
	r := &moveReader{m: m, f: f}
	for n := range f.Parts {
		info, err := m.files.Stat(ctx, movePart(f.ID, n))
		if err != nil {
			return nil, err
		}
		r.sizes = append(r.sizes, info.Size)
	}
	return r, nil
}

func (r *moveReader) ReadAt(p []byte, off int64) (int, error) {
	done := none
	for n, size := range r.sizes {
		if off >= size {
			off -= size
			continue
		}
		want := min(int64(len(p)-done), size-off)
		src, err := r.m.files.Get(context.Background(), movePart(r.f.ID, n), off, want)
		if err != nil {
			return done, err
		}
		got, err := io.ReadFull(src, p[done:done+int(want)])
		_ = src.Close()
		done += got
		if err != nil {
			return done, err
		}
		if off = int64(none); done == len(p) {
			return done, nil
		}
	}
	return done, io.EOF
}

func (r *moveReader) open() (io.ReadCloser, error) {
	return io.NopCloser(io.NewSectionReader(r, 0, r.f.Size)), nil
}

func moveWorkbook(data []byte) ([]movein.Sheet, error) {
	sheets, err := doctender.ReadSpreadsheet(data)
	out := make([]movein.Sheet, 0, len(sheets))
	for _, s := range sheets {
		out = append(out, movein.Sheet{Name: s.Name, Rows: s.Rows})
	}
	return out, err
}

func moveSum(v ...any) string {
	raw, _ := json.Marshal(v)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:16])
}

// reading is what the files hold, by the answers so far. Callers hold mu.
func (m *moveIn) reading(ctx context.Context, st *moveState) (*moveRead, error) {
	filesOf := moveSum(st.Files)
	if m.read == nil || m.read.filesOf != filesOf {
		r, err := m.readFiles(ctx, st)
		if err != nil {
			return nil, err
		}
		r.filesOf = filesOf
		m.read = r
	}
	today := m.app.firmTime(ctx, m.app.now())
	foundOf := moveSum(filesOf, st.Said, st.Hints, today.Format(time.DateOnly))
	if m.read.foundOf != foundOf {
		e := movein.Export{Tables: m.read.tables, Docs: m.read.docs, Today: time.Date(today.Year(), today.Month(), today.Day(), 0, 0, 0, 0, time.UTC)}
		users, err := ListUsers(ctx, m.app)
		if err != nil {
			return nil, err
		}
		for _, u := range users {
			e.Staff = append(e.Staff, u.Name)
		}
		areas, err := m.app.Practice.ListAreas(ctx, domain.Principal{UserID: domain.SystemUserID, Roles: []domain.Role{domain.RoleAdmin}, Source: domain.SourceSystem})
		if err != nil {
			return nil, err
		}
		for _, a := range areas {
			e.Areas = append(e.Areas, a.Name)
		}
		m.read.found, m.read.foundOf = movein.Read(e, st.Said, st.Hints), foundOf
	}
	return m.read, nil
}

// readFiles opens every file: lists are read, ZIPs are looked into, the rest are documents.
func (m *moveIn) readFiles(ctx context.Context, st *moveState) (*moveRead, error) {
	out := &moveRead{open: map[string]func() (io.ReadCloser, error){}}
	type entry struct {
		name string
		size int64
		open func() (io.ReadCloser, error)
	}
	var all []entry
	var look func(e entry, at io.ReaderAt, deep int) error
	look = func(e entry, at io.ReaderAt, deep int) error {
		if !strings.EqualFold(path.Ext(e.name), ".zip") || deep > 1 {
			all = append(all, e)
			return nil
		}
		base := strings.TrimSuffix(path.Base(e.name), path.Ext(e.name))
		return movein.Unzip(at, e.size, func(name string, size int64, open func() (io.ReadCloser, error)) error {
			// A document loose in a ZIP is in the folder the ZIP is named for.
			if !strings.Contains(name, "/") && !movein.IsList(name) {
				name = base + "/" + name
			}
			in := entry{name, size, open}
			if !strings.EqualFold(path.Ext(name), ".zip") || size > domain.MoveUnzipBytes {
				return look(in, nil, 2)
			}
			src, err := open()
			if err != nil {
				return err
			}
			defer src.Close()
			raw, err := io.ReadAll(io.LimitReader(src, domain.MoveUnzipBytes))
			if err != nil {
				return err
			}
			return look(in, bytes.NewReader(raw), deep+1)
		})
	}
	for _, f := range st.Files {
		if !f.whole() {
			continue
		}
		r, err := m.reader(ctx, f)
		if err != nil {
			return nil, err
		}
		if err := look(entry{f.Name, f.Size, r.open}, r, 0); err != nil {
			if !errors.Is(err, movein.ErrUnreadable) {
				log.Printf("core: move in: read a file: %v", err)
			}
			out.bad = append(out.bad, f.Name)
		}
	}
	// A spreadsheet that sits among documents is a document.
	beside := map[string]bool{}
	for _, e := range all {
		if !movein.IsList(e.name) {
			beside[path.Dir(e.name)] = true
		}
	}
	seen := map[string]bool{}
	for _, e := range all {
		if movein.IsList(e.name) && (path.Dir(e.name) == "." || !beside[path.Dir(e.name)]) && e.size <= domain.MoveListBytes {
			raw, err := readAll(e.open)
			var tables []*movein.Table
			if err == nil {
				tables, err = movein.ReadList(path.Base(e.name), raw, moveWorkbook)
			}
			if err != nil {
				out.bad = append(out.bad, e.name)
				continue
			}
			for _, t := range tables {
				for n := 2; seen[t.ID]; n++ {
					t.ID = fmt.Sprintf("%s (%d)", strings.TrimSuffix(t.ID, fmt.Sprintf(" (%d)", n-1)), n)
				}
				seen[t.ID] = true
				out.tables = append(out.tables, t)
			}
			continue
		}
		if out.open[e.name] != nil {
			continue
		}
		out.docs = append(out.docs, movein.Doc{Path: e.name, Size: e.size})
		out.open[e.name] = e.open
	}
	return out, nil
}

func readAll(open func() (io.ReadCloser, error)) ([]byte, error) {
	r, err := open()
	if err != nil {
		return nil, err
	}
	defer r.Close()
	return io.ReadAll(r)
}

// of is the fingerprint a practice run is good for: the same files, the same answers.
func (st *moveState) of() string { return moveSum(st.Files, st.Said, st.Bank) }

// clear deletes the staged files and the record of the move. Callers hold mu.
func (m *moveIn) clear(ctx context.Context) error {
	if err := os.RemoveAll(m.dir); err != nil {
		return err
	}
	// The count goes on, so a copy of the old record can never read as newer.
	m.st, m.read = &moveState{Seq: m.st.Seq}, nil
	return m.save(ctx)
}
