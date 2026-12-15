package archive

import (
	"archive/tar"
	"archive/zip"
	"compress/flate"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/opengits/worker-sidecar/internal/platform/cache"
	"github.com/opengits/worker-sidecar/internal/platform/filecache"
)

const (
	compactFileCacheCapacity     = 256
	compactFileCacheMaxEntrySize = 256 * 1024
)

type compactCachedFile struct {
	content       string
	found         bool
	mtimeUnixNano int64
	size          int64
}

// Pure in-memory LRU keyed by archivePath+"\x00"+relPath; staleness is verified via archive mtime+size.
// Do NOT use filecache here because filecache calls os.Stat(key), which fails with EINVAL on NUL-byte keys.
var compactFileCache = cache.New[compactCachedFile](compactFileCacheCapacity, 0, nil)

// File-stat validated directory listing cache keyed by the real compact archive filesystem path.
var compactEntriesCache = filecache.New[[]CompactArchiveEntry](64)

const DefaultArchiveAutoCompactThresholdBytes = 30 * 1024 * 1024

var ErrFileTooLarge = errors.New("file exceeds maximum size limit")

func ArchiveAutoCompactThresholdBytes() int64 {
	if val := strings.TrimSpace(os.Getenv("ARCHIVE_AUTO_COMPACT_MIN_MB")); val != "" {
		if mb, err := strconv.ParseInt(val, 10, 64); err == nil && mb > 0 {
			return mb * 1024 * 1024
		}
	}
	return DefaultArchiveAutoCompactThresholdBytes
}

// CompactArchivePathFor returns the canonical random-access compact archive path (.zip).
func CompactArchivePathFor(root, owner, repo, sha string) string {
	if root == "" {
		root = "storage/repos"
	}
	return ArchiveDirFor(root, owner, repo, sha) + ".zip"
}

func legacyTarGzPathFor(root, owner, repo, sha string) string {
	if root == "" {
		root = "storage/repos"
	}
	return ArchiveDirFor(root, owner, repo, sha) + ".tar.gz"
}

// ResolveCompactArchivePath prefers the canonical .zip archive and transparently falls back
// to a legacy .tar.gz archive if present on disk.
func ResolveCompactArchivePath(root, owner, repo, sha string) string {
	zipPath := CompactArchivePathFor(root, owner, repo, sha)
	if st, err := os.Stat(zipPath); err == nil && !st.IsDir() {
		return zipPath
	}
	tarPath := legacyTarGzPathFor(root, owner, repo, sha)
	if st, err := os.Stat(tarPath); err == nil && !st.IsDir() {
		return tarPath
	}
	return zipPath
}

// resolveExistingCompactPath allows callers passing either canonical .zip or legacy .tar.gz
// paths to transparently hit whichever physical format exists on disk.
func resolveExistingCompactPath(compactPath string) (string, os.FileInfo, error) {
	if st, err := os.Stat(compactPath); err == nil {
		return compactPath, st, nil
	} else if !os.IsNotExist(err) {
		return "", nil, err
	}
	var alt string
	switch {
	case strings.HasSuffix(compactPath, ".zip"):
		alt = strings.TrimSuffix(compactPath, ".zip") + ".tar.gz"
	case strings.HasSuffix(compactPath, ".tar.gz"):
		alt = strings.TrimSuffix(compactPath, ".tar.gz") + ".zip"
	}
	if alt != "" {
		if st, err := os.Stat(alt); err == nil {
			return alt, st, nil
		}
	}
	return "", nil, os.ErrNotExist
}

// Shard compact locks across 128 fixed mutexes to bound memory without an unbounded lock map.
var compactLocks [128]sync.Mutex

func getArchiveCompactLock(owner, repo, sha string) *sync.Mutex {
	key := archiveKey(owner, repo, sha)
	var h uint64 = 14695981039346656037
	for i := 0; i < len(key); i++ {
		h ^= uint64(key[i])
		h *= 1099511628211
	}
	return &compactLocks[h%128]
}

