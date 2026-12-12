package ingest

import (
	"fmt"
	"strings"

	"github.com/opengits/worker-sidecar/internal/platform/contracts"
)

// Populated from config/languages.json via contracts.CurriculumLabels for idempotent nav trees without TS/Go drift.

type curriculumLabels struct {
	MainText     string
	LabPrefix    string
	ChapterTitle func(order int) string
}

var curriculumLabelsTable = map[string]curriculumLabels{}

func init() {
	for code, spec := range contracts.CurriculumLabels {
		chapterFmt := spec.ChapterFmt
		curriculumLabelsTable[code] = curriculumLabels{
			MainText:     spec.MainText,
			LabPrefix:    spec.LabPrefix,
			ChapterTitle: func(order int) string { return fmt.Sprintf(chapterFmt, order) },
		}
	}
}

func curriculumLabelsFor(targetLang string) curriculumLabels {
	code := strings.ToLower(strings.TrimSpace(targetLang))
	if l, ok := curriculumLabelsTable[code]; ok {
		return l
	}
	switch {
	case strings.HasPrefix(code, "zh"):
		if strings.Contains(code, "tw") || strings.Contains(code, "hk") {
			return curriculumLabelsTable["zh-tw"]
		}
		return curriculumLabelsTable["zh-cn"]
	case strings.HasPrefix(code, "en"):
		return curriculumLabelsTable["en"]
	}
	return curriculumLabelsTable["zh-cn"]
}
