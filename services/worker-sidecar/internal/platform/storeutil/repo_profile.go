package storeutil

import (
	"encoding/json"
	"strings"
)

const (
	BaseEditionLabel            = "标准教程"
	standardPresetKey           = "standard"
	genericDefaultLabel         = "默认"
	genericThematicEditionLabel = "自定义专题"
	editionLabelPrefixZh        = "讲法 "
	editionIDPrefix             = "ed_"
)

var transcriptionPresetNames = map[string]string{
	standardPresetKey: "教学解读",
	"deep":            "深度剖析",
	"cheatsheet":      "速查手册",
	"faithful":        "忠实原文",
	"analogy":         "类比桥接",
}

var genericEditionLabels = map[string]bool{
	BaseEditionLabel:                                  true,
	genericDefaultLabel:                               true,
	transcriptionPresetNames[standardPresetKey]:       true,
	transcriptionPresetNames[standardPresetKey] + "版": true,
	genericThematicEditionLabel:                       true,
}

// IsTranslatedRepoProfile reports whether repoProfile belongs to a translated edition
// linked back to its canonical mother edition via translationOfRepositoryId.
func IsTranslatedRepoProfile(rawProfile []byte) bool {
	if len(rawProfile) == 0 {
		return false
	}
	var profile map[string]any
	if err := json.Unmarshal(rawProfile, &profile); err != nil || profile == nil {
		return false
	}
	raw, ok := profile["translationOfRepositoryId"].(string)
	return ok && strings.TrimSpace(raw) != ""
}

// DeriveEditionLabel resolves a human-readable edition badge from repoProfile,
// falling back to BaseEditionLabel when the repository is the default standard edition.
func DeriveEditionLabel(rawProfile []byte) string {
	if len(rawProfile) == 0 {
		return BaseEditionLabel
	}
	var profile map[string]any
	if err := json.Unmarshal(rawProfile, &profile); err != nil || profile == nil {
		return BaseEditionLabel
	}
	if label, ok := profile["editionLabel"].(string); ok && strings.TrimSpace(label) != "" {
		trimmed := strings.TrimSpace(label)
		if !isGenericEditionLabel(trimmed) {
			return trimmed
		}
	}
	if model, ok := profile["transcriptionModel"].(string); ok && strings.TrimSpace(model) != "" {
		return strings.TrimSpace(model)
	}
	if model, ok := profile["model"].(string); ok && strings.TrimSpace(model) != "" {
		return strings.TrimSpace(model)
	}
	var presetID string
	if ep, ok := profile["editionPreset"].(string); ok && strings.TrimSpace(ep) != "" {
		presetID = strings.TrimSpace(ep)
	} else if tp, ok := profile["transcriptionPreset"].(string); ok && strings.TrimSpace(tp) != "" {
		presetID = strings.TrimSpace(tp)
	}
	if presetID != "" {
		name, exists := transcriptionPresetNames[presetID]
		if !exists {
			presetID = standardPresetKey
			name = transcriptionPresetNames[standardPresetKey]
		}
		if presetID != standardPresetKey {
			return name + "版"
		}
	}
	return BaseEditionLabel
}

// DeriveEditionLabelFromProfile returns the non-default edition label, or empty string for base editions.
func DeriveEditionLabelFromProfile(rawProfile []byte) string {
	lbl := DeriveEditionLabel(rawProfile)
	if lbl == BaseEditionLabel {
		return ""
	}
	return lbl
}

var pedagogicalArchetypeNames = map[string]string{
	"CODE_DIVER":       "深度源码",
	"SYSTEM_ARCHITECT": "宏观架构",
	"ARCHITECTURE":     "宏观架构",
	"HOLISTIC_PRIMER":  "通俗入门",
	"COMPREHENSIVE":    "通俗入门",
	"TUTORIAL":         "通俗入门",
	"FOCUSED_CORE":     "直击核心",
	"PRACTICAL":        "直击核心",
	"PRODUCTION":       "直击核心",
	"BALANCED":         "全能综合",
}

