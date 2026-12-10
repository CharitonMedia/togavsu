package modulekit

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/modules"
)

// FileShareScope is the scope a module needs, with files:read, to ask for a file share
// link (CORE-44).
const FileShareScope = "files:share"

// FileShareLink is the core's answer to GET /api/v1/files/{file_id}/share-link: an
// address that serves the file's current version once, with no sign-in, until
// ExpiresAt (files.share_link_minutes after it was made). Hand URL to the outside
// service and keep it nowhere: don't store it, log it or show it.
type FileShareLink struct {
	URL       string `json:"url"`
	ExpiresAt string `json:"expires_at"`
}

// GetFileShareLink asks the core at coreURL for a share link to fileID with the
// module's bearer token. Pass contextToken to act for a signed-in viewer, or "" for the
// module's own service call. client nil uses http.DefaultClient. A refusal comes back
// as an error whose Code (modulekit.Code) is the core's problem code, such as
// not_found for a file the caller can't read or scope_denied without files:share.
func GetFileShareLink(ctx context.Context, client *http.Client, coreURL, token, contextToken, fileID string) (FileShareLink, error) {
	if client == nil {
		client = http.DefaultClient
	}
	if strings.TrimSpace(fileID) == "" {
		return FileShareLink{}, fmt.Errorf("modulekit: file share link: file id is required")
	}
	u := strings.TrimRight(coreURL, "/") + "/api/v1/files/" + url.PathEscape(fileID) + "/share-link"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return FileShareLink{}, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if contextToken != "" {
		req.Header.Set(modules.ContextHeader, contextToken)
	}
	res, err := client.Do(req)
	if err != nil {
		return FileShareLink{}, err
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	if err != nil {
		return FileShareLink{}, err
	}
	if res.StatusCode != http.StatusOK {
		var problem struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		}
		_ = json.Unmarshal(raw, &problem)
		return FileShareLink{}, fmt.Errorf("modulekit: file share link: status %d: %w", res.StatusCode,
			&domain.APIError{Code: problem.Code, Message: problem.Message})
	}
	var out FileShareLink
	if err := json.Unmarshal(raw, &out); err != nil {
		return FileShareLink{}, fmt.Errorf("modulekit: file share link: %w", err)
	}
	if out.URL == "" {
		return FileShareLink{}, fmt.Errorf("modulekit: file share link: the core sent no address")
	}
	return out, nil
}
