package mdpat

import (
	"regexp"
	"strings"
)

// WarningAdmonitionRe matches explicit warning/caution callouts; [!IMPORTANT] is excluded because it denotes general design notes.
var WarningAdmonitionRe = regexp.MustCompile(`(?i)\[!(?:WARNING|CAUTION)\]|:::warning`)

var (
	gotchaCJKTokens = []string{"踩坑", "陷阱", "反模式", "避坑", "破坏性变更", "不兼容", "警告", "慎用"}
	gotchaWordTokens = map[string]bool{
		"breaking":     true,
		"gotcha":       true,
		"gotchas":      true,
		"pitfall":      true,
		"pitfalls":     true,
		"antipattern":  true,
		"antipatterns": true,
		"deprecated":   true,
		"deprecation":  true,
		"caveat":       true,
		"caveats":      true,
		"migration":    true,
		"migrations":   true,
		"warning":      true,
		"warnings":     true,
		"caution":      true,
		"workaround":   true,
		"workarounds":  true,
	}
)

// GotchaPgRegexPattern mirrors the gotcha vocabulary for PostgreSQL case-insensitive (~*) pre-filtering.
const GotchaPgRegexPattern = `(?:\y(?:breaking|gotchas?|pitfalls?|anti-?patterns?|deprecated|deprecation|caveats?|migration|migrations|warnings?|caution|workarounds?)\y|踩坑|陷阱|反模式|避坑|破坏性变更|不兼容|警告|慎用)`

// GotchaScanResult holds signals discovered outside Markdown code fences and inline code spans.
type GotchaScanResult struct {
	AdmonitionMarker string
	GotchaHeading    string
	HasTextSignal    bool
}

// StripInlineCode replaces inline backtick/tilde code spans with spaces to prevent literal syntax tokens from false-triggering text scans.
func StripInlineCode(s string) string {
	s = InlineFenceSpanRe.ReplaceAllString(s, " ")
	return InlineCodeRe.ReplaceAllString(s, " ")
}

// ForEachNonFencedLine invokes fn for each Markdown line outside fenced code blocks until fn returns false.
func ForEachNonFencedLine(text string, fn func(line string) bool) {
	if text == "" || fn == nil {
		return
	}
	normalized := strings.ReplaceAll(text, "\r\n", "\n")
	normalized = strings.ReplaceAll(normalized, "\r", "\n")

	var fenceChar byte
	fenceLen := 0
	for _, rawLine := range strings.Split(normalized, "\n") {
		line := strings.TrimRight(rawLine, "\r")
		if fenceLen > 0 {
			body := strings.TrimLeft(line, " \t")
			if len(body) >= fenceLen && body[0] == fenceChar && strings.Trim(body, string(fenceChar)+" \t") == "" {
				fenceChar = 0
				fenceLen = 0
			}
			continue
		}
		if m := FenceOpenRe.FindStringSubmatch(line); len(m) == 3 {
			// CommonMark: backtick fence info strings cannot contain backticks, so single-line ```foo``` stays inline prose.
			if !(m[1][0] == '`' && strings.ContainsRune(m[2], '`')) {
				fenceChar = m[1][0]
				fenceLen = len(m[1])
				continue
			}
		}
		if !fn(line) {
			return
		}
	}
}

// HasGotchaTextSignal reports whether any provided metadata or line string expresses a gotcha/breaking signal.
func HasGotchaTextSignal(parts ...string) bool {
	for _, raw := range parts {
		if hasGotchaTextSignalPart(raw) {
			return true
		}
	}
	return false
}

func hasGotchaTextSignalPart(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return false
	}
	lower := strings.ToLower(trimmed)
	if WarningAdmonitionRe.MatchString(lower) || strings.Contains(lower, "anti-pattern") {
		return true
	}
	for _, cjk := range gotchaCJKTokens {
		if strings.Contains(lower, cjk) {
			return true
		}
	}
	wordStart := -1
	for i := 0; i <= len(lower); i++ {
		isAlnum := i < len(lower) && ((lower[i] >= 'a' && lower[i] <= 'z') || (lower[i] >= '0' && lower[i] <= '9'))
		if isAlnum {
			if wordStart < 0 {
				wordStart = i
			}
			continue
		}
		if wordStart >= 0 {
			if gotchaWordTokens[lower[wordStart:i]] {
				return true
			}
			wordStart = -1
		}
	}
	return false
}

// ScanGotchaSignals scans Markdown content outside fenced code blocks and inline code spans in a single pass.
func ScanGotchaSignals(content string) GotchaScanResult {
	var res GotchaScanResult
	ForEachNonFencedLine(content, func(line string) bool {
		outsideInline := StripInlineCode(line)
		if res.AdmonitionMarker == "" {
			if loc := WarningAdmonitionRe.FindString(outsideInline); loc != "" {
				res.AdmonitionMarker = strings.ToLower(loc)
			}
		}
		if res.GotchaHeading == "" {
			if _, title, ok := ParseAtxHeading(line); ok {
				if HasGotchaTextSignal(StripInlineCode(title)) {
					res.GotchaHeading = title
				}
			}
		}
		if !res.HasTextSignal && HasGotchaTextSignal(outsideInline) {
			res.HasTextSignal = true
		}
		return res.AdmonitionMarker == "" || res.GotchaHeading == "" || !res.HasTextSignal
	})
	return res
}

// HasGotchaSignal reports whether metadata fields or non-fenced content lines carry a gotcha signal.
func HasGotchaSignal(content string, metadata ...string) bool {
	if HasGotchaTextSignal(metadata...) {
		return true
	}
	if strings.TrimSpace(content) == "" {
		return false
	}
	return ScanGotchaSignals(content).HasTextSignal
}
