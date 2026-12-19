package modules

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// errLayoutRefused rolls the mutation's transaction back while the HTTP answer
// is kept and stored for a later retry.
var errLayoutRefused = errors.New("layout refused")

// Module screen layouts (manifest layout_pages). A module draws its screen in its frame,
// so it reads and changes the viewer's arrangement with its API token and the frame's
// context token (X-Togavsu-Context-Token): the call then runs as the viewer, and the
// dashboard keeps the arrangement under the viewer's account, the same layout
// /api/v1/me/layout?page=m.<module>.<page> reads. A module reaches only the pages it declares,
// and only for the viewer its context token names.
//
// layouts:read returns the arrangement. layouts:write changes it. A token with both
// gets the arrangement after the change. A token with only layouts:write still makes
// the change, and the answer is an acknowledgement with no panels, setups, or names.
// Drawing the screen needs layouts:read.
//
//	GET    /api/v1/modules/{module_id}/layout-pages/{page}
//	POST   /api/v1/modules/{module_id}/layout-pages/{page}/panels/{panel}/{op}  {"past": "<panel>"}
//	POST   /api/v1/modules/{module_id}/layout-pages/{page}/setups               {"name": "...", "default": false}
//	POST   /api/v1/modules/{module_id}/layout-pages/{page}/setups/{setup_id}/apply
//	POST   /api/v1/modules/{module_id}/layout-pages/{page}/setups/{setup_id}/default
//	DELETE /api/v1/modules/{module_id}/layout-pages/{page}/setups/{setup_id}
//	POST   /api/v1/modules/{module_id}/layout-pages/{page}/reset                {"setup_id": "..."}
//	POST   /api/v1/modules/{module_id}/layout-pages/{page}/setups/{setup_id}/rename     {"name": "..."}
//	POST   /api/v1/modules/{module_id}/layout-pages/{page}/setups/{setup_id}/overwrite
//	POST   /api/v1/modules/{module_id}/layout-pages/{page}/role-layout          {"role": "staff"}
func (h *Handler) layoutRoutes(m *http.ServeMux) {
	// Reads need the approved layouts:read permission. Writes, including a role's
	// starting layout, need layouts:write and replay an Idempotency-Key.
	m.HandleFunc(LayoutRoutes[0], h.scoped("layouts:read", h.layoutGet))
	writes := []handlerFunc{h.layoutPanel, h.layoutSave, h.layoutApply, h.layoutDefault, h.layoutDelete, h.layoutReset, h.layoutRename, h.layoutOverwrite, h.layoutRole}
	for i, fn := range writes {
		m.HandleFunc(LayoutRoutes[i+1], h.layoutMutate(fn))
	}
}

// layoutMutate is a layout write. With the core's idempotency store, the key lives
// in that store for the retention window, including across a restart. A refused
// answer is stored after the change rolls back. Without the store, the write runs
// once and the process map is not used.
func (h *Handler) layoutMutate(fn handlerFunc) http.HandlerFunc {
	return h.scoped("layouts:write", func(w http.ResponseWriter, r *http.Request, c Caller) {
		key := r.Header.Get("Idempotency-Key")
		if h.Idem == nil {
			h.memoryWrite(w, r, c, fn)
			return
		}
		if key == "" {
			fn(w, r, c)
			return
		}
		if len(key) > limits().IdemKeyChars {
			writeErr(w, invalid("Idempotency-Key", "an Idempotency-Key is at most 200 characters"))
			return
		}
		raw, err := io.ReadAll(io.LimitReader(r.Body, limits().MaxPackageBytes+1))
		if err != nil {
			writeErr(w, invalid("body", "the request body is unreadable"))
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(raw))
		op := r.Method + " " + r.URL.Path
		var rec *httptest.ResponseRecorder
		status, out, replay, err := h.Idem(r.Context(), c.Principal, op, key, raw, func(ctx context.Context) (int, any, error) {
			rec = httptest.NewRecorder()
			req := r.Clone(ctx)
			req.Body = io.NopCloser(bytes.NewReader(raw))
			fn(rec, req, c)
			if rec.Code >= http.StatusInternalServerError {
				return 0, nil, errors.New("layout write failed")
			}
			if rec.Code >= http.StatusBadRequest {
				return 0, nil, errLayoutRefused
			}
			body := append([]byte(nil), bytes.TrimSpace(rec.Body.Bytes())...)
			if len(body) == 0 {
				body = []byte("null")
			}
			return rec.Code, json.RawMessage(body), nil
		})
		if errors.Is(err, errLayoutRefused) && rec != nil {
			if h.Remember != nil {
				_ = h.Remember(r.Context(), c.Principal, op, key, raw, rec.Code, bytes.TrimSpace(rec.Body.Bytes()))
			}
			copyRecorded(w, rec)
			return
		}
		if err != nil {
			if rec != nil && rec.Code >= http.StatusInternalServerError {
				copyRecorded(w, rec)
				return
			}
			writeErr(w, err)
			return
		}
		if replay && !hasScope(c.Scopes, "layouts:read") && status >= http.StatusOK && status < http.StatusMultipleChoices {
			status, out = http.StatusOK, json.RawMessage("{\"acknowledged\":true}\n")
		}
		if replay {
			w.Header().Set(IdempotentReplayHeader, "true")
		}
		w.WriteHeader(status)
		switch body := out.(type) {
		case json.RawMessage:
			_, _ = w.Write(body)
		case []byte:
			_, _ = w.Write(body)
		default:
			raw, err := json.Marshal(out)
			if err != nil {
				return
			}
			_, _ = w.Write(raw)
		}
	})
}

