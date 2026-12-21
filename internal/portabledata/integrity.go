// Package portabledata contains the shared portable business archive format.
package portabledata

import (
	"archive/zip"
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"math"
	"path"
	"regexp"
	"strings"
)

const (
	checksumPath = "checksums.sha256"
	manifestPath = "manifest.json"
)

var archivePath = regexp.MustCompile(`^[A-Za-z0-9._-]+(/[A-Za-z0-9._-]+)*$`)

// VerifyIntegrity checks the archive's ZIP members and their uncompressed
// checksums without extracting files. It verifies integrity, not authenticity,
// manifest semantics, record coverage, or authorization.
func VerifyIntegrity(ctx context.Context, input io.ReaderAt, size int64) error {
	return verifyIntegrity(ctx, input, size, nil, nil)
}

func verifyIntegrity(ctx context.Context, input io.ReaderAt, size int64, manifest io.Writer, core *coreInventory) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	archive, err := zip.NewReader(input, size)
	if err != nil {
		return fmt.Errorf("open portable ZIP: %w", err)
	}
	members := make(map[string]*zip.File, len(archive.File))
	for _, member := range archive.File {
		if !validArchivePath(member.Name) || !member.Mode().IsRegular() {
			return fmt.Errorf("invalid archive member %q", member.Name)
		}
		if members[member.Name] != nil {
			return fmt.Errorf("duplicate archive member %q", member.Name)
		}
		members[member.Name] = member
	}
	for _, required := range []string{manifestPath, "README.txt", checksumPath} {
		if members[required] == nil {
			return fmt.Errorf("missing archive member %q", required)
		}
	}
	checksums, err := members[checksumPath].Open()
	if err != nil {
		return fmt.Errorf("open checksums: %w", err)
	}
	defer checksums.Close()
	delete(members, checksumPath)
	lines := bufio.NewScanner(cancelableReader{ctx, checksums})
	// A ZIP filename can occupy 65,535 bytes before the checksum prefix.
	lines.Buffer(nil, math.MaxUint16+2*sha256.Size+len("  \r\n"))
	for line := 0; lines.Scan(); line++ {
		hash, name, ok := strings.Cut(lines.Text(), "  ")
		if !ok || len(hash) != sha256.Size*2 || strings.ToLower(hash) != hash {
			return fmt.Errorf("invalid checksum at line %d", line+1)
		}
		if _, err := hex.DecodeString(hash); err != nil {
			return fmt.Errorf("invalid checksum at line %d", line+1)
		}
		member := members[name]
		if member == nil {
			return fmt.Errorf("checksum for unknown or repeated member %q", name)
		}
		hashWriter := sha256.New()
		var output io.Writer = hashWriter
		if name == manifestPath && manifest != nil {
			if member.UncompressedSize64 > maxManifestBytes {
				return fmt.Errorf("manifest exceeds %d bytes", maxManifestBytes)
			}
			output = io.MultiWriter(hashWriter, manifest)
		}
		switch {
		case core != nil && path.Dir(name) == "data" && path.Ext(name) == ".jsonl":
			core.counts[name], err = checkCoreMember(ctx, member, output, core.remaining)
		case core != nil && core.schemas != nil && path.Dir(name) == "schemas" && strings.HasSuffix(name, ".schema.json"):
			err = checkCoreSchema(ctx, member, output)
			core.schemas[name] = struct{}{}
		default:
			err = copyMember(ctx, member, output)
		}
		if err != nil {
			return fmt.Errorf("read archive member %q: %w", name, err)
		}
		if hex.EncodeToString(hashWriter.Sum(nil)) != hash {
			return fmt.Errorf("checksum mismatch for %q", name)
		}
		delete(members, name)
	}
	if err := lines.Err(); err != nil {
		return fmt.Errorf("read checksums: %w", err)
	}
	if len(members) != 0 {
		return fmt.Errorf("%d archive members lack checksums", len(members))
	}
	return nil
}

func validArchivePath(name string) bool {
	if !archivePath.MatchString(name) {
		return false
	}
	for _, segment := range strings.Split(name, "/") {
		if segment == "." || segment == ".." {
			return false
		}
	}
	return true
}

func copyMember(ctx context.Context, member *zip.File, output io.Writer) error {
	input, err := member.Open()
	if err != nil {
		return err
	}
	defer input.Close()
	_, err = io.Copy(output, cancelableReader{ctx, input})
	return err
}

type cancelableReader struct {
	ctx context.Context
	io.Reader
}

func (r cancelableReader) Read(buffer []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.Reader.Read(buffer)
}