// DeriveArchetypeLabel extracts the pedagogical archetype label from reviewLlm JSON.
func DeriveArchetypeLabel(rawReviewLlm []byte) string {
	if len(rawReviewLlm) == 0 {
		return ""
	}
	var review struct {
		Unavailable bool   `json:"unavailable"`
		Archetype   string `json:"archetype"`
	}
	if err := json.Unmarshal(rawReviewLlm, &review); err != nil || review.Unavailable {
		return ""
	}
	key := strings.ToUpper(strings.TrimSpace(review.Archetype))
	return pedagogicalArchetypeNames[key]
}

// DeriveEditionLabelWithReview combines edition preset/custom label with reviewLlm archetype
// so editions sharing the same preset remain distinguishable in MCP and connect dialogs.
func DeriveEditionLabelWithReview(rawProfile, rawReviewLlm []byte) string {
	base := DeriveEditionLabelFromProfile(rawProfile)
	arch := DeriveArchetypeLabel(rawReviewLlm)
	if isPlaceholderCustomEdition(rawProfile) {
		if shortFocus := extractConciseEditionFocus(rawProfile, rawReviewLlm); shortFocus != "" {
			if arch != "" && !strings.Contains(shortFocus, arch) {
				return shortFocus + " · " + arch
			}
			return shortFocus
		}
		if arch != "" {
			return genericThematicEditionLabel + " · " + arch
		}
	}
	if base != "" && arch != "" && !strings.Contains(base, arch) {
		return base + " · " + arch
	}
	if base != "" {
		return base
	}
	return arch
}

func isGenericEditionLabel(trimmed string) bool {
	if trimmed == "" || genericEditionLabels[trimmed] {
		return true
	}
	lower := strings.ToLower(trimmed)
	return strings.HasPrefix(trimmed, editionLabelPrefixZh) || strings.HasPrefix(lower, editionIDPrefix)
}

func isPlaceholderCustomEdition(rawProfile []byte) bool {
	if len(rawProfile) == 0 {
		return false
	}
	var profile map[string]any
	if err := json.Unmarshal(rawProfile, &profile); err != nil || profile == nil {
		return false
	}
	label, _ := profile["editionLabel"].(string)
	return strings.TrimSpace(label) == genericThematicEditionLabel
}

func extractConciseEditionFocus(rawProfile, rawReviewLlm []byte) string {
	var raw string
	if len(rawReviewLlm) > 0 {
		var review struct {
			Unavailable  bool   `json:"unavailable"`
			FocusSummary string `json:"focusSummary"`
		}
		if err := json.Unmarshal(rawReviewLlm, &review); err == nil && !review.Unavailable {
			raw = normalizeInlineSummary(review.FocusSummary)
		}
	}
	if raw == "" && len(rawProfile) > 0 {
		var profile map[string]any
		if err := json.Unmarshal(rawProfile, &profile); err == nil && profile != nil {
			raw = readProfileString(profile, "focusSummary")
			if raw == "" {
				raw = readProfileString(profile, "transcriptionPrompt")
			}
		}
	}
	if raw == "" {
		return ""
	}
	for _, sep := range []string{"。", "；", "，", ".", ";", ","} {
		if idx := strings.Index(raw, sep); idx > 0 {
			clause := strings.TrimSpace(raw[:idx])
			if len([]rune(clause)) >= 4 {
				raw = clause
				break
			}
		}
	}
	return truncateSummaryRunes(raw, 20)
}

// DeriveScopeEditionLabel resolves a pedagogical style + archetype badge for UI scopes
// where models are rendered separately, avoiding model duplication or generic filler labels.
func DeriveScopeEditionLabel(rawProfile, rawReviewLlm []byte) string {
	var style string
	if len(rawProfile) > 0 {
		var profile map[string]any
		if err := json.Unmarshal(rawProfile, &profile); err == nil && profile != nil {
			if label, ok := profile["editionLabel"].(string); ok {
				trimmed := strings.TrimSpace(label)
				if !isGenericEditionLabel(trimmed) {
					style = trimmed
				}
			}
			if style == "" {
				var presetID string
				if ep, ok := profile["editionPreset"].(string); ok && strings.TrimSpace(ep) != "" {
					presetID = strings.TrimSpace(ep)
				} else if tp, ok := profile["transcriptionPreset"].(string); ok && strings.TrimSpace(tp) != "" {
					presetID = strings.TrimSpace(tp)
				}
				if presetID != "" && presetID != standardPresetKey {
					if name, exists := transcriptionPresetNames[presetID]; exists {
						style = name
					}
				}
			}
		}
	}

	arch := DeriveArchetypeLabel(rawReviewLlm)
	if style != "" && arch != "" && !strings.Contains(style, arch) {
		return style + " · " + arch
	}
	if style != "" {
		return style
	}
	return arch
}

