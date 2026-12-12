package core

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

// lockedBuffer collects the process log while other goroutines may write to it.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func shareModuleManifest(id string, share bool) string {
	extra := ""
	if share {
		extra = "  - scope: files:share\n"
	}
	return `id: ` + id + `
name: Synthetic Texting ` + id + `
version: "1.0.0"
author: Chariton Media
container:
  image: ghcr.io/example/` + id + `
  digest: sha256:5555555555555555555555555555555555555555555555555555555555555555
  port: 8080
permissions:
  - scope: files:read
` + extra
}

// TestCU305FileShareLink is CU3-05 (CORE-44): a file share link from a module with
// files:read and files:share serves the file's current version once within its time,
// answers 410 after that and after files.share_link_minutes, and its address never
// appears in the audit log, the process log, any core table, or any response but the
// one that made it. A walled file, a missing scope and a client-facing role get none.
func TestCU305FileShareLink(t *testing.T) {
	var offset atomic.Int64
	clock := func() time.Time { return time.Now().Add(time.Duration(offset.Load())) }
	var logs lockedBuffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(io.Discard) })

	x := newExt(t, func(c *Config) { c.Now = clock })
	d := x.docs
	ctx := context.Background()
	x.trustKey("Sample module key", x.priv.Public().(ed25519.PublicKey))
	mods := map[string]*client{}
	for id, share := range map[string]bool{"texting": true, "reader": false} {
		x.rt.Handle(id, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
		if _, problem := x.tabForm(x.admin, "install", nil, x.build(onlyManifest(shareModuleManifest(id, share)))); problem != "" {
			t.Fatalf("install %s: %s", id, problem)
		}
		x.approveOnTab(id)
		c := newClient(t, d.srv.URL)
		c.bearer = x.rt.Last(id).Secrets["togavsu_api_token"]
		mods[id] = c
	}
	texting, reader := mods["texting"], mods["reader"]

	matter, _ := d.matter("Sample v. Placeholder", "avery.sample@client.example", nil)
	walled, _ := d.matter("Sealed Placeholder", "", nil)
	if err := x.app.Practice.SetWall(ctx, x.adminP(), domain.ID(walled), []domain.ID{domain.ID(x.attyID)}); err != nil {
		t.Fatal(err)
	}
	first := []byte("SYNTHETIC PHOTO V1\n")
	file := d.upload(d.atty, matter, "receipt.txt", "text/plain", first, nil)
	fileID := str(t, file, "id")
	sealed := d.upload(d.atty, walled, "sealed.txt", "text/plain", []byte("SEALED\n"), nil)
	sealedID := str(t, sealed, "id")

	var tokens []string
	var made []string // bodies of the responses that made a link
	link := func(c *client) (string, string) {
		t.Helper()
		r := c.must(http.StatusOK, "GET", "/api/v1/files/"+fileID+"/share-link", nil)
		made = append(made, r.body)
		raw := str(t, r.json, "url")
		u, err := url.Parse(raw)
		if err != nil || u.Scheme != "https" || u.Host != "firm.example" || !strings.HasPrefix(u.Path, "/share/f/") {
			t.Fatalf("share link address: %q", raw)
		}
		token := strings.TrimPrefix(u.Path, "/share/f/")
		if len(token) < 43 {
			t.Fatalf("share link secret is too short: %d characters", len(token))
		}
		if _, err := time.Parse(time.RFC3339, str(t, r.json, "expires_at")); err != nil {
			t.Fatalf("expires_at: %v", err)
		}
		tokens = append(tokens, token)
		return token, u.Path
	}
	get := func(path string) (int, string, string) {
		t.Helper()
		res, err := http.Get(d.srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return res.StatusCode, res.Header.Get("Content-Type"), string(b)
	}

	// A module with files:read and files:share gets a link; a new version added after the
	// link was made is what the link serves.
	_, modPath := link(texting)
	second := []byte("SYNTHETIC PHOTO V2\n")
	up := d.atty.must(http.StatusCreated, "POST", "/api/v1/file-uploads", map[string]any{"file_name": "receipt.txt", "matter_id": matter, "size_bytes": len(second), "media_type": "text/plain"})
	d.atty.raw("PUT", "/api/v1/file-uploads/"+str(t, up.json, "id"), second, "Content-Type", "application/octet-stream", "Content-Range", fmt.Sprintf("bytes 0-%d/%d", len(second)-1, len(second)))
	d.atty.must(http.StatusOK, "POST", "/api/v1/file-uploads/"+str(t, up.json, "id")+"/complete", map[string]any{})
	d.atty.must(http.StatusCreated, "POST", "/api/v1/files/"+fileID+"/versions", map[string]any{"upload_id": str(t, up.json, "id")})
	code, ctype, body := get(modPath)
	if code != http.StatusOK || body != string(second) || !strings.HasPrefix(ctype, "text/plain") {
		t.Fatalf("first use: %d %q %q", code, ctype, body)
	}
	if code, _, _ := get(modPath); code != http.StatusGone {
		t.Fatalf("second use: %d, want 410", code)
	}

	// A staff session gets one too. Past files.share_link_minutes it answers 410.
	d.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/files.share_link_minutes", map[string]any{"value": 5})
	_, staffPath := link(d.staff)
	offset.Store(int64(6 * time.Minute))
	if code, _, _ := get(staffPath); code != http.StatusGone {
		t.Fatalf("after the setting's minutes: %d, want 410", code)
	}
	offset.Store(0)
	// An address Togavsu never made is not found.
	if code, _, _ := get("/share/f/" + strings.Repeat("A", 43)); code != http.StatusNotFound {
		t.Fatalf("unknown link: %d", code)
	}

	// Walls: the module's own service call and staff are outside the wall.
	for name, c := range map[string]*client{"module": texting, "staff": d.staff} {
		if r := c.do("GET", "/api/v1/files/"+sealedID+"/share-link", nil); r.code != http.StatusNotFound {
			t.Fatalf("%s outside the wall: %d %s", name, r.code, r.body)
		}
	}
	// The attorney on the wall can share the walled file.
	if r := d.atty.do("GET", "/api/v1/files/"+sealedID+"/share-link", nil); r.code != http.StatusOK {
		t.Fatalf("attorney on the wall: %d %s", r.code, r.body)
	} else {
		made = append(made, r.body)
		u, _ := url.Parse(str(t, r.json, "url"))
		tokens = append(tokens, strings.TrimPrefix(u.Path, "/share/f/"))
		// A link made before the file was trashed stops working.
		d.atty.must(http.StatusOK, "POST", "/api/v1/files/"+sealedID+"/trash", map[string]any{})
		if code, _, _ := get(u.Path); code != http.StatusGone {
			t.Fatalf("trashed file: %d, want 410", code)
		}
		if r := d.atty.do("GET", "/api/v1/files/"+sealedID+"/share-link", nil); r.code != http.StatusConflict {
			t.Fatalf("share a trashed file: %d %s", r.code, r.body)
		}
	}
	// No files:share: scope_denied. An accountant session: forbidden.
	if r := reader.do("GET", "/api/v1/files/"+fileID+"/share-link", nil); r.code != http.StatusForbidden || !strings.Contains(r.body, "scope_denied") {
		t.Fatalf("module without files:share: %d %s", r.code, r.body)
	}
	if r := d.acct.do("GET", "/api/v1/files/"+fileID+"/share-link", nil); r.code != http.StatusForbidden {
		t.Fatalf("accountant: %d %s", r.code, r.body)
	}

	// The address appears nowhere else: not in any core table, the audit log API, the
	// event feed, the file's own reads, or the process log.
	var reads []string
	for _, path := range []string{"/api/v1/audit-log", "/api/v1/events", "/api/v1/files/" + fileID, "/api/v1/files/" + fileID + "/versions"} {
		reads = append(reads, d.admin.must(http.StatusOK, "GET", path, nil).body)
	}
	if x.count(`SELECT COUNT(*) FROM core.core_file_share_links`) != 3 {
		t.Fatal("expected three share link rows")
	}
	if x.count(`SELECT COUNT(*) FROM core.audit_log WHERE field = 'share_link'`) != 3 {
		t.Fatal("each link's creation should be audited")
	}
	rows, err := x.app.Pool.QueryContext(ctx, `SELECT table_name FROM information_schema.tables WHERE table_schema = 'core' AND table_type = 'BASE TABLE'`)
	if err != nil {
		t.Fatal(err)
	}
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		tables = append(tables, name)
	}
	rows.Close()
	if len(tables) < 10 {
		t.Fatalf("core tables: %v", tables)
	}
	for _, token := range tokens {
		for _, table := range tables {
			var n int
			if err := x.app.Pool.QueryRowContext(ctx, `SELECT COUNT(*) FROM core."`+table+`" AS r WHERE strpos(r::text, $1) > 0`, token).Scan(&n); err != nil {
				t.Fatalf("scan %s: %v", table, err)
			}
			if n != 0 {
				t.Fatalf("a share link secret is stored in core.%s", table)
			}
		}
		for _, body := range reads {
			if strings.Contains(body, token) {
				t.Fatal("a share link secret came back in a later response")
			}
		}
		if strings.Contains(logs.String(), token) {
			t.Fatal("a share link secret is in the process log")
		}
		inMade := 0
		for _, body := range made {
			if strings.Contains(body, token) {
				inMade++
			}
		}
		if inMade != 1 {
			t.Fatalf("a share link secret is in %d creating responses, want exactly 1", inMade)
		}
	}
}

