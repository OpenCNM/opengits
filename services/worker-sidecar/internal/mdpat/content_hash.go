package mdpat

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

// NormalizeContentLang collapses UI sentinel strings ("none", "other") to "" so CAS
// content hashes and DocumentContent.lang align across Go and TypeScript.
func NormalizeContentLang(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.EqualFold(trimmed, "none") || strings.EqualFold(trimmed, "other") {
		return ""
	}
	return trimmed
}

// ComputeContentHash matches TS computeContentHash: sha256(CRLF->LF + trim + "\0" + normalizedLang).
func ComputeContentHash(content, lang string) string {
	normalized := strings.TrimSpace(strings.ReplaceAll(content, "\r\n", "\n"))
	cleanLang := NormalizeContentLang(lang)
	h := sha256.Sum256([]byte(normalized + "\x00" + cleanLang))
	return hex.EncodeToString(h[:])
}
