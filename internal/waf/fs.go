// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build waf

package waf

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	coreruleset "github.com/corazawaf/coraza-coreruleset/v4"
)

// normalizeFS wraps an fs.FS so that every path uses forward slashes.
// Coraza's parser resolves glob results with filepath.Join, which on Windows
// converts '/' into '\'.  embed.FS (used by the embedded CRS) only accepts
// '/', so '\' names never match.  This adapter transparently remaps names
// before every downstream call.
type normalizeFS struct {
	inner fs.FS
}

func (n *normalizeFS) Open(name string) (fs.File, error) {
	return n.inner.Open(normSlashes(name))
}

func (n *normalizeFS) ReadFile(name string) ([]byte, error) {
	if rfs, ok := n.inner.(fs.ReadFileFS); ok {
		return rfs.ReadFile(normSlashes(name))
	}
	f, err := n.inner.Open(normSlashes(name))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(f)
}

func (n *normalizeFS) ReadDir(name string) ([]fs.DirEntry, error) {
	if rfs, ok := n.inner.(fs.ReadDirFS); ok {
		return rfs.ReadDir(normSlashes(name))
	}
	f, err := n.inner.Open(normSlashes(name))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	rdf, ok := f.(fs.ReadDirFile)
	if !ok {
		return nil, errors.New("not a directory")
	}
	return rdf.ReadDir(-1)
}

func (n *normalizeFS) Glob(pattern string) ([]string, error) {
	normalized := normSlashes(pattern)
	if gfs, ok := n.inner.(fs.GlobFS); ok {
		matches, err := gfs.Glob(normalized)
		for i := range matches {
			matches[i] = normSlashes(matches[i])
		}
		return matches, err
	}
	return nil, fs.ErrInvalid
}

func (n *normalizeFS) Stat(name string) (fs.FileInfo, error) {
	if sfs, ok := n.inner.(fs.StatFS); ok {
		return sfs.Stat(normSlashes(name))
	}
	f, err := n.inner.Open(normSlashes(name))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return f.Stat()
}

func normSlashes(s string) string { return strings.ReplaceAll(s, "\\", "/") }

type metaOpKind uint8

const (
	metaOpInclude metaOpKind = iota + 1
	metaOpAuditTarget
	metaOpAuditWriter
	metaOpUploadDir
	metaOpUploadKeep
)

type metaOp struct {
	kind  metaOpKind
	value string
}

// metadataOnlyState records neutralized SecLang operations per source so
// post-parse validation evaluates DirectivesFiles, InlineRules, and nested
// Includes in Coraza's exact execution order.
type metadataOnlyState struct {
	inlineOps []metaOp
	fileOps   map[string][]metaOp
}

func (s *metadataOnlyState) resolve(directivesFiles []string, mfs *metadataOnlyFS) (hadAuditTarget bool, err error) {
	var hadUploadDir bool
	auditWriterType := "serial"
	keepFiles := "off"

	var applyOps func(currentDir string, ops []metaOp, depth int)
	applyFile := func(currentDir, rawPattern string, depth int) {
		if depth > 100 {
			return
		}
		for _, norm := range mfs.expandInclude(currentDir, rawPattern) {
			applyOps(filepath.Dir(norm), s.fileOps[norm], depth+1)
		}
	}
	applyOps = func(currentDir string, ops []metaOp, depth int) {
		for _, op := range ops {
			switch op.kind {
			case metaOpInclude:
				applyFile(currentDir, op.value, depth)
			case metaOpAuditTarget:
				hadAuditTarget = true
			case metaOpAuditWriter:
				auditWriterType = op.value
			case metaOpUploadDir:
				hadUploadDir = true
			case metaOpUploadKeep:
				keepFiles = op.value
			}
		}
	}

	if mfs != nil && mfs.crsEnabled {
		applyFile("", "@coraza.conf-recommended", 0)
		applyFile("", "@crs-setup.conf.example", 0)
		applyFile("", "@owasp_crs/*.conf", 0)
	}
	for _, p := range directivesFiles {
		trimmed := strings.TrimSpace(p)
		if trimmed == "" {
			continue
		}
		applyFile("", trimmed, 0)
	}
	applyOps("", s.inlineOps, 0)

	if auditWriterType != "serial" {
		return hadAuditTarget, fmt.Errorf("SecAuditLogType selects an unsupported audit writer (%s); only the Jul serial adapter is supported under the inspection governor", auditWriterType)
	}
	if (keepFiles == "on" || keepFiles == "relevantonly") && !hadUploadDir {
		return hadAuditTarget, errors.New("SecUploadDir is required when SecUploadKeepFiles is enabled")
	}
	return hadAuditTarget, nil
}

