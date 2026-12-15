package archive

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func (s *EnsureService) downloadAndExtract(ctx context.Context, owner, repo, sha, token string, effectiveCap int64, scope string, sizeHintBytes int64, onProgress ProgressCallback) (string, error) {
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		timeout := time.Duration(s.cfg.ArchiveDownloadTimeoutMs) * time.Millisecond
		if timeout <= 0 {
			timeout = 60 * time.Second
		}
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}

	finalDir, err := s.ArchiveDirFor(owner, repo, sha)
	if err != nil {
		return "", err
	}
	tmpDir := fmt.Sprintf("%s.tmp-%d-%s", finalDir, time.Now().UnixMilli(), randomArchiveSuffix())
	if err := os.MkdirAll(tmpDir, 0o755); err != nil {
		return "", err
	}

	size, err := s.downloadExtractInto(ctx, owner, repo, sha, token, tmpDir, effectiveCap, sizeHintBytes, onProgress, scope)
	if err != nil {
		_ = os.RemoveAll(tmpDir)
		return "", err
	}

	allowedFiles := AllowedFilesFromContext(ctx)
	isScoped := scope != "" || len(allowedFiles) > 0
	if isScoped {
		markerContent := scope
		if len(allowedFiles) > 0 {
			if markerContent != "" {
				markerContent += "\n"
			}
			markerContent += "outline:" + hashAllowedFiles(allowedFiles)
		}
		markerBytes := []byte(markerContent + "\n")
		if werr := os.WriteFile(filepath.Join(tmpDir, scopedMarkerFile), markerBytes, 0o644); werr == nil {
			size += int64(len(markerBytes))
		}
	}

	if size > effectiveCap {
		_ = os.RemoveAll(tmpDir)
		return "", errArchiveSkipped
	}

	if err := os.MkdirAll(filepath.Dir(finalDir), 0o755); err != nil {
		_ = os.RemoveAll(tmpDir)
		return "", err
	}
	merged, err := mergeOrRenameInto(tmpDir, finalDir, isScoped)
	if err != nil {
		_ = os.RemoveAll(tmpDir)
		return "", err
	}

	now := time.Now().UnixMilli()
	// A merge grows a pre-existing directory beyond this extract's own byte count, and sweep LRU
	// trusts meta.Size over a real dirSize walk, so record the measured directory size instead.
	if merged {
		size = dirSize(finalDir)
	}
	_ = s.meta.Update(func(meta MetaStore) bool {
		meta[archiveKey(owner, repo, sha)] = ArchiveMeta{
			Owner: owner, Repo: repo, Sha: sha,
			Size: size, Hits: 0, LastHitAt: now, CreatedAt: now,
		}
		return true
	})
	log.Printf("[archive-ensure] extracted archive for %s/%s@%s (scope=%q, %d bytes, cap=%d)", owner, repo, sha, scope, size, effectiveCap)
	return finalDir, nil
}

