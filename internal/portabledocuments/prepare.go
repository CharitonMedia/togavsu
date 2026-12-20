package portabledocuments

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"slices"
	"strings"
)

const (
	// OriginalVerified means the original member matched its declared size and digest.
	OriginalVerified = "verified"
	// OriginalExcluded means the original was withheld. Its bytes were not opened.
	OriginalExcluded = "excluded"
)

// ErrExcluded means the version was withheld. Its bytes are not returned.
var ErrExcluded = errors.New("excluded document version")

// ErrUnprepared means the version is not a verified original in this preparation.
var ErrUnprepared = errors.New("document version is not prepared")

// Reference is an optional typed link. A withheld reference keeps the reason
// and no ID.
type Reference struct {
	ID       string `json:"id,omitempty"`
	Withheld string `json:"withheld,omitempty"`
}

// File is one source file.
//
// Versions are that file's source versions in ascending source number. The
// numbers are kept as archived. A missing number is not invented, and the
// current version is not moved to the end. Approved is true only when every
// version's original was verified, including the current version. One excluded
// version leaves the file unapproved.
type File struct {
	ID             string    `json:"id"`
	CurrentVersion string    `json:"current_version"`
	Matter         Reference `json:"matter"`
	Contact        Reference `json:"contact"`
	Folder         Reference `json:"folder"`
	Versions       []Version `json:"versions"`
	Approved       bool      `json:"approved"`
	// restricted means the source declared an access flag this slice cannot keep.
	restricted bool
	// name is the archived file name. It is not serialized, so a preparation or
	// plan still omits display names. Only PlaceMatterFiles uses it.
	name string
}

// Version is one immutable source version. Original is OriginalVerified or
// OriginalExcluded. Reason is set only for an exclusion.
type Version struct {
	ID          string `json:"id"`
	Number      uint64 `json:"number"`
	MediaType   string `json:"media_type"`
	SizeBytes   uint64 `json:"size_bytes"`
	SHA256      string `json:"sha256"`
	SavedAt     string `json:"saved_at"`
	Quarantined bool   `json:"quarantined"`
	Original    string `json:"original"`
	Reason      string `json:"reason,omitempty"`
}

// Link is one typed file relationship from the archive.
type Link struct {
	ID       string `json:"id"`
	FromFile string `json:"from_file"`
	ToFile   string `json:"to_file"`
	Kind     string `json:"kind"`
}

// Preparation is the validated handoff for a later authorized file import.
//
// It does not retain payloads, display names, incoming names, or member paths.
// Renditions counts rendition members whose bytes were checked and then left
// closed. OpenOriginal is the only byte path, and it reads the same archive
// Validate used.
type Preparation struct {
	Completeness string      `json:"completeness"`
	Files        []File      `json:"files"`
	Links        []Link      `json:"links"`
	Exclusions   []Exclusion `json:"exclusions,omitempty"`
	Renditions   int         `json:"renditions"`

	originals map[string]planned
	excluded  map[string]string
	archive   *archiveFiles
}

// Prepare validates one immutable archive and returns the originals, version
// order, metadata, links, and exclusions a later file import can consume.
//
// input must stay unchanged for the life of the preparation. A missing,
// contradictory, or corrupt member returns no preparation. An exclusion is
// kept, and the affected file is not approved. Prepare does not write domain
// rows, open a network route, or copy bytes onto disk.
func Prepare(ctx context.Context, input io.ReaderAt, size int64) (*Preparation, error) {
	check, err := evaluate(ctx, input, size)
	if err != nil {
		return nil, err
	}
	result, err := check.outcome()
	if err != nil {
		return nil, err
	}
	prep, err := check.preparation(result)
	if err != nil {
		return nil, sanitize(err)
	}
	return prep, nil
}

// FormatPreparation renders counts only. It omits record IDs, names, digests,
// and payloads.
func FormatPreparation(prep *Preparation) string {
	if prep == nil {
		return ""
	}
	var verified, excluded, approved int
	for _, file := range prep.Files {
		if file.Approved {
			approved++
		}
		for _, version := range file.Versions {
			switch version.Original {
			case OriginalVerified:
				verified++
			case OriginalExcluded:
				excluded++
			}
		}
	}
	var text strings.Builder
	fmt.Fprintf(&text, "Document preparation passed. Declared completeness: %s.\n", prep.Completeness)
	fmt.Fprintf(&text, "Files: %d.\n", len(prep.Files))
	fmt.Fprintf(&text, "Approved files: %d.\n", approved)
	fmt.Fprintf(&text, "Verified original versions: %d.\n", verified)
	fmt.Fprintf(&text, "Excluded original versions: %d.\n", excluded)
	fmt.Fprintf(&text, "Verified renditions left closed: %d.\n", prep.Renditions)
	fmt.Fprintf(&text, "Links: %d.\n", len(prep.Links))
	fmt.Fprintf(&text, "Exclusions: %d.\n", len(prep.Exclusions))
	return text.String()
}

