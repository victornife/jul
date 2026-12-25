// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build waf

package waf

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"strings"
	"sync"

	coreruleset "github.com/corazawaf/coraza-coreruleset/v4"

	"jul/internal/config"
	"jul/internal/versionid"
)

// sourceRecorder wraps the OS filesystem the rule parser reads from and
// records a digest of every file's bytes. Each read is served from the exact
// bytes that were hashed, so the digest identifies what was compiled, with no
// hash-then-reread window (#440, following #429).
type sourceRecorder struct {
	inner fs.FS

	mu        sync.Mutex
	names     map[string]struct{}
	assets    []ExternalAssetRecord
	chain     bytes.Buffer
	paths     bytes.Buffer
	unbound   bool
	customTun bool
}

func newSourceRecorder(inner fs.FS) *sourceRecorder {
	return &sourceRecorder{inner: inner, names: map[string]struct{}{}}
}

func (r *sourceRecorder) record(name, resolved string, data []byte) {
	sum := sha256.Sum256(data)
	hexSum := hex.EncodeToString(sum[:])
	text := string(data)
	hasCustom := DetectCustomTuningDirectives(text)
	r.mu.Lock()
	defer r.mu.Unlock()
	if hasCustom {
		r.customTun = true
	}
	if _, seen := r.names[name]; !seen {
		r.assets = append(r.assets, ExternalAssetRecord{
			Path:         name,
			SizeBytes:    int64(len(data)),
			SHA256:       hexSum,
			ResolvedPath: resolved,
		})
	}
	r.names[name] = struct{}{}
	r.chain.WriteString("sha256:")
	r.chain.WriteString(hexSum)
	r.chain.WriteByte('\n')
	if resolved == "" {
		r.unbound = true
	} else {
		_, _ = fmt.Fprintf(&r.paths, "%q:%s\n", filepath.ToSlash(resolved), hexSum)
	}
}

func (r *sourceRecorder) deploymentAssets(versions *versionid.Context) (string, string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case r.unbound:
		return "unavailable", ""
	case len(r.names) == 0:
		return "none", versions.Digest("waf-resolved-assets-v1", nil)
	default:
		return "present", versions.Digest("waf-resolved-assets-v1", r.paths.Bytes())
	}
}

func (r *sourceRecorder) hasCustomTuning() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.customTun
}

func (r *sourceRecorder) externalAssets() []ExternalAssetRecord {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]ExternalAssetRecord(nil), r.assets...)
}

// identity returns the number of distinct files read, the context-keyed
// public digest over the ordered per-read digests ("" when nothing was read),
// and the private raw chain digest used only for in-memory content-change
// comparison (#649 / EX01).
func (r *sourceRecorder) identity(versions *versionid.Context) (int, string, [32]byte) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.names) == 0 {
		return 0, "", [32]byte{}
	}
	chain := r.chain.Bytes()
	return len(r.names), versions.Digest("waf-external-source", chain), sha256.Sum256(chain)
}

func (r *sourceRecorder) Open(name string) (fs.File, error) {
	f, err := r.inner.Open(name)
	if err != nil {
		return nil, err
	}
	st, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	if st.IsDir() {
		return f, nil
	}
	if st.Size() > MaxExternalRuleFileBytes {
		_ = f.Close()
		return nil, fmt.Errorf("waf: rule file %q exceeds %d bytes", name, MaxExternalRuleFileBytes)
	}
	data, err := io.ReadAll(io.LimitReader(f, MaxExternalRuleFileBytes+1))
	_ = f.Close()
	if err != nil {
		return nil, err
	}
	if len(data) > MaxExternalRuleFileBytes {
		return nil, fmt.Errorf("waf: rule file %q exceeds %d bytes", name, MaxExternalRuleFileBytes)
	}
	var resolved string
	if absolute, absErr := filepath.Abs(name); absErr == nil {
		if path, resolveErr := filepath.EvalSymlinks(absolute); resolveErr == nil {
			if current, statErr := os.Stat(path); statErr == nil && os.SameFile(st, current) {
				resolved = path
			}
		}
	}
	r.record(name, resolved, data)
	return &memFile{Reader: bytes.NewReader(data), info: st}, nil
}

func (r *sourceRecorder) ReadFile(name string) ([]byte, error) {
	f, err := r.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(f)
}

func (r *sourceRecorder) ReadDir(name string) ([]fs.DirEntry, error) {
	return fs.ReadDir(r.inner, name)
}

func (r *sourceRecorder) Glob(pattern string) ([]string, error) {
	return fs.Glob(r.inner, pattern)
}

func (r *sourceRecorder) Stat(name string) (fs.FileInfo, error) {
	return fs.Stat(r.inner, name)
}

// memFile serves already-read file bytes.
type memFile struct {
	*bytes.Reader
	info fs.FileInfo
}

func (m *memFile) Stat() (fs.FileInfo, error) { return m.info, nil }
func (m *memFile) Close() error               { return nil }

// ruleCounter classifies rules as the parser adds them, by source file:
// embedded assets are "@"-prefixed, inline directives have no file or the
// parser's "_inline_" marker, anything else was read from disk.
type ruleCounter struct {
	counts      RuleCounts
	seenRuleIDs map[int]bool
	collisionID int
}

func (c *ruleCounter) observe(file string) {
	c.counts.Total++
	switch {
	case file == "" || file == "_inline_":
		c.counts.Inline++
	case strings.HasPrefix(file, "@"):
		c.counts.Embedded++
	default:
		c.counts.External++
	}
}

func (c *ruleCounter) observeRule(id int, file string) {
	if c.seenRuleIDs == nil {
		c.seenRuleIDs = make(map[int]bool, 64)
	}
	if id > 0 {
		if id >= config.WAFGeneratedExceptionIDBase-1 && id <= config.WAFGeneratedRuleIDMax && file != "" && file != "_inline_" {
			c.collisionID = id
		}
		c.seenRuleIDs[id] = true
	}
	c.observe(file)
}

var crsSignature = regexp.MustCompile(`SecComponentSignature\s+"OWASP_CRS/([0-9][0-9A-Za-z.\-]*)"`)

// EmbeddedCRSVersion returns the version of the OWASP CRS compiled into this
// binary, read from the embedded rule set's own component signature — the
// rules Jul actually loads, not a duplicated constant. "" if unreadable.
var EmbeddedCRSVersion = sync.OnceValue(func() string {
	data, err := fs.ReadFile(coreruleset.FS, "@owasp_crs/REQUEST-901-INITIALIZATION.conf")
	if err != nil {
		return ""
	}
	m := crsSignature.FindSubmatch(data)
	if m == nil {
		return ""
	}
	return string(m[1])
})

// EngineVersion returns the pinned Coraza module version from build
// information. Local source replacements have no module version, so their
// declared requirement remains the truthful upstream base version.
var EngineVersion = sync.OnceValue(func() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return ""
	}
	for _, dep := range info.Deps {
		if dep.Path == "github.com/corazawaf/coraza/v3" {
			if dep.Replace != nil && dep.Replace.Version != "" && dep.Replace.Version != "(devel)" {
				dep = dep.Replace
			}
			return dep.Version
		}
	}
	return ""
})