func isValidGzip(p string) bool {
	f, err := os.Open(p)
	if err != nil {
		return false
	}
	defer f.Close()
	magic := make([]byte, 2)
	n, _ := io.ReadFull(f, magic)
	return n == 2 && magic[0] == 0x1f && magic[1] == 0x8b
}

func isValidZip(p string) bool {
	zr, err := zip.OpenReader(p)
	if err != nil {
		return false
	}
	_ = zr.Close()
	return true
}

func isZipFile(p string) bool {
	f, err := os.Open(p)
	if err != nil {
		return strings.HasSuffix(p, ".zip")
	}
	defer f.Close()
	var magic [4]byte
	n, _ := io.ReadFull(f, magic[:])
	if n >= 4 && magic[0] == 'P' && magic[1] == 'K' && (magic[2] == 0x03 || magic[2] == 0x05) && (magic[3] == 0x04 || magic[3] == 0x06) {
		return true
	}
	return false
}

func CompactArchive(ctx context.Context, archiveRoot, owner, repo, sha string) (int64, error) {
	if err := AssertSafeArchiveSegments(owner, repo, sha); err != nil {
		return 0, err
	}
	if archiveRoot == "" {
		archiveRoot = "storage/repos"
	}

	lock := getArchiveCompactLock(owner, repo, sha)
	lock.Lock()
	defer lock.Unlock()

	expandedDir := ArchiveDirFor(archiveRoot, owner, repo, sha)
	compactPath := CompactArchivePathFor(archiveRoot, owner, repo, sha)
	legacyTarPath := legacyTarGzPathFor(archiveRoot, owner, repo, sha)

	if cst, cerr := os.Stat(compactPath); cerr == nil && !cst.IsDir() && cst.Size() > 0 {
		if isValidZip(compactPath) {
			if _, err := os.Stat(expandedDir); err == nil {
				_ = os.RemoveAll(expandedDir)
			}
			_ = os.Remove(legacyTarPath)
			return cst.Size(), nil
		}
	}

	st, err := os.Stat(expandedDir)
	if err != nil {
		if os.IsNotExist(err) {
			if lst, lerr := os.Stat(legacyTarPath); lerr == nil && !lst.IsDir() && lst.Size() > 0 && isValidGzip(legacyTarPath) {
				// A zip proven invalid above stat-shadows this valid tarball in ResolveCompactArchivePath;
				// remove it so readers resolve the legacy archive again instead of failing until a full
				// re-download. Absence is also fine (tar-only layout) and keeps the prior success path.
				if rmErr := os.Remove(compactPath); rmErr != nil && !os.IsNotExist(rmErr) {
					return 0, fmt.Errorf("remove invalid compact archive %s: %w", compactPath, rmErr)
				}
				return lst.Size(), nil
			}
			return 0, fmt.Errorf("expanded archive directory does not exist: %s", expandedDir)
		}
		return 0, err
	}
	if !st.IsDir() {
		return 0, fmt.Errorf("archive path is not a directory: %s", expandedDir)
	}

	entries, err := os.ReadDir(expandedDir)
	if err != nil {
		return 0, fmt.Errorf("read archive directory failed: %w", err)
	}
	if len(entries) == 0 {
		return 0, fmt.Errorf("refusing to compact empty directory: %s", expandedDir)
	}

	if err := os.MkdirAll(filepath.Dir(compactPath), 0o755); err != nil {
		return 0, fmt.Errorf("create compact parent dir failed: %w", err)
	}

	tmpPath := fmt.Sprintf("%s.tmp-%d-%s", compactPath, time.Now().UnixNano(), randomArchiveSuffix())
	tmpFile, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return 0, fmt.Errorf("create temp compact file failed: %w", err)
	}

	success := false
	defer func() {
		if !success {
			_ = tmpFile.Close()
			_ = os.Remove(tmpPath)
		}
	}()

	zw := zip.NewWriter(tmpFile)
	zw.RegisterCompressor(zip.Deflate, func(out io.Writer) (io.WriteCloser, error) {
		return flate.NewWriter(out, flate.BestSpeed)
	})

	walkErr := filepath.WalkDir(expandedDir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == expandedDir {
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}

		rel, err := filepath.Rel(expandedDir, p)
		if err != nil {
			return err
		}
		relSlash := filepath.ToSlash(rel)

		info, err := d.Info()
		if err != nil {
			return err
		}

		mode := info.Mode()
		if !mode.IsDir() && !mode.IsRegular() && (mode&os.ModeSymlink == 0) {
			return nil
		}

		hdr, err := zip.FileInfoHeader(info)
		if err != nil {
			return err
		}
		hdr.Name = relSlash
		if mode.IsDir() {
			if !strings.HasSuffix(hdr.Name, "/") {
				hdr.Name += "/"
			}
			hdr.Method = zip.Store
			_, err = zw.CreateHeader(hdr)
			return err
		}
		if mode&os.ModeSymlink != 0 {
			linkTarget, err := os.Readlink(p)
			if err != nil {
				return err
			}
			hdr.Method = zip.Store
			hdr.SetMode(mode)
			w, err := zw.CreateHeader(hdr)
			if err != nil {
				return err
			}
			_, err = io.WriteString(w, linkTarget)
			return err
		}

		hdr.Method = zip.Deflate
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			return err
		}
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(w, f)
		f.Close()
		return copyErr
	})

	if walkErr != nil {
		_ = zw.Close()
		_ = tmpFile.Close()
		return 0, fmt.Errorf("zip archive failed: %w", walkErr)
	}

	if err := zw.Close(); err != nil {
		_ = tmpFile.Close()
		return 0, fmt.Errorf("close zip writer failed: %w", err)
	}
	if err := tmpFile.Sync(); err != nil {
		_ = tmpFile.Close()
		return 0, fmt.Errorf("sync temp file failed: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		return 0, fmt.Errorf("close temp file failed: %w", err)
	}

	tmpStat, err := os.Stat(tmpPath)
	if err != nil || tmpStat.Size() == 0 {
		return 0, fmt.Errorf("compact file verification failed: %v", err)
	}
	if !isValidZip(tmpPath) {
		return 0, errors.New("compact archive validation failed: invalid zip central directory")
	}

	if err := os.Rename(tmpPath, compactPath); err != nil {
		return 0, fmt.Errorf("rename compact file failed: %w", err)
	}
	success = true

	_ = os.Remove(legacyTarPath)
	if err := os.RemoveAll(expandedDir); err != nil {
		log.Printf("[archive-compact] warning: remove expanded dir %s failed: %v", expandedDir, err)
	}

	compactedSize := tmpStat.Size()
	metaStore := NewMetaStore(archiveRoot)
	now := time.Now().UnixMilli()
	_ = metaStore.Update(func(meta MetaStore) bool {
		key := archiveKey(owner, repo, sha)
		entry, ok := meta[key]
		if !ok {
			entry = ArchiveMeta{
				Owner:     owner,
				Repo:      repo,
				Sha:       sha,
				CreatedAt: now,
			}
		}
		entry.Size = compactedSize
		entry.Compacted = true
		entry.LastHitAt = now
		meta[key] = entry
		return true
	})
	_ = metaStore.Flush()

	return compactedSize, nil
}

