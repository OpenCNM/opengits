package archive

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/opengits/worker-sidecar/internal/platform/httpx"
	"github.com/opengits/worker-sidecar/internal/transform"
)

func init() {
	// Register SVG MIME explicitly for minimal distroless/scratch images lacking /etc/mime.types.
	_ = mime.AddExtensionType(".svg", "image/svg+xml")
	_ = mime.AddExtensionType(".webp", "image/webp")
	_ = mime.AddExtensionType(".avif", "image/avif")
	_ = mime.AddExtensionType(".ico", "image/x-icon")
	_ = mime.AddExtensionType(".mp4", "video/mp4")
	_ = mime.AddExtensionType(".webm", "video/webm")
	_ = mime.AddExtensionType(".mp3", "audio/mpeg")
	_ = mime.AddExtensionType(".wav", "audio/wav")
	_ = mime.AddExtensionType(".woff", "font/woff")
	_ = mime.AddExtensionType(".woff2", "font/woff2")
	_ = mime.AddExtensionType(".ttf", "font/ttf")
}

var errAssetNotFound = errors.New("asset not found upstream")

func (h *Handler) HandleAssetServe(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		httpx.Error(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	owner := r.URL.Query().Get("owner")
	repo := r.URL.Query().Get("repo")
	pathParam := r.URL.Query().Get("path")
	sha := r.URL.Query().Get("sha")
	branch := r.URL.Query().Get("branch")

	// Guard owner/repo segments against path traversal; BOLA enforcement lives upstream.
	if !IsSafeSegment(owner) || !IsSafeSegment(repo) {
		httpx.Error(w, http.StatusBadRequest, "invalid owner or repo segment")
		return
	}

	if pathParam == "" || strings.HasPrefix(pathParam, "/") || strings.HasPrefix(pathParam, "\\") || strings.Contains(pathParam, "\\") {
		httpx.Error(w, http.StatusBadRequest, "invalid asset path: must be a relative path without backslashes")
		return
	}

	if !transform.IsSafeRelativePath(pathParam) {
		httpx.Error(w, http.StatusBadRequest, "invalid asset path")
		return
	}

	cleanPath := path.Clean(pathParam)
	if cleanPath == "." || cleanPath == ".." || strings.HasPrefix(cleanPath, "..") || strings.HasPrefix(cleanPath, "/") {
		httpx.Error(w, http.StatusBadRequest, "path traversal detected")
		return
	}

	if cleanPath == "api/assets" || strings.HasPrefix(cleanPath, "api/assets/") {
		httpx.Error(w, http.StatusBadRequest, "invalid asset self-nesting path")
		return
	}

	assetsRoot := h.cfg.AssetsRoot
	if assetsRoot == "" {
		assetsRoot = "storage/assets"
	}
	localAssetPath := filepath.Join(assetsRoot, owner, repo, filepath.FromSlash(cleanPath))
	relAssets, err := filepath.Rel(assetsRoot, localAssetPath)
	if err != nil || strings.HasPrefix(relAssets, "..") || relAssets == "." {
		httpx.Error(w, http.StatusBadRequest, "invalid asset path traversal")
		return
	}

	if st, err := os.Stat(localAssetPath); err == nil && !st.IsDir() {
		serveAssetFile(w, r, localAssetPath)
		return
	}

	key := fmt.Sprintf("%s/%s/%s", owner, repo, cleanPath)
	assetsKey := fmt.Sprintf("assets/%s/%s/%s", owner, repo, cleanPath)

	if h.cfg.StorageDriver == "s3" && h.assets != nil && h.cfg.StoragePublicBaseURL != "" {
		targetKey := key
		exists, err := h.assets.Exists(r.Context(), key)
		if err != nil || !exists {
			if existsAssets, errAssets := h.assets.Exists(r.Context(), assetsKey); errAssets == nil && existsAssets {
				exists = true
				targetKey = assetsKey
			}
		}
		if exists {
			targetURL := fmt.Sprintf("%s/%s", strings.TrimRight(h.cfg.StoragePublicBaseURL, "/"), targetKey)
			w.Header().Set("Location", targetURL)
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			w.WriteHeader(http.StatusFound)
			return
		}
	}

	ref := sha
	if ref == "" || !shaRE.MatchString(ref) {
		ref = branch
	}
	if ref == "" || !transform.IsSafeBranch(ref) {
		ref = h.cfg.DefaultBranch
	}
	if ref == "" {
		ref = "main"
	}

	sfKey := fmt.Sprintf("%s/%s/%s/%s", owner, repo, ref, cleanPath)
	_, sfErr, _ := h.assetSF.Do(sfKey, func() (any, error) {
		if st, err := os.Stat(localAssetPath); err == nil && !st.IsDir() {
			return nil, nil
		}

		if h.tryFetchFromS3(key, assetsKey, localAssetPath) {
			return nil, nil
		}

		if h.tryServeFromArchive(owner, repo, sha, cleanPath, localAssetPath, key) {
			return nil, nil
		}

		rawBase := h.cfg.RawBase
		if rawBase == "" {
			rawBase = "https://raw.githubusercontent.com"
		}
		u, err := url.Parse(rawBase)
		if err != nil {
			return nil, fmt.Errorf("invalid rawBase url: %w", err)
		}
		u.Path = path.Join(u.Path, owner, repo, ref, cleanPath)
		rawURL := u.String()

		fetchCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()

		fetchReq, err := http.NewRequestWithContext(fetchCtx, http.MethodGet, rawURL, nil)
		if err != nil {
			return nil, fmt.Errorf("failed to create upstream raw request: %w", err)
		}
		userAgent := h.cfg.UserAgent
		if userAgent == "" {
			userAgent = "OpenGits-Engine/1.0"
		}
		fetchReq.Header.Set("User-Agent", userAgent)
		if h.cfg.GitHubToken != "" {
			fetchReq.Header.Set("Authorization", "Bearer "+h.cfg.GitHubToken)
		}

		client := h.assetClient
		if client == nil {
			client = &http.Client{Timeout: 30 * time.Second}
		}

		resp, err := client.Do(fetchReq)
		if err != nil {
			return nil, fmt.Errorf("failed to fetch remote raw asset: %w", err)
		}
		defer resp.Body.Close()

		if resp.StatusCode == http.StatusNotFound {
			return nil, errAssetNotFound
		}
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("upstream returned status %d", resp.StatusCode)
		}

		if resp.ContentLength > maxAssetBytes {
			return nil, fmt.Errorf("%w: upstream reports %d bytes", ErrAssetTooLarge, resp.ContentLength)
		}

		// Stream remote assets directly to atomic temp files without full heap buffering.
		if _, err := atomicWriteStreamAssetFile(localAssetPath, resp.Body, maxAssetBytes); err != nil {
			if errors.Is(err, ErrAssetTooLarge) {
				return nil, err
			}
			return nil, fmt.Errorf("failed to cache asset locally: %w", err)
		}

		h.mirrorToS3IfConfigured(key, localAssetPath)

		return nil, nil
	})

	if errors.Is(sfErr, errAssetNotFound) {
		httpx.Error(w, http.StatusNotFound, "asset not found upstream")
		return
	}
	if errors.Is(sfErr, ErrAssetTooLarge) {
		httpx.Error(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("asset exceeds the maximum size of %d bytes", maxAssetBytes))
		return
	}
	if sfErr != nil {
		httpx.Error(w, http.StatusBadGateway, fmt.Sprintf("failed to fetch asset: %v", sfErr))
		return
	}

	serveAssetFile(w, r, localAssetPath)
}