// ExtractRepositoryModels returns deduplicated transcription model names from DB array
// values, falling back to repoProfile model keys when the DB column is empty.
func ExtractRepositoryModels(dbModels []string, rawProfile []byte) []string {
	seen := make(map[string]struct{}, len(dbModels))
	out := make([]string, 0, len(dbModels))
	for _, raw := range dbModels {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		if _, ok := seen[trimmed]; ok {
			continue
		}
		seen[trimmed] = struct{}{}
		out = append(out, trimmed)
	}
	if len(out) > 0 || len(rawProfile) == 0 {
		return out
	}

	var profile map[string]any
	if err := json.Unmarshal(rawProfile, &profile); err != nil || profile == nil {
		return out
	}
	for _, key := range []string{"transcriptionModel", "model", "activeModel"} {
		if val, ok := profile[key].(string); ok {
			trimmed := strings.TrimSpace(val)
			if trimmed != "" {
				return []string{trimmed}
			}
		}
	}
	return out
}

func normalizeInlineSummary(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	return strings.Join(strings.Fields(trimmed), " ")
}

func readProfileString(profile map[string]any, key string) string {
	if profile == nil {
		return ""
	}
	if val, ok := profile[key].(string); ok {
		return normalizeInlineSummary(val)
	}
	return ""
}

const (
	thematicPromptMaxRunes = 160
	backboneMaxChapters    = 4
)

// SummaryProjectionOptions controls thematic summary prioritization, language parity, and outline backbone fallback.
type SummaryProjectionOptions struct {
	Edition       string
	PreferredLang string
	ChapterTitles []string
}

func truncateSummaryRunes(s string, maxRunes int) string {
	norm := normalizeInlineSummary(s)
	if maxRunes <= 0 {
		return norm
	}
	runes := []rune(norm)
	if len(runes) <= maxRunes {
		return norm
	}
	return strings.TrimSpace(string(runes[:maxRunes])) + "..."
}