func (s *EnsureService) downloadExtractInto(ctx context.Context, owner, repo, sha, token, destDir string, effectiveCap int64, sizeHintBytes int64, onProgress ProgressCallback, prefixScope ...string) (int64, error) {
	var scope string
	if len(prefixScope) > 0 {
		scope = strings.Trim(filepath.ToSlash(prefixScope[0]), "/ ")
	}

	url := fmt.Sprintf("%s/repos/%s/%s/tarball/%s", s.cfg.GitHubAPIBase, pathEscape(owner), pathEscape(repo), pathEscape(sha))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("User-Agent", s.cfg.UserAgent)
	effectiveToken := token
	if effectiveToken == "" {
		effectiveToken = s.cfg.GitHubToken
	}
	if effectiveToken != "" {
		req.Header.Set("Authorization", "Bearer "+effectiveToken)
	}

	resp, err := s.http.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		if (s.cfg.GitHubAPIBase == "https://api.github.com" || s.cfg.GitHubAPIBase == "") && effectiveToken == "" {
			if resp != nil {
				resp.Body.Close()
			}
			codeloadURL := fmt.Sprintf("https://codeload.github.com/%s/%s/tar.gz/%s", pathEscape(owner), pathEscape(repo), pathEscape(sha))
			clReq, clErr := http.NewRequestWithContext(ctx, http.MethodGet, codeloadURL, nil)
			if clErr == nil {
				clReq.Header.Set("User-Agent", s.cfg.UserAgent)
				clResp, doErr := s.http.Do(clReq)
				if doErr == nil && clResp.StatusCode == http.StatusOK {
					resp = clResp
					err = nil
				} else if clResp != nil {
					clResp.Body.Close()
				}
			}
		}
	}
	if err != nil {
		if ctx.Err() != nil {
			return 0, timeBoxedErr{cause: ctx.Err()}
		}
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("github tarball %s/%s@%s: HTTP %d", owner, repo, sha, resp.StatusCode)
	}

	allowedFiles := AllowedFilesFromContext(ctx)
	var allowedFileSet, allowedDirSet map[string]struct{}
	if len(allowedFiles) > 0 {
		allowedFileSet = make(map[string]struct{}, len(allowedFiles))
		allowedDirSet = make(map[string]struct{}, len(allowedFiles)*2)
		for f := range allowedFiles {
			cleanF := strings.Trim(filepath.ToSlash(f), "/ ")
			if cleanF == "" {
				continue
			}
			allowedFileSet[cleanF] = struct{}{}
			for idx := strings.IndexByte(cleanF, '/'); idx != -1; {
				allowedDirSet[cleanF[:idx]] = struct{}{}
				next := strings.IndexByte(cleanF[idx+1:], '/')
				if next == -1 {
					break
				}
				idx += 1 + next
			}
		}
	}

	if cl := resp.ContentLength; cl > 0 && cl > effectiveCap {
		if len(allowedFiles) == 0 {
			return 0, errArchiveSkipped
		}
	}

	tracker := NewProgressTracker(resp.ContentLength, sizeHintBytes, onProgress)
	pr := newProgressReader(resp.Body, tracker)
	gzr, err := gzip.NewReader(pr)
	if err != nil {
		return 0, fmt.Errorf("gzip: %w", err)
	}
	defer gzr.Close()

	var extracted int64
	tr := tar.NewReader(gzr)
	cleanDestDir := filepath.Clean(destDir)

	for {
		header, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			if ctx.Err() != nil {
				return 0, timeBoxedErr{cause: ctx.Err()}
			}
			return 0, fmt.Errorf("tar: %w", err)
		}
		if header.Typeflag != tar.TypeReg && header.Typeflag != tar.TypeDir {
			continue
		}

		if header.Typeflag == tar.TypeReg {
			ext := strings.ToLower(filepath.Ext(header.Name))
			if _, isIgnored := IgnoredPayloadExts[ext]; isIgnored {
				continue
			}
		}

		cleanName := strings.TrimPrefix(strings.TrimSuffix(header.Name, "/"), "/")
		parts := strings.Split(cleanName, "/")
		if len(parts) < 2 {
			continue
		}
		rel := parts[1:]

		if !safeTarSegments(rel) {
			continue
		}

		relPath := strings.Join(rel, "/")

		if len(allowedFiles) > 0 {
			if header.Typeflag == tar.TypeDir {
				cleanRel := strings.Trim(relPath, "/ ")
				if _, ok := allowedDirSet[cleanRel]; !ok {
					if _, isFile := allowedFileSet[cleanRel]; !isFile {
						continue
					}
				}
			} else {
				cleanRel := strings.Trim(relPath, "/ ")
				if _, ok := allowedFileSet[cleanRel]; !ok && !isGlobalManifest(relPath) {
					continue
				}
			}
		} else if scope != "" {
			if header.Typeflag == tar.TypeDir {
				if !isSubvolumeOrParent(relPath, scope) {
					continue
				}
			} else {
				isTargetSubvolume := strings.HasPrefix(relPath+"/", scope+"/")
				isGlobal := isGlobalManifest(relPath)
				if !isTargetSubvolume && !isGlobal {
					continue
				}
			}
		}

		target := filepath.Join(cleanDestDir, filepath.FromSlash(relPath))

		// Defense-in-depth: verify filepath.Rel stays inside cleanDestDir before opening target.
		relToDest, err := filepath.Rel(cleanDestDir, filepath.Clean(target))
		if err != nil || relToDest == "." || filepath.IsAbs(relToDest) || strings.HasPrefix(relToDest, "..") {
			continue
		}

		remainingCap := effectiveCap - extracted
		if remainingCap <= 0 {
			return 0, errArchiveSkipped
		}
		if header.Size > 0 && header.Size > remainingCap {
			return 0, errArchiveSkipped
		}

		tracker.SetCurrentFile(relPath)

		if header.Typeflag == tar.TypeDir {
			if err := os.MkdirAll(target, 0o755); err != nil {
				return 0, err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return 0, err
		}
		f, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
		if err != nil {
			return 0, err
		}
		// Cap tar entry copy at remainingCap+1 via io.LimitReader to abort oversized streams before OOM.
		n, err := io.Copy(f, io.LimitReader(tr, remainingCap+1))
		closeErr := f.Close()
		if err != nil {
			if ctx.Err() != nil {
				return 0, timeBoxedErr{cause: ctx.Err()}
			}
			return 0, err
		}
		if closeErr != nil {
			return 0, closeErr
		}
		extracted += n
		tracker.AddExtracted(n)
		tracker.IncrementFiles()
		if extracted > effectiveCap {
			return 0, errArchiveSkipped
		}

		// Require >5MB extracted before 30x zip-bomb ratio check to avoid false positives on small compressed text.
		if extracted > 5*1024*1024 && pr.TotalRead() > 0 {
			expansionRatio := float64(extracted) / float64(pr.TotalRead())
			if expansionRatio > 30.0 {
				return 0, errZipBombDetected
			}
		}
	}

	tracker.Finish()
	return extracted, nil
}

