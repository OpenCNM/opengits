package mdpat

import "regexp"

// MachineDirectiveRe matches non-prose prologue lines (shebangs, build constraints, preprocessor directives,
// JS/TS use-directives, Rust/C# attributes, and linter/formatter pragmas) that may precede a file's doc comment.
var MachineDirectiveRe = regexp.MustCompile(`^(?:#!|#\[|//go:(?:build|generate|embed)\b|//\s*\+build\b|//\s*(?:NOLINT\w*|@generated\b|Code generated\b|@flow\b)|///\s*<reference\b|#\s*(?:include|import)\s*[<"]|#\s*(?:define|undef|if|ifdef|ifndef|elif|else|endif|pragma|line|nullable|region|endregion)\b|#error\b|#\s*-\*-|#\s*(?:coding|frozen_string_literal|typed|noqa|type|pylint|pyright|fmt:|isort:|shellcheck|yaml-language-server|ruff:\s*noqa|@generated)\b|#\s*(?:vi|vim|ex):|//\s*(?:eslint-(?:disable|enable|ignore)|@ts-(?:check|expect-error|nocheck|ignore)|prettier-ignore|clang-format\s+(?:off|on)|ktlint)|/\*\s*(?:eslint-(?:disable|enable|ignore)|prettier-ignore|clang-format\s+(?:off|on)|(?:istanbul|c8)\s+ignore|@generated)\b|(?i)['"]use (?:strict|client|server)['"];?$)`)

func IsMachineDirectiveLine(line string) bool {
	return MachineDirectiveRe.MatchString(line)
}

// LicenseNoticeRe matches English and CJK licence banner vocabulary; callers check the full first paragraph
// before clipping so multi-line notices never leak.
var LicenseNoticeRe = regexp.MustCompile(`(?i)\bcopyright\b|\blicen[cs]e[sd]?\b|\bspdx\b|\ball rights reserved\b|\bpermission is hereby\b|\bredistribution and use\b|\bwarrant(?:y|ies)\b|©|\(c\)\s*\d{4}|版权所有|著作权|保留所有权利|开源协议|许可证|著作権|저작권`)

func IsLicenseNotice(paragraph string) bool {
	return LicenseNoticeRe.MatchString(paragraph)
}
