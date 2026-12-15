package ingest

import (
	"strings"
	"unicode/utf8"
)

func SanitizeOutlineBestUsedFor(raw []string) []string {
	seen := make(map[string]struct{}, len(raw))
	list := make([]string, 0, 4)
	for _, item := range raw {
		trimmed := strings.TrimSpace(item)
		if utf8.RuneCountInString(trimmed) > 120 {
			runes := []rune(trimmed)
			trimmed = string(runes[:120])
		}
		if trimmed == "" {
			continue
		}
		if _, dup := seen[trimmed]; dup {
			continue
		}
		seen[trimmed] = struct{}{}
		list = append(list, trimmed)
		if len(list) >= 4 {
			break
		}
	}
	return list
}

// ResolveBestUsedFor persists outline-curated entries only when at least 2 remain; sparse repos stay nil for read-side projection.
func ResolveBestUsedFor(fromOutline []string) []string {
	if sanitized := SanitizeOutlineBestUsedFor(fromOutline); len(sanitized) >= 2 {
		return sanitized
	}
	return nil
}
