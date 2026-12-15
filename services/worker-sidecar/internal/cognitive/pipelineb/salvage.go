package pipelineb

import (
	"encoding/json"
	"strings"
	"unicode"

	"github.com/opengits/worker-sidecar/internal/cognitive"
	"github.com/opengits/worker-sidecar/internal/pipeline"
)

func SalvageOutlineChapters(truncated string) []cognitive.OutlineChapter {
	if len(truncated) == 0 {
		return nil
	}
	clean, _ := pipeline.StripPayloadShell(truncated)
	clean = strings.TrimSpace(clean)
	if len(clean) == 0 {
		clean = truncated
	}

	candidates := scanChapterArrayElements(clean, maxChapters)
	if len(candidates) == 0 && clean != truncated {
		candidates = scanChapterArrayElements(truncated, maxChapters)
	}
	if len(candidates) == 0 {
		return nil
	}
	items := make([]rawChapterItem, 0, len(candidates))
	for _, c := range candidates {
		var item rawChapterItem
		if err := json.Unmarshal([]byte(c), &item); err != nil {
			continue
		}
		items = append(items, item)
	}
	if len(items) == 0 {
		return nil
	}
	out, err := validateAndAssembleOutline(items)
	if err != nil {
		return nil
	}
	return out
}

// SalvageOutlineWithMeta additionally recovers the book brief: it precedes the chapters in a response, so a cut tail
// must never cost the book-level contract that the surviving chapters were planned under.
func SalvageOutlineWithMeta(truncated string) ([]cognitive.OutlineChapter, *cognitive.BookNarrativeBrief) {
	chapters := SalvageOutlineChapters(truncated)
	if len(chapters) == 0 {
		return nil, nil
	}
	clean, _ := pipeline.StripPayloadShell(truncated)
	clean = strings.TrimSpace(clean)
	if len(clean) == 0 {
		clean = truncated
	}
	briefJSON := scanCompleteMemberObject(clean, "bookBrief")
	if briefJSON == "" && clean != truncated {
		briefJSON = scanCompleteMemberObject(truncated, "bookBrief")
	}
	return chapters, cognitive.DecodeBookBrief(json.RawMessage(briefJSON))
}

// scanCompleteMemberObject scans the outermost JSON object for a top-level (depth == 1) member whose key matches
// `key` and returns its balanced object value `{...}`. String state and brace/bracket depth are tracked across the
// full prefix so key names mentioned inside prose, array values, or nested objects never mask the real member.
func scanCompleteMemberObject(text, key string) string {
	start := strings.IndexByte(text, '{')
	if start < 0 {
		return ""
	}
	objDepth := 0
	arrDepth := 0
	inString := false
	escaped := false

	for i := start; i < len(text); i++ {
		ch := text[i]
		if inString {
			if escaped {
				escaped = false
				continue
			}
			if ch == '\\' {
				escaped = true
				continue
			}
			if ch == '"' {
				inString = false
			}
			continue
		}

		switch ch {
		case '{':
			objDepth++
		case '}':
			objDepth--
			if objDepth <= 0 {
				return ""
			}
		case '[':
			arrDepth++
		case ']':
			if arrDepth > 0 {
				arrDepth--
			}
		case '"':
			// Parse the string token; only a depth-1 object member key (outside arrays) can match `key`.
			j := i + 1
			strEsc := false
			for j < len(text) {
				c := text[j]
				if strEsc {
					strEsc = false
					j++
					continue
				}
				if c == '\\' {
					strEsc = true
					j++
					continue
				}
				if c == '"' {
					break
				}
				j++
			}
			if j >= len(text) {
				return ""
			}
			token := text[i+1 : j]
			i = j
			if objDepth == 1 && arrDepth == 0 && token == key {
				rest := strings.TrimLeftFunc(text[j+1:], unicode.IsSpace)
				if len(rest) == 0 || rest[0] != ':' {
					continue
				}
				rest = strings.TrimLeftFunc(rest[1:], unicode.IsSpace)
				if len(rest) == 0 || rest[0] != '{' {
					continue
				}
				if balanced := extractBalancedObject(rest); balanced != "" {
					return balanced
				}
				return ""
			}
		}
	}
	return ""
}

func extractBalancedObject(rest string) string {
	depth, inString, escaped := 0, false, false
	for i := 0; i < len(rest); i++ {
		ch := rest[i]
		switch {
		case escaped:
			escaped = false
		case inString && ch == '\\':
			escaped = true
		case ch == '"':
			inString = !inString
		case inString:
		case ch == '{':
			depth++
		case ch == '}':
			depth--
			if depth == 0 {
				return rest[:i+1]
			}
		}
	}
	return ""
}

// Anchor after "chapters" key before scanning {...} objects so truncated outer wrappers never hide inner chapters.
func scanChapterArrayElements(text string, limit int) []string {
	arrStart := -1
	if idx := strings.Index(text, `"chapters"`); idx >= 0 {
		if rel := strings.Index(text[idx:], "["); rel >= 0 {
			arrStart = idx + rel
		}
	}
	if arrStart < 0 {
		arrStart = strings.Index(text, "[")
	}
	if arrStart < 0 {
		return nil
	}

	var out []string
	depth := 0
	inString := false
	escaped := false
	start := -1
	for i := arrStart + 1; i < len(text) && len(out) < limit; i++ {
		ch := text[i]
		if escaped {
			escaped = false
			continue
		}
		if ch == '\\' {
			escaped = true
			continue
		}
		if ch == '"' {
			inString = !inString
			continue
		}
		if inString {
			continue
		}
		switch ch {
		case '{':
			if depth == 0 {
				start = i
			}
			depth++
		case '}':
			if depth > 0 {
				depth--
				if depth == 0 && start >= 0 {
					out = append(out, text[start:i+1])
					start = -1
				}
			}
		case ']':
			if depth == 0 {
				return out
			}
		}
	}
	return out
}
