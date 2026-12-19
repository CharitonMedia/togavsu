package files_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/files"
	"github.com/CharitonMedia/togavsu/internal/portabledocumentapproval"
	"github.com/CharitonMedia/togavsu/internal/portabledocuments"
	"github.com/CharitonMedia/togavsu/internal/portableimport"
	"github.com/CharitonMedia/togavsu/internal/portablesource"
)

// One source file and version id rule holds from planning to replay. Ids at
// the 255-byte bound, and ids that use every allowed character, are staged,
// approved, committed with provenance stored byte for byte, and replayed. An
// id one byte longer, an id the old approval bound of 1024 bytes allowed, or
// an id with a character outside the rule is refused before an approval is
// published: an id outside the member path syntax at staging, a long one when
// the approval is asked for. No approval, file, or byte is published.
func TestCommitSourceIDDomainEndToEnd(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	stage := func(t *testing.T, n int, fileID, versionID string) (portableimport.Scope, error) {
		t.Helper()
		return w.stageRaw(t, n, originalArchiveFor(t, fileID, versionID, originalBody))
	}
	ask := func(scope portableimport.Scope, n int) portabledocumentapproval.Request {
		return portabledocumentapproval.Request{
			FirmID: w.install, JobID: scope.Job, ProfileID: profileID, EvidenceReference: fmt.Sprintf("evidence-id-%d", n),
			EvidenceRevision: revCurrent, MatterID: string(w.env.OpenMatter()), FolderID: string(w.folder),
			DisplayName: fmt.Sprintf("Source id %d.pdf", n),
		}
	}
	n := 0
	for _, tc := range []struct{ name, file, version string }{
		{"bound", strings.Repeat("f", 255), strings.Repeat("v", 255)},
		{"every character", "AZaz09._-file", "...ver_1-Z"},
	} {
		n++
		t.Run(tc.name, func(t *testing.T) {
			scope, err := stage(t, n, tc.file, tc.version)
			if err != nil {
				t.Fatal(err)
			}
			req := w.approveJob(t, scope.Job, fmt.Sprintf("evidence-id-%d", n), fmt.Sprintf("Source id %d.pdf", n))
			stored, ok, err := w.repo.DocumentApproval(ctx, scope)
			if err != nil || !ok || stored.SourceFileID != tc.file || stored.SourceVersionID != tc.version {
				t.Fatalf("approval %q %q ok=%v %v", stored.SourceFileID, stored.SourceVersionID, ok, err)
			}
			first, err := w.commit.Commit(ctx, w.admin, req)
			if err != nil || first.Repeated || first.SourceFileID != tc.file || first.SourceVersionID != tc.version {
				t.Fatalf("commit %+v %v", first, err)
			}
			var fileID, versionID string
			if err := w.pool.QueryRowContext(ctx, `SELECT source_file_id, source_version_id FROM portable_document_provenance WHERE file_id = $1`, string(first.FileID)).Scan(&fileID, &versionID); err != nil {
				t.Fatal(err)
			}
			if fileID != tc.file || versionID != tc.version {
				t.Fatalf("stored %q %q", fileID, versionID)
			}
			again, err := w.commit.Commit(ctx, w.admin, req)
			if err != nil || !again.Repeated || again.FileID != first.FileID || again.VersionID != first.VersionID {
				t.Fatalf("replay %+v %v", again, err)
			}
		})
	}
	for _, tc := range []struct{ name, file, version string }{
		{"file one byte long", strings.Repeat("f", 256), "ver-1"},
		{"version one byte long", "file-1", strings.Repeat("v", 256)},
		{"old approval bound", strings.Repeat("f", 1<<10), strings.Repeat("v", 1<<10)},
		{"colon", "file:1", "ver-1"},
		{"plus", "file-1", "ver+1"},
	} {
		n++
		t.Run(tc.name, func(t *testing.T) {
			before := count(t, w.pool, `SELECT count(*) FROM files`)
			scope, err := stage(t, n, tc.file, tc.version)
			if err == nil {
				request := ask(scope, n)
				if revision, err := w.approval.Revision(ctx, w.admin, request); err == nil {
					request.Revision = revision
					if _, err := w.approval.Approve(ctx, w.admin, request); err == nil {
						t.Fatalf("approved source ids %q and %q", tc.file, tc.version)
					}
				}
			}
			// A staging refusal leaves nothing published to hold an approval.
			if _, ok, err := w.repo.DocumentApproval(ctx, scope); ok || (err != nil && !errors.Is(err, portableimport.ErrNotPublished)) {
				t.Fatalf("an approval was published: ok=%v %v", ok, err)
			}
			if count(t, w.pool, `SELECT count(*) FROM files`) != before {
				t.Fatal("a refused source id wrote a file")
			}
		})
	}
}

