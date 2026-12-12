package archive

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/opengits/worker-sidecar/internal/mdpat"
)

type Config struct {
	InternalToken            string
	DatabaseURL              string
	ArchiveRoot              string
	AssetsRoot               string
	EntryCapBytes            int64
	ArchiveDownloadTimeoutMs int
	GitHubAPIBase            string
	GitHubToken              string
	UserAgent                string
	StorageDriver            string
	StorageRoot              string
	StoragePublicBaseURL     string
	DefaultBranch            string
	RawBase                  string
	S3Endpoint               string
	S3Bucket                 string
	S3Region                 string
	S3AccessKeyID            string
	S3SecretAccessKey        string
	MinFreeDiskMB            int
}

func (c Config) ValidateStartup() error {
	if c.InternalToken == "" {
		return errors.New("INTERNAL_API_TOKEN is not set — refusing to start")
	}
	if c.DatabaseURL == "" {
		return errors.New("DATABASE_URL is not set — refusing to start")
	}
	return nil
}

var (
	pathSegmentRE = mdpat.PathSegmentRe
	shaRE         = mdpat.GitShaRe
)

func IsSafeSegment(seg string) bool {
	return pathSegmentRE.MatchString(seg) && seg != "." && seg != ".."
}

func isSafeSegment(seg string) bool {
	return IsSafeSegment(seg)
}

var errArchiveSkipped = errors.New("archive skipped (over cap)")

var errZipBombDetected = errors.New("zip bomb detected: decompression expansion ratio exceeded safe limit (30x)")

const ScopedMarkerFile = ".scoped_unpack"

const scopedMarkerFile = ScopedMarkerFile

var IgnoredPayloadExts = map[string]struct{}{
	".safetensors": {},
	".onnx":        {},
	".weights":     {},
	".pt":          {},
	".pth":         {},
	".h5":          {},
	".ckpt":        {},
	".gguf":        {},
	".tflite":      {},
	".iso":         {},
	".dmg":         {},
	".msi":         {},
	".exe":         {},
	".apk":         {},
	".ipa":         {},
	".tar":         {},
	".gz":          {},
	".zip":         {},
	".7z":          {},
	".rar":         {},
	".bz2":         {},
	".xz":          {},
	".mp4":         {},
	".avi":         {},
	".mov":         {},
	".webm":        {},
	".mkv":         {},
	".flv":         {},
	".mp3":         {},
	".wav":         {},
	".ogg":         {},
	".flac":        {},
}

type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

type timeBoxedErr struct{ cause error }

func (e timeBoxedErr) Error() string { return "time-boxed: " + e.cause.Error() }

type allowedFilesContextKey struct{}

func WithAllowedFiles(ctx context.Context, files map[string]bool) context.Context {
	if len(files) == 0 {
		return ctx
	}
	return context.WithValue(ctx, allowedFilesContextKey{}, files)
}

func AllowedFilesFromContext(ctx context.Context) map[string]bool {
	if f, ok := ctx.Value(allowedFilesContextKey{}).(map[string]bool); ok {
		return f
	}
	return nil
}

type invalidSegmentsErr struct{ msg string }

func (e invalidSegmentsErr) Error() string { return e.msg }

func IsInvalidSegments(err error) bool {
	var segErr invalidSegmentsErr
	return errors.As(err, &segErr)
}

func isInvalidSegments(err error) bool {
	return IsInvalidSegments(err)
}

func AssertSafeArchiveSegments(owner, repo, sha string) error {
	if !IsSafeSegment(owner) || !IsSafeSegment(repo) {
		return invalidSegmentsErr{msg: fmt.Sprintf("invalid owner/repo segment: %s/%s", owner, repo)}
	}
	if !shaRE.MatchString(sha) {
		return invalidSegmentsErr{msg: fmt.Sprintf("invalid sha segment: %s", sha)}
	}
	return nil
}

func assertSafeArchiveSegments(owner, repo, sha string) error {
	return AssertSafeArchiveSegments(owner, repo, sha)
}

type ArchiveMeta struct {
	Owner     string `json:"owner"`
	Repo      string `json:"repo"`
	Sha       string `json:"sha"`
	Size      int64  `json:"size"`
	Hits      int64  `json:"hits"`
	LastHitAt int64  `json:"lastHitAt"`
	CreatedAt int64  `json:"createdAt"`
	Compacted bool   `json:"compacted,omitempty"`
}

type MetaStore map[string]ArchiveMeta

// Share one MetaStoreManager per root path so concurrent ensure/sweep calls never clobber metadata.
var (
	metaStoreRegistryMu sync.Mutex
	metaStoreRegistry   = map[string]*MetaStoreManager{}
)

// Debounce metadata writes for 30s in memory before atomic rename so cache hits avoid lock-held disk I/O.
type MetaStoreManager struct {
	mu      sync.Mutex
	path    string
	store   MetaStore
	dirty   bool
	flushTk *time.Timer
}

type metaStore = MetaStoreManager

const metaFlushDebounce = 30 * time.Second

func NewMetaStore(storageRoot string) *MetaStoreManager {
	if storageRoot == "" {
		storageRoot = "storage/repos"
	}
	path := filepath.Join(storageRoot, "metadata.json")
	metaStoreRegistryMu.Lock()
	defer metaStoreRegistryMu.Unlock()
	if m, ok := metaStoreRegistry[path]; ok {
		return m
	}
	m := &MetaStoreManager{path: path}
	metaStoreRegistry[path] = m
	return m
}

func newMetaStore(storageRoot string) *metaStore {
	return NewMetaStore(storageRoot)
}

func (m *MetaStoreManager) Load() (MetaStore, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	store, err := m.loadLocked()
	if err != nil {
		return nil, err
	}
	cp := make(MetaStore, len(store))
	for k, v := range store {
		cp[k] = v
	}
	return cp, nil
}

func (m *MetaStoreManager) loadLocked() (MetaStore, error) {
	if m.store != nil {
		return m.store, nil
	}
	raw, err := os.ReadFile(m.path)
	if err != nil {
		if os.IsNotExist(err) {
			m.store = MetaStore{}
			return m.store, nil
		}
		return nil, err
	}
	var meta MetaStore
	if err := json.Unmarshal(raw, &meta); err != nil {
		meta = MetaStore{}
	}
	if meta == nil {
		meta = MetaStore{}
	}
	m.store = meta
	return m.store, nil
}

func (m *MetaStoreManager) load() (MetaStore, error) {
	return m.Load()
}

func (m *MetaStoreManager) Update(fn func(meta MetaStore) bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	meta, err := m.loadLocked()
	if err != nil {
		return err
	}
	if !fn(meta) {
		return nil
	}
	m.dirty = true
	if m.flushTk == nil {
		m.flushTk = time.AfterFunc(metaFlushDebounce, func() { _ = m.Flush() })
	}
	return nil
}

func (m *MetaStoreManager) update(fn func(meta MetaStore) bool) error {
	return m.Update(fn)
}

func (m *MetaStoreManager) Flush() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.flushLocked()
}

func (m *MetaStoreManager) flushLocked() error {
	if !m.dirty {
		return nil
	}
	if m.flushTk != nil {
		m.flushTk.Stop()
		m.flushTk = nil
	}
	raw, err := json.MarshalIndent(m.store, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(m.path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(m.path), "metadata.json.tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, m.path); err != nil {
		return err
	}
	m.dirty = false
	return nil
}