func copyRecorded(w http.ResponseWriter, rec *httptest.ResponseRecorder) {
	for k, vals := range rec.Header() {
		w.Header()[k] = vals
	}
	w.WriteHeader(rec.Code)
	_, _ = w.Write(rec.Body.Bytes())
}

// LayoutRoutes are the module layout call patterns, in layoutRoutes' order. They sit
// outside the published contract, like the context verify and settings calls: the core
// lets a module token through to them only for that module's id (core
// moduleRuntimeRoute), and the handler checks the module again.
var LayoutRoutes = []string{
	"GET " + layoutBase,
	"POST " + layoutBase + "/panels/{panel}/{op}",
	"POST " + layoutBase + "/setups",
	"POST " + layoutBase + "/setups/{setup_id}/apply",
	"POST " + layoutBase + "/setups/{setup_id}/default",
	"DELETE " + layoutBase + "/setups/{setup_id}",
	"POST " + layoutBase + "/reset",
	"POST " + layoutBase + "/setups/{setup_id}/rename",
	"POST " + layoutBase + "/setups/{setup_id}/overwrite",
	"POST " + layoutBase + "/role-layout",
}

const layoutBase = "/api/v1/modules/{module_id}/layout-pages/{page}"

// layouts is the dashboard, or not_found when the core runs without module layouts.
func (h *Handler) layouts() (LayoutPages, error) {
	if h.Svc.d.Pages == nil {
		return nil, domain.NotFound("page")
	}
	return h.Svc.d.Pages, nil
}

// layoutCall is a module's layout call: the module in the path must be the caller.
func layoutCall(r *http.Request, c Caller) (module, page string, err error) {
	module, page = r.PathValue("module_id"), r.PathValue("page")
	if c.Principal.Source != domain.SourceModule || c.Principal.ModuleID != module {
		return "", "", domain.Forbidden("a module arranges only the pages it declares, with its API token")
	}
	return module, page, nil
}

// layoutAnswer writes the arrangement after a change, or the change's error. A write
// without layouts:read gets only an acknowledgement, so the answer stays inside the
// token's approved read scope.
func (h *Handler) layoutAnswer(w http.ResponseWriter, r *http.Request, c Caller, err error) {
	if err != nil {
		writeErr(w, err)
		return
	}
	if c.Bearer && !hasScope(c.Scopes, "layouts:read") {
		writeResult(w, http.StatusOK, map[string]bool{"acknowledged": true}, nil)
		return
	}
	// The change is already saved. If reading the arrangement fails, answer with an
	// acknowledgement the idempotency record can replay, instead of an error that
	// would run the change again.
	rec := httptest.NewRecorder()
	h.layoutGet(rec, r, c)
	if rec.Code < http.StatusOK || rec.Code >= http.StatusMultipleChoices {
		writeResult(w, http.StatusOK, map[string]bool{"acknowledged": true}, nil)
		return
	}
	for k, vals := range rec.Header() {
		w.Header()[k] = vals
	}
	w.WriteHeader(rec.Code)
	_, _ = w.Write(rec.Body.Bytes())
}

func (h *Handler) layoutGet(w http.ResponseWriter, r *http.Request, c Caller) {
	pages, err := h.layouts()
	if err != nil {
		writeErr(w, err)
		return
	}
	module, page, err := layoutCall(r, c)
	if err != nil {
		writeErr(w, err)
		return
	}
	a, err := pages.ModuleArrange(r.Context(), c.Principal, module, page)
	if err != nil {
		writeErr(w, err)
		return
	}
	// A delegated read is audited under the module. The answer after a write is that
	// write's own record; this row is only the read.
	if r.Method == http.MethodGet {
		if err := h.Svc.audit(r.Context(), c.Principal, module, "layout.read", "", page, "module.layout.read"); err != nil {
			writeErr(w, err)
			return
		}
	}
	writeResult(w, http.StatusOK, a, nil)
}