func formatChapterBackbone(titles []string) string {
	if len(titles) == 0 {
		return ""
	}
	clean := make([]string, 0, minInt(len(titles), backboneMaxChapters))
	seen := make(map[string]struct{}, backboneMaxChapters)
	for _, raw := range titles {
		t := normalizeInlineSummary(raw)
		if t == "" {
			continue
		}
		key := strings.ToLower(t)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		clean = append(clean, t)
		if len(clean) >= backboneMaxChapters {
			break
		}
	}
	if len(clean) == 0 {
		return ""
	}
	return strings.Join(clean, " → ")
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func resolveLanguageFromProfileMap(profile map[string]any, preferredLang string) string {
	if trimmed := strings.TrimSpace(preferredLang); trimmed != "" {
		return trimmed
	}
	for _, key := range []string{"targetLanguage", "language", "lang"} {
		if v := readProfileString(profile, key); v != "" {
			return v
		}
	}
	return ""
}

// ResolveProfileLanguage extracts target language from repoProfile when caller omits preferredLang.
func ResolveProfileLanguage(rawProfile []byte, preferredLang string) string {
	if trimmed := strings.TrimSpace(preferredLang); trimmed != "" {
		return trimmed
	}
	if len(rawProfile) == 0 {
		return ""
	}
	var profile map[string]any
	if err := json.Unmarshal(rawProfile, &profile); err != nil || profile == nil {
		return ""
	}
	return resolveLanguageFromProfileMap(profile, "")
}

// ExtractRepositorySummary returns the full untruncated single-line summary for an edition
// by prioritizing reviewLlm focus/highlights over repoProfile descriptions and prompts.
func ExtractRepositorySummary(rawProfile, rawReviewLlm []byte, preferredLang string) string {
	return ExtractRepositorySummaryWithOptions(rawProfile, rawReviewLlm, SummaryProjectionOptions{
		PreferredLang: preferredLang,
	})
}

// ExtractRepositorySummaryWithOptions resolves a single-line summary with thematic-slice awareness
// so custom editions prioritize focusSummary, prompt, and active outline backbone ahead of generic repo bios.
func ExtractRepositorySummaryWithOptions(rawProfile, rawReviewLlm []byte, opts SummaryProjectionOptions) string {
	var review struct {
		Unavailable   bool   `json:"unavailable"`
		FocusSummary  string `json:"focusSummary"`
		CoreHighlight string `json:"coreHighlight"`
		Summary       string `json:"summary"`
	}
	hasReview := false
	if len(rawReviewLlm) > 0 {
		if err := json.Unmarshal(rawReviewLlm, &review); err == nil && !review.Unavailable {
			hasReview = true
		}
	}

	var profile map[string]any
	if len(rawProfile) > 0 {
		_ = json.Unmarshal(rawProfile, &profile)
	}

	effLang := resolveLanguageFromProfileMap(profile, opts.PreferredLang)
	isEnglish := strings.HasPrefix(strings.ToLower(effLang), "en")

	edition := strings.TrimSpace(opts.Edition)
	intentMode := readProfileString(profile, "intentMode")
	transcriptionPrompt := readProfileString(profile, "transcriptionPrompt")
	if transcriptionPrompt == "" {
		transcriptionPrompt = readProfileString(profile, "customPrompt")
	}
	isThematic := strings.HasPrefix(edition, "ed_fq_") ||
		intentMode == "thematic_slice" ||
		(edition != "" && transcriptionPrompt != "")

	descKeys := []string{"descriptionZh", "description", "summary", "descriptionEn"}
	if isEnglish {
		descKeys = []string{"descriptionEn", "description", "summary", "descriptionZh"}
	}

	if isThematic {
		if hasReview {
			if norm := normalizeInlineSummary(review.FocusSummary); norm != "" {
				return norm
			}
		}
		if norm := readProfileString(profile, "focusSummary"); norm != "" {
			return norm
		}
		if transcriptionPrompt != "" {
			return truncateSummaryRunes(transcriptionPrompt, thematicPromptMaxRunes)
		}
		if backbone := formatChapterBackbone(opts.ChapterTitles); backbone != "" {
			return backbone
		}
		if hasReview {
			for _, candidate := range []string{review.CoreHighlight, review.Summary} {
				if norm := normalizeInlineSummary(candidate); norm != "" {
					return norm
				}
			}
		}
		for _, k := range descKeys {
			if norm := readProfileString(profile, k); norm != "" {
				return norm
			}
		}
		return ""
	}

	if hasReview {
		for _, candidate := range []string{review.FocusSummary, review.CoreHighlight, review.Summary} {
			if norm := normalizeInlineSummary(candidate); norm != "" {
				return norm
			}
		}
	}
	if norm := readProfileString(profile, "focusSummary"); norm != "" {
		return norm
	}
	for _, k := range descKeys {
		if norm := readProfileString(profile, k); norm != "" {
			return norm
		}
	}
	if transcriptionPrompt != "" {
		return truncateSummaryRunes(transcriptionPrompt, thematicPromptMaxRunes)
	}
	return formatChapterBackbone(opts.ChapterTitles)
}

// NormalizeTranslationLanguages deduplicates translated edition language codes,
// filtering placeholder markers while preserving original order.
func NormalizeTranslationLanguages(rawLangs []string) []string {
	if len(rawLangs) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(rawLangs))
	out := make([]string, 0, len(rawLangs))
	for _, raw := range rawLangs {
		trimmed := strings.TrimSpace(raw)
		lower := strings.ToLower(trimmed)
		if trimmed == "" || lower == "other" || lower == "none" {
			continue
		}
		if _, ok := seen[lower]; ok {
			continue
		}
		seen[lower] = struct{}{}
		out = append(out, trimmed)
	}
	return out
}