// metadataOnlyFS wraps the normalized rule filesystem for MetadataOnly
// compilations. Underlying files are still read through sourceRecorder first,
// preserving exact raw file digests and @pmFromFile dataset contents; only
// files reached via DirectivesFiles or SecLang Include directives have
// filesystem-mutating logging/upload directives neutralized before parsing.
type metadataOnlyFS struct {
	inner        fs.FS
	crsEnabled   bool
	includeFiles map[string]struct{}
	state        *metadataOnlyState
}

func newMetadataOnlyFS(inner fs.FS, crsEnabled bool, directivesFiles []string, state *metadataOnlyState) *metadataOnlyFS {
	if state.fileOps == nil {
		state.fileOps = make(map[string][]metaOp)
	}
	m := &metadataOnlyFS{
		inner:        inner,
		crsEnabled:   crsEnabled,
		includeFiles: make(map[string]struct{}, len(directivesFiles)),
		state:        state,
	}
	if m.crsEnabled {
		m.registerInclude("", "@coraza.conf-recommended")
		m.registerInclude("", "@crs-setup.conf.example")
		m.registerInclude("", "@owasp_crs/*.conf")
	}
	for _, p := range directivesFiles {
		if trimmed := strings.TrimSpace(p); trimmed != "" && !strings.ContainsAny(p, "\r\n") && !strings.HasSuffix(trimmed, "\\") && !strings.HasSuffix(trimmed, "`") {
			m.registerInclude("", trimmed)
		}
	}
	return m
}

func isEmbeddedOWASPCRSFile(p string) bool {
	norm := normSlashes(strings.TrimSpace(p))
	idx := strings.IndexByte(norm, '@')
	if idx < 0 || !strings.HasPrefix(norm[idx:], "@owasp_crs/") {
		return false
	}
	_, err := fs.ReadFile(coreruleset.FS, norm)
	return err == nil
}

func unquoteSecLangArg(s string) string {
	if len(s) >= 3 && s[0] == '"' && s[len(s)-1] == '"' {
		return strings.Trim(s, `"`)
	}
	return s
}

func (m *metadataOnlyFS) expandInclude(currentDir, rawPattern string) []string {
	pattern := unquoteSecLangArg(rawPattern)
	if pattern == "" {
		return nil
	}
	if strings.Contains(pattern, "*") {
		matches, err := fs.Glob(m.inner, normSlashes(pattern))
		if err != nil {
			return nil
		}
		out := make([]string, 0, len(matches))
		for _, match := range matches {
			trimmed := strings.TrimSpace(match)
			if trimmed == "" || (m.crsEnabled && isEmbeddedOWASPCRSFile(trimmed)) {
				continue
			}
			out = append(out, normSlashes(trimmed))
		}
		return out
	}
	profilePath := strings.TrimSpace(pattern)
	if profilePath == "" {
		return nil
	}
	if !strings.HasPrefix(profilePath, "/") {
		profilePath = filepath.Join(currentDir, profilePath)
	}
	norm := normSlashes(profilePath)
	if m.crsEnabled && isEmbeddedOWASPCRSFile(norm) {
		return nil
	}
	return []string{norm}
}

