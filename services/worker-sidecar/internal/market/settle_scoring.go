package market

import (
	"context"
	"fmt"
	"math"
	"strings"
	"unicode/utf8"

	"github.com/opengits/worker-sidecar/internal/armor"
	"github.com/opengits/worker-sidecar/internal/mdpat"
)

func clampScore(v float64) int {
	return int(math.Max(0, math.Min(100, math.Round(v))))
}

type PipelineScoreDims struct {
	Coverage     int `json:"coverage"`
	Practicality int `json:"practicality"`
	Pedagogy     int `json:"pedagogy"`
	Modernity    int `json:"modernity"`
	Production   int `json:"production"`
}

func PipelineScoreTotalAST(_ context.Context, chapterCount int, docs []PipelineScoreDoc) int {
	total, _, _ := EvaluatePhysicalPipelineScore(chapterCount, RepoAuditMeta{}, docs)
	return total
}

func PipelineScoreTotalASTWithDims(_ context.Context, chapterCount int, docs []PipelineScoreDoc) (int, PipelineScoreDims) {
	total, _, dims := EvaluatePhysicalPipelineScore(chapterCount, RepoAuditMeta{}, docs)
	return total, dims
}

var nonSourceFenceLangs = map[string]bool{
	"mermaid": true, "bash": true, "sh": true, "shell": true, "zsh": true, "console": true,
	"powershell": true, "ps1": true, "pwsh": true, "cmd": true, "bat": true,
	"json": true, "jsonc": true, "yaml": true, "yml": true, "toml": true, "ini": true, "xml": true,
	"csv": true, "txt": true, "text": true, "plain": true, "output": true, "diff": true,
	"ascii": true, "md": true, "markdown": true, "math": true, "latex": true, "env": true, "dotenv": true,
}

