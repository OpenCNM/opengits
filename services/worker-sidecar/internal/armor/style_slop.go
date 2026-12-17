package armor

import (
	"math"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/opengits/worker-sidecar/internal/mdpat"
)

// StyleSlopMetrics captures read-only, deterministic mainline prose telemetry.
// All fenced code blocks, Mermaid diagrams, JSON widgets, YAML frontmatter, deep-dive
// <details data-layer="deep"> blocks, and inline code spans are excluded so source syntax
// never pollutes prose signals.
type StyleSlopMetrics struct {
	ProseUnits           int     // CJK ideographs + Latin word tokens in mainline prose
	NegParallelismCount  int     // "不是…而是…" / "并非…而是…" / "不仅…更…" / "not just … but …"
	NegParallelismPerK   float64 // NegParallelismCount per 1000 prose units
	MaxBoldLeadBulletRun int     // Longest consecutive run of "- **Bold**: ..." bullet lines
	ListLineRatio        float64 // Fraction of non-empty mainline prose lines formatted as list items
	PreachyTailCount     int     // Section-ending wrap-up or philosophical elevation sentences
	FillerPhraseCount    int     // Teacher/customer-service filler phrases anywhere in mainline prose
	FillerPhrasePerK     float64 // FillerPhraseCount per 1000 prose units
	EmDashPerK           float64 // "——" occurrences per 1000 prose units
	ParaLenStdDevNorm    float64 // Normalized paragraph length std-dev (CJK-rune / Latin-word units)
}

// MeasureStyleSlop computes read-only prose rhythm & AI-slop telemetry over body markdown
// (with YAML frontmatter already stripped). Matches MeasureLayers' mainline scope by excluding
// fences and <details data-layer="deep"> regions.
func MeasureStyleSlop(body string) StyleSlopMetrics {
	if strings.TrimSpace(body) == "" {
		return StyleSlopMetrics{}
	}
	regions := SplitLayerRegions(body)
	var m StyleSlopMetrics

	var proseBuf strings.Builder
	var paraLens []float64
	totalLines := 0
	listLines := 0
	boldBulletRun := 0
	emDashCount := 0

	var sectionBuf strings.Builder
	flushSectionTail := func() {
		sec := strings.TrimSpace(sectionBuf.String())
		sectionBuf.Reset()
		if sec == "" {
			return
		}
		if lastSent := lastProseSentence(sec); lastSent != "" && mdpat.SlopPreachyTailRe.MatchString(lastSent) {
			m.PreachyTailCount++
		}
	}

	for _, reg := range regions {
		if reg.IsFence || reg.IsDeepDive {
			boldBulletRun = 0
			continue
		}
		normalized := strings.ReplaceAll(reg.Text, "\r\n", "\n")
		for _, para := range strings.Split(normalized, "\n\n") {
			var paraProseLines []string
			for _, rawLine := range strings.Split(para, "\n") {
				trimmed := strings.TrimSpace(rawLine)
				if trimmed == "" {
					boldBulletRun = 0
					continue
				}
				if isStyleHeadingLine(trimmed) {
					flushSectionTail()
					boldBulletRun = 0
					continue
				}
				if isStyleStructuralLine(trimmed) {
					boldBulletRun = 0
					continue
				}
				totalLines++
				if isStyleListLine(trimmed) {
					listLines++
					if mdpat.SlopBoldLeadBulletRe.MatchString(trimmed) {
						boldBulletRun++
						if boldBulletRun > m.MaxBoldLeadBulletRun {
							m.MaxBoldLeadBulletRun = boldBulletRun
						}
					} else {
						boldBulletRun = 0
					}
				} else {
					boldBulletRun = 0
					paraProseLines = append(paraProseLines, trimmed)
				}

				stripped := stripInlineCodeSpans(trimmed)
				proseBuf.WriteString(stripped)
				proseBuf.WriteByte('\n')
				sectionBuf.WriteString(stripped)
				sectionBuf.WriteByte('\n')
				emDashCount += strings.Count(stripped, "——")
			}
			if len(paraProseLines) > 0 {
				units := countNormalizedProseUnits(strings.Join(paraProseLines, " "))
				if units > 0 {
					paraLens = append(paraLens, float64(units))
				}
			}
		}
	}
	flushSectionTail()

	fullProse := proseBuf.String()
	m.ProseUnits = countNormalizedProseUnits(fullProse)
	m.NegParallelismCount = len(mdpat.SlopNegParallelismRe.FindAllString(fullProse, -1))
	m.FillerPhraseCount = len(mdpat.SlopFillerPhraseRe.FindAllString(fullProse, -1))
	if m.ProseUnits > 0 {
		scale := 1000.0 / float64(m.ProseUnits)
		m.NegParallelismPerK = roundStyle2(float64(m.NegParallelismCount) * scale)
		m.FillerPhrasePerK = roundStyle2(float64(m.FillerPhraseCount) * scale)
		m.EmDashPerK = roundStyle2(float64(emDashCount) * scale)
	}
	if totalLines > 0 {
		m.ListLineRatio = roundStyle3(float64(listLines) / float64(totalLines))
	}
	if len(paraLens) >= 2 {
		m.ParaLenStdDevNorm = roundStyle2(styleStdDev(paraLens))
	}
	return m
}