func DecompactArchive(ctx context.Context, archiveRoot, owner, repo, sha string) (string, error) {
	if err := AssertSafeArchiveSegments(owner, repo, sha); err != nil {
		return "", err
	}
	if archiveRoot == "" {
		archiveRoot = "storage/repos"
	}

	lock := getArchiveCompactLock(owner, repo, sha)
	lock.Lock()
	defer lock.Unlock()

	expandedDir := ArchiveDirFor(archiveRoot, owner, repo, sha)
	compactPath := ResolveCompactArchivePath(archiveRoot, owner, repo, sha)

	if st, err := os.Stat(expandedDir); err == nil && st.IsDir() {
		if entries, err := os.ReadDir(expandedDir); err == nil && len(entries) > 0 {
			_ = os.Remove(CompactArchivePathFor(archiveRoot, owner, repo, sha))
			_ = os.Remove(legacyTarGzPathFor(archiveRoot, owner, repo, sha))
			return expandedDir, nil
		}
	}

	cst, err := os.Stat(compactPath)
	if err != nil {
		return "", fmt.Errorf("compact archive not found: %s (%w)", compactPath, err)
	}
	if cst.IsDir() {
		return "", fmt.Errorf("compact archive path is a directory: %s", compactPath)
	}

	tmpDir := fmt.Sprintf("%s.tmp-%d-%s", expandedDir, time.Now().UnixNano(), randomArchiveSuffix())
	if err := os.MkdirAll(tmpDir, 0o755); err != nil {
		return "", fmt.Errorf("create temp decompact dir failed: %w", err)
	}

	success := false
	defer func() {
		if !success {
			_ = os.RemoveAll(tmpDir)
		}
	}()

	var expandedSize int64
	if isZipFile(compactPath) {
		expandedSize, err = extractZipToDir(ctx, compactPath, tmpDir)
	} else {
		expandedSize, err = extractTarGzToDir(ctx, compactPath, tmpDir)
	}
	if err != nil {
		return "", err
	}

	if _, err := os.Stat(expandedDir); err == nil {
		_ = os.RemoveAll(expandedDir)
	}
	if err := os.Rename(tmpDir, expandedDir); err != nil {
		return "", fmt.Errorf("failed to move unpacked directory: %w", err)
	}
	success = true

	// Remove compact archive after decompact to preserve single-state invariant (expanded xor compacted).
	_ = os.Remove(CompactArchivePathFor(archiveRoot, owner, repo, sha))
	_ = os.Remove(legacyTarGzPathFor(archiveRoot, owner, repo, sha))

	metaStore := NewMetaStore(archiveRoot)
	now := time.Now().UnixMilli()
	_ = metaStore.Update(func(meta MetaStore) bool {
		key := archiveKey(owner, repo, sha)
		entry, ok := meta[key]
		if !ok {
			entry = ArchiveMeta{
				Owner:     owner,
				Repo:      repo,
				Sha:       sha,
				CreatedAt: now,
			}
		}
		entry.Size = expandedSize
		entry.Compacted = false
		entry.LastHitAt = now
		meta[key] = entry
		return true
	})
	_ = metaStore.Flush()

	return expandedDir, nil
}

