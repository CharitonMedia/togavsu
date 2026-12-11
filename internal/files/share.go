package files

import (
	"context"
	"errors"
	"fmt"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/repository"
)

// CORE-44: a share link serves one file's current version once, with no sign-in. The
// core keeps the link itself (internal/core/file_share.go); this side decides whether
// the person or module behind the link may hand the file out, when the link is made and
// again when it is opened.

// ErrNotShareable means the file is trashed, purged or its current version quarantined.
var ErrNotShareable = domain.Conflict("This file can't be shared now. It's in the trash, or a scanner quarantined it.")

// ErrShareTooLarge means the version a share link would serve is over the size its
// caller can carry. The caller rolls back the link's use, so it still works elsewhere.
var ErrShareTooLarge = errors.New("files: the shared version is over the caller's size limit")

// CheckShareable reports whether p may share file id: p must be able to read it (walls
// and attorney-only rules apply, and a hidden file is not found), and the file must be
// live with a current version no scanner quarantined.
func (s *Service) CheckShareable(ctx context.Context, p domain.Principal, id domain.ID) (FileView, error) {
	f, _, err := s.shareable(ctx, p, id)
	if err != nil {
		return FileView{}, err
	}
	return view(f, nil), nil
}

// SharedVersion is the version a share link serves, checked and logged by
// CheckShared and opened by OpenSharedVersion.
type SharedVersion struct {
	name string
	v    domain.FileVersion
}

// OpenShared opens the current version of file id for a share link made by p: it is
// CheckShared followed by OpenSharedVersion. A caller that holds a transaction should
// call the two apart, so the storage read waits on no database connection.
func (s *Service) OpenShared(ctx context.Context, p domain.Principal, id domain.ID, fits func(size int64) bool) (*Download, error) {
	sv, err := s.CheckShared(ctx, p, id, fits)
	if err != nil {
		return nil, err
	}
	return s.OpenSharedVersion(ctx, sv)
}

// CheckShared picks the current version of file id for a share link made by p and
// logs its download, opening nothing. It checks the file again as p, so a file walled,
// trashed or quarantined since the link was made is refused. The download goes to the
// audit log and the case timeline as p's, with no trace of the link's address. When
// fits is set and refuses the version's size, the answer is ErrShareTooLarge and
// nothing is logged. It runs inside the caller's transaction when ctx has one.
func (s *Service) CheckShared(ctx context.Context, p domain.Principal, id domain.ID, fits func(size int64) bool) (SharedVersion, error) {
	f, v, err := s.shareable(ctx, p, id)
	if err != nil {
		return SharedVersion{}, err
	}
	// The limit is checked against the version that is served, before its
	// download is logged.
	if fits != nil && !fits(v.SizeBytes) {
		return SharedVersion{}, ErrShareTooLarge
	}
	if err := s.logDownload(ctx, p, f, fmt.Sprintf("v%d by share link", v.Number)); err != nil {
		return SharedVersion{}, err
	}
	return SharedVersion{name: f.Name, v: v}, nil
}

// OpenSharedVersion opens the exact version CheckShared picked, checking its SHA-256
// as it streams. A missing or changed object fails and raises a storage alert. Call it
// after the caller's transaction has ended: on a remote backend the read can wait.
func (s *Service) OpenSharedVersion(ctx context.Context, sv SharedVersion) (*Download, error) {
	body, err := s.open(ctx, versionObject(sv.v))
	if err != nil {
		return nil, err
	}
	return &Download{Name: sv.name, MediaType: sv.v.MediaType, Size: sv.v.SizeBytes, SHA256: sv.v.SHA256, Body: body}, nil
}

// StatShared reports the current version's name, media type, size and SHA-256 for a
// share link made by p, with the same checks as OpenShared. It opens nothing and logs
// no download, so a HEAD request doesn't count as the link's use.
func (s *Service) StatShared(ctx context.Context, p domain.Principal, id domain.ID) (Download, error) {
	f, v, err := s.shareable(ctx, p, id)
	if err != nil {
		return Download{}, err
	}
	return Download{Name: f.Name, MediaType: v.MediaType, Size: v.SizeBytes, SHA256: v.SHA256}, nil
}

func (s *Service) shareable(ctx context.Context, p domain.Principal, id domain.ID) (fileRow, domain.FileVersion, error) {
	f, err := s.loadFile(ctx, id)
	if err != nil {
		return fileRow{}, domain.FileVersion{}, err
	}
	if err := s.visible(ctx, p, f); err != nil {
		return fileRow{}, domain.FileVersion{}, err
	}
	if f.TrashedAt != zero || f.CurrentVersionID.IsZero() {
		return fileRow{}, domain.FileVersion{}, ErrNotShareable
	}
	v, err := s.st.getVersion(ctx, f.CurrentVersionID)
	if errors.Is(err, repository.ErrNotFound) {
		return fileRow{}, domain.FileVersion{}, ErrNotShareable
	}
	if err != nil {
		return fileRow{}, domain.FileVersion{}, err
	}
	q, err := s.st.quarantined(ctx, v)
	if err != nil {
		return fileRow{}, domain.FileVersion{}, err
	}
	if q {
		return fileRow{}, domain.FileVersion{}, ErrNotShareable
	}
	return f, v, nil
}
