package pipeline

import (
	"encoding/json"
	"log"
	"path"
	"strings"

	"github.com/opengits/worker-sidecar/internal/armor"
)

type widgetSourceRef struct {
	File      string `json:"file"`
	Symbol    string `json:"symbol,omitempty"`
	StartLine int    `json:"startLine,omitempty"`
	EndLine   int    `json:"endLine,omitempty"`
}

type memoryFieldSpec struct {
	Name    string  `json:"name"`
	Type    string  `json:"type,omitempty"`
	Size    float64 `json:"size"`
	Kind    string  `json:"kind,omitempty"`
	Pointer string  `json:"pointer,omitempty"`
	Note    string  `json:"note"`
}

type memoryVariantSpec struct {
	Label   string            `json:"label"`
	Summary string            `json:"summary,omitempty"`
	Fields  []memoryFieldSpec `json:"fields"`
}

type memoryLayoutSpec struct {
	Title     string              `json:"title"`
	Subtitle  string              `json:"subtitle,omitempty"`
	Unit      string              `json:"unit,omitempty"`
	Alignment int                 `json:"alignment,omitempty"`
	Variants  []memoryVariantSpec `json:"variants,omitempty"`
	Fields    []memoryFieldSpec   `json:"fields,omitempty"`
	SourceRef *widgetSourceRef    `json:"sourceRef,omitempty"`
}

type stateItemSpec struct {
	Name   string `json:"name"`
	Value  string `json:"value"`
	Status string `json:"status,omitempty"`
}

type stateFrameSpec struct {
	Label     string           `json:"label"`
	Summary   string           `json:"summary"`
	Highlight string           `json:"highlight,omitempty"`
	States    []stateItemSpec  `json:"states"`
	SourceRef *widgetSourceRef `json:"sourceRef,omitempty"`
}

type stateStepperSpec struct {
	Title    string           `json:"title"`
	Subtitle string           `json:"subtitle,omitempty"`
	Frames   []stateFrameSpec `json:"frames"`
}

type tradeoffRowSpec struct {
	Decision  string           `json:"decision"`
	Gain      string           `json:"gain"`
	Cost      string           `json:"cost"`
	AvoidWhen string           `json:"avoidWhen,omitempty"`
	SourceRef *widgetSourceRef `json:"sourceRef,omitempty"`
}

type tradeoffMatrixSpec struct {
	Title    string            `json:"title"`
	Subtitle string            `json:"subtitle,omitempty"`
	Rows     []tradeoffRowSpec `json:"rows"`
}

var explorableWidgetLangs = map[string]bool{
	"memory-layout":   true,
	"state-stepper":   true,
	"tradeoff-matrix": true,
}

func isExplorableWidgetFenceLang(lang string) bool {
	return explorableWidgetLangs[strings.ToLower(strings.TrimSpace(lang))]
}

// Removes trailing commas before closing '}' or ']' so minor LLM JSON syntax slips still validate cleanly.
func stripTrailingJSONCommas(raw string) string {
	var b strings.Builder
	b.Grow(len(raw))
	inString := false
	escaped := false
	for i := 0; i < len(raw); i++ {
		ch := raw[i]
		if inString {
			b.WriteByte(ch)
			if escaped {
				escaped = false
			} else if ch == '\\' {
				escaped = true
			} else if ch == '"' {
				inString = false
			}
			continue
		}
		if ch == '"' {
			inString = true
			b.WriteByte(ch)
			continue
		}
		if ch == ',' {
			j := i + 1
			for j < len(raw) && (raw[j] == ' ' || raw[j] == '\t' || raw[j] == '\r' || raw[j] == '\n') {
				j++
			}
			if j < len(raw) && (raw[j] == '}' || raw[j] == ']') {
				continue
			}
		}
		b.WriteByte(ch)
	}
	return b.String()
}

func buildWidgetPathLookup(refs []armor.ArmorFileRef) (exact map[string]string, uniqueBase map[string]string) {
	exact = make(map[string]string, len(refs))
	baseCounts := make(map[string]int, len(refs))
	baseMap := make(map[string]string, len(refs))
	for _, r := range refs {
		clean := strings.TrimPrefix(strings.TrimSpace(strings.ReplaceAll(r.Path, "\\", "/")), "./")
		if clean == "" {
			continue
		}
		exact[strings.ToLower(clean)] = clean
		base := strings.ToLower(path.Base(clean))
		baseCounts[base]++
		baseMap[base] = clean
	}
	uniqueBase = make(map[string]string, len(baseMap))
	for base, cnt := range baseCounts {
		if cnt == 1 {
			uniqueBase[base] = baseMap[base]
		}
	}
	return exact, uniqueBase
}

