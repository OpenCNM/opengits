package archive

import (
	"context"
	"errors"
	"fmt"
	"log"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type EnsureService struct {
	cfg                Config
	meta               *MetaStoreManager
	http               *http.Client
	mu                 sync.Mutex
	calls              map[string]*archiveCall
	timedOut           map[string]time.Time
	timedOutCaps       map[string]int64
	lastTimedOutSweep  time.Time
	startupOnce        sync.Once
	activeKeysProvider func(ctx context.Context) map[string]bool
}

type ArchiveEnsureService = EnsureService

type archiveCall struct {
	done      chan struct{}
	dir       string
	fromCache bool
	err       error
	mu        sync.Mutex
	callbacks []ProgressCallback
}

func (c *archiveCall) addCallback(cb ProgressCallback) {
	if cb == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.callbacks = append(c.callbacks, cb)
}

func (c *archiveCall) broadcast(p Progress) {
	c.mu.Lock()
	if len(c.callbacks) == 0 {
		c.mu.Unlock()
		return
	}
	cbs := make([]ProgressCallback, len(c.callbacks))
	copy(cbs, c.callbacks)
	c.mu.Unlock()
	for _, cb := range cbs {
		if cb == nil {
			continue
		}
		func() {
			defer func() {
				_ = recover()
			}()
			cb(p)
		}()
	}
}

const (
	archiveTimeoutMemo    = 5 * time.Minute
	maxTimedOutEntries    = 2048
	timedOutSweepInterval = 1 * time.Minute
)

// Use MaxInt64 sentinel cap for zip-bomb hits so wider quota retries remain blocked within the memo window.
const zipBombSentinelCap = int64(math.MaxInt64)

func NewEnsureService(cfg Config) *EnsureService {
	root := cfg.ArchiveRoot
	if root == "" {
		root = "storage/repos"
		cfg.ArchiveRoot = root
	}
	if cfg.EntryCapBytes <= 0 {
		cfg.EntryCapBytes = 50 * 1024 * 1024
	}
	if cfg.ArchiveDownloadTimeoutMs <= 0 {
		cfg.ArchiveDownloadTimeoutMs = 60000
	}
	if cfg.MinFreeDiskMB <= 0 {
		cfg.MinFreeDiskMB = ReadMinFreeDiskMB()
	}
	if cfg.GitHubAPIBase == "" {
		cfg.GitHubAPIBase = "https://api.github.com"
	}
	if cfg.UserAgent == "" {
		cfg.UserAgent = "worker-sidecar"
	}
	return &EnsureService{
		cfg:      cfg,
		meta:     NewMetaStore(root),
		calls:    make(map[string]*archiveCall),
		timedOut: make(map[string]time.Time),
		http: &http.Client{
			Transport: &http.Transport{
				MaxIdleConns:       10,
				IdleConnTimeout:    90 * time.Second,
				DisableCompression: true,
			},
		},
	}
}

func (s *EnsureService) FlushMeta() { _ = s.meta.Flush() }

func (s *EnsureService) SetActiveKeysProvider(fn func(ctx context.Context) map[string]bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.activeKeysProvider = fn
}

func (s *EnsureService) Ensure(ctx context.Context, owner, repo, sha string, sizeHintBytes int64, token string) (string, bool, error) {
	return s.EnsureWithCap(ctx, owner, repo, sha, sizeHintBytes, token, 0)
}

func (s *EnsureService) EnsureWithProgress(ctx context.Context, owner, repo, sha string, sizeHintBytes int64, token string, maxCapBytes int64, onProgress ProgressCallback, prefixScope ...string) (string, bool, error) {
	if onProgress != nil {
		ctx = WithProgress(ctx, onProgress)
	}
	return s.EnsureWithCap(ctx, owner, repo, sha, sizeHintBytes, token, maxCapBytes, prefixScope...)
}

func (s *EnsureService) EnsureWithCap(ctx context.Context, owner, repo, sha string, sizeHintBytes int64, token string, maxCapBytes int64, prefixScope ...string) (string, bool, error) {
	s.startupOnce.Do(func() {
		s.cleanupOrphanTmpDirs()
		s.normalizeLegacyCaseDirs()
	})

	if err := AssertSafeArchiveSegments(owner, repo, sha); err != nil {
		return "", false, err
	}

	var scope string
	if len(prefixScope) > 0 {
		scope = strings.Trim(filepath.ToSlash(prefixScope[0]), "/ ")
	}

	effectiveCap := maxCapBytes
	if effectiveCap <= 0 {
		effectiveCap = s.cfg.EntryCapBytes
	}

	cb := ProgressFromContext(ctx)
	allowedFiles := AllowedFilesFromContext(ctx)
	key := archiveKeyWithAllowed(owner, repo, sha, scope, allowedFiles)

	s.mu.Lock()
	now := time.Now()
	if now.Sub(s.lastTimedOutSweep) >= timedOutSweepInterval {
		s.sweepTimedOutLocked(now)
	}
	if ts, ok := s.timedOut[key]; ok {
		if now.Sub(ts) < archiveTimeoutMemo {
			skippedCap := s.timedOutCaps[key]
			if skippedCap == 0 || effectiveCap <= skippedCap {
				s.mu.Unlock()
				return "", false, nil
			}
		} else {
			delete(s.timedOut, key)
			delete(s.timedOutCaps, key)
		}
	}
	fullKey := archiveKey(owner, repo, sha)
	if scope != "" || len(allowedFiles) > 0 {
		if pendingFull, ok := s.calls[fullKey]; ok {
			if cb != nil {
				pendingFull.addCallback(cb)
			}
			s.mu.Unlock()
			select {
			case <-pendingFull.done:
				return pendingFull.dir, pendingFull.fromCache, pendingFull.err
			case <-ctx.Done():
				return "", false, ctx.Err()
			}
		}
	}
	if pending, ok := s.calls[key]; ok {
		if cb != nil {
			pending.addCallback(cb)
		}
		s.mu.Unlock()
		select {
		case <-pending.done:
			return pending.dir, pending.fromCache, pending.err
		case <-ctx.Done():
			return "", false, ctx.Err()
		}
	}
	c := &archiveCall{done: make(chan struct{})}
	if cb != nil {
		c.addCallback(cb)
	}
	s.calls[key] = c
	s.mu.Unlock()

	defer func() {
		s.mu.Lock()
		delete(s.calls, key)
		s.mu.Unlock()
		close(c.done)
	}()

	dir, fromCache, err := s.ensureSlow(ctx, owner, repo, sha, sizeHintBytes, token, maxCapBytes, scope, c.broadcast)
	if err == nil {
		if dir == "" {
			s.mu.Lock()
			s.recordTimedOutLocked(key, time.Now(), effectiveCap)
			s.mu.Unlock()
			c.dir, c.fromCache, c.err = "", false, nil
			return "", false, nil
		}
		s.mu.Lock()
		delete(s.timedOut, key)
		delete(s.timedOutCaps, key)
		s.mu.Unlock()
	} else if errors.Is(err, errZipBombDetected) {
		s.mu.Lock()
		s.recordTimedOutLocked(key, time.Now(), zipBombSentinelCap)
		s.mu.Unlock()
		c.dir, c.fromCache, c.err = "", false, nil
		return "", false, nil
	} else {
		var tb timeBoxedErr
		if errors.As(err, &tb) {
			if errors.Is(tb.cause, context.DeadlineExceeded) {
				s.mu.Lock()
				s.recordTimedOutLocked(key, time.Now(), 0)
				s.mu.Unlock()
				c.dir, c.fromCache, c.err = "", false, nil
				return "", false, nil
			}
			c.dir, c.fromCache, c.err = "", false, tb.cause
			return "", false, tb.cause
		}
	}
	c.dir, c.fromCache, c.err = dir, fromCache, err
	return dir, fromCache, err
}

func (s *EnsureService) sweepTimedOutLocked(now time.Time) int {
	s.lastTimedOutSweep = now
	purged := 0
	for k, ts := range s.timedOut {
		if now.Sub(ts) >= archiveTimeoutMemo {
			delete(s.timedOut, k)
			delete(s.timedOutCaps, k)
			purged++
		}
	}
	return purged
}

func (s *EnsureService) recordTimedOutLocked(key string, now time.Time, capLimit int64) {
	limit := capLimit
	if s.timedOut == nil {
		s.timedOut = make(map[string]time.Time)
	}
	if s.timedOutCaps == nil {
		s.timedOutCaps = make(map[string]int64)
	}
	if len(s.timedOut) >= maxTimedOutEntries || now.Sub(s.lastTimedOutSweep) >= timedOutSweepInterval {
		s.sweepTimedOutLocked(now)
	}
	for len(s.timedOut) >= maxTimedOutEntries {
		var oldestKey string
		var oldestTime time.Time
		first := true
		for k, ts := range s.timedOut {
			if first || ts.Before(oldestTime) {
				oldestKey = k
				oldestTime = ts
				first = false
			}
		}
		if oldestKey == "" {
			break
		}
		delete(s.timedOut, oldestKey)
		delete(s.timedOutCaps, oldestKey)
	}
	s.timedOut[key] = now
	if limit > 0 {
		s.timedOutCaps[key] = limit
	} else {
		delete(s.timedOutCaps, key)
	}
}

func (s *EnsureService) ArchiveDirFor(owner, repo, sha string) (string, error) {
	if err := AssertSafeArchiveSegments(owner, repo, sha); err != nil {
		return "", err
	}
	root := s.cfg.ArchiveRoot
	if root == "" {
		root = "storage/repos"
	}
	return ArchiveDirFor(root, owner, repo, sha), nil
}

func (s *EnsureService) archiveDirFor(owner, repo, sha string) (string, error) {
	return s.ArchiveDirFor(owner, repo, sha)
}

func (s *EnsureService) ensureSlow(ctx context.Context, owner, repo, sha string, sizeHintBytes int64, token string, maxCapBytes int64, scope string, onProgress ProgressCallback) (string, bool, error) {
	finalDir, err := s.ArchiveDirFor(owner, repo, sha)
	if err != nil {
		return "", false, err
	}

	allowedFiles := AllowedFilesFromContext(ctx)
	if st, err := os.Stat(finalDir); err == nil && st.IsDir() {
		if isArchiveCovered(finalDir, scope, allowedFiles) {
			s.recordExpandedCacheHit(owner, repo, sha, finalDir, false)
			log.Printf("[archive-ensure] cache hit: %s/%s@%s (scope=%q)", owner, repo, sha, scope)
			if onProgress != nil {
				onProgress(Progress{
					Percent:        100.0,
					SpeedFormatted: "cached",
					CurrentFile:    "cached",
				})
			}
			return finalDir, true, nil
		}
	}

	compactPath := ResolveCompactArchivePath(s.cfg.ArchiveRoot, owner, repo, sha)
	if cst, cerr := os.Stat(compactPath); cerr == nil && !cst.IsDir() {
		log.Printf("[archive-ensure] found compact archive, decompacting: %s/%s@%s", owner, repo, sha)
		if decompDir, err := DecompactArchive(ctx, s.cfg.ArchiveRoot, owner, repo, sha); err == nil {
			finalDir = decompDir
			if isArchiveCovered(finalDir, scope, allowedFiles) {
				s.recordExpandedCacheHit(owner, repo, sha, finalDir, true)
				log.Printf("[archive-ensure] cache hit (decompacted): %s/%s@%s", owner, repo, sha)
				if onProgress != nil {
					onProgress(Progress{
						Percent:        100.0,
						SpeedFormatted: "cached",
						CurrentFile:    "cached",
					})
				}
				return finalDir, true, nil
			}
			log.Printf("[archive-ensure] decompacted archive does not cover requested scope %q or allowed files: %s/%s@%s", scope, owner, repo, sha)
		} else {
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
				return "", false, err
			}
			log.Printf("[archive-ensure] decompact failed for %s/%s@%s: %v, removing corrupt archive and falling back to download", owner, repo, sha, err)
			_ = os.Remove(compactPath)
		}
	}

	minFreeMB := int64(s.cfg.MinFreeDiskMB)
	var activeKeys map[string]bool
	var activeKeysFailed bool
	s.mu.Lock()
	keyFn := s.activeKeysProvider
	s.mu.Unlock()
	if keyFn != nil {
		activeKeys = keyFn(ctx)
		if activeKeys == nil {
			activeKeysFailed = true
		}
	}
	if activeKeysFailed {
		requiredMB := minFreeMB
		if requiredMB <= 0 {
			requiredMB = DefaultMinFreeDiskMB
		}
		if freeBytes, diskErr := CheckFreeDiskSpace(s.cfg.ArchiveRoot); diskErr == nil && freeBytes < uint64(requiredMB)<<20 {
			err := fmt.Errorf("archive ensure: active keys query failed and insufficient disk space on %s (%d MB < %d MB); aborted unsafe sweep",
				s.cfg.ArchiveRoot, freeBytes>>20, requiredMB)
			log.Printf("[archive-ensure] aborted download for %s/%s@%s: %v", owner, repo, sha, err)
			return "", false, err
		}
	} else if _, err := EnsureDiskSpaceForArchive(ctx, s.cfg.ArchiveRoot, minFreeMB, activeKeys); err != nil {
		log.Printf("[archive-ensure] aborted download for %s/%s@%s: %v", owner, repo, sha, err)
		return "", false, err
	}

	effectiveCap := maxCapBytes
	if effectiveCap <= 0 {
		effectiveCap = s.cfg.EntryCapBytes
	}

	if len(allowedFiles) == 0 && sizeHintBytes > 0 && sizeHintBytes > effectiveCap {
		return "", false, nil
	}

	dir, err := s.downloadAndExtract(ctx, owner, repo, sha, token, effectiveCap, scope, sizeHintBytes, onProgress)
	if errors.Is(err, errArchiveSkipped) {
		return "", false, nil
	}
	return dir, false, err
}

// recordExpandedCacheHit updates metadata without holding MetaStoreManager.mu during recursive WalkDir.
func (s *EnsureService) recordExpandedCacheHit(owner, repo, sha, finalDir string, clearCompacted bool) {
	now := time.Now().UnixMilli()
	key := archiveKey(owner, repo, sha)
	missing := false
	_ = s.meta.Update(func(meta MetaStore) bool {
		entry, ok := meta[key]
		if !ok {
			missing = true
			return false
		}
		entry.Hits++
		entry.LastHitAt = now
		if clearCompacted {
			entry.Compacted = false
		}
		meta[key] = entry
		return true
	})
	if !missing {
		return
	}
	size, err := computeArchiveDirSize(finalDir)
	if err != nil {
		return
	}
	_ = s.meta.Update(func(meta MetaStore) bool {
		if entry, ok := meta[key]; ok {
			entry.Hits++
			entry.LastHitAt = now
			if clearCompacted {
				entry.Compacted = false
			}
			meta[key] = entry
			return true
		}
		meta[key] = ArchiveMeta{
			Owner: owner, Repo: repo, Sha: sha,
			Size: size, Hits: 1, LastHitAt: now, CreatedAt: now,
			Compacted: false,
		}
		return true
	})
}
