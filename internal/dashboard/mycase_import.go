package dashboard

import (
	"net/http"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

const MyCaseImportPath = PortableReviewPath + "/mycase"

// MyCaseArchiveBytes allows a full native backup while bounding decoded data.
const MyCaseArchiveBytes = 2 << 30

// MyCaseResult describes one direct import. Case and file names are shown
// only in this response and do not go in a redirect URL.
type MyCaseResult struct {
	MattersCreated    int
	MattersReused     int
	FilesFiled        int
	FilesAlreadyFiled int
	FilesSkipped      int
	FilesUnconfirmed  int
	Issues            []MyCaseIssue
}

type MyCaseIssue struct {
	CaseID string
	File   string
	Reason string
}

type MyCaseReview struct {
	MatterID, DatasetID, MatterName, Field, SourceValue, Reason string
}

type myCasePageData struct {
	Result *MyCaseResult
	Review []MyCaseReview
}

func (h *Handler) myCasePage(w http.ResponseWriter, r *http.Request, p domain.Principal) (string, string, any, error) {
	const templateName = "mycase_import.html"
	const title = "Import MyCase matters and files"
	if err := admin(p); err != nil {
		return "", "", nil, err
	}
	if h.MyCaseImport == nil {
		return "", "", nil, domain.NotFound("MyCase import is unavailable")
	}
	// ServeMux's GET pattern also matches HEAD. Both render the form.
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		var page myCasePageData
		if h.MyCaseReview != nil {
			review, err := h.MyCaseReview(r.Context(), p)
			if err != nil {
				return "", "", nil, err
			}
			page.Review = review
		}
		return templateName, title, page, nil
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "GET, HEAD, POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return "", "", nil, nil
	}
	r.Body = http.MaxBytesReader(w, r.Body, MyCaseArchiveBytes+(1<<20))
	result, err := h.MyCaseImport(r, p)
	if err != nil {
		return "", "", nil, err
	}
	return templateName, title, myCasePageData{Result: &result}, nil
}
