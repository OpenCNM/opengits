package userinteraction

import (
	"errors"
	"net/http"
	"strings"

	"github.com/opengits/worker-sidecar/internal/platform/httpx"
)

func (h *Handler) HandleRepoPatch(w http.ResponseWriter, r *http.Request) {
	var req RepoPatchInput
	if !httpx.ReadJSON(w, r, &req, httpx.LimitLarge) {
		return
	}
	if strings.TrimSpace(req.ID) == "" {
		httpx.Error(w, http.StatusBadRequest, "id is required")
		return
	}
	if h == nil || h.store == nil {
		httpx.Error(w, http.StatusInternalServerError, "store is not available")
		return
	}

	patched, err := h.store.PatchRepo(r.Context(), req)
	if err != nil {
		if errors.Is(err, ErrRepositoryNotFound) {
			httpx.Error(w, http.StatusNotFound, "repository not found")
			return
		}
		httpx.Error(w, http.StatusInternalServerError, err.Error())
		return
	}
	if patched && req.touchesCachedReadViews() {
		h.notifyRepoChanged(RepoChange{RepositoryID: req.ID})
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"patched": patched,
	})
}

func (h *Handler) HandleRepoPublish(w http.ResponseWriter, r *http.Request) {
	var req RepoPublishInput
	if !httpx.ReadJSON(w, r, &req, httpx.LimitLarge) {
		return
	}
	if strings.TrimSpace(req.ID) == "" || strings.TrimSpace(req.PublisherUserID) == "" {
		httpx.Error(w, http.StatusBadRequest, "id and publisherUserId are required")
		return
	}
	if h == nil || h.store == nil {
		httpx.Error(w, http.StatusInternalServerError, "store is not available")
		return
	}

	res, err := h.store.PublishRepo(r.Context(), req)
	if err != nil {
		if errors.Is(err, ErrRepositoryNotFound) {
			httpx.Error(w, http.StatusNotFound, "repository not found")
			return
		}
		if errors.Is(err, ErrRepoStateConflict) || errors.Is(err, ErrPublishContentChanged) {
			httpx.Error(w, http.StatusConflict, err.Error())
			return
		}
		httpx.Error(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !res.AlreadyApproved {
		h.notifyRepoChanged(RepoChange{RepositoryID: req.ID})
	}
	httpx.WriteJSON(w, http.StatusOK, res)
}

func (h *Handler) HandleRepoBatchPatch(w http.ResponseWriter, r *http.Request) {
	var req RepoBatchPatchInput
	if !httpx.ReadJSON(w, r, &req, httpx.LimitMedium) {
		return
	}
	if len(req.IDs) == 0 {
		httpx.WriteJSON(w, http.StatusOK, map[string]any{
			"ok":      true,
			"updated": 0,
		})
		return
	}
	if h == nil || h.store == nil {
		httpx.Error(w, http.StatusInternalServerError, "store is not available")
		return
	}

	count, err := h.store.BatchPatchRepos(r.Context(), req)
	if err != nil {
		httpx.Error(w, http.StatusInternalServerError, err.Error())
		return
	}
	if count > 0 && req.McpStatus != nil {
		// The MCP gate reads the cached status, so a pause or resume must take effect at once.
		for _, id := range req.IDs {
			h.notifyRepoChanged(RepoChange{RepositoryID: id})
		}
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"updated": count,
	})
}

func (h *Handler) HandleRepoIncrement(w http.ResponseWriter, r *http.Request) {
	var req RepoIncrementInput
	if !httpx.ReadJSON(w, r, &req, httpx.LimitSmall) {
		return
	}
	if h == nil || h.store == nil {
		httpx.Error(w, http.StatusInternalServerError, "store is not available")
		return
	}

	res, err := h.store.IncrementRepoCounters(r.Context(), req)
	if err != nil {
		httpx.Error(w, http.StatusInternalServerError, err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, res)
}

// deletedRepoChange names what a delete removed: by ID when the caller gave one, by owner/repo
// otherwise, which is all the cached views keyed by name can be matched against.
func deletedRepoChange(req RepoDeleteInput) RepoChange {
	if req.ID != nil && strings.TrimSpace(*req.ID) != "" {
		return RepoChange{RepositoryID: strings.TrimSpace(*req.ID)}
	}
	owner, repo := "", ""
	if req.Owner != nil {
		owner = *req.Owner
	}
	if req.Repo != nil {
		repo = *req.Repo
	}
	return RepoChange{Owner: owner, Repo: repo}
}

func (h *Handler) HandleRepoDelete(w http.ResponseWriter, r *http.Request) {
	var req RepoDeleteInput
	if !httpx.ReadJSON(w, r, &req, httpx.LimitSmall) {
		return
	}
	if h == nil || h.store == nil {
		httpx.Error(w, http.StatusInternalServerError, "store is not available")
		return
	}

	count, err := h.store.DeleteRepo(r.Context(), req)
	if err != nil {
		httpx.Error(w, http.StatusInternalServerError, err.Error())
		return
	}
	if count > 0 {
		h.notifyRepoChanged(deletedRepoChange(req))
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"deleted": count,
	})
}

func (h *Handler) HandleRepoUnpublish(w http.ResponseWriter, r *http.Request) {
	var req RepoUnpublishInput
	if !httpx.ReadJSON(w, r, &req, httpx.LimitSmall) {
		return
	}
	if strings.TrimSpace(req.ID) == "" {
		httpx.Error(w, http.StatusBadRequest, "id is required")
		return
	}
	if h == nil || h.store == nil {
		httpx.Error(w, http.StatusInternalServerError, "store is not available")
		return
	}

	res, err := h.store.UnpublishRepo(r.Context(), req)
	if err != nil {
		if errors.Is(err, ErrRepositoryNotFound) {
			httpx.Error(w, http.StatusNotFound, "repository not found")
			return
		}
		if strings.Contains(err.Error(), "not public") || strings.Contains(err.Error(), "already private") {
			httpx.Error(w, http.StatusBadRequest, err.Error())
			return
		}
		httpx.Error(w, http.StatusInternalServerError, err.Error())
		return
	}
	h.notifyRepoChanged(RepoChange{RepositoryID: req.ID})
	httpx.WriteJSON(w, http.StatusOK, res)
}

func (h *Handler) HandleRepoPromoteEdition(w http.ResponseWriter, r *http.Request) {
	var req RepoPromoteEditionInput
	if !httpx.ReadJSON(w, r, &req, httpx.LimitSmall) {
		return
	}
	if strings.TrimSpace(req.ID) == "" {
		httpx.Error(w, http.StatusBadRequest, "id is required")
		return
	}
	if h == nil || h.store == nil {
		httpx.Error(w, http.StatusInternalServerError, "store is not available")
		return
	}

	res, err := h.store.PromoteEditionRepo(r.Context(), req)
	if err != nil {
		if errors.Is(err, ErrRepositoryNotFound) {
			httpx.Error(w, http.StatusNotFound, "repository not found")
			return
		}
		if errors.Is(err, ErrPromoteNotApproved) ||
			errors.Is(err, ErrPromoteSafetyFlagged) ||
			errors.Is(err, ErrPromoteLicenseBlocked) ||
			strings.Contains(err.Error(), "already the default edition") {
			httpx.Error(w, http.StatusBadRequest, err.Error())
			return
		}
		httpx.Error(w, http.StatusInternalServerError, err.Error())
		return
	}
	h.notifyRepoChanged(RepoChange{RepositoryID: res.PromotedRepoID})
	h.notifyRepoChanged(RepoChange{RepositoryID: res.OldDefaultRepoID})
	httpx.WriteJSON(w, http.StatusOK, res)
}

func (h *Handler) HandleContentReportCreate(w http.ResponseWriter, r *http.Request) {
	var req ContentReportCreateInput
	if !httpx.ReadJSON(w, r, &req, httpx.LimitSmall) {
		return
	}
	if strings.TrimSpace(req.RepositoryID) == "" || strings.TrimSpace(req.ReporterID) == "" || strings.TrimSpace(req.Reason) == "" {
		httpx.Error(w, http.StatusBadRequest, "repositoryId, reporterId and reason are required")
		return
	}
	if h == nil || h.store == nil {
		httpx.Error(w, http.StatusInternalServerError, "store is not available")
		return
	}

	res, err := h.store.CreateContentReport(r.Context(), req)
	if err != nil {
		httpx.Error(w, http.StatusInternalServerError, err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, res)
}