func (h *Handler) layoutPanel(w http.ResponseWriter, r *http.Request, c Caller) {
	var in struct {
		Past string `json:"past"`
	}
	h.layoutWrite(w, r, c, &in, func(pages LayoutPages, module, page string) error {
		return pages.ModulePanelOp(r.Context(), c.Principal, module, page, r.PathValue("panel"), r.PathValue("op"), in.Past)
	})
}

func (h *Handler) layoutSave(w http.ResponseWriter, r *http.Request, c Caller) {
	var in struct {
		Name    string `json:"name"`
		Default bool   `json:"default"`
	}
	h.layoutWrite(w, r, c, &in, func(pages LayoutPages, module, page string) error {
		_, err := pages.ModuleSaveSetup(r.Context(), c.Principal, module, page, in.Name, in.Default)
		return err
	})
}

func (h *Handler) layoutApply(w http.ResponseWriter, r *http.Request, c Caller) {
	h.layoutWrite(w, r, c, nil, func(pages LayoutPages, module, page string) error {
		_, err := pages.ModuleApplySetup(r.Context(), c.Principal, module, page, domain.ID(r.PathValue("setup_id")))
		return err
	})
}

func (h *Handler) layoutDefault(w http.ResponseWriter, r *http.Request, c Caller) {
	h.layoutWrite(w, r, c, nil, func(pages LayoutPages, module, page string) error {
		_, err := pages.ModuleDefaultSetup(r.Context(), c.Principal, module, page, domain.ID(r.PathValue("setup_id")))
		return err
	})
}

func (h *Handler) layoutDelete(w http.ResponseWriter, r *http.Request, c Caller) {
	h.layoutWrite(w, r, c, nil, func(pages LayoutPages, module, page string) error {
		return pages.ModuleDeleteSetup(r.Context(), c.Principal, module, page, domain.ID(r.PathValue("setup_id")))
	})
}

func (h *Handler) layoutRename(w http.ResponseWriter, r *http.Request, c Caller) {
	var in struct {
		Name string `json:"name"`
	}
	h.layoutWrite(w, r, c, &in, func(pages LayoutPages, module, page string) error {
		_, err := pages.ModuleRenameSetup(r.Context(), c.Principal, module, page, in.Name, domain.ID(r.PathValue("setup_id")))
		return err
	})
}

func (h *Handler) layoutOverwrite(w http.ResponseWriter, r *http.Request, c Caller) {
	h.layoutWrite(w, r, c, nil, func(pages LayoutPages, module, page string) error {
		_, err := pages.ModuleOverwriteSetup(r.Context(), c.Principal, module, page, domain.ID(r.PathValue("setup_id")))
		return err
	})
}

func (h *Handler) layoutRole(w http.ResponseWriter, r *http.Request, c Caller) {
	var in struct {
		Role string `json:"role"`
	}
	h.layoutWrite(w, r, c, &in, func(pages LayoutPages, module, page string) error {
		_, err := pages.ModuleSetRoleLayout(r.Context(), c.Principal, module, page, in.Role)
		return err
	})
}

func (h *Handler) layoutReset(w http.ResponseWriter, r *http.Request, c Caller) {
	var in struct {
		SetupID domain.ID `json:"setup_id"`
	}
	h.layoutWrite(w, r, c, &in, func(pages LayoutPages, module, page string) error {
		_, err := pages.ModuleReset(r.Context(), c.Principal, module, page, in.SetupID)
		return err
	})
}

// layoutWrite reads the optional JSON body into in (an empty body leaves it zero), runs
// change and answers the arrangement.
func (h *Handler) layoutWrite(w http.ResponseWriter, r *http.Request, c Caller, in any, change func(LayoutPages, string, string) error) {
	pages, err := h.layouts()
	if err != nil {
		writeErr(w, err)
		return
	}
	module, page, err := layoutCall(r, c)
	if err != nil {
		writeErr(w, err)
		return
	}
	if in != nil {
		raw, err := io.ReadAll(io.LimitReader(r.Body, limits().MaxPackageBytes))
		if err != nil {
			writeErr(w, invalid("body", "the request body is unreadable"))
			return
		}
		if len(bytes.TrimSpace(raw)) > int(0) {
			r.Body = io.NopCloser(bytes.NewReader(raw))
			if err := decode(r, in); err != nil {
				writeErr(w, err)
				return
			}
		}
	}
	h.layoutAnswer(w, r, c, change(pages, module, page))
}