func extractZipToDir(ctx context.Context, compactPath, tmpDir string) (int64, error) {
	zr, err := zip.OpenReader(compactPath)
	if err != nil {
		return 0, fmt.Errorf("open zip archive failed: %w", err)
	}
	defer zr.Close()

	var totalBytes int64
	for _, zf := range zr.File {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		cleanName := filepath.Clean(zf.Name)
		if strings.HasPrefix(cleanName, "/") || strings.HasPrefix(cleanName, "\\") || strings.Contains(cleanName, "..") {
			return 0, fmt.Errorf("unsafe entry path in archive: %s", zf.Name)
		}
		targetPath := filepath.Join(tmpDir, filepath.FromSlash(cleanName))
		rel, err := filepath.Rel(tmpDir, targetPath)
		if err != nil || strings.HasPrefix(rel, "..") {
			return 0, fmt.Errorf("path traversal detected: %s", zf.Name)
		}

		mode := zf.Mode()
		switch {
		case zf.FileInfo().IsDir() || strings.HasSuffix(zf.Name, "/"):
			if err := os.MkdirAll(targetPath, 0o755); err != nil {
				return 0, err
			}
		case mode&os.ModeSymlink != 0:
			rc, err := zf.Open()
			if err != nil {
				return 0, err
			}
			linkBytes, rerr := io.ReadAll(io.LimitReader(rc, 4096))
			rc.Close()
			if rerr != nil {
				return 0, rerr
			}
			linkTarget := string(linkBytes)
			if filepath.IsAbs(linkTarget) {
				return 0, fmt.Errorf("unsafe absolute symlink target: %s -> %s", zf.Name, linkTarget)
			}
			resolved := filepath.Clean(filepath.Join(filepath.Dir(targetPath), filepath.FromSlash(linkTarget)))
			relCheck, err := filepath.Rel(tmpDir, resolved)
			if err != nil || strings.HasPrefix(relCheck, "..") {
				return 0, fmt.Errorf("unsafe symlink escaping archive root: %s -> %s", zf.Name, linkTarget)
			}
			if err := os.MkdirAll(filepath.Dir(targetPath), 0o755); err != nil {
				return 0, err
			}
			_ = os.Symlink(linkTarget, targetPath)
		default:
			if err := os.MkdirAll(filepath.Dir(targetPath), 0o755); err != nil {
				return 0, err
			}
			perm := mode.Perm()
			if perm == 0 {
				perm = 0o644
			}
			rc, err := zf.Open()
			if err != nil {
				return 0, err
			}
			outFile, err := os.OpenFile(targetPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm)
			if err != nil {
				rc.Close()
				return 0, err
			}
			n, copyErr := io.Copy(outFile, rc)
			rc.Close()
			closeErr := outFile.Close()
			if copyErr != nil {
				return 0, copyErr
			}
			if closeErr != nil {
				return 0, closeErr
			}
			totalBytes += n
		}
	}
	return totalBytes, nil
}

