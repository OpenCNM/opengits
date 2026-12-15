package pipelineb

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/opengits/worker-sidecar/internal/cognitive"
	"github.com/opengits/worker-sidecar/internal/pipeline"
)

type rawChapterItem struct {
	Name        string   `json:"name"`
	Title       string   `json:"title"`
	Summary     string   `json:"summary"`
	Description string   `json:"description"`
	ChapterRole string   `json:"chapterRole"`
	ThesisRole  string   `json:"thesisRole"`
	Files       []string `json:"files"`
	Paths       []string `json:"paths"`
	Phase       string   `json:"phase"`
	PartTitle   string   `json:"partTitle"`
	ModuleTitle string   `json:"moduleTitle"`
}

// Must stay synchronized with gateway outline_map_v1 Zod limits (chapters<=14, partTitle<=100).
const (
	maxChapters     = 14
	maxNameLen      = 120
	maxSummaryLen   = 400
	maxFilesPerChap = 40
	maxPartTitleLen = 100
)

func validateAndAssembleOutline(items []rawChapterItem) ([]cognitive.OutlineChapter, error) {
	if len(items) == 0 {
		return nil, errors.New("zero chapters")
	}

	out := make([]cognitive.OutlineChapter, 0, len(items))
	for _, c := range items {
		name := strings.TrimSpace(c.Name)
		if name == "" {
			name = strings.TrimSpace(c.Title)
		}
		name = cognitive.CleanChapterTitle(name)
		summary := strings.TrimSpace(c.Summary)
		if summary == "" {
			summary = strings.TrimSpace(c.Description)
		}
		fileList := c.Files
		if len(fileList) == 0 {
			fileList = c.Paths
		}

		if name == "" || len([]rune(name)) > maxNameLen ||
			len([]rune(summary)) > maxSummaryLen || len(fileList) == 0 {
			continue
		}
		if len(fileList) > maxFilesPerChap {
			fileList = fileList[:maxFilesPerChap]
		}
		files := make([]cognitive.ChapterFile, 0, len(fileList))
		for _, p := range fileList {
			p = strings.TrimSpace(p)
			if p != "" {
				files = append(files, cognitive.ChapterFile{Path: p})
			}
		}
		if len(files) == 0 {
			continue
		}
		partTitle := strings.TrimSpace(c.PartTitle)
		if partTitle == "" {
			partTitle = strings.TrimSpace(c.ModuleTitle)
		}
		if r := []rune(partTitle); len(r) > maxPartTitleLen {
			partTitle = string(r[:maxPartTitleLen])
		}
		out = append(out, cognitive.OutlineChapter{
			Name:        name,
			Summary:     summary,
			Files:       files,
			PartTitle:   partTitle,
			ChapterRole: cognitive.NormalizeChapterRole(c.ChapterRole),
			ThesisRole:  cognitive.ClipThesisRole(c.ThesisRole),
		})
		if len(out) >= maxChapters {
			break
		}
	}
	if len(out) == 0 {
		return nil, errors.New("no valid chapter after validation")
	}
	return out, nil
}

func ParseOutlineJSON(raw string) ([]cognitive.OutlineChapter, error) {
	out, _, err := ParseOutlineWithMeta(raw)
	return out, err
}