func groundWidgetSourceRef(ref *widgetSourceRef, exact, uniqueBase map[string]string) *widgetSourceRef {
	if ref == nil {
		return nil
	}
	clean := strings.TrimPrefix(strings.TrimSpace(strings.ReplaceAll(ref.File, "\\", "/")), "./")
	if clean == "" {
		return nil
	}
	if len(exact) == 0 {
		ref.File = clean
		return ref
	}
	lower := strings.ToLower(clean)
	if canonical, ok := exact[lower]; ok {
		ref.File = canonical
		return ref
	}
	if canonical, ok := uniqueBase[strings.ToLower(path.Base(clean))]; ok {
		ref.File = canonical
		return ref
	}
	// Strip hallucinated sourceRef rather than discarding a valid widget.
	return nil
}

func validateMemoryFields(fields []memoryFieldSpec) bool {
	if len(fields) == 0 || len(fields) > 16 {
		return false
	}
	for _, f := range fields {
		if strings.TrimSpace(f.Name) == "" || f.Size <= 0 || strings.TrimSpace(f.Note) == "" {
			return false
		}
	}
	return true
}

func validateAndCanonicalizeWidget(lang, raw string, exact, uniqueBase map[string]string) (string, bool) {
	cleaned := stripTrailingJSONCommas(strings.TrimSpace(strings.TrimPrefix(raw, "\uFEFF")))
	if cleaned == "" {
		return "", false
	}

	switch lang {
	case "memory-layout":
		var spec memoryLayoutSpec
		if err := json.Unmarshal([]byte(cleaned), &spec); err != nil {
			return "", false
		}
		if strings.TrimSpace(spec.Title) == "" {
			return "", false
		}
		if len(spec.Variants) > 0 {
			if len(spec.Variants) > 4 {
				spec.Variants = spec.Variants[:4]
			}
			for _, v := range spec.Variants {
				if strings.TrimSpace(v.Label) == "" || !validateMemoryFields(v.Fields) {
					return "", false
				}
			}
		} else if !validateMemoryFields(spec.Fields) {
			return "", false
		}
		spec.SourceRef = groundWidgetSourceRef(spec.SourceRef, exact, uniqueBase)
		out, err := json.MarshalIndent(spec, "", "  ")
		if err != nil {
			return "", false
		}
		return string(out), true

	case "state-stepper":
		var spec stateStepperSpec
		if err := json.Unmarshal([]byte(cleaned), &spec); err != nil {
			return "", false
		}
		if strings.TrimSpace(spec.Title) == "" || len(spec.Frames) < 2 || len(spec.Frames) > 8 {
			return "", false
		}
		for i := range spec.Frames {
			fr := &spec.Frames[i]
			if strings.TrimSpace(fr.Label) == "" || strings.TrimSpace(fr.Summary) == "" || len(fr.States) == 0 || len(fr.States) > 10 {
				return "", false
			}
			for _, st := range fr.States {
				if strings.TrimSpace(st.Name) == "" || strings.TrimSpace(st.Value) == "" {
					return "", false
				}
			}
			fr.SourceRef = groundWidgetSourceRef(fr.SourceRef, exact, uniqueBase)
		}
		out, err := json.MarshalIndent(spec, "", "  ")
		if err != nil {
			return "", false
		}
		return string(out), true

	case "tradeoff-matrix":
		var spec tradeoffMatrixSpec
		if err := json.Unmarshal([]byte(cleaned), &spec); err != nil {
			return "", false
		}
		if strings.TrimSpace(spec.Title) == "" || len(spec.Rows) < 2 || len(spec.Rows) > 8 {
			return "", false
		}
		for i := range spec.Rows {
			r := &spec.Rows[i]
			if strings.TrimSpace(r.Decision) == "" || strings.TrimSpace(r.Gain) == "" || strings.TrimSpace(r.Cost) == "" {
				return "", false
			}
			r.SourceRef = groundWidgetSourceRef(r.SourceRef, exact, uniqueBase)
		}
		out, err := json.MarshalIndent(spec, "", "  ")
		if err != nil {
			return "", false
		}
		return string(out), true
	}

	return "", false
}