func ComputeArchiveDirSize(dir string) (int64, error) {
	return computeArchiveDirSize(dir)
}

func computeArchiveDirSize(dir string) (int64, error) {
	var total int64
	err := filepath.WalkDir(dir, func(_ string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		total += info.Size()
		return nil
	})
	return total, err
}

func (s *EnsureService) cleanupOrphanTmpDirs() {
	root := s.cfg.ArchiveRoot
	if root == "" {
		root = "storage/repos"
	}
	_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() && p != root && (strings.Contains(d.Name(), ".tmp-") || strings.HasSuffix(d.Name(), ".tmp")) {
			if err := os.RemoveAll(p); err == nil {
				fmt.Fprintf(os.Stderr, "[worker-sidecar] startup cleanup removed orphan tmp dir %s\n", p)
			}
			return filepath.SkipDir
		}
		if !d.IsDir() && (strings.HasPrefix(d.Name(), "metadata.json.tmp-") || strings.HasSuffix(d.Name(), ".tmp") || strings.Contains(d.Name(), ".tmp-")) {
			if err := os.Remove(p); err == nil {
				fmt.Fprintf(os.Stderr, "[worker-sidecar] startup cleanup removed orphan tmp file %s\n", p)
			}
		}
		return nil
	})
}

func ArchiveDirFor(root, owner, repo, sha string) string {
	return filepath.Join(root, strings.ToLower(owner), strings.ToLower(repo), sha)
}

func IsScopedArchiveDir(dir string) bool {
	if strings.TrimSpace(dir) == "" {
		return false
	}
	_, err := os.Stat(filepath.Join(dir, ScopedMarkerFile))
	return err == nil
}

func IsScopedArchive(archiveRoot, owner, repo, sha string) bool {
	if owner == "" || repo == "" || sha == "" {
		return false
	}
	root := archiveRoot
	if root == "" {
		root = "storage/repos"
	}
	return IsScopedArchiveDir(ArchiveDirFor(root, owner, repo, sha)) ||
		IsScopedArchiveDir(filepath.Join(root, owner, repo, sha))
}

func (s *EnsureService) normalizeLegacyCaseDirs() {
	root := s.cfg.ArchiveRoot
	if root == "" {
		root = "storage/repos"
	}
	renamed, removed := 0, 0

	ownerEntries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	for _, oe := range ownerEntries {
		if !oe.IsDir() {
			continue
		}
		ownerDir := filepath.Join(root, oe.Name())
		lowerOwner := strings.ToLower(oe.Name())
		repoEntries, err := os.ReadDir(ownerDir)
		if err != nil {
			continue
		}
		for _, re := range repoEntries {
			if !re.IsDir() {
				continue
			}
			src := filepath.Join(ownerDir, re.Name())
			lowerRepo := strings.ToLower(re.Name())
			dst := filepath.Join(root, lowerOwner, lowerRepo)
			if src == dst {
				continue
			}
			srcStat, srcErr := os.Stat(src)
			if srcErr != nil {
				continue
			}
			dstStat, dstErr := os.Stat(dst)
			if dstErr == nil {
				if os.SameFile(srcStat, dstStat) {
					// Skip case normalization on case-insensitive filesystems (e.g. APFS) where src and dst alias the same directory.
					continue
				}
				if err := os.RemoveAll(src); err == nil {
					removed++
				}
				continue
			}
			if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
				continue
			}
			if err := os.Rename(src, dst); err == nil {
				renamed++
			}
		}
		if leftover, err := os.ReadDir(ownerDir); err == nil && len(leftover) == 0 && oe.Name() != lowerOwner {
			_ = os.Remove(ownerDir)
		}
	}

	_ = s.meta.Update(func(meta MetaStore) bool {
		changed := false
		for key, entry := range meta {
			normalized := archiveKey(entry.Owner, entry.Repo, entry.Sha)
			if normalized == key {
				continue
			}
			if _, exists := meta[normalized]; exists {
				delete(meta, key)
			} else {
				meta[normalized] = entry
				delete(meta, key)
			}
			changed = true
		}
		return changed
	})

	if renamed > 0 || removed > 0 {
		fmt.Fprintf(os.Stderr, "[worker-sidecar] startup case normalization: renamed %d, removed %d legacy archive dir(s)\n", renamed, removed)
	}
}