// TestCU305ShareLinkServesLikeADownload is CU3-05 (CORE-44) for how a share link hands
// out the file. An HTML or SVG file goes out as an attachment in a sandbox with nosniff,
// the same as the signed-in download, so script in it never runs as the firm's origin; a
// plain preview type opens inline. A HEAD request, which a texting provider often sends
// before it fetches a picture, gets the same headers and no body and leaves the link
// unused. A stored file that fails its SHA-256 check never arrives as a clean transfer.
func TestCU305ShareLinkServesLikeADownload(t *testing.T) {
	var dataDir string
	d := newDocs(t, func(c *Config) { dataDir = c.DataDir })
	matter, _ := d.matter("Sample v. Placeholder", "avery.sample@client.example", nil)

	link := func(fileID string) string {
		t.Helper()
		u, err := url.Parse(str(t, d.atty.must(http.StatusOK, "GET", "/api/v1/files/"+fileID+"/share-link", nil).json, "url"))
		if err != nil {
			t.Fatal(err)
		}
		return u.Path
	}
	type answer struct {
		code    int
		header  http.Header
		body    []byte
		readErr error
	}
	fetch := func(method, path string) answer {
		t.Helper()
		req, err := http.NewRequest(method, d.srv.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			return answer{readErr: err}
		}
		defer res.Body.Close()
		b, err := io.ReadAll(res.Body)
		return answer{code: res.StatusCode, header: res.Header, body: b, readErr: err}
	}
	const sandbox = "sandbox; default-src 'none'"
	headersOK := func(t *testing.T, what string, a answer, media string, size int, inline bool) {
		t.Helper()
		h := a.header
		if h.Get("X-Content-Type-Options") != "nosniff" || h.Get("Cache-Control") != "no-store" {
			t.Errorf("%s: nosniff %q cache %q", what, h.Get("X-Content-Type-Options"), h.Get("Cache-Control"))
		}
		if !strings.HasPrefix(h.Get("Content-Type"), media) || h.Get("Content-Length") != fmt.Sprint(size) {
			t.Errorf("%s: type %q length %q", what, h.Get("Content-Type"), h.Get("Content-Length"))
		}
		disp, csp := h.Get("Content-Disposition"), h.Get("Content-Security-Policy")
		if inline && (!strings.HasPrefix(disp, "inline") || csp != "") {
			t.Errorf("%s: a plain preview type should open inline with no sandbox: %q %q", what, disp, csp)
		}
		if !inline && (!strings.HasPrefix(disp, "attachment") || csp != sandbox) {
			t.Errorf("%s: should be a sandboxed attachment: %q %q", what, disp, csp)
		}
	}

	for _, c := range []struct {
		name, media string
		body        []byte
		inline      bool
	}{
		{"notice.html", "text/html", []byte("<html><body><script>document.title='x'</script>Synthetic notice</body></html>\n"), false},
		{"seal.svg", "image/svg+xml", []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>document.title='x'</script></svg>` + "\n"), false},
		{"receipt.txt", "text/plain", []byte("SYNTHETIC RECEIPT FOR AVERY SAMPLE\n"), true},
	} {
		t.Run(c.name, func(t *testing.T) {
			fileID := str(t, d.upload(d.atty, matter, c.name, c.media, c.body, nil), "id")
			path := link(fileID)
			for i := range 2 {
				head := fetch(http.MethodHead, path)
				if head.code != http.StatusOK || len(head.body) != 0 {
					t.Fatalf("HEAD %d: %d with %d body bytes", i+1, head.code, len(head.body))
				}
				headersOK(t, "HEAD", head, c.media, len(c.body), c.inline)
			}
			got := fetch(http.MethodGet, path)
			if got.code != http.StatusOK || got.readErr != nil || !bytes.Equal(got.body, c.body) {
				t.Fatalf("GET after HEAD: %d %v %q", got.code, got.readErr, got.body)
			}
			headersOK(t, "GET", got, c.media, len(c.body), c.inline)
			for _, m := range []string{http.MethodHead, http.MethodGet} {
				if a := fetch(m, path); a.code != http.StatusGone {
					t.Fatalf("%s after use: %d, want 410", m, a.code)
				}
			}
		})
	}
	if a := fetch(http.MethodHead, "/share/f/"+strings.Repeat("A", 43)); a.code != http.StatusNotFound {
		t.Fatalf("HEAD on an unknown link: %d", a.code)
	}

	// A changed byte in the stored object: the transfer breaks, it never ends clean.
	// Objects are sealed at rest, so the new object is the file that appears on disk.
	objects := func() map[string]int64 {
		out := map[string]int64{}
		if err := filepath.WalkDir(dataDir, func(p string, e fs.DirEntry, err error) error {
			if err != nil || e.IsDir() {
				return err
			}
			info, err := e.Info()
			if err == nil {
				out[p] = info.Size()
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return out
	}
	before := objects()
	body := []byte("SYNTHETIC INTEGRITY CHECK FOR SAMPLE V. PLACEHOLDER " + strings.Repeat("Z", 40) + "\n")
	fileID := str(t, d.upload(d.atty, matter, "integrity.txt", "text/plain", body, nil), "id")
	changed := 0
	for p, size := range objects() {
		if _, old := before[p]; old || size < int64(len(body)) {
			continue
		}
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		b[len(b)-1] ^= 0x01
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
		changed++
	}
	if changed == 0 {
		t.Fatal("no stored object to change")
	}
	a := fetch(http.MethodGet, link(fileID))
	if a.code == http.StatusOK && a.readErr == nil {
		t.Fatalf("a file that failed its SHA-256 check came through clean: %q", a.body)
	}
}

// TestCU305ShareLinkOpensAfterItsTransaction: the link's transaction has committed
// before the stored object is opened, so a slow storage backend holds no database
// connection and no lock on the link. Another connection sees the link used and can
// lock its row at once. The download is logged only once the object has opened.
func TestCU305ShareLinkOpensAfterItsTransaction(t *testing.T) {
	d := newDocs(t)
	matter, _ := d.matter("Sample v. Placeholder", "avery.sample@client.example", nil)
	body := []byte("SYNTHETIC SHARE LINK BODY FOR SAMPLE V. PLACEHOLDER\n")
	fileID := str(t, d.upload(d.atty, matter, "after-commit.txt", "text/plain", body, nil), "id")
	u, err := url.Parse(str(t, d.atty.must(http.StatusOK, "GET", "/api/v1/files/"+fileID+"/share-link", nil).json, "url"))
	if err != nil {
		t.Fatal(err)
	}
	token := strings.TrimPrefix(u.Path, shareLinkPath)
	hash := sha256.Sum256([]byte(token))

	var ran atomic.Bool
	var hookErr atomic.Value
	t.Cleanup(func() { beforeShareOpen = nil })
	beforeShareOpen = func(ctx context.Context, got string) {
		if got != token {
			return
		}
		ran.Store(true)
		fail := func(err error) { hookErr.Store(err) }
		if audit.Tx(ctx, d.app.Pool) != nil {
			fail(fmt.Errorf("the object is opened inside a transaction"))
			return
		}
		tx, err := d.app.Pool.BeginTx(ctx, nil)
		if err != nil {
			fail(err)
			return
		}
		defer func() { _ = tx.Rollback() }()
		var usedAt int64
		if err := tx.QueryRowContext(ctx, `SELECT used_at FROM core_file_share_links WHERE token_hash = $1 FOR UPDATE NOWAIT`, hash[:]).Scan(&usedAt); err != nil {
			fail(fmt.Errorf("the link's row is still locked or unreadable: %w", err))
			return
		}
		if usedAt == 0 {
			fail(fmt.Errorf("the link's use was not committed before the object was opened"))
			return
		}
		var logged bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM audit_log WHERE entity_id = $1 AND field = 'download' AND new_value LIKE '%by share link')`, fileID).Scan(&logged); err != nil {
			fail(err)
			return
		}
		if logged {
			fail(fmt.Errorf("the download was logged before the object was opened"))
		}
	}
	res, err := http.Get(d.srv.URL + u.Path)
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(res.Body)
	res.Body.Close()
	if err != nil || res.StatusCode != http.StatusOK || !bytes.Equal(got, body) {
		t.Fatalf("share link: %d %v %q", res.StatusCode, err, got)
	}
	if !ran.Load() {
		t.Fatal("the hook before the object is opened did not run")
	}
	if err, _ := hookErr.Load().(error); err != nil {
		t.Fatal(err)
	}
	if n := shareDownloads(t, d, fileID); n != 1 {
		t.Fatalf("an opened share link logged %d downloads, want 1", n)
	}
}