// OpenOriginal reads one verified original from the archive given to Prepare.
//
// The member is hashed again before a reader is returned. An excluded or
// unknown version returns no reader. The reader stops at the declared size.
// The caller must read it to completion and Close it; a divergent stream
// fails instead of reporting success.
func (p *Preparation) OpenOriginal(ctx context.Context, versionID string) (io.ReadCloser, error) {
	if p == nil || p.archive == nil || !safeToken(versionID) {
		return nil, ErrUnprepared
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if _, excluded := p.excluded[versionID]; excluded {
		return nil, ErrExcluded
	}
	item, ok := p.originals[versionID]
	if !ok {
		return nil, ErrUnprepared
	}
	member := p.archive.members[item.path]
	if member == nil || item.size != member.UncompressedSize64 || item.size > maxVersionBytes {
		return nil, openErr(errSize)
	}
	got, err := hashMember(ctx, member, item.size)
	if err != nil {
		return nil, openErr(err)
	}
	recorded, ok := p.archive.checksums[item.path]
	if !ok || got != recorded || got != item.sha {
		return nil, errors.New("consumed bytes differ from verified checksum")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	input, err := member.Open()
	if err != nil {
		return nil, openErr(err)
	}
	return &verifiedOriginal{
		ctx:    ctx,
		body:   cancelReader{ctx: ctx, Reader: io.LimitReader(input, int64(item.size))},
		closer: input,
		remain: item.size,
		sum:    sha256.New(),
		want:   item.sha,
	}, nil
}

type verifiedOriginal struct {
	ctx    context.Context
	body   io.Reader
	closer io.Closer
	remain uint64
	sum    hash.Hash
	want   string
	fail   error
}

func (r *verifiedOriginal) Read(p []byte) (int, error) {
	var none int
	var empty uint64
	if r.fail != nil {
		return none, openErr(r.fail)
	}
	if err := r.ctx.Err(); err != nil {
		r.fail = err
		return none, err
	}
	if r.remain == empty {
		if err := r.finish(); err != nil {
			return none, err
		}
		return none, io.EOF
	}
	if uint64(len(p)) > r.remain {
		p = p[:r.remain]
	}
	n, err := r.body.Read(p)
	if n > none {
		_, _ = r.sum.Write(p[:n])
		r.remain -= uint64(n)
	}
	if err != nil && err != io.EOF {
		r.fail = err
		return n, openErr(err)
	}
	if r.remain == empty {
		if ferr := r.finish(); ferr != nil {
			return n, ferr
		}
		return n, io.EOF
	}
	if err == io.EOF {
		r.fail = errSize
		return n, openErr(errSize)
	}
	return n, nil
}

func (r *verifiedOriginal) finish() error {
	if hex.EncodeToString(r.sum.Sum(nil)) != r.want {
		r.fail = errors.New("consumed bytes differ from verified checksum")
		return r.fail
	}
	r.fail = io.EOF
	return nil
}

func (r *verifiedOriginal) Close() error {
	if r.closer == nil {
		return nil
	}
	err := r.closer.Close()
	r.closer = nil
	if r.fail != nil && r.fail != io.EOF {
		if err == nil {
			return openErr(r.fail)
		}
	}
	return err
}

func openErr(err error) error {
	if err == nil || errors.Is(err, io.EOF) || errors.Is(err, ErrExcluded) || errors.Is(err, ErrUnprepared) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return sanitize(err)
}

func (c *checker) preparation(result Result) (*Preparation, error) {
	if err := c.ctx.Err(); err != nil {
		return nil, err
	}
	grouped, err := c.versionsByFile()
	if err != nil {
		return nil, err
	}
	prep := &Preparation{
		Completeness: result.Completeness,
		Files:        []File{},
		Links:        []Link{},
		Exclusions:   append([]Exclusion(nil), result.Exclusions...),
		Renditions:   result.Renditions,
		originals:    map[string]planned{},
		excluded:     map[string]string{},
		archive:      c.archive,
	}
	ids := make([]string, 0, len(c.fileRows))
	for id := range c.fileRows {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	attached := map[string]struct{}{}
	for _, id := range ids {
		if err := c.ctx.Err(); err != nil {
			return nil, err
		}
		file := c.fileRows[id]
		versions, err := c.preparedVersions(grouped[file.id], attached, prep)
		if err != nil {
			return nil, err
		}
		prep.Files = append(prep.Files, File{
			ID:             file.id,
			CurrentVersion: file.current,
			Matter:         file.matter.reference(),
			Contact:        file.contact.reference(),
			Folder:         file.folder.reference(),
			Versions:       versions,
			Approved:       fileApproved(file, versions),
			restricted:     file.restricted,
			name:           file.name,
		})
	}
	if err := c.ctx.Err(); err != nil {
		return nil, err
	}
	if len(attached) != len(c.versionRows) {
		return nil, errors.New("document validation failed")
	}
	links, err := c.preparedLinks(c.linkRows)
	if err != nil {
		return nil, err
	}
	prep.Links = links
	return prep, nil
}

// versionsByFile indexes each version once. Preparation then reads one file's
// versions instead of scanning the whole set for every file.
func (c *checker) versionsByFile() (map[string][]versionRec, error) {
	grouped := make(map[string][]versionRec, len(c.fileRows))
	for _, row := range c.versionRows {
		if err := c.ctx.Err(); err != nil {
			return nil, err
		}
		grouped[row.fileID] = append(grouped[row.fileID], row)
	}
	return grouped, nil
}

func (c *checker) preparedVersions(rows []versionRec, attached map[string]struct{}, prep *Preparation) ([]Version, error) {
	versions := make([]Version, 0, len(rows))
	for _, row := range rows {
		if err := c.ctx.Err(); err != nil {
			return nil, err
		}
		version, err := c.preparedVersion(row, prep)
		if err != nil {
			return nil, err
		}
		attached[row.id] = struct{}{}
		versions = append(versions, version)
	}
	slices.SortFunc(versions, func(a, b Version) int {
		return strings.Compare(orderKey(a.Number, a.ID), orderKey(b.Number, b.ID))
	})
	return versions, nil
}

func (c *checker) preparedVersion(row versionRec, prep *Preparation) (Version, error) {
	_, verified := c.verified[row.id]
	reason := c.withheldVersions[row.id]
	if reason == "" && c.documentScope {
		reason = c.scopeReason
	}
	version := Version{
		ID: row.id, Number: row.number, MediaType: row.media, SizeBytes: row.size,
		SHA256: row.sha, SavedAt: row.savedAt, Quarantined: row.quarantine,
	}
	switch {
	case verified && reason == "":
		path, ok := originalPath(row.fileID, row.id)
		if !ok {
			return Version{}, errors.New("document validation failed")
		}
		version.Original = OriginalVerified
		prep.originals[row.id] = planned{path: path, entity: entityVersions, id: row.id, sha: row.sha, size: row.size}
	case !verified && reason != "":
		version.Original = OriginalExcluded
		version.Reason = reason
		prep.excluded[row.id] = reason
	default:
		return Version{}, errors.New("document validation failed")
	}
	return version, nil
}

func fileApproved(file fileRec, versions []Version) bool {
	if len(versions) == 0 {
		return false
	}
	var current bool
	for _, version := range versions {
		if version.Original != OriginalVerified {
			return false
		}
		if version.ID == file.current {
			current = true
		}
	}
	return current
}

func (c *checker) preparedLinks(rows []linkRec) ([]Link, error) {
	links := make([]Link, 0, len(rows))
	for _, row := range rows {
		if err := c.ctx.Err(); err != nil {
			return nil, err
		}
		links = append(links, Link{ID: row.id, FromFile: row.from, ToFile: row.to, Kind: row.kind})
	}
	slices.SortFunc(links, func(a, b Link) int {
		return strings.Compare(a.ID, b.ID)
	})
	if err := c.ctx.Err(); err != nil {
		return nil, err
	}
	return links, nil
}

func (rel relation) reference() Reference {
	return Reference{ID: rel.id, Withheld: rel.withheld}
}

// orderKey pads a uint64 to its full decimal width so version numbers sort
// numerically, including a gap, without renumbering them.
func orderKey(number uint64, id string) string {
	return fmt.Sprintf("%020d\x00%s", number, id)
}