// inferAndPromoteJSONWidget checks whether a ```json / ```jsonc fence carries an exact, unknown-field-free
// explorable widget payload (tradeoff-matrix, state-stepper, or memory-layout) so models that mislabel the
// fence as json still converge to the interactive widget while normal JSON configs stay untouched.
func inferAndPromoteJSONWidget(raw string, exact, uniqueBase map[string]string) (string, string, bool) {
	cleaned := stripTrailingJSONCommas(strings.TrimSpace(strings.TrimPrefix(raw, "\uFEFF")))
	if !strings.HasPrefix(cleaned, "{") {
		return "", "", false
	}
	checkStrict := func(dst any) bool {
		dec := json.NewDecoder(strings.NewReader(cleaned))
		dec.DisallowUnknownFields()
		return dec.Decode(dst) == nil
	}

	var tm tradeoffMatrixSpec
	if checkStrict(&tm) {
		if canonical, ok := validateAndCanonicalizeWidget("tradeoff-matrix", cleaned, exact, uniqueBase); ok {
			return "tradeoff-matrix", canonical, true
		}
	}
	var ss stateStepperSpec
	if checkStrict(&ss) {
		if canonical, ok := validateAndCanonicalizeWidget("state-stepper", cleaned, exact, uniqueBase); ok {
			return "state-stepper", canonical, true
		}
	}
	var ml memoryLayoutSpec
	if checkStrict(&ml) {
		if canonical, ok := validateAndCanonicalizeWidget("memory-layout", cleaned, exact, uniqueBase); ok {
			return "memory-layout", canonical, true
		}
	}
	return "", "", false
}

// SanitizeExplorableWidgetBlocks validates and grounds ```memory-layout / ```state-stepper / ```tradeoff-matrix
// fences deterministically (and promotes mislabeled ```json fences matching a strict widget schema),
// canonicalizing valid JSON and dropping malformed widget blocks so broken JSON never reaches readers.
func SanitizeExplorableWidgetBlocks(content string, refs []armor.ArmorFileRef) string {
	if !strings.Contains(content, "```memory-layout") &&
		!strings.Contains(content, "```state-stepper") &&
		!strings.Contains(content, "```tradeoff-matrix") &&
		!strings.Contains(content, "```json") {
		return content
	}

	exact, uniqueBase := buildWidgetPathLookup(refs)
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	var out []string

	i := 0
	for i < len(lines) {
		trimmed := strings.TrimSpace(lines[i])
		if strings.HasPrefix(trimmed, "```") {
			rest := strings.TrimSpace(strings.TrimPrefix(trimmed, "```"))
			langToken := rest
			if sp := strings.IndexAny(rest, " \t"); sp >= 0 {
				langToken = rest[:sp]
			}
			lang := strings.ToLower(strings.TrimSpace(langToken))
			isExplicitWidget := isExplorableWidgetFenceLang(lang)
			isJSONFence := lang == "json" || lang == "jsonc"
			if isExplicitWidget || isJSONFence {
				var bodyLines []string
				j := i + 1
				closed := false
				for j < len(lines) {
					if strings.TrimSpace(lines[j]) == "```" {
						closed = true
						break
					}
					bodyLines = append(bodyLines, lines[j])
					j++
				}
				rawBody := strings.Join(bodyLines, "\n")
				if isExplicitWidget {
					if closed {
						if canonical, ok := validateAndCanonicalizeWidget(lang, rawBody, exact, uniqueBase); ok {
							out = append(out, "```"+lang)
							out = append(out, strings.Split(canonical, "\n")...)
							out = append(out, "```")
						} else {
							log.Printf("[explorable-widget-gate] dropped malformed %s block", lang)
						}
						i = j + 1
						continue
					}
					log.Printf("[explorable-widget-gate] dropped unclosed %s block", lang)
					break
				}
				if closed {
					if promotedLang, canonical, ok := inferAndPromoteJSONWidget(rawBody, exact, uniqueBase); ok {
						log.Printf("[explorable-widget-gate] promoted mislabeled %s fence to %s", lang, promotedLang)
						out = append(out, "```"+promotedLang)
						out = append(out, strings.Split(canonical, "\n")...)
						out = append(out, "```")
						i = j + 1
						continue
					}
				}
			}
		}
		out = append(out, lines[i])
		i++
	}

	return strings.Join(out, "\n")
}
