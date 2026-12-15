package mdpat

import "regexp"

// MachineDirectiveRe matches lines that may precede a file's doc comment while being neither code nor prose:
// shebangs, build constraints, C preprocessor lines (include guards, includes), interpreter pragmas and
// editor/linter directives. Preprocessor keywords must follow "#" directly so prose comments in scripting
// languages ("# error handling ...") stay comments.
var MachineDirectiveRe = regexp.MustCompile(`^(?:#!|//go:build\b|//\s*\+build\b|!\[|#(?:include|import|define|undef|if|ifdef|ifndef|elif|else|endif|error|pragma|line)\b|#\s*(?:include|import)\s*[<"]|#\s*-\*-|#\s*(?:coding|frozen_string_literal|typed|noqa|type|pylint|pyright|fmt:|isort:|shellcheck|yaml-language-server)\b|#\s*(?:vi|vim|ex):|//\s*(?:eslint-(?:disable|enable|ignore)|@ts-(?:check|expect-error|nocheck|ignore)|prettier-ignore|ktlint)|/\*\s*(?:eslint-(?:disable|enable|ignore)|prettier-ignore)\b)`)

// IsMachineDirectiveLine reports whether a trimmed line is a machine directive rather than code or prose.
func IsMachineDirectiveLine(line string) bool {
	return MachineDirectiveRe.MatchString(line)
}

// LicenseNoticeRe matches the generic vocabulary shared by licence banners.
var LicenseNoticeRe = regexp.MustCompile(`(?i)\bcopyright\b|\blicen[cs]e[sd]?\b|\bspdx\b|\ball rights reserved\b|\bpermission is hereby\b|\bwarrant(?:y|ies)\b`)

// IsLicenseNotice reports whether a comment paragraph is a licence notice. Callers drop a licence-led comment group
// whole, because licence text routinely trails into sentences no keyword list can enumerate.
func IsLicenseNotice(paragraph string) bool {
	return LicenseNoticeRe.MatchString(paragraph)
}
