package userinteraction

type Handler struct {
	store         Store
	onResume      func()
	onUserRevoked func(userID string)
	onRepoChanged func(repoID string)
}

func NewHandler(store Store) *Handler {
	return &Handler{store: store}
}

func (h *Handler) SetOnResume(fn func()) {
	h.onResume = fn
}

func (h *Handler) SetOnUserRevoked(fn func(userID string)) {
	h.onUserRevoked = fn
}

func (h *Handler) SetOnRepoChanged(fn func(repoID string)) {
	h.onRepoChanged = fn
}

func (h *Handler) notifyUserRevoked(userID string) {
	if h != nil && h.onUserRevoked != nil && userID != "" {
		h.onUserRevoked(userID)
	}
}

func (h *Handler) notifyRepoChanged(repoID string) {
	if h != nil && h.onRepoChanged != nil && repoID != "" {
		h.onRepoChanged(repoID)
	}
}
