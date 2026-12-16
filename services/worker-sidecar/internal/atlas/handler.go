package atlas

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/opengits/worker-sidecar/internal/platform/httpx"
)

type UpsertRequest struct {
	Owner string `json:"owner"`
	Repo  string `json:"repo"`
	Nodes []Node `json:"nodes"`
}

type DeleteRequest struct {
	ID string `json:"id"`
}

type Handler struct {
	store     Store
	onUpdated func(owner, repo string)
}

func NewHandler(store Store, onUpdated func(owner, repo string)) *Handler {
	return &Handler{store: store, onUpdated: onUpdated}
}

// ClampAutomatedNodes caps both node and subgroup confidence at ConfidenceVerified so automated
// /v1/atlas/upsert callers can never forge L3_CURATED locks at either level.
func ClampAutomatedNodes(nodes []Node) []Node {
	out := make([]Node, 0, len(nodes))
	for _, n := range nodes {
		if n.Confidence >= ConfidenceCurated {
			n.Confidence = ConfidenceVerified
		}
		if len(n.SubGroups) > 0 {
			sgs := make([]SubGroup, len(n.SubGroups))
			for i, sg := range n.SubGroups {
				if sg.Confidence >= ConfidenceCurated {
					sg.Confidence = ConfidenceVerified
				}
				sgs[i] = sg
			}
			n.SubGroups = sgs
		}
		out = append(out, n)
	}
	return out
}

func (h *Handler) HandleUpsert(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.store == nil {
		httpx.WriteJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "atlas store unavailable"})
		return
	}
	var req UpsertRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpx.WriteJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid json payload"})
		return
	}
	owner, repo := NormalizeOwnerRepo(req.Owner, req.Repo)
	if owner == "" || repo == "" || IsWebDocOwner(owner) || len(req.Nodes) == 0 {
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "upserted": 0})
		return
	}
	sanitized := ClampAutomatedNodes(req.Nodes)
	if err := h.store.MergeAndUpsertNodes(r.Context(), owner, repo, sanitized); err != nil {
		httpx.WriteJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	if h.onUpdated != nil {
		h.onUpdated(owner, repo)
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "upserted": len(sanitized)})
}

func (h *Handler) HandleCurate(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.store == nil {
		httpx.WriteJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "atlas store unavailable"})
		return
	}
	var patch CuratePatch
	if err := json.NewDecoder(r.Body).Decode(&patch); err != nil {
		httpx.WriteJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid json payload"})
		return
	}
	if strings.TrimSpace(patch.ID) == "" {
		httpx.WriteJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "id is required"})
		return
	}
	if patch.Responsibility != nil && strings.TrimSpace(*patch.Responsibility) == "" {
		httpx.WriteJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": ErrInvalidCurateInput.Error()})
		return
	}
	node, err := h.store.CurateNode(r.Context(), patch)
	if errors.Is(err, ErrInvalidCurateInput) {
		httpx.WriteJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	if errors.Is(err, ErrNodeNotFound) {
		httpx.WriteJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "atlas node not found"})
		return
	}
	if err != nil {
		httpx.WriteJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	if h.onUpdated != nil && node != nil {
		h.onUpdated(node.Owner, node.Repo)
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "node": node})
}

func (h *Handler) HandleDelete(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.store == nil {
		httpx.WriteJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "atlas store unavailable"})
		return
	}
	var req DeleteRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpx.WriteJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid json payload"})
		return
	}
	owner, repo, err := h.store.DeleteNodeByID(r.Context(), req.ID)
	if errors.Is(err, ErrNodeNotFound) {
		httpx.WriteJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "atlas node not found"})
		return
	}
	if err != nil {
		httpx.WriteJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	if h.onUpdated != nil && owner != "" && repo != "" {
		h.onUpdated(owner, repo)
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
}