func extractTarGzToDir(ctx context.Context, compactPath, tmpDir string) (int64, error) {
	f, err := os.Open(compactPath)
	if err != nil {
		return 0, fmt.Errorf("open compact archive failed: %w", err)
	}
	defer f.Close()

	gzr, err := gzip.NewReader(f)
	if err != nil {
		return 0, fmt.Errorf("create gzip reader failed: %w", err)
	}
	defer gzr.Close()

	var totalBytes int64
	tr := tar.NewReader(gzr)
	for {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return 0, fmt.Errorf("read tar entry failed: %w", err)
		}

		cleanName := filepath.Clean(hdr.Name)
		if strings.HasPrefix(cleanName, "/") || strings.HasPrefix(cleanName, "\\") || strings.Contains(cleanName, "..") {
			return 0, fmt.Errorf("unsafe entry path in archive: %s", hdr.Name)
		}

		targetPath := filepath.Join(tmpDir, filepath.FromSlash(cleanName))
		rel, err := filepath.Rel(tmpDir, targetPath)
		if err != nil || strings.HasPrefix(rel, "..") {
			return 0, fmt.Errorf("path traversal detected: %s", hdr.Name)
		}

		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(targetPath, 0o755); err != nil {
				return 0, err
			}
		case tar.TypeReg, tar.TypeRegA:
			if err := os.MkdirAll(filepath.Dir(targetPath), 0o755); err != nil {
				return 0, err
			}
			outFile, err := os.OpenFile(targetPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, hdr.FileInfo().Mode().Perm())
			if err != nil {
				return 0, err
			}
			n, copyErr := io.Copy(outFile, tr)
			outFile.Close()
			if copyErr != nil {
				return 0, copyErr
			}
			totalBytes += n
		case tar.TypeSymlink:
			if filepath.IsAbs(hdr.Linkname) {
				return 0, fmt.Errorf("unsafe absolute symlink target: %s -> %s", hdr.Name, hdr.Linkname)
			}
			resolved := filepath.Clean(filepath.Join(filepath.Dir(targetPath), filepath.FromSlash(hdr.Linkname)))
			relCheck, err := filepath.Rel(tmpDir, resolved)
			if err != nil || strings.HasPrefix(relCheck, "..") {
				return 0, fmt.Errorf("unsafe symlink escaping archive root: %s -> %s", hdr.Name, hdr.Linkname)
			}
			if err := os.MkdirAll(filepath.Dir(targetPath), 0o755); err != nil {
				return 0, err
			}
			_ = os.Symlink(hdr.Linkname, targetPath)
		}
	}
	return totalBytes, nil
}