// stripInlineCodeSpans replaces closed inline backtick spans with a single space so code tokens
// (paths, flags, comments) never trigger prose slop patterns or em-dash counts.
func stripInlineCodeSpans(s string) string {
	if !strings.ContainsRune(s, '`') {
		return s
	}
	var sb strings.Builder
	sb.Grow(len(s))
	n := len(s)
	last := 0
	for i := 0; i < n; {
		if s[i] == '`' && !isEscapedAt(s, i) {
			end, closed := ScanInlineCodeSpanEnd(s, i, n)
			if closed {
				sb.WriteString(s[last:i])
				sb.WriteByte(' ')
				last = end
				i = end
				continue
			}
			i = end
			continue
		}
		i++
	}
	sb.WriteString(s[last:])
	return sb.String()
}

// countNormalizedProseUnits counts CJK ideographs (1 unit each) + Latin word tokens (1 unit each)
// outside inline code spans so Chinese and English chapters share comparable scale.
func countNormalizedProseUnits(s string) int {
	units := 0
	inWord := false
	n := len(s)
	for i := 0; i < n; {
		if s[i] == '`' && !isEscapedAt(s, i) {
			end, closed := ScanInlineCodeSpanEnd(s, i, n)
			if closed {
				inWord = false
				i = end
				continue
			}
			i = end
			continue
		}
		r, w := utf8.DecodeRuneInString(s[i:])
		i += w
		if unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r) || unicode.Is(unicode.Hangul, r) {
			units++
			inWord = false
			continue
		}
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			if !inWord {
				units++
				inWord = true
			}
			continue
		}
		inWord = false
	}
	return units
}

func isStyleHeadingLine(trimmed string) bool {
	if trimmed == "" || trimmed[0] != '#' {
		return false
	}
	h := 0
	for h < len(trimmed) && trimmed[h] == '#' {
		h++
	}
	return h <= 6 && (h == len(trimmed) || trimmed[h] == ' ' || trimmed[h] == '\t')
}

func isStyleStructuralLine(trimmed string) bool {
	if trimmed == "---" || trimmed == "***" || trimmed == "___" {
		return true
	}
	if strings.HasPrefix(trimmed, "|") || strings.HasPrefix(trimmed, ">") {
		return true
	}
	lower := strings.ToLower(trimmed)
	if strings.HasPrefix(lower, "<summary") || strings.HasSuffix(lower, "</summary>") {
		return true
	}
	if strings.HasPrefix(trimmed, "<!--") && strings.HasSuffix(trimmed, "-->") {
		return true
	}
	if tag, ok := ScanProseTag(trimmed, 0, len(trimmed)); ok && tag.End == len(trimmed) {
		return true
	}
	return false
}

func isStyleListLine(trimmed string) bool {
	if trimmed == "-" || trimmed == "*" || trimmed == "+" ||
		strings.HasPrefix(trimmed, "- ") || strings.HasPrefix(trimmed, "* ") || strings.HasPrefix(trimmed, "+ ") ||
		strings.HasPrefix(trimmed, "-\t") || strings.HasPrefix(trimmed, "*\t") || strings.HasPrefix(trimmed, "+\t") {
		return true
	}
	d := 0
	for d < len(trimmed) && trimmed[d] >= '0' && trimmed[d] <= '9' {
		d++
	}
	return d > 0 && d+1 < len(trimmed) && (trimmed[d] == '.' || trimmed[d] == ')') && (trimmed[d+1] == ' ' || trimmed[d+1] == '\t')
}

func isClosingQuoteOrParen(r rune) bool {
	switch r {
	case '”', '’', '"', '\'', '）', ')', '】', ']', '」', '』', '》':
		return true
	default:
		return false
	}
}

// lastProseSentence isolates the final sentence from a section's inline-code-stripped prose.
// ASCII '.'/'!'/'?' only terminate a sentence when followed by whitespace so dotted tokens like
// "v1.2" or "sds.c" never split mid-sentence.
func lastProseSentence(sec string) string {
	lines := strings.Split(strings.TrimSpace(sec), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if line == "" {
			continue
		}
		lastBreak := 0
		n := len(line)
		for pos := 0; pos < n; {
			r, w := utf8.DecodeRuneInString(line[pos:])
			next := pos + w
			isCJKTerm := r == '。' || r == '！' || r == '？'
			isASCIITerm := r == '.' || r == '!' || r == '?'
			if !isCJKTerm && !isASCIITerm {
				pos = next
				continue
			}
			for next < n {
				nr, nw := utf8.DecodeRuneInString(line[next:])
				if !isClosingQuoteOrParen(nr) {
					break
				}
				next += nw
			}
			if isASCIITerm {
				if next >= n || (line[next] != ' ' && line[next] != '\t') {
					pos += w
					continue
				}
			}
			if strings.TrimSpace(line[next:]) != "" {
				lastBreak = next
			}
			pos = next
		}
		if lastBreak > 0 && lastBreak < n {
			return strings.TrimSpace(line[lastBreak:])
		}
		return line
	}
	return ""
}

func styleStdDev(vals []float64) float64 {
	if len(vals) < 2 {
		return 0
	}
	sum := 0.0
	for _, v := range vals {
		sum += v
	}
	mean := sum / float64(len(vals))
	var sq float64
	for _, v := range vals {
		d := v - mean
		sq += d * d
	}
	return math.Sqrt(sq / float64(len(vals)))
}

func roundStyle2(v float64) float64 { return math.Round(v*100) / 100 }
func roundStyle3(v float64) float64 { return math.Round(v*1000) / 1000 }
