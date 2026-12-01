package storeutil

import (
	"encoding/json"
	"strings"
)

const BaseEditionLabel = "标准教程"

var transcriptionPresetNames = map[string]string{
	"standard":   "教学解读",
	"deep":       "深度剖析",
	"cheatsheet": "速查手册",
	"faithful":   "忠实原文",
	"analogy":    "类比桥接",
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
		if trimmed != "标准教程" && trimmed != "默认" && trimmed != "教学解读版" && trimmed != "教学解读" && !strings.HasPrefix(trimmed, "讲法 ") {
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
			presetID = "standard"
			name = transcriptionPresetNames["standard"]
		}
		if presetID != "standard" {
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
	if base != "" && arch != "" && !strings.Contains(base, arch) {
		return base + " · " + arch
	}
	if base != "" {
		return base
	}
	return arch
}

func isGenericEditionLabel(trimmed string) bool {
	if trimmed == "" {
		return true
	}
	if trimmed == "标准教程" || trimmed == "默认" || trimmed == "教学解读版" || trimmed == "教学解读" {
		return true
	}
	lower := strings.ToLower(trimmed)
	return strings.HasPrefix(trimmed, "讲法 ") || strings.HasPrefix(lower, "ed_")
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
				if presetID != "" && presetID != "standard" {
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

// ExtractRepositorySummary returns the full untruncated single-line summary for an edition
// by prioritizing reviewLlm focus/highlights over repoProfile descriptions and prompts.
func ExtractRepositorySummary(rawProfile, rawReviewLlm []byte, preferredLang string) string {
	if len(rawReviewLlm) > 0 {
		var review struct {
			Unavailable   bool   `json:"unavailable"`
			FocusSummary  string `json:"focusSummary"`
			CoreHighlight string `json:"coreHighlight"`
			Summary       string `json:"summary"`
		}
		if err := json.Unmarshal(rawReviewLlm, &review); err == nil && !review.Unavailable {
			for _, candidate := range []string{review.FocusSummary, review.CoreHighlight, review.Summary} {
				if norm := normalizeInlineSummary(candidate); norm != "" {
					return norm
				}
			}
		}
	}

	if len(rawProfile) == 0 {
		return ""
	}
	var profile map[string]any
	if err := json.Unmarshal(rawProfile, &profile); err != nil || profile == nil {
		return ""
	}

	keys := []string{"focusSummary", "descriptionZh", "description", "summary", "descriptionEn", "transcriptionPrompt"}
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(preferredLang)), "en") {
		keys = []string{"focusSummary", "descriptionEn", "description", "summary", "descriptionZh", "transcriptionPrompt"}
	}
	for _, k := range keys {
		if norm := readProfileString(profile, k); norm != "" {
			return norm
		}
	}
	return ""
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