func normalizeCompactTargetPath(targetRelPath string) (string, error) {
	if targetRelPath == "" {
		return "", errors.New("targetRelPath must not be empty")
	}
	if strings.Contains(targetRelPath, "\x00") || strings.Contains(targetRelPath, "..") {
		return "", fmt.Errorf("unsafe or invalid targetRelPath: %s", targetRelPath)
	}
	normTarget := strings.ReplaceAll(targetRelPath, "\\", "/")
	targetClean := strings.Trim(filepath.ToSlash(filepath.Clean("/"+normTarget)), "/")
	if targetClean == "" || targetClean == "." || strings.Contains(targetClean, "..") {
		return "", fmt.Errorf("unsafe or invalid targetRelPath: %s", targetRelPath)
	}
	return targetClean, nil
}

func readBoundedEntryContent(r io.Reader, cleanHdr string, hdrSize int64, maxBytes int) (string, error) {
	if maxBytes > 0 && hdrSize > int64(maxBytes) {
		return "", fmt.Errorf("file %s (%d bytes) exceeds limit of %d bytes: %w", cleanHdr, hdrSize, maxBytes, ErrFileTooLarge)
	}
	buf, err := io.ReadAll(io.LimitReader(r, int64(maxBytes)+1))
	if err != nil && err != io.EOF {
		return "", err
	}
	if maxBytes > 0 && len(buf) > maxBytes {
		return "", fmt.Errorf("file %s exceeds limit of %d bytes: %w", cleanHdr, maxBytes, ErrFileTooLarge)
	}
	return string(buf), nil
}

func ReadSingleFileFromCompactArchive(compactPath, targetRelPath string, startLine, endLine, maxBytes int) (string, error) {
	if compactPath == "" || targetRelPath == "" {
		return "", errors.New("compactPath and targetRelPath must not be empty")
	}
	targetClean, err := normalizeCompactTargetPath(targetRelPath)
	if err != nil {
		return "", err
	}

	if maxBytes <= 0 {
		maxBytes = 2 * 1024 * 1024
	}

	files, err := ReadFilesFromCompactArchive(compactPath, []string{targetClean}, maxBytes)
	if err != nil {
		return "", err
	}
	content, ok := files[targetClean]
	if !ok {
		return "", os.ErrNotExist
	}

	if startLine > 0 {
		lines := strings.Split(content, "\n")
		totalLines := len(lines)
		if startLine > totalLines {
			return "", nil
		}
		clampedEnd := endLine
		if clampedEnd <= 0 || clampedEnd > totalLines {
			clampedEnd = totalLines
		}
		if clampedEnd < startLine {
			return "", nil
		}
		return strings.Join(lines[startLine-1:clampedEnd], "\n"), nil
	}

	return content, nil
}

type CompactArchiveEntry struct {
	Path string
	Size int64
}

func ListCompactArchiveEntries(compactPath string) ([]CompactArchiveEntry, error) {
	if compactPath == "" {
		return nil, errors.New("compactPath must not be empty")
	}

	resolvedPath, st, err := resolveExistingCompactPath(compactPath)
	if err != nil {
		return nil, err
	}
	if st.IsDir() {
		return nil, fmt.Errorf("compact archive path is a directory: %s", resolvedPath)
	}
	if cached, ok := compactEntriesCache.Get(resolvedPath); ok {
		return cached, nil
	}

	var entries []CompactArchiveEntry
	if isZipFile(resolvedPath) {
		zr, zerr := zip.OpenReader(resolvedPath)
		if zerr != nil {
			return nil, zerr
		}
		entries = make([]CompactArchiveEntry, 0, len(zr.File))
		for _, zf := range zr.File {
			mode := zf.Mode()
			if zf.FileInfo().IsDir() || strings.HasSuffix(zf.Name, "/") || (mode&os.ModeSymlink != 0) {
				continue
			}
			cleanPath, normErr := normalizeCompactTargetPath(zf.Name)
			if normErr != nil {
				continue
			}
			entries = append(entries, CompactArchiveEntry{
				Path: cleanPath,
				Size: int64(zf.UncompressedSize64),
			})
		}
		_ = zr.Close()
	} else {
		f, oerr := os.Open(resolvedPath)
		if oerr != nil {
			return nil, oerr
		}
		defer f.Close()

		gzr, gerr := gzip.NewReader(f)
		if gerr != nil {
			return nil, gerr
		}
		defer gzr.Close()

		tr := tar.NewReader(gzr)
		for {
			hdr, terr := tr.Next()
			if terr == io.EOF {
				break
			}
			if terr != nil {
				return nil, terr
			}
			if hdr.Typeflag != tar.TypeReg && hdr.Typeflag != tar.TypeRegA {
				continue
			}
			cleanPath, normErr := normalizeCompactTargetPath(hdr.Name)
			if normErr != nil {
				continue
			}
			entries = append(entries, CompactArchiveEntry{
				Path: cleanPath,
				Size: hdr.Size,
			})
		}
	}

	compactEntriesCache.Put(resolvedPath, entries)
	return entries, nil
}

