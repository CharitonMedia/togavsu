package harness

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// Claude and Gemini keep a sign-in in a folder of its own. A new sign-in gets a new folder,
// and the file "current" names the one in use. So a failed try changes nothing, and a call
// that is still running for the older account can't touch the newer one.

const accountInUse = "current"

type staged struct{ service, dir string }

type stagedKey struct{}

// account returns the folder of the account in use. While a new sign-in is being checked,
// its own context sees the new folder.
func (m *Manager) account(ctx context.Context, service string) (string, error) {
	if s, ok := ctx.Value(stagedKey{}).(staged); ok && s.service == service {
		return s.dir, nil
	}
	if len(m.Env) > 0 { // a stand-in model server needs no account
		return m.folder(service, "test")
	}
	name, err := os.ReadFile(filepath.Join(m.Dir, service, accountInUse))
	if os.IsNotExist(err) {
		return "", ErrSignedOut
	}
	if err != nil {
		return "", err
	}
	dir := filepath.Join(m.Dir, service, filepath.Base(strings.TrimSpace(string(name))))
	if _, err := os.Stat(dir); err != nil {
		return "", ErrSignedOut
	}
	return dir, nil
}

// newAccount makes the folder for a sign-in that has not proved itself yet.
func (m *Manager) newAccount(service string) (string, error) {
	base, err := m.folder(service)
	if err != nil {
		return "", err
	}
	return os.MkdirTemp(base, "account-")
}

// useAccount puts a checked sign-in to use and removes every other one.
func (m *Manager) useAccount(s staged) error {
	base := filepath.Join(m.Dir, s.service)
	next := filepath.Join(base, accountInUse+".new")
	if err := os.WriteFile(next, []byte(filepath.Base(s.dir)), 0o600); err != nil {
		return err
	}
	if err := os.Rename(next, filepath.Join(base, accountInUse)); err != nil {
		return err
	}
	m.dropAhead() // it holds the sign-in that was in use until now
	others, err := os.ReadDir(base)
	if err != nil {
		return err
	}
	for _, e := range others {
		if e.IsDir() && e.Name() != filepath.Base(s.dir) {
			_ = os.RemoveAll(filepath.Join(base, e.Name()))
		}
	}
	return nil
}

// runs is this process's own folder for work in progress. Its lock tells another process on
// the same folder, such as the older server during an update, to leave it alone.
func (m *Manager) runs() (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return "", errClosed
	}
	if m.runDir != "" {
		return m.runDir, nil
	}
	base, err := m.folder("runs")
	if err != nil {
		return "", err
	}
	dir, err := os.MkdirTemp(base, "server-")
	if err != nil {
		return "", err
	}
	lock, err := lockRun(dir, os.O_CREATE)
	if err != nil {
		return "", err
	}
	m.runDir, m.runLock = dir, lock
	return dir, nil
}

func lockRun(dir string, flag int) (*os.File, error) {
	f, err := os.OpenFile(filepath.Join(dir, "lock"), os.O_RDWR|flag, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

// Tidy removes what a server that no longer runs left behind. Call it once at start.
func (m *Manager) Tidy() error {
	base := filepath.Join(m.Dir, "runs")
	left, err := os.ReadDir(base)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, e := range left {
		dir := filepath.Join(base, e.Name())
		lock, err := lockRun(dir, os.O_CREATE)
		if err != nil {
			continue // a running server holds it
		}
		if err := os.RemoveAll(dir); err != nil {
			_ = lock.Close()
			return err
		}
		_ = lock.Close()
	}
	return nil
}