func serveAssetFile(w http.ResponseWriter, r *http.Request, filePath string) {
	st, err := os.Stat(filePath)
	if err != nil || st.IsDir() {
		httpx.Error(w, http.StatusNotFound, "asset not found")
		return
	}
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	http.ServeFile(w, r, filePath)
}

// maxAssetBytes is the one size limit for an asset fetched from upstream or object storage.
var maxAssetBytes int64 = 64 << 20

// ErrAssetTooLarge reports an asset over maxAssetBytes. Such an asset is refused as a whole: cutting
// it at the limit would cache, mirror and serve a truncated file under immutable caching.
var ErrAssetTooLarge = errors.New("asset exceeds the maximum size")

// copyAssetFileAtomic copies a file that is already on disk, which is served whole whatever its size.
func copyAssetFileAtomic(src, dest string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	_, err = atomicWriteStreamAssetFile(dest, in, 0)
	return err
}

// atomicWriteStreamAssetFile streams r into dest through a temporary file. At most maxBytes are
// written when it is positive, and a longer stream is ErrAssetTooLarge with dest left untouched.
func atomicWriteStreamAssetFile(dest string, r io.Reader, maxBytes int64) (int64, error) {
	dir := filepath.Dir(dest)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return 0, err
	}
	tmp, err := os.CreateTemp(dir, "asset-tmp-*")
	if err != nil {
		return 0, err
	}
	tmpName := tmp.Name()
	defer func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}()

	if maxBytes > 0 {
		// One byte of slack tells "exactly at the limit" apart from "over it".
		r = io.LimitReader(r, maxBytes+1)
	}
	n, err := io.Copy(tmp, r)
	if err != nil {
		return n, err
	}
	if maxBytes > 0 && n > maxBytes {
		return n, fmt.Errorf("%w of %d bytes", ErrAssetTooLarge, maxBytes)
	}
	if err := tmp.Sync(); err != nil {
		return n, err
	}
	if err := tmp.Close(); err != nil {
		return n, err
	}
	if err := os.Rename(tmpName, dest); err != nil {
		return n, err
	}
	return n, nil
}