// Both writers apply the same rule at the boundary. The single-original
// writer and the history writer refuse a 256-byte id and an id outside the
// rule with a validation error and write nothing. The history writer stores a
// 255-byte file id and two 255-byte version ids beside the longest source
// names, which is the widest key its provenance indexes hold, and replays it.
func TestPortableWritersShareTheSourceIDRule(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	svc := w.env.Service()
	for name, hurt := range map[string]func(*files.PortableOriginal){
		"long file":       func(in *files.PortableOriginal) { in.SourceFileID = strings.Repeat("f", 256) },
		"long version":    func(in *files.PortableOriginal) { in.SourceVersionID = strings.Repeat("v", 256) },
		"colon file":      func(in *files.PortableOriginal) { in.SourceFileID = "file:1" },
		"unicode version": func(in *files.PortableOriginal) { in.SourceVersionID = "vér-1" },
		"dot dot file":    func(in *files.PortableOriginal) { in.SourceFileID = ".." },
		"spaced file":     func(in *files.PortableOriginal) { in.SourceFileID = "file 1" },
		"slashed file":    func(in *files.PortableOriginal) { in.SourceFileID = "file/1" },
		"spaced version":  func(in *files.PortableOriginal) { in.SourceVersionID = "ver 1" },
	} {
		in := w.replayOriginal(w.admin)
		in.BeforeCommit = nil
		hurt(&in)
		_, err := svc.ImportPortableOriginal(ctx, w.admin, in, bytes.NewReader([]byte(originalBody)))
		var api *domain.APIError
		if !errors.As(err, &api) || api.Code != domain.CodeValidation {
			t.Errorf("%s: %v", name, err)
		}
	}
	in := w.replayOriginal(w.admin)
	in.BeforeCommit = nil
	in.SourceFileID, in.SourceVersionID = strings.Repeat("f", 255), strings.Repeat("v", 255)
	if got, err := svc.ImportPortableOriginal(ctx, w.admin, in, bytes.NewReader([]byte(originalBody))); err != nil || got.Repeated {
		t.Fatalf("255-byte ids: %+v %v", got, err)
	}

	e := w.env
	longFile, longV1, longV2 := strings.Repeat("f", 255), strings.Repeat("1", 255), strings.Repeat("2", 255)
	parts := []historyPart{
		{id: longV1, media: "application/pdf", body: "synthetic-long-id-v1"},
		{id: longV2, media: "application/pdf", body: "synthetic-long-id-v2"},
	}
	body := historyArchive(t, longFile, "matter-1", "", longV2, parts, "")
	identity := portabledocuments.Identity{InstallationID: strings.Repeat("i", 255), SourceSystem: strings.Repeat("s", 1<<8), DatasetID: strings.Repeat("d", 1<<8)}
	req := importRequest(body, string(e.OpenMatter()), "", identity, "Long ids.pdf")
	got, err := portabledocuments.Import(ctx, e.Service(), e.Admin(), req)
	if err != nil || got.Repeated || got.SourceFileID != longFile || len(got.Versions) != 2 {
		t.Fatalf("history with 255-byte ids: %+v %v", got, err)
	}
	if countRows(t, e, `SELECT count(*) FROM portable_document_version_provenance WHERE source_file_id = $1`, longFile) != 2 {
		t.Fatal("the history provenance was not stored")
	}
	again, err := portabledocuments.Import(ctx, e.Service(), e.Admin(), importRequest(body, string(e.OpenMatter()), "", identity, "Long ids.pdf"))
	if err != nil || !again.Repeated || again.FileID != got.FileID {
		t.Fatalf("history replay: %+v %v", again, err)
	}

	stored := countRows(t, e, `SELECT count(*) FROM files`)
	for name, version := range map[string]string{"long": strings.Repeat("3", 256), "colon": "ver:3"} {
		parts := []historyPart{
			{id: "ver-1", media: "application/pdf", body: "synthetic-bad-id-v1"},
			{id: version, media: "application/pdf", body: "synthetic-bad-id-v2"},
		}
		body := historyArchive(t, "file-bad-"+name, "matter-1", "", version, parts, "")
		if _, err := portabledocuments.Import(ctx, e.Service(), e.Admin(), importRequest(body, string(e.OpenMatter()), "", identity, "Bad "+name+".pdf")); err == nil {
			t.Errorf("history with a %s version id was imported", name)
		}
		direct := files.PortableHistory{
			Name: "Direct " + name + ".pdf", MatterID: e.OpenMatter(), InstallationID: "install-1", SourceSystem: "synthetic", DatasetID: "dataset-1",
			SourceFileID: "file-direct-" + name, ArchiveSHA256: shaHex(body),
			Versions: []files.PortableHistoryVersion{
				{MediaType: "application/pdf", Size: 1, SHA256: shaHex([]byte("a")), SourceVersionID: "ver-1", SourceVersionNumber: 1},
				{MediaType: "application/pdf", Size: 1, SHA256: shaHex([]byte("b")), SourceVersionID: version, SourceVersionNumber: 2},
			},
		}
		_, err := e.Service().ImportPortableHistory(ctx, e.Admin(), direct, nil)
		var api *domain.APIError
		if !errors.As(err, &api) || api.Code != domain.CodeValidation {
			t.Errorf("history writer, %s version id: %v", name, err)
		}
	}
	if countRows(t, e, `SELECT count(*) FROM files`) != stored {
		t.Fatal("a refused history wrote a file")
	}
}

