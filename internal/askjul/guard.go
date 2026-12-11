// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build askjul

package askjul

import (
	"regexp"
	"strings"
)

// The input guard refuses recognizable private material before anything is
// previewed or sent. Pattern matching cannot prove that arbitrary text holds
// no secret; it fails closed on the shapes operators most often paste by
// mistake, and the preview and confirmation remain the final control.

const (
	refusedCredential = "credential_like_input"
	refusedConfig     = "config_like_input"
	refusedLog        = "log_like_input"
	refusedBundle     = "bundle_like_input"
	refusedTooManyLns = "pasted_text_too_long"
	maxQuestionLines  = 12
)

var (
	credentialPatterns = []*regexp.Regexp{
		regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*(PRIVATE KEY|CERTIFICATE)-----`),
		regexp.MustCompile(`(?i)\b(bearer|basic)\s+[A-Za-z0-9._~+/=-]{12,}`),
		regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{16,}`),
		regexp.MustCompile(`\b(AKIA|ASIA)[0-9A-Z]{16}\b`),
		regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{20,}`),
		regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{20,}`),
		regexp.MustCompile(`\bxox[abprs]-[A-Za-z0-9-]{10,}`),
		regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]*`),
		regexp.MustCompile(`(?i)\b(password|passwd|pwd|secret|token|api[_-]?key|access[_-]?key|private[_-]?key|client[_-]?secret|credential)s?\s*[:=]\s*["']?[^\s"'$]{4,}`),
		regexp.MustCompile(`(?i)\b[a-z][a-z0-9+.-]*://[^/\s:@]+:[^/\s@]+@`),
	}
	// A long unbroken run mixing letters and digits looks like a key or token.
	opaqueRun = regexp.MustCompile(`[A-Za-z0-9+/_=-]{32,}`)

	tomlTable   = regexp.MustCompile(`^\s*\[\[?[A-Za-z0-9_.<>"-]+\]\]?\s*(#.*)?$`)
	tomlAssign  = regexp.MustCompile(`^\s*[A-Za-z0-9_."-]+\s*=\s*\S`)
	nginxLine   = regexp.MustCompile(`^\s*[a-z_]+(\s+[^;{}]+)?\s*[;{]\s*$`)
	logPatterns = []*regexp.Regexp{
		regexp.MustCompile(`^\s*\[?\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}:\d{2}`),
		regexp.MustCompile(`\[\d{2}/[A-Z][a-z]{2}/\d{4}:\d{2}:\d{2}:\d{2}`),
		regexp.MustCompile(`(?i)\blevel=(debug|info|warn|warning|error)\b`),
		regexp.MustCompile(`"(level|msg|time|ts)"\s*:`),
		regexp.MustCompile(`^\s*(?:time|ts)=\S+`),
	}
	bundlePattern = regexp.MustCompile(`(?i)(support[-_ ]bundle|bundle[-_]manifest|manifest\.json|redaction[-_]report|doctor\.json)`)
)

// screenInput returns a refusal reason, or "" when the text may be previewed.
func screenInput(text string) string {
	if strings.TrimSpace(text) == "" {
		return ""
	}
	for _, pattern := range credentialPatterns {
		if pattern.MatchString(text) {
			return refusedCredential
		}
	}
	for _, run := range opaqueRun.FindAllString(text, -1) {
		if looksOpaque(run) {
			return refusedCredential
		}
	}
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	config, logs := 0, 0
	for _, line := range lines {
		if tomlTable.MatchString(line) || tomlAssign.MatchString(line) || nginxLine.MatchString(line) {
			config++
		}
		for _, pattern := range logPatterns {
			if pattern.MatchString(line) {
				logs++
				break
			}
		}
	}
	switch {
	case logs >= 2 || (logs == 1 && len(lines) == 1 && len(text) > 160):
		return refusedLog
	case config >= 2:
		return refusedConfig
	case bundlePattern.MatchString(text) && len(lines) > 2:
		return refusedBundle
	case len(lines) > maxQuestionLines:
		return refusedTooManyLns
	}
	return ""
}

// looksOpaque separates key-like runs from long ordinary identifiers such as
// paths, hyphenated words or setting names.
func looksOpaque(run string) bool {
	var lower, upper, digit int
	for _, r := range run {
		switch {
		case r >= 'a' && r <= 'z':
			lower++
		case r >= 'A' && r <= 'Z':
			upper++
		case r >= '0' && r <= '9':
			digit++
		}
	}
	classes := 0
	for _, n := range []int{lower, upper, digit} {
		if n > 0 {
			classes++
		}
	}
	return classes == 3 || (digit >= 8 && classes >= 2)
}
