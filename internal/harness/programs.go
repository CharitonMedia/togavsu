package harness

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"runtime"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// release is one pinned build. Move the version, addresses and digests together.
type release struct {
	version string
	file    string // the program's path inside the archive
	builds  map[string]build
}

type build struct {
	url    string
	digest string // "sha512-<base64>" as npm writes it, or "sha256:<hex>"
}

const (
	programClaude   = "claude"
	programGemini   = "antigravity"
	programOpenCode = "opencode"
)

var releases = map[string]release{
	programClaude: {version: "2.1.358", file: "package/claude", builds: map[string]build{
		"amd64": {"https://registry.npmjs.org/@anthropic-ai/claude-code-linux-x64/-/claude-code-linux-x64-2.1.358.tgz", "sha512-hJzq7K+oWwLZAe6VlpCAvk2WE3ZQKybzSveBE3a+9VD5ICQHkoc+J5wu1aiabJuTafMImHES9i9CQYI6LfF1KA=="},
		"arm64": {"https://registry.npmjs.org/@anthropic-ai/claude-code-linux-arm64/-/claude-code-linux-arm64-2.1.358.tgz", "sha512-Ygp6cwBQruDgABJMGuNqU9vzBke06TY2XnS6TWr+7LgQfiKSBwqrrTFmKCICdVQRZIw1+Z8OToxAMqvUq+caEg=="},
	}},
	programGemini: {version: "1.5.31", file: "antigravity", builds: map[string]build{
		"amd64": {"https://github.com/google-antigravity/antigravity-cli/releases/download/1.5.31/agy_cli_linux_x64.tar.gz", "sha256:5aa8b7ef5fe9c5d008bfceeb9db6ad9519f5a4be4b32d15711e5991e9138d076"},
		"arm64": {"https://github.com/google-antigravity/antigravity-cli/releases/download/1.5.31/agy_cli_linux_arm64.tar.gz", "sha256:821aa8ed33fc494b53f178b1a77b6fb9e9bbb4fd3f9e41ea32fb6ded19be4d08"},
	}},
	programOpenCode: {version: "2.6.7", file: "package/bin/opencode", builds: map[string]build{
		"amd64": {"https://registry.npmjs.org/@opencode/cli-linux-x64/-/cli-linux-x64-2.6.7.tgz", "sha512-4pfpm0qmYurFPWJe30ev/hw6BTub0mgdLkBgqukTsQxwOh/DIF0erJsB0mSbT6VSMJS8i/ZyHlMOQVAvSfbvRA=="},
		"arm64": {"https://registry.npmjs.org/@opencode/cli-linux-arm64/-/cli-linux-arm64-2.6.7.tgz", "sha512-AorHS/AjYMOe28JI/EWBVpNLf7eQSMpU8sGf8rK8SENixtiKGtYxPRGdwPvNUVtyf+5tuVgiwmmOiZdiS4K1Ug=="},
	}},
}

const (
	maxProgramBytes = 1 << 30
	downloadWait    = domain.HarnessDownload
)

// ErrDownload means a program could not be fetched or did not match its checksum.
var ErrDownload = errors.New("the sign-in program could not be downloaded; check this server's internet connection")

// install is one download that every waiting request shares.
type install struct {
	done chan struct{}
	path string
	err  error
}

// program returns a pinned program, downloading it the first time. A caller that gives up
// does not stop the download.
func (m *Manager) program(ctx context.Context, name string) (string, error) {
	if local := m.Programs[name]; local != "" {
		return local, nil
	}
	rel, ok := releases[name]
	if !ok {
		return "", ErrDownload
	}
	target := filepath.Join(m.Dir, "programs", name+"-"+rel.version, name)
	if _, err := os.Stat(target); err == nil {
		return target, nil
	}
	m.mu.Lock()
	job := m.installs[name]
	if job == nil {
		job = &install{done: make(chan struct{})}
		if m.installs == nil {
			m.installs = map[string]*install{}
		}
		m.installs[name] = job
		go func() {
			ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), downloadWait)
			defer cancel()
			job.path, job.err = target, m.fetch(ctx, rel, target)
			if job.err != nil {
				m.logger().Error("download sign-in program", "program", name, "error", job.err)
				job.err = ErrDownload
			}
			m.mu.Lock()
			delete(m.installs, name)
			m.mu.Unlock()
			close(job.done)
		}()
	}
	m.mu.Unlock()
	select {
	case <-job.done:
		return job.path, job.err
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

func digester(want string) (hash.Hash, []byte, error) {
	if len(want) > 7 && want[:7] == "sha512-" {
		sum, err := base64.StdEncoding.DecodeString(want[7:])
		return sha512.New(), sum, err
	}
	if len(want) > 7 && want[:7] == "sha256:" {
		sum, err := hex.DecodeString(want[7:])
		return sha256.New(), sum, err
	}
	return nil, nil, errors.New("unknown digest")
}

// fetch downloads an archive, checks the whole of it, and only then puts the program in place.
func (m *Manager) fetch(ctx context.Context, rel release, target string) error {
	b, ok := rel.builds[runtime.GOARCH]
	if !ok || runtime.GOOS != "linux" {
		return fmt.Errorf("no build for %s/%s", runtime.GOOS, runtime.GOARCH)
	}
	h, want, err := digester(b.digest)
	if err != nil {
		return err
	}
	base, err := m.folder("programs")
	if err != nil {
		return err
	}
	work, err := os.MkdirTemp(base, "download-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, b.url, nil)
	if err != nil {
		return err
	}
	client := m.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download: %s", resp.Status)
	}
	archive, err := os.Create(filepath.Join(work, "archive"))
	if err != nil {
		return err
	}
	defer archive.Close()
	if _, err := io.Copy(io.MultiWriter(archive, h), io.LimitReader(resp.Body, maxProgramBytes)); err != nil {
		return err
	}
	if string(h.Sum(nil)) != string(want) {
		return errors.New("the download does not match its checksum")
	}
	if _, err := archive.Seek(0, io.SeekStart); err != nil {
		return err
	}
	out := filepath.Join(work, "out")
	if err := os.Mkdir(out, 0o755); err != nil {
		return err
	}
	if err := extract(archive, rel.file, filepath.Join(out, filepath.Base(target))); err != nil {
		return err
	}
	place := filepath.Dir(target)
	if err := os.RemoveAll(place); err != nil {
		return err
	}
	return os.Rename(out, place)
}

// extract writes the one named file and ignores the rest of the archive.
func extract(archive io.Reader, name, target string) error {
	gz, err := gzip.NewReader(archive)
	if err != nil {
		return err
	}
	defer gz.Close()
	files := tar.NewReader(gz)
	for {
		head, err := files.Next()
		if err != nil {
			return fmt.Errorf("find %s: %w", name, err)
		}
		if head.Typeflag != tar.TypeReg || path.Clean(head.Name) != name {
			continue
		}
		if head.Size > maxProgramBytes {
			return errors.New("the program is too large")
		}
		out, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o755)
		if err != nil {
			return err
		}
		if _, err := io.Copy(out, io.LimitReader(files, head.Size)); err != nil {
			_ = out.Close()
			return err
		}
		return out.Close()
	}
}
