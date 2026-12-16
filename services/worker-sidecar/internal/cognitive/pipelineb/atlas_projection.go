package pipelineb

import (
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/opengits/worker-sidecar/internal/atlas"
)

const (
	// Ranking weights for focused subgroup projection (physical file match > topic keyword > base confidence).
	atlasScoreBasePerConfidence = 10
	atlasScoreIntentFileMatch   = 80
	atlasScoreIntentTopicMatch  = 50
	// Hard character budget so giant repositories never inflate outline prompt tokens.
	maxAtlasSubGroupSectionRunes = 900
	maxAtlasSubGroupFilePathLen  = 48
)

func lookupAtlasNodeForPrefix(nodes map[string]atlas.Node, prefix string) (atlas.Node, bool) {
	if len(nodes) == 0 {
		return atlas.Node{}, false
	}
	norm := atlas.NormalizeDirPath(prefix)
	if n, ok := nodes[norm]; ok {
		return n, true
	}
	return atlas.Node{}, false
}

// selectFocusedAtlasSubGroups projects at most maxGroups compact subgroup hints from persisted
// RepoAtlasNodes, ranking by lightweight in-memory overlap with active IntentTopics within a strict
// rune budget so custom angles see relevant flat-directory clusters without inflating prompt tokens.
func selectFocusedAtlasSubGroups(m *RepoMap, panoSubs []SubsystemSpec, maxGroups int) []string {
	if m == nil || len(m.AtlasNodes) == 0 || maxGroups <= 0 {
		return nil
	}

	visible := make(map[string]bool, len(panoSubs))
	for _, s := range panoSubs {
		visible[atlas.NormalizeDirPath(s.Prefix)] = true
	}

	intentTokens := make([]string, 0, len(m.IntentTopics)*2)
	intentFiles := make(map[string]bool)
	for _, topic := range m.IntentTopics {
		if t := strings.ToLower(strings.TrimSpace(topic.Topic)); t != "" {
			intentTokens = append(intentTokens, t)
		}
		for _, f := range topic.Files {
			if norm := atlas.NormalizeFilePath(f); norm != "" {
				intentFiles[norm] = true
			}
		}
	}

	type scoredGroup struct {
		dirPath string
		sg      atlas.SubGroup
		score   int
	}
	var candidates []scoredGroup
	for dp, node := range m.AtlasNodes {
		if len(node.SubGroups) == 0 {
			continue
		}
		if len(visible) > 0 && !visible[dp] && dp != "" {
			continue
		}
		for _, sg := range node.SubGroups {
			if sg.Confidence < atlas.ConfidenceScout || len(sg.Files) == 0 {
				continue
			}
			sc := int(sg.Confidence)*atlasScoreBasePerConfidence + len(sg.Files)
			for _, f := range sg.Files {
				if intentFiles[atlas.NormalizeFilePath(f)] {
					sc += atlasScoreIntentFileMatch
				}
			}
			if len(intentTokens) > 0 {
				haystack := strings.ToLower(sg.Key + " " + sg.Label + " " + sg.Responsibility + " " + strings.Join(sg.Files, " "))
				for _, tok := range intentTokens {
					if strings.Contains(haystack, tok) {
						sc += atlasScoreIntentTopicMatch
					}
				}
			}
			candidates = append(candidates, scoredGroup{dirPath: dp, sg: sg, score: sc})
		}
	}
	if len(candidates) == 0 {
		return nil
	}

	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].score != candidates[j].score {
			return candidates[i].score > candidates[j].score
		}
		if candidates[i].dirPath != candidates[j].dirPath {
			return candidates[i].dirPath < candidates[j].dirPath
		}
		return candidates[i].sg.Key < candidates[j].sg.Key
	})
	if len(candidates) > maxGroups {
		candidates = candidates[:maxGroups]
	}

	lines := make([]string, 0, len(candidates))
	usedRunes := 0
	for _, c := range candidates {
		dirLabel := c.dirPath
		if dirLabel == "" {
			dirLabel = "."
		}
		sampleFiles := make([]string, 0, 4)
		for i, f := range c.sg.Files {
			if i >= 4 {
				break
			}
			sampleFiles = append(sampleFiles, atlas.TruncateRunes(f, maxAtlasSubGroupFilePathLen))
		}
		resp := atlas.TruncateRunes(c.sg.Responsibility, 45)
		var line string
		if resp != "" {
			line = fmt.Sprintf("- %s [%s]: %s (%s)", dirLabel, c.sg.Label, resp, strings.Join(sampleFiles, ", "))
		} else {
			line = fmt.Sprintf("- %s [%s]: (%s)", dirLabel, c.sg.Label, strings.Join(sampleFiles, ", "))
		}
		lineRunes := utf8.RuneCountInString(line) + 1
		if len(lines) > 0 && usedRunes+lineRunes > maxAtlasSubGroupSectionRunes {
			break
		}
		usedRunes += lineRunes
		lines = append(lines, line)
	}
	return lines
}