func (m *metadataOnlyFS) registerInclude(currentDir, rawPattern string) {
	for _, norm := range m.expandInclude(currentDir, rawPattern) {
		m.includeFiles[norm] = struct{}{}
	}
}

func (m *metadataOnlyFS) Open(name string) (fs.File, error) {
	if _, ok := m.includeFiles[normSlashes(name)]; !ok {
		return m.inner.Open(name)
	}
	data, err := m.ReadFile(name)
	if err != nil {
		return nil, err
	}
	st, _ := fs.Stat(m.inner, name)
	return &memFile{Reader: bytes.NewReader(data), info: st}, nil
}

func (m *metadataOnlyFS) ReadFile(name string) ([]byte, error) {
	data, err := fs.ReadFile(m.inner, name)
	if err != nil {
		return nil, err
	}
	norm := normSlashes(name)
	if _, ok := m.includeFiles[norm]; !ok {
		return data, nil
	}
	sanitized, ops, err := sanitizeMetadataOnlySecLang(string(data), filepath.Dir(norm), m)
	if err != nil {
		return nil, err
	}
	if m.state != nil {
		m.state.fileOps[norm] = ops
	}
	return []byte(sanitized), nil
}

func (m *metadataOnlyFS) Glob(pattern string) ([]string, error) {
	return fs.Glob(m.inner, pattern)
}

// sanitizeMetadataOnlySecLang neutralizes SecAuditLog, SecDebugLog,
// SecUploadDir, and SecUploadKeepFiles directives with non-empty arguments so
// Coraza's parser does not create or touch files on disk during offline checks.
// Line counts are preserved 1-to-1 so line-numbered parse diagnostics remain
// accurate.
func sanitizeMetadataOnlySecLang(src, currentDir string, mfs *metadataOnlyFS) (string, []metaOp, error) {
	var out strings.Builder
	var ops []metaOp
	sc := bufio.NewScanner(strings.NewReader(src))
	maxToken := max(len(src)+1024, MaxExternalRuleFileBytes+1024)
	sc.Buffer(make([]byte, 0, min(64<<10, maxToken)), maxToken)

	var logical strings.Builder
	var rawLines []string
	inBackticks := false

	flushRaw := func() {
		for _, raw := range rawLines {
			out.WriteString(raw)
			out.WriteByte('\n')
		}
		rawLines = rawLines[:0]
		logical.Reset()
	}
	flushCommented := func() {
		for range rawLines {
			out.WriteString("#\n")
		}
		rawLines = rawLines[:0]
		logical.Reset()
	}

	for sc.Scan() {
		raw := sc.Text()
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || trimmed[0] == '#' {
			if len(rawLines) == 0 {
				out.WriteString(raw)
				out.WriteByte('\n')
				continue
			}
			// Inside a backslash continuation or backtick dataset Coraza skips blank and '#' lines.
			rawLines = append(rawLines, raw)
			continue
		}

		if !inBackticks && trimmed[len(trimmed)-1] == '`' {
			inBackticks = true
		} else if inBackticks && trimmed[0] == '`' {
			inBackticks = false
		}
		if inBackticks {
			rawLines = append(rawLines, raw)
			logical.WriteString(trimmed)
			logical.WriteByte('\n')
			continue
		}

		rawLines = append(rawLines, raw)
		if trimmed[len(trimmed)-1] == '\\' {
			logical.WriteString(strings.TrimSuffix(trimmed, "\\"))
			continue
		}
		logical.WriteString(trimmed)
		stmt := logical.String()
		dir, rawOpts, _ := strings.Cut(stmt, " ")
		arg := unquoteSecLangArg(rawOpts)
		switch strings.ToLower(dir) {
		case "include":
			if mfs != nil && arg != "" {
				mfs.registerInclude(currentDir, arg)
			}
			if arg != "" {
				ops = append(ops, metaOp{kind: metaOpInclude, value: arg})
			}
			flushRaw()
		case "secauditlogtype":
			lower := strings.ToLower(arg)
			switch lower {
			case "serial":
				ops = append(ops, metaOp{kind: metaOpAuditWriter, value: "serial"})
				flushRaw()
			case "concurrent", "https", "syslog":
				ops = append(ops, metaOp{kind: metaOpAuditWriter, value: lower})
				flushCommented()
			default:
				flushRaw()
			}
		case "secauditlog":
			if arg == "" {
				flushRaw()
			} else {
				if err := checkLeadingWhitespaceLogPath(arg); err != nil {
					return "", nil, err
				}
				ops = append(ops, metaOp{kind: metaOpAuditTarget})
				flushCommented()
			}
		case "secdebuglog":
			if arg == "" {
				flushRaw()
			} else {
				if err := checkLeadingWhitespaceLogPath(arg); err != nil {
					return "", nil, err
				}
				flushCommented()
			}
		case "secuploaddir":
			if arg == "" {
				flushRaw()
			} else {
				info, err := os.Stat(arg)
				if err != nil {
					return "", nil, fmt.Errorf("filesystem access check: %w. Check SecUploadDir provided dir: %s", err, arg)
				}
				if !info.IsDir() {
					return "", nil, fmt.Errorf("filesystem access check: %s is not a directory. Check SecUploadDir provided dir: %s", arg, arg)
				}
				ops = append(ops, metaOp{kind: metaOpUploadDir})
				flushCommented()
			}
		case "secuploadkeepfiles":
			lower := strings.ToLower(arg)
			if lower == "on" || lower == "relevantonly" || lower == "off" {
				ops = append(ops, metaOp{kind: metaOpUploadKeep, value: lower})
				flushCommented()
			} else {
				flushRaw()
			}
		default:
			flushRaw()
		}
	}
	if err := sc.Err(); err != nil {
		return "", nil, err
	}
	if inBackticks {
		return "", nil, errors.New("backticks left open")
	}
	if len(rawLines) > 0 {
		return "", nil, errors.New("unterminated backslash line continuation at end of SecLang input")
	}
	return out.String(), ops, nil
}

