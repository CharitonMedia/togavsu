package modulekit

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/modules"
)

// FileRecordField is the publishFile and files:bulk body field that keeps a new file as
// a record (REC-01). Send "record": true when the file is published; only that call can
// set it, and nothing clears it. A record file's content never changes: the core refuses
// a new version, a restored version, trash, purge and a move to another matter, for
// every caller, admins included. Its name and folder can still change.
const FileRecordField = "record"

// PublishFileRequest is one file for PublishFile. Data is the whole file. Name is the
// file's name with its extension. Leave MatterID empty only under an unassigned
// publication grant. Record keeps the file as a record.
type PublishFileRequest struct {
	Name             string
	MatterID         string
	ContactID        string
	FolderID         string
	MediaType        string
	AttorneyOnly     bool
	SharedWithClient bool
	// Origin is firm or received; empty lets the core decide.
	Origin string
	// Status is draft, final, executed, filed or received; empty sets none.
	Status string
	Record bool
	Data   []byte
}

// PublishedFile is the part of the core's File answer a module usually needs.
type PublishedFile struct {
	ID               string   `json:"id"`
	Name             string   `json:"name"`
	MatterID         *string  `json:"matter_id"`
	CurrentVersionID *string  `json:"current_version_id"`
	Record           bool     `json:"record"`
	Warnings         []string `json:"warnings"`
}

// PublishFile sends in.Data to the core at coreURL as a staged upload in the chunks the
// core asks for, completes it and publishes it as one file (createFileUpload,
// putFileUploadChunk, completeFileUpload, publishFile). It needs files:write. Pass
// contextToken to act for a signed-in viewer, or "" for the module's own service call,
// which needs a publication grant for the matter. client nil uses http.DefaultClient. A
// refusal comes back as an error whose Code (modulekit.Code) is the core's problem code.
func PublishFile(ctx context.Context, client *http.Client, coreURL, token, contextToken string, in PublishFileRequest) (PublishedFile, error) {
	if client == nil {
		client = http.DefaultClient
	}
	if strings.TrimSpace(in.Name) == "" || len(in.Data) == 0 {
		return PublishedFile{}, errors.New("modulekit: publish file: a name and some bytes are required")
	}
	c := coreCall{client: client, base: strings.TrimRight(coreURL, "/"), token: token, context: contextToken}
	media := in.MediaType
	if media == "" {
		media = "application/octet-stream"
	}
	sum := sha256.Sum256(in.Data)
	start := map[string]any{"file_name": in.Name, "size_bytes": len(in.Data), "media_type": media, "sha256": hex.EncodeToString(sum[:])}
	if in.MatterID != "" {
		start["matter_id"] = in.MatterID
	}
	if in.ContactID != "" {
		start["contact_id"] = in.ContactID
	}
	var up struct {
		ID         string `json:"id"`
		ChunkBytes int64  `json:"chunk_size_bytes"`
		NextOffset int64  `json:"next_offset"`
	}
	if err := c.json(ctx, http.MethodPost, "/api/v1/file-uploads", start, http.StatusCreated, &up); err != nil {
		return PublishedFile{}, err
	}
	if up.ID == "" {
		return PublishedFile{}, errors.New("modulekit: publish file: the core sent no upload")
	}
	total := int64(len(in.Data))
	for off := up.NextOffset; off < total; {
		end := min(off+up.ChunkBytes, total)
		req, err := c.request(ctx, http.MethodPut, "/api/v1/file-uploads/"+up.ID, bytes.NewReader(in.Data[off:end]))
		if err != nil {
			return PublishedFile{}, err
		}
		req.Header.Set("Content-Type", "application/octet-stream")
		req.Header.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", off, end-1, total))
		var next struct {
			NextOffset int64 `json:"next_offset"`
		}
		if err := c.do(req, http.StatusOK, &next); err != nil {
			return PublishedFile{}, err
		}
		if next.NextOffset <= off {
			return PublishedFile{}, errors.New("modulekit: publish file: the upload did not move forward")
		}
		off = next.NextOffset
	}
	if err := c.json(ctx, http.MethodPost, "/api/v1/file-uploads/"+up.ID+"/complete", map[string]any{}, http.StatusOK, nil); err != nil {
		return PublishedFile{}, err
	}
	pub := map[string]any{"upload_id": up.ID, "name": in.Name, "attorney_only": in.AttorneyOnly, "shared_with_client": in.SharedWithClient}
	if in.MatterID != "" {
		pub["matter_id"] = in.MatterID
	}
	if in.ContactID != "" {
		pub["contact_id"] = in.ContactID
	}
	if in.FolderID != "" {
		pub["folder_id"] = in.FolderID
	}
	if in.Origin != "" {
		pub["origin"] = in.Origin
	}
	if in.Status != "" {
		pub["status"] = in.Status
	}
	if in.Record {
		pub[FileRecordField] = true
	}
	var out PublishedFile
	if err := c.json(ctx, http.MethodPost, "/api/v1/files", pub, http.StatusCreated, &out); err != nil {
		return PublishedFile{}, err
	}
	if in.Record && !out.Record {
		return out, errors.New("modulekit: publish file: the core did not keep the file as a record")
	}
	return out, nil
}

// coreCall sends a module's calls to the core with its bearer and optional context token.
type coreCall struct {
	client               *http.Client
	base, token, context string
}

func (c coreCall) request(ctx context.Context, method, path string, body io.Reader) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	if c.context != "" {
		req.Header.Set(modules.ContextHeader, c.context)
	}
	return req, nil
}

func (c coreCall) json(ctx context.Context, method, path string, body any, want int, out any) error {
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := c.request(ctx, method, path, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	return c.do(req, want, out)
}

func (c coreCall) do(req *http.Request, want int, out any) error {
	res, err := c.client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	if err != nil {
		return err
	}
	if res.StatusCode != want {
		var problem struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		}
		_ = json.Unmarshal(raw, &problem)
		return fmt.Errorf("modulekit: %s %s: status %d: %w", req.Method, req.URL.Path, res.StatusCode,
			&domain.APIError{Code: problem.Code, Message: problem.Message})
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("modulekit: %s %s: %w", req.Method, req.URL.Path, err)
	}
	return nil
}