// shareDownloads counts a file's share link downloads in the audit log and on its
// case timeline, and fails when the two disagree.
func shareDownloads(t *testing.T, d *docs, fileID string) int {
	t.Helper()
	ctx := context.Background()
	var logged, events int
	if err := d.app.Pool.QueryRowContext(ctx, `SELECT count(*) FROM audit_log WHERE entity_id = $1 AND field = 'download' AND new_value LIKE '%by share link'`, fileID).Scan(&logged); err != nil {
		t.Fatal(err)
	}
	if err := d.app.Pool.QueryRowContext(ctx, `SELECT count(*) FROM events WHERE record_id = $1 AND action = 'file.downloaded'`, fileID).Scan(&events); err != nil {
		t.Fatal(err)
	}
	if logged != events {
		t.Fatalf("share downloads: %d in the audit log, %d on the timeline", logged, events)
	}
	return logged
}

// TestCU305ShareLinkMissingObjectLogsNoDownload: a link whose stored object is gone
// stays used and raises a storage alert, but logs no download in the audit log or on
// the case timeline, since the recipient got no file.
func TestCU305ShareLinkMissingObjectLogsNoDownload(t *testing.T) {
	var dataDir string
	d := newDocs(t, func(c *Config) { dataDir = c.DataDir })
	matter, _ := d.matter("Sample v. Placeholder", "avery.sample@client.example", nil)
	objects := func() map[string]bool {
		out := map[string]bool{}
		if err := filepath.WalkDir(dataDir, func(p string, e fs.DirEntry, err error) error {
			if err == nil && !e.IsDir() {
				out[p] = true
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return out
	}
	before := objects()
	body := []byte("SYNTHETIC MISSING OBJECT FOR SAMPLE V. PLACEHOLDER\n")
	fileID := str(t, d.upload(d.atty, matter, "missing.txt", "text/plain", body, nil), "id")
	u, err := url.Parse(str(t, d.atty.must(http.StatusOK, "GET", "/api/v1/files/"+fileID+"/share-link", nil).json, "url"))
	if err != nil {
		t.Fatal(err)
	}
	removed := false
	for p := range objects() {
		if before[p] {
			continue
		}
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
		removed = true
	}
	if !removed {
		t.Fatal("no stored object to remove")
	}
	ctx := context.Background()
	alerts := func() int {
		t.Helper()
		var n int
		if err := d.app.Pool.QueryRowContext(ctx, `SELECT count(*) FROM storage_alerts WHERE file_id = $1`, fileID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	res, err := http.Get(d.srv.URL + u.Path)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode == http.StatusOK && bytes.Equal(got, body) {
		t.Fatal("a share link served a file whose stored object is gone")
	}
	if n := shareDownloads(t, d, fileID); n > 0 {
		t.Fatalf("a share link on a missing object logged %d downloads", n)
	}
	if n := alerts(); n == 0 {
		t.Fatal("a share link on a missing object raised no storage alert")
	}
	hash := sha256.Sum256([]byte(strings.TrimPrefix(u.Path, shareLinkPath)))
	var usedAt int64
	if err := d.app.Pool.QueryRowContext(ctx, `SELECT used_at FROM core_file_share_links WHERE token_hash = $1`, hash[:]).Scan(&usedAt); err != nil || usedAt == 0 {
		t.Fatalf("the link on a missing object was not used: %d, %v", usedAt, err)
	}
	if again, err := http.Get(d.srv.URL + u.Path); err != nil || again.StatusCode != http.StatusGone {
		t.Fatalf("the link on a missing object worked a second time: %v", err)
	} else {
		again.Body.Close()
	}
}
