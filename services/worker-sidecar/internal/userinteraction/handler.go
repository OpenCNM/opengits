package userinteraction

// RepoChange names the repository a write touched. A write passes every identifier it knows: most
// know only the repository ID, a delete by owner/repo knows only the pair.
type RepoChange struct {
	RepositoryID string
	Owner        string
	Repo         string
}

type Handler struct {
	store              Store
	onResume           func()
	onUserRevoked      func(userID string)
	onRepoChanged      func(RepoChange)
	onBookshelfChanged func(userID string)
	onBundleChanged    func()
	onTokensRevoked    func(userID string)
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

// SetOnRepoChanged registers the subscriber told about every write that changes a repository's
// visibility, status, documents or editions. Cached read views of the repository are only as fresh as
// these announcements.
func (h *Handler) SetOnRepoChanged(fn func(RepoChange)) {
	h.onRepoChanged = fn
}

// SetOnBookshelfChanged registers the subscriber told about every write to a user's saved repositories.
func (h *Handler) SetOnBookshelfChanged(fn func(userID string)) {
	h.onBookshelfChanged = fn
}

// SetOnBundleChanged registers the subscriber told about every write to a bundle.
func (h *Handler) SetOnBundleChanged(fn func()) {
	h.onBundleChanged = fn
}

// SetOnTokensRevoked registers the subscriber told about every API token revocation, named by the
// user whose tokens were revoked.
func (h *Handler) SetOnTokensRevoked(fn func(userID string)) {
	h.onTokensRevoked = fn
}

func (h *Handler) notifyUserRevoked(userID string) {
	if h != nil && h.onUserRevoked != nil && userID != "" {
		h.onUserRevoked(userID)
	}
}

func (h *Handler) notifyRepoChanged(change RepoChange) {
	if h == nil || h.onRepoChanged == nil || (change.RepositoryID == "" && (change.Owner == "" || change.Repo == "")) {
		return
	}
	h.onRepoChanged(change)
}

func (h *Handler) notifyTokensRevoked(userID string) {
	if h != nil && userID != "" && h.onTokensRevoked != nil {
		h.onTokensRevoked(userID)
	}
}

func (h *Handler) notifyBundleChanged() {
	if h != nil && h.onBundleChanged != nil {
		h.onBundleChanged()
	}
}

func (h *Handler) notifyBookshelfChanged(userID string) {
	if h != nil && h.onBookshelfChanged != nil && userID != "" {
		h.onBookshelfChanged(userID)
	}
}