func ResolveCompactArchivePathSuffix(compactPath, suffix string) (string, error) {
	cleanSuffix, err := normalizeCompactTargetPath(strings.TrimSpace(suffix))
	if err != nil {
		return "", err
	}

	entries, err := ListCompactArchiveEntries(compactPath)
	if err != nil {
		return "", err
	}

	var exactCI string
	suffixPattern := "/" + strings.ToLower(cleanSuffix)
	var bestSuffix string

	for _, e := range entries {
		if e.Path == cleanSuffix {
			return e.Path, nil
		}
		if strings.EqualFold(e.Path, cleanSuffix) {
			if exactCI == "" || e.Path < exactCI {
				exactCI = e.Path
			}
			continue
		}
		if strings.HasSuffix(strings.ToLower(e.Path), suffixPattern) {
			if bestSuffix == "" || len(e.Path) < len(bestSuffix) || (len(e.Path) == len(bestSuffix) && e.Path < bestSuffix) {
				bestSuffix = e.Path
			}
		}
	}

	if exactCI != "" {
		return exactCI, nil
	}
	if bestSuffix != "" {
		return bestSuffix, nil
	}
	return "", os.ErrNotExist
}

// ReadFilesFromCompactArchive extracts multiple paths via O(1) random-access zip reads
// (or a single sequential pass on legacy .tar.gz archives), short-circuiting via an
// mtime/size-validated in-process LRU cache for repeated MCP/symbol/transcription reads.
func ReadFilesFromCompactArchive(compactPath string, targetRelPaths []string, maxBytesPerFile int) (map[string]string, error) {
	if compactPath == "" {
		return nil, errors.New("compactPath must not be empty")
	}
	if len(targetRelPaths) == 0 {
		return map[string]string{}, nil
	}
	if maxBytesPerFile <= 0 {
		maxBytesPerFile = 2 * 1024 * 1024
	}

	resolvedPath, st, statErr := resolveExistingCompactPath(compactPath)
	if statErr != nil {
		return nil, statErr
	}
	mtimeNano := st.ModTime().UnixNano()
	archiveSize := st.Size()

	result := make(map[string]string, len(targetRelPaths))
	wanted := make(map[string]bool, len(targetRelPaths))
	for _, raw := range targetRelPaths {
		clean, err := normalizeCompactTargetPath(raw)
		if err != nil {
			return nil, err
		}
		cacheKey := resolvedPath + "\x00" + clean
		if cached, ok := compactFileCache.Lookup(cacheKey); ok && cached.mtimeUnixNano == mtimeNano && cached.size == archiveSize {
			if cached.found {
				if len(cached.content) > maxBytesPerFile {
					return nil, fmt.Errorf("file %s exceeds limit of %d bytes: %w", clean, maxBytesPerFile, ErrFileTooLarge)
				}
				result[clean] = cached.content
			}
			continue
		}
		wanted[clean] = true
	}

	if len(wanted) == 0 {
		return result, nil
	}

	if isZipFile(resolvedPath) {
		return readFilesFromZip(resolvedPath, wanted, result, maxBytesPerFile, mtimeNano, archiveSize)
	}
	return readFilesFromTarGz(resolvedPath, wanted, result, maxBytesPerFile, mtimeNano, archiveSize)
}