func (h *Handler) tryFetchFromS3(key, assetsKey, localAssetPath string) bool {
	if h.cfg.StorageDriver != "s3" || h.assets == nil {
		return false
	}
	s3Ctx, s3Cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer s3Cancel()

	targetKey := key
	exists, err := h.assets.Exists(s3Ctx, key)
	if err != nil || !exists {
		existsAssets, errAssets := h.assets.Exists(s3Ctx, assetsKey)
		if errAssets != nil || !existsAssets {
			return false
		}
		targetKey = assetsKey
	}

	if ss, ok := h.assets.(StreamingAssetStore); ok {
		rc, err := ss.GetStream(s3Ctx, targetKey)
		if err != nil {
			return false
		}
		defer rc.Close()
		_, err = atomicWriteStreamAssetFile(localAssetPath, rc, maxAssetBytes)
		return err == nil
	}

	data, err := h.assets.Get(s3Ctx, targetKey)
	if err != nil {
		return false
	}
	_, err = atomicWriteStreamAssetFile(localAssetPath, bytes.NewReader(data), 0)
	return err == nil
}

func (h *Handler) tryServeFromArchive(owner, repo, archiveSha, cleanPath, localAssetPath, key string) bool {
	if archiveSha == "" || !shaRE.MatchString(archiveSha) {
		return false
	}
	archiveRoot := h.cfg.ArchiveRoot
	if archiveRoot == "" {
		archiveRoot = "storage/repos"
	}
	archiveDir := ArchiveDirFor(archiveRoot, owner, repo, archiveSha)
	archiveFilePath := filepath.Join(archiveDir, filepath.FromSlash(cleanPath))
	relArchive, err := filepath.Rel(archiveDir, archiveFilePath)
	if err != nil || strings.HasPrefix(relArchive, "..") {
		return false
	}
	st, err := os.Stat(archiveFilePath)
	if err != nil || st.IsDir() {
		return false
	}
	if err := copyAssetFileAtomic(archiveFilePath, localAssetPath); err != nil {
		return false
	}
	h.mirrorToS3IfConfigured(key, localAssetPath)
	return true
}

func (h *Handler) mirrorToS3IfConfigured(key, localAssetPath string) {
	if h.cfg.StorageDriver != "s3" || h.assets == nil {
		return
	}
	putCtx, putCancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer putCancel()
	if ss, ok := h.assets.(StreamingAssetStore); ok {
		f, err := os.Open(localAssetPath)
		if err != nil {
			return
		}
		defer f.Close()
		st, err := f.Stat()
		if err != nil || st.IsDir() {
			return
		}
		_ = ss.PutReader(putCtx, key, f, st.Size())
		return
	}
	data, err := os.ReadFile(localAssetPath)
	if err != nil {
		return
	}
	_ = h.assets.Put(putCtx, key, data)
}