// ParseOutlineWithMeta also surfaces the top-level bookBrief. Bare-array payloads (continuation and repair answers)
// carry no brief, so the first parse of an outline run is the only place a brief can come from.
func ParseOutlineWithMeta(raw string) ([]cognitive.OutlineChapter, *cognitive.BookNarrativeBrief, error) {
	clean, _ := pipeline.StripPayloadShell(raw)
	clean = strings.TrimSpace(clean)

	var items []rawChapterItem
	var owner map[string]json.RawMessage
	var rootMap map[string]json.RawMessage
	assemble := func() ([]cognitive.OutlineChapter, *cognitive.BookNarrativeBrief, error) {
		out, err := validateAndAssembleOutline(items)
		if err != nil {
			return nil, nil, err
		}
		if owner != nil {
			if brief := cognitive.DecodeBookBrief(owner["bookBrief"]); brief != nil {
				return out, brief, nil
			}
		}
		if rootMap != nil {
			if brief := cognitive.DecodeBookBrief(rootMap["bookBrief"]); brief != nil {
				return out, brief, nil
			}
		}
		return out, nil, nil
	}

	if strings.HasPrefix(clean, "[") && strings.HasSuffix(clean, "]") {
		if err := json.Unmarshal([]byte(clean), &items); err == nil && len(items) > 0 {
			return assemble()
		}
	}

	arrayStart := strings.Index(clean, "[")
	arrayEnd := strings.LastIndex(clean, "]")
	braceStart := strings.Index(clean, "{")
	braceEnd := strings.LastIndex(clean, "}")

	if arrayStart != -1 && (braceStart == -1 || arrayStart < braceStart) && arrayEnd > arrayStart {
		arrayStr := clean[arrayStart : arrayEnd+1]
		if err := json.Unmarshal([]byte(arrayStr), &items); err == nil && len(items) > 0 {
			return assemble()
		}
	}

	if braceStart >= 0 && braceEnd > braceStart {
		jsonStr := clean[braceStart : braceEnd+1]
		var rawMap map[string]json.RawMessage
		if err := json.Unmarshal([]byte(jsonStr), &rawMap); err == nil && len(rawMap) > 0 {
			rootMap = rawMap
			aliasKeys := []string{"chapters", "modules", "tableOfContents", "sections"}
			containerKeys := []string{"data", "result", "plan", "curriculum", "course", "output", "response"}

			type chapterNode struct {
				owner    map[string]json.RawMessage
				chapters json.RawMessage
			}
			// The owning map is returned as well so a sibling bookBrief can be read from the same nesting level.
			var findChaptersInMap func(m map[string]json.RawMessage, depth int) chapterNode
			findChaptersInMap = func(m map[string]json.RawMessage, depth int) chapterNode {
				if depth > 4 || len(m) == 0 {
					return chapterNode{}
				}
				for _, k := range aliasKeys {
					if val, ok := m[k]; ok && len(val) > 0 {
						return chapterNode{owner: m, chapters: val}
					}
				}
				for _, c := range containerKeys {
					subVal, ok := m[c]
					if !ok || len(subVal) == 0 {
						continue
					}
					var subMap map[string]json.RawMessage
					if err := json.Unmarshal(subVal, &subMap); err != nil {
						continue
					}
					if res := findChaptersInMap(subMap, depth+1); len(res.chapters) > 0 {
						return res
					}
				}
				return chapterNode{}
			}

			node := findChaptersInMap(rawMap, 0)
			if len(node.chapters) > 0 && json.Unmarshal(node.chapters, &items) == nil && len(items) > 0 {
				owner = node.owner
				return assemble()
			}
		}
	}

	if err := json.Unmarshal([]byte(clean), &items); err == nil && len(items) > 0 {
		return assemble()
	}

	if braceStart < 0 && arrayStart < 0 {
		return nil, nil, errors.New("no JSON object in response")
	}

	return nil, nil, errors.New("no valid chapter after validation")
}

func FilterChaptersByRepoMap(chapters []cognitive.OutlineChapter, m *RepoMap) ([]cognitive.OutlineChapter, []string) {
	if m == nil {
		return chapters, nil
	}
	realFiles := make(map[string]bool, len(m.Files))
	for _, f := range m.Files {
		realFiles[f.Path] = true
	}

	var filtered []cognitive.OutlineChapter
	var dropped []string

	for _, ch := range chapters {
		var keptFiles []cognitive.ChapterFile
		for _, f := range ch.Files {
			if realFiles[f.Path] {
				var keptCompanions []string
				for _, comp := range f.CompanionFiles {
					if realFiles[comp] {
						keptCompanions = append(keptCompanions, comp)
					}
				}
				f.CompanionFiles = keptCompanions
				keptFiles = append(keptFiles, f)
			} else {
				dropped = append(dropped, f.Path)
			}
		}
		if len(keptFiles) > 0 {
			ch.Files = keptFiles
			filtered = append(filtered, ch)
		}
	}
	return filtered, dropped
}

type walkedFile struct {
	rel  string
	full string
	size int64
}

func readFileLimited(path string, limit int64) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	buf := make([]byte, limit)
	n, err := f.Read(buf)
	if err != nil && n == 0 {
		return "", err
	}
	return string(buf[:n]), nil
}

func walkContentFiles(root string, patterns cognitive.Patterns, prefixScope ...string) ([]walkedFile, error) {
	var scope string
	if len(prefixScope) > 0 {
		scope = strings.Trim(filepath.ToSlash(prefixScope[0]), "/ ")
	}

	const maxDirectoryDepth = 16
	var out []walkedFile
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, rerr := filepath.Rel(root, p)
		if rerr != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)

		if d.IsDir() {
			if p == root || rel == "." {
				return nil
			}
			// Cap traversal at 16 levels to prevent symlink loops and unbounded recursion.
			if strings.Count(rel, "/") >= maxDirectoryDepth {
				return filepath.SkipDir
			}
			name := d.Name()
			if name == ".git" || name == "node_modules" || patterns.IsNonContentDir(rel) {
				return filepath.SkipDir
			}
			if scope != "" {
				if !strings.HasPrefix(scope+"/", rel+"/") && !strings.HasPrefix(rel+"/", scope+"/") {
					return filepath.SkipDir
				}
			}
			return nil
		}

		if scope != "" && !strings.HasPrefix(rel+"/", scope+"/") {
			return nil
		}

		if patterns.IsBinaryOrArchiveFile(rel) || patterns.IsNonContentFile(rel) || cognitive.IsGeneratedCodeArtifact(rel) {
			return nil
		}
		if !patterns.IsCodeFile(rel) && !patterns.IsDocFile(rel) && !isMonorepoManifestBasename(d.Name()) {
			return nil
		}
		var size int64
		if fi, err := d.Info(); err == nil {
			size = fi.Size()
		}
		out = append(out, walkedFile{rel: rel, full: p, size: size})
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