func readFilesFromZip(
	resolvedPath string,
	wanted map[string]bool,
	result map[string]string,
	maxBytesPerFile int,
	mtimeNano, archiveSize int64,
) (map[string]string, error) {
	zr, err := zip.OpenReader(resolvedPath)
	if err != nil {
		return nil, err
	}
	defer zr.Close()

	foundInScan := 0
	for _, zf := range zr.File {
		if zf.FileInfo().IsDir() || strings.HasSuffix(zf.Name, "/") {
			continue
		}
		cleanHdr := strings.Trim(filepath.ToSlash(filepath.Clean("/"+strings.ReplaceAll(zf.Name, "\\", "/"))), "/")
		if !wanted[cleanHdr] {
			continue
		}
		rc, oerr := zf.Open()
		if oerr != nil {
			return nil, oerr
		}
		content, rerr := readBoundedEntryContent(rc, cleanHdr, int64(zf.UncompressedSize64), maxBytesPerFile)
		_ = rc.Close()
		if rerr != nil {
			return nil, rerr
		}
		result[cleanHdr] = content
		foundInScan++
		if len(content) <= compactFileCacheMaxEntrySize {
			compactFileCache.Put(resolvedPath+"\x00"+cleanHdr, compactCachedFile{
				content:       content,
				found:         true,
				mtimeUnixNano: mtimeNano,
				size:          archiveSize,
			})
		}
		if foundInScan == len(wanted) {
			break
		}
	}

	if foundInScan < len(wanted) {
		for clean := range wanted {
			if _, ok := result[clean]; !ok {
				compactFileCache.Put(resolvedPath+"\x00"+clean, compactCachedFile{
					found:         false,
					mtimeUnixNano: mtimeNano,
					size:          archiveSize,
				})
			}
		}
	}

	return result, nil
}

func readFilesFromTarGz(
	resolvedPath string,
	wanted map[string]bool,
	result map[string]string,
	maxBytesPerFile int,
	mtimeNano, archiveSize int64,
) (map[string]string, error) {
	f, err := os.Open(resolvedPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	gzr, err := gzip.NewReader(f)
	if err != nil {
		return nil, err
	}
	defer gzr.Close()

	foundInScan := 0
	reachedEOF := false
	tr := tar.NewReader(gzr)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			reachedEOF = true
			break
		}
		if err != nil {
			return nil, err
		}
		if hdr.Typeflag == tar.TypeDir {
			continue
		}

		cleanHdr := strings.Trim(filepath.ToSlash(filepath.Clean("/"+strings.ReplaceAll(hdr.Name, "\\", "/"))), "/")
		if !wanted[cleanHdr] {
			continue
		}
		content, err := readBoundedEntryContent(tr, cleanHdr, hdr.Size, maxBytesPerFile)
		if err != nil {
			return nil, err
		}
		result[cleanHdr] = content
		foundInScan++
		if len(content) <= compactFileCacheMaxEntrySize {
			compactFileCache.Put(resolvedPath+"\x00"+cleanHdr, compactCachedFile{
				content:       content,
				found:         true,
				mtimeUnixNano: mtimeNano,
				size:          archiveSize,
			})
		}
		if foundInScan == len(wanted) {
			break
		}
	}

	// Only negative-cache misses when the full archive was scanned to EOF.
	if reachedEOF {
		for clean := range wanted {
			if _, ok := result[clean]; !ok {
				compactFileCache.Put(resolvedPath+"\x00"+clean, compactCachedFile{
					found:         false,
					mtimeUnixNano: mtimeNano,
					size:          archiveSize,
				})
			}
		}
	}

	return result, nil
}