// validateSecLangFragmentTermination checks that an inline SecLang fragment
// does not end mid-backtick or mid-backslash continuation, which would swallow
// Jul's subsequently appended guard and mode directives.
func validateSecLangFragmentTermination(src string) error {
	sc := bufio.NewScanner(strings.NewReader(src))
	maxToken := max(len(src)+1024, MaxExternalRuleFileBytes+1024)
	sc.Buffer(make([]byte, 0, min(64<<10, maxToken)), maxToken)
	inBackticks := false
	continued := false
	for sc.Scan() {
		trimmed := strings.TrimSpace(sc.Text())
		if trimmed == "" || trimmed[0] == '#' {
			continue
		}
		if !inBackticks && trimmed[len(trimmed)-1] == '`' {
			inBackticks = true
		} else if inBackticks && trimmed[0] == '`' {
			inBackticks = false
		}
		if inBackticks {
			continue
		}
		continued = trimmed[len(trimmed)-1] == '\\'
	}
	if err := sc.Err(); err != nil {
		return err
	}
	if inBackticks {
		return errors.New("backticks left open")
	}
	if continued {
		return errors.New("unterminated backslash line continuation at end of inline_rules")
	}
	return nil
}

func checkLeadingWhitespaceLogPath(arg string) error {
	if strings.TrimLeft(arg, " \t") == arg {
		return nil
	}
	dir := filepath.Dir(arg)
	info, err := os.Stat(dir)
	if err != nil {
		if inner := errors.Unwrap(err); inner != nil {
			return fmt.Errorf("open %s: %w", arg, inner)
		}
		return fmt.Errorf("open %s: invalid log directory", arg)
	}
	if !info.IsDir() {
		return fmt.Errorf("open %s: parent is not a directory", arg)
	}
	return nil
}