// stageRaw registers evidence for job n and stages, reviews, and confirms raw
// under it. It reports a refusal at any of those steps instead of failing.
func (w *world) stageRaw(t *testing.T, n int, raw []byte) (portableimport.Scope, error) {
	t.Helper()
	ctx := context.Background()
	job, reference := fmt.Sprintf("job-id-%d", n), fmt.Sprintf("evidence-id-%d", n)
	scope := portableimport.Scope{Owner: w.install, Job: job}
	if err := w.source.RegisterEvidence(ctx, w.admin, portableimport.Evidence{
		FirmID: w.install, Reference: reference, Revision: revCurrent, Namespace: namespaceOK,
		SourceSystem: w.system, DatasetID: w.dataset, Payload: []byte(secretRaw),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.repo.Stage(ctx, scope, bytes.NewReader(raw), int64(len(raw))); err != nil {
		return scope, err
	}
	sum := sha256.Sum256(raw)
	payload := sha256.Sum256([]byte(secretRaw))
	if err := w.source.RecordEvidenceReview(ctx, w.admin, portablesource.EvidenceReview{
		FirmID: w.install, ProfileID: profileID, JobID: job, ArchiveSHA256: hex.EncodeToString(sum[:]),
		Reference: reference, Revision: revCurrent, Namespace: namespaceOK, SourceSystem: w.system, DatasetID: w.dataset,
		PayloadSHA256: hex.EncodeToString(payload[:]),
	}); err != nil {
		return scope, err
	}
	_, err := w.source.Confirm(ctx, w.admin, portablesource.Confirmation{FirmID: w.install, ProfileID: profileID, JobID: job, EvidenceReference: reference, EvidenceRevision: revCurrent})
	return scope, err
}

// mediaArchive is originalArchiveFor with a declared media type.
func mediaArchive(t *testing.T, media string) []byte {
	t.Helper()
	sum := sha256.Sum256([]byte(originalBody))
	folder := `{"entity":"folders","id":"folder-1"}`
	streams := map[string]string{
		"matters":       `{"id":"matter-1"}`,
		"folders":       `{"id":"folder-1"}`,
		"files":         `{"id":"file-1","current_version":{"entity":"file_versions","id":"ver-1"},"matter":{"entity":"matters","id":"matter-1"},"contact":null,"folder":` + folder + `}`,
		"file_versions": fmt.Sprintf(`{"id":"ver-1","file":{"entity":"files","id":"file-1"},"number":1,"media_type":%q,"size_bytes":%d,"sha256":%q,"saved_at":%q,"quarantined":false}`, media, len(originalBody), hex.EncodeToString(sum[:]), savedAt),
	}
	return buildSourceArchive(t, verifiedSys, verifiedSet, streams, map[string]string{"documents/file-1/ver-1/original": originalBody})
}

// A declared media type the file writer stores is approved, committed with
// the declared text kept exactly, and replayed. One the writer would refuse,
// such as 256 bytes or a parameter separated by a tab, both of which approval
// used to publish, is refused when the approval is asked for.
func TestCommitMediaTypeDomainEndToEnd(t *testing.T) {
	ctx := context.Background()
	prefix := "application/pdf; x="
	bound := prefix + strings.Repeat("a", 255-len(prefix))
	for n, tc := range []struct {
		name, media string
		ok          bool
	}{
		{"bound", bound, true},
		{"parameter space", "text/plain; charset=utf-8", true},
		{"one byte long", bound + "a", false},
		{"tab parameter", "text/plain;\tcharset=utf-8", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			media := tc.media
			scope, err := w.stageRaw(t, n, mediaArchive(t, media))
			if tc.ok {
				if err != nil {
					t.Fatal(err)
				}
				req := w.approveJob(t, scope.Job, fmt.Sprintf("evidence-id-%d", n), "Media.pdf")
				first, err := w.commit.Commit(ctx, w.admin, req)
				if err != nil || first.Repeated {
					t.Fatalf("commit %+v %v", first, err)
				}
				var stored string
				if err := w.pool.QueryRowContext(ctx, `SELECT media_type FROM portable_document_provenance WHERE file_id = $1`, string(first.FileID)).Scan(&stored); err != nil {
					t.Fatal(err)
				}
				if stored != media {
					t.Fatalf("stored media %q, declared %q", stored, media)
				}
				again, err := w.commit.Commit(ctx, w.admin, req)
				if err != nil || !again.Repeated || again.FileID != first.FileID {
					t.Fatalf("replay %+v %v", again, err)
				}
				return
			}
			if err == nil {
				request := portabledocumentapproval.Request{
					FirmID: w.install, JobID: scope.Job, ProfileID: profileID, EvidenceReference: fmt.Sprintf("evidence-id-%d", n),
					EvidenceRevision: revCurrent, MatterID: string(w.env.OpenMatter()), FolderID: string(w.folder), DisplayName: "Media.pdf",
				}
				if revision, err := w.approval.Revision(ctx, w.admin, request); err == nil {
					request.Revision = revision
					if _, err := w.approval.Approve(ctx, w.admin, request); err == nil {
						t.Fatalf("approved media type %q", media)
					}
				}
			}
			if _, ok, err := w.repo.DocumentApproval(ctx, scope); ok || (err != nil && !errors.Is(err, portableimport.ErrNotPublished)) {
				t.Fatalf("an approval was published: ok=%v %v", ok, err)
			}
			assertNoFile(t, w)
		})
	}
}