func EvaluatePhysicalPipelineScore(chapterCount int, meta RepoAuditMeta, docs []PipelineScoreDoc) (int, []PipelineDimensionItem, PipelineScoreDims) {
	processed, validProcessed, errored, nonEmptyDocs := 0, 0, 0, 0
	for _, d := range docs {
		trimmed := strings.TrimSpace(d.Content)
		if trimmed != "" {
			nonEmptyDocs++
		}
		if d.Status == "PROCESSED" {
			processed++
			if utf8.RuneCountInString(trimmed) >= 80 {
				validProcessed++
			}
		}
		if d.Status == "ERROR" {
			errored++
		}
	}
	expectedChapters := len(docs)
	if chapterCount > expectedChapters {
		expectedChapters = chapterCount
	}
	compScore := 0
	compDetail := "0 章有效交付"
	if expectedChapters > 0 && len(docs) > 0 {
		compScore = clampScore(float64(validProcessed)/float64(expectedChapters)*100.0 - float64(errored)/float64(expectedChapters)*40.0)
		compDetail = fmt.Sprintf("%d/%d 章有效交付 · %d 报错", validProcessed, expectedChapters, errored)
	} else if expectedChapters > 0 {
		compDetail = fmt.Sprintf("0/%d 章有效交付 · 0 报错", expectedChapters)
	}

	synScore := 0
	synDetail := "无正文可检"
	unclosedFenceDocs, residualSlots, brokenMermaid, leakedSentinels := 0, 0, 0, 0
	if nonEmptyDocs > 0 {
		for _, d := range docs {
			if strings.TrimSpace(d.Content) == "" {
				continue
			}
			if hasUnclosedCodeFence(d.Content) {
				unclosedFenceDocs++
			}
			residualSlots += len(armor.ScanResidualCodeSlots(d.Content))
			for _, b := range armor.EnumerateFencedBlocks(d.Content) {
				if strings.EqualFold(b.Lang, "mermaid") && !isValidMermaidBlock(b.Body) {
					brokenMermaid++
				}
			}
			leakedSentinels += countLeakedSentinels(d.Content)
		}
		penalty := unclosedFenceDocs*40 + residualSlots*25 + brokenMermaid*20 + leakedSentinels*30
		synScore = clampScore(100.0 - float64(penalty))
		if penalty == 0 {
			synDetail = "围栏与图表完好 · 0 残余泄漏"
		} else {
			synDetail = fmt.Sprintf("未闭合围栏 %d · 残余槽 %d · 图表/模板异常 %d", unclosedFenceDocs, residualSlots, brokenMermaid+leakedSentinels)
		}
	}

	groundScore := 0
	groundDetail := "无正文可检"
	isWebOrDocMode := strings.EqualFold(meta.Owner, "web-doc") ||
		strings.EqualFold(meta.SourceType, "web") ||
		strings.EqualFold(meta.IngestMode, "text_only") ||
		strings.EqualFold(meta.Preset, "cheatsheet") ||
		strings.EqualFold(meta.Preset, "faithful")

	sourceBlocks, preciseBlocks, barePathBlocks := 0, 0, 0
	if !isWebOrDocMode {
		for _, d := range docs {
			if strings.TrimSpace(d.Content) == "" {
				continue
			}
			exemptIllustrative := 0
			for _, b := range armor.EnumerateFencedBlocks(d.Content) {
				lang := strings.ToLower(strings.TrimSpace(b.Lang))
				if nonSourceFenceLangs[lang] {
					continue
				}
				if lang == "" && !armor.IsResolvedFenceHeader(b.FirstLine) {
					continue
				}
				if !armor.IsResolvedFenceHeader(b.FirstLine) &&
					exemptIllustrative < armor.MaxIllustrativeContrastFencesPerChapter &&
					armor.IsIllustrativeContrastFence(b.FirstLine, b.Body) {
					exemptIllustrative++
					continue
				}
				sourceBlocks++
				if !b.BodyDroppable && hasClosingFenceLine(b.Body) && armor.IsResolvedFenceHeader(b.FirstLine) {
					if armor.HasPreciseFenceAnchor(b.FirstLine) {
						preciseBlocks++
					} else {
						barePathBlocks++
					}
				}
			}
		}
	}

	if !isWebOrDocMode && sourceBlocks > 0 {
		// Weight bare path comments (// file.rs) at 0.55x of precise #Symbol / (Lx-Ly) anchors so unanchored prose paths cannot score 100/100.
		effectiveRatio := (float64(preciseBlocks) + 0.55*float64(barePathBlocks)) / float64(sourceBlocks)
		if effectiveRatio >= 0.5 {
			groundScore = clampScore(90.0 + (effectiveRatio-0.5)*20.0)
		} else {
			groundScore = clampScore(40.0 + effectiveRatio*100.0)
		}
		if sourceBlocks >= 3 && preciseBlocks == 0 && groundScore > 75 {
			groundScore = 75
		}
		if barePathBlocks > 0 {
			groundDetail = fmt.Sprintf("%d/%d 精确锚点(符号/行号) · %d 仅路径 (%d%%)", preciseBlocks, sourceBlocks, barePathBlocks, int(math.Round(effectiveRatio*100)))
		} else {
			groundDetail = fmt.Sprintf("%d/%d 源码块具精确物理锚点 (%d%%)", preciseBlocks, sourceBlocks, int(math.Round(effectiveRatio*100)))
		}
	} else if nonEmptyDocs > 0 {
		if !isWebOrDocMode && (strings.EqualFold(meta.IngestMode, "code_only") || strings.EqualFold(meta.IngestMode, "hybrid")) {
			groundScore = 25
			groundDetail = "0 处源码块证据"
		} else if processed > 0 {
			expectZh := strings.HasPrefix(strings.ToLower(strings.TrimSpace(meta.TargetLanguage)), "zh")
			groundedDocs := 0
			for _, d := range docs {
				if d.Status != "PROCESSED" {
					continue
				}
				proseRunes, hanRunes := extractNonWhitespaceProseStats(d.Content)
				if proseRunes < 80 {
					continue
				}
				if expectZh && hanRunes < 20 && float64(hanRunes)/float64(proseRunes) < 0.08 {
					continue
				}
				groundedDocs++
			}
			groundScore = clampScore(float64(groundedDocs) / float64(processed) * 100.0)
			groundDetail = fmt.Sprintf("%d/%d 章正文与语种保真", groundedDocs, processed)
		} else {
			groundScore = 0
			groundDetail = "尚无已交付章节"
		}
	}

	structScore := 0
	structDetail := "尚无成稿章节"
	if processed > 0 {
		docsWithSubheadings := 0
		outOfBoundsRefs := 0
		maxChapter := expectedChapters
		if maxChapter < 1 {
			maxChapter = len(docs)
		}
		for _, d := range docs {
			if hasMarkdownSubheading(d.Content) && d.Status == "PROCESSED" {
				docsWithSubheadings++
			}
			for _, reg := range armor.SplitFencedRegions(d.Content) {
				if reg.IsFence {
					continue
				}
				for _, n := range mdpat.FindChapterRefs(reg.Text) {
					if n < 1 || n > maxChapter {
						outOfBoundsRefs++
					}
				}
			}
		}
		headingPts := float64(docsWithSubheadings) / float64(processed) * 65.0
		outlinePts := 12.0
		if chapterCount > 0 {
			outlinePts = 20.0
		}
		refPts := math.Max(0.0, 15.0-float64(outOfBoundsRefs)*5.0)
		structScore = clampScore(headingPts + outlinePts + refPts)
		structDetail = fmt.Sprintf("%d/%d 章小节层次清晰 · %d 越界引用", docsWithSubheadings, processed, outOfBoundsRefs)
	}

	dimensions := []PipelineDimensionItem{
		{Key: "completeness", Label: "交付完整度", Score: compScore, Detail: compDetail},
		{Key: "syntaxHealth", Label: "语法与渲染", Score: synScore, Detail: synDetail},
		{Key: "grounding", Label: "事实锚定", Score: groundScore, Detail: groundDetail},
		{Key: "structure", Label: "结构编排", Score: structScore, Detail: structDetail},
	}
	legacyDims := PipelineScoreDims{
		Coverage:     compScore,
		Practicality: groundScore,
		Pedagogy:     structScore,
		Modernity:    synScore,
		Production:   synScore,
	}
	total := clampScore(
		float64(compScore)*0.30 +
			float64(synScore)*0.30 +
			float64(groundScore)*0.25 +
			float64(structScore)*0.15,
	)
	return total, dimensions, legacyDims
}
