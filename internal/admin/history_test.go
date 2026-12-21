// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"jul/internal/config"
)

func TestHistoryDeleteSnapshotAndMetadata(t *testing.T) {
	h := newHistory(t.TempDir(), 50)
	id, metaErr, err := h.snapshotWithMeta([]byte("a = 1\n"), &HistoryMetadata{})
	if err != nil || metaErr != nil {
		t.Fatalf("snapshot: %v, metadata: %v", err, metaErr)
	}
	if err := h.delete("../secret"); err == nil {
		t.Fatal("path traversal accepted")
	}
	if err := h.delete(id); err != nil {
		t.Fatal(err)
	}
	for _, ext := range []string{historyExt, historyMetaExt} {
		if _, err := os.Stat(filepath.Join(h.dir, id+ext)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s still exists: %v", ext, err)
		}
	}
	if err := h.delete(id); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("repeat delete: %v", err)
	}
}

func TestHistoryDeleteRawFailurePreservesRecoveryMetadata(t *testing.T) {
	h := newHistory(t.TempDir(), 50)
	id, metaErr, err := h.snapshotWithMeta([]byte("a = 1\n"), &HistoryMetadata{Reason: historyReasonRecovery})
	if err != nil || metaErr != nil {
		t.Fatalf("snapshot: %v, metadata: %v", err, metaErr)
	}
	h.remove = func(path string) error {
		if filepath.Ext(path) == historyExt {
			return errors.New("injected failure")
		}
		return os.Remove(path)
	}
	if err := h.delete(id); err == nil {
		t.Fatal("expected snapshot removal failure")
	}
	for _, ext := range []string{historyExt, historyMetaExt} {
		if _, err := os.Stat(filepath.Join(h.dir, id+ext)); err != nil {
			t.Fatalf("%s removed after failure: %v", ext, err)
		}
	}
	entries, err := h.list()
	if err != nil || len(entries) != 1 || entries[0].Reason != historyReasonRecovery {
		t.Fatalf("recovery classification after failed delete: %+v, %v", entries, err)
	}
}

func TestHistoryProtectsActiveConfigAndUnrelatedFiles(t *testing.T) {
	dir := t.TempDir()
	activeID, legacyID := "20240101T120000.000Z", "20240101T120001.000Z-1-2"
	configPath := filepath.Join(dir, activeID+historyExt)
	s := newTestServer(t, config.AdminConfig{HistoryDir: dir, HistoryKeep: 1}, Deps{ConfigPath: configPath})
	for _, id := range []string{"server", activeID, legacyID} {
		if err := os.WriteFile(filepath.Join(dir, id+historyExt), []byte("a = 1\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	h := s.hist
	entries, err := h.list()
	if err != nil || len(entries) != 1 || entries[0].ID != legacyID || entries[0].Time.IsZero() {
		t.Fatalf("history entries: %+v, %v", entries, err)
	}
	for _, id := range []string{"server", activeID} {
		if err := h.delete(id); err == nil {
			t.Fatalf("deleted non-snapshot %s", id)
		}
		if _, err := h.get(id); err == nil {
			t.Fatalf("read non-snapshot %s", id)
		}
	}
	if _, err := h.snapshot([]byte("a = 2\n")); err != nil {
		t.Fatal(err)
	}
	if _, err := h.get(legacyID); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("legacy snapshot was not pruned: %v", err)
	}
	for _, id := range []string{"server", activeID} {
		if _, err := os.Stat(filepath.Join(dir, id+historyExt)); err != nil {
			t.Fatalf("non-snapshot %s removed: %v", id, err)
		}
	}
}

func TestHistoryProtectsConfigAliasAndReplacement(t *testing.T) {
	dir := t.TempDir()
	configID := "20240101T120000.000Z"
	aliasID := "20240101T120000.000Z_1"
	h := newHistory(dir, 50)
	configPath := filepath.Join(dir, configID+historyExt)
	h.configPath = configPath
	if err := os.WriteFile(configPath, []byte("prior"), 0o600); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(dir, aliasID+historyExt)
	if err := os.Link(configPath, alias); err != nil {
		t.Fatal(err)
	}
	if err := h.delete(aliasID); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("delete config alias: %v", err)
	}
	active, err := h.activeConfigInfo()
	if err != nil {
		t.Fatal(err)
	}
	staged := filepath.Join(dir, "staged.toml")
	if err := os.WriteFile(staged, []byte("current"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(staged, configPath); err != nil {
		t.Fatal(err)
	}
	if err := h.removeSnapshot(configID, active); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("delete after config replacement: %v", err)
	}
	if err := h.pruneSnapshot(configID, active); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("prune after config replacement: %v", err)
	}
	got, err := os.ReadFile(configPath)
	if err != nil || string(got) != "current" {
		t.Fatalf("active config after delete: %q, %v", got, err)
	}
}

func TestHistoryFailsClosedOnUnresolvableConfig(t *testing.T) {
	h := newHistory(t.TempDir(), 1)
	h.configPath = filepath.Join(h.dir, "server.toml")
	raw := []byte("a = 1\n")
	id, err := h.snapshot(raw)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(h.configPath, h.configPath); err != nil {
		t.Skipf("cannot create config symlink: %v", err)
	}
	if _, err := h.list(); err == nil {
		t.Fatal("listed snapshots when the active config could not be resolved")
	}
	if _, err := h.get(id); err == nil {
		t.Fatal("read snapshot when the active config could not be resolved")
	}
	if err := h.delete(id); err == nil {
		t.Fatal("deleted snapshot when the active config could not be resolved")
	}
	if got, err := os.ReadFile(filepath.Join(h.dir, id+historyExt)); err != nil || string(got) != string(raw) {
		t.Fatalf("snapshot after refused deletion: %q, %v", got, err)
	}
}

func TestHistoryConcurrentSnapshotAndDeleteLeavesNoSidecars(t *testing.T) {
	h := newHistory(t.TempDir(), 0)
	var wg sync.WaitGroup
	for range 5 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 20 {
				id, metaErr, err := h.snapshotWithMeta([]byte("a = 1\n"), &HistoryMetadata{})
				if err != nil || metaErr != nil {
					t.Errorf("snapshot: %v, metadata: %v", err, metaErr)
					return
				}
				if err := h.delete(id); err != nil {
					t.Errorf("delete: %v", err)
					return
				}
			}
		}()
	}
	wg.Wait()
	entries, err := os.ReadDir(h.dir)
	if err != nil || len(entries) != 0 {
		t.Fatalf("remaining history files: %v, error: %v", entries, err)
	}
}

func TestHistorySnapshotAndList(t *testing.T) {
	dir := t.TempDir()
	h := newHistory(dir, 50)

	id1, err := h.snapshot([]byte("a = 1\n"))
	if err != nil {
		t.Fatalf("snapshot 1: %v", err)
	}
	id2, err := h.snapshot([]byte("a = 2\n"))
	if err != nil {
		t.Fatalf("snapshot 2: %v", err)
	}
	if id1 == "" || id2 == "" {
		t.Fatalf("snapshot returned empty id: %q %q", id1, id2)
	}

	list, err := h.list()
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("list len = %d, want 2", len(list))
	}
	// Newest first.
	if list[0].ID != id2 {
		t.Errorf("newest = %q, want %q", list[0].ID, id2)
	}
	if list[0].Size == 0 {
		t.Error("expected non-zero snapshot size")
	}

	got, err := h.get(id1)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if string(got) != "a = 1\n" {
		t.Errorf("get content = %q, want %q", got, "a = 1\n")
	}
}

func TestHistorySkipsEmptyContent(t *testing.T) {
	h := newHistory(t.TempDir(), 50)
	id, err := h.snapshot([]byte("   \n\t"))
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	if id != "" {
		t.Errorf("expected empty id for whitespace-only content, got %q", id)
	}
	list, _ := h.list()
	if len(list) != 0 {
		t.Errorf("expected no snapshots, got %d", len(list))
	}
}

func TestHistoryPruneKeepsNewest(t *testing.T) {
	dir := t.TempDir()
	h := newHistory(dir, 3)
	for i := 0; i < 6; i++ {
		if _, err := h.snapshot([]byte("v\n")); err != nil {
			t.Fatalf("snapshot %d: %v", i, err)
		}
	}
	list, err := h.list()
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(list) != 3 {
		t.Fatalf("retained %d snapshots, want 3", len(list))
	}
	// Confirm only three files remain on disk.
	entries, _ := os.ReadDir(dir)
	if len(entries) != 3 {
		t.Errorf("on-disk files = %d, want 3", len(entries))
	}
}

func TestHistoryGetRejectsPathTraversal(t *testing.T) {
	dir := t.TempDir()
	// Plant a file outside the history dir we must never be able to read.
	secret := filepath.Join(filepath.Dir(dir), "secret.toml")
	if err := os.WriteFile(secret, []byte("token = \"top-secret\"\n"), 0o600); err != nil {
		t.Fatalf("seed secret: %v", err)
	}
	h := newHistory(dir, 50)

	bad := []string{
		"../secret",
		"..\\secret",
		"/etc/passwd",
		"a/../../secret",
		"foo/bar",
		"",
		"with space",
	}
	for _, id := range bad {
		if _, err := h.get(id); err == nil {
			t.Errorf("get(%q) succeeded, want rejection", id)
		}
	}
}

func TestHistoryDisabledNoOps(t *testing.T) {
	h := newHistory("", 50)
	if h.enabled() {
		t.Fatal("blank dir should be disabled")
	}
	id, err := h.snapshot([]byte("a = 1\n"))
	if err != nil || id != "" {
		t.Errorf("disabled snapshot = (%q, %v), want empty/nil", id, err)
	}
	list, err := h.list()
	if err != nil || list != nil {
		t.Errorf("disabled list = (%v, %v), want nil/nil", list, err)
	}
	if _, err := h.get("anything"); err == nil {
		t.Error("disabled get should error")
	}
}

func TestValidHistoryID(t *testing.T) {
	good := []string{"20240101T120000.000Z", "20240101T120000.000Z-1", "20240101T120000.000Z_1_2"}
	for _, id := range good {
		if !validHistoryID(id) {
			t.Errorf("validHistoryID(%q) = false, want true", id)
		}
	}
	bad := []string{"", "..", "a/b", "a\\b", "server", "20240230T120000.000Z", "20240101T120000.000Z.extra", string(make([]byte, 65))}
	for _, id := range bad {
		if validHistoryID(id) {
			t.Errorf("validHistoryID(%q) = true, want false", id)
		}
	}
}

// TestParseHistoryID verifies the timestamp is recovered from both plain IDs and
// the "_N" collision suffix actually appended by snapshot(), and that any
// malformed-but-safe name degrades to the zero time rather than an error.
func TestParseHistoryID(t *testing.T) {
	stamp := "20240101T120000.000Z"
	base, err := time.Parse(historyTimeLayout, stamp)
	if err != nil {
		t.Fatalf("layout parse: %v", err)
	}
	cases := []struct {
		name string
		id   string
		want time.Time
	}{
		{"plain", stamp, base},
		{"collision_1", stamp + "_1", base},
		{"collision_10", stamp + "_10", base},
		{"non_digit_suffix", stamp + "_x", time.Time{}},
		{"digit_suffix_bad_prefix", "abc_1", time.Time{}},
		{"unparseable", "not-a-timestamp", time.Time{}},
		{"empty", "", time.Time{}},
	}
	for _, tc := range cases {
		if got := parseHistoryID(tc.id); !got.Equal(tc.want) {
			t.Errorf("%s: parseHistoryID(%q) = %v, want %v", tc.name, tc.id, got, tc.want)
		}
	}
}

// TestHistoryNextSnapshotIDThirdCollision proves the third same-millisecond
// snapshot allocates a stable "<ts>_2" id — never the nested "<ts>_1_2" the old
// loop produced, which parsed back to a zero time (defect 5A).
func TestHistoryNextSnapshotIDThirdCollision(t *testing.T) {
	dir := t.TempDir()
	h := newHistory(dir, 50)
	now := time.Date(2024, 1, 1, 12, 0, 0, 0, time.UTC)
	base := now.UTC().Format(historyTimeLayout)

	for _, id := range []string{base, base + "_1"} {
		if err := os.WriteFile(filepath.Join(dir, id+historyExt), []byte("a = 1\n"), 0o600); err != nil {
			t.Fatalf("seed %s: %v", id, err)
		}
	}

	id, _, err := h.nextSnapshotID(now)
	if err != nil {
		t.Fatalf("nextSnapshotID: %v", err)
	}
	if want := base + "_2"; id != want {
		t.Fatalf("id = %q, want %q (must not nest suffixes)", id, want)
	}
	if got := parseHistoryID(id); got.IsZero() {
		t.Fatalf("parseHistoryID(%q) returned the zero time", id)
	}
}

// TestHistoryNextSnapshotIDManyCollisions proves the suffix stays flat past ten
// same-millisecond collisions: after _1.._10 the next id is _11, confirming no
// nested suffix is ever produced.
func TestHistoryNextSnapshotIDManyCollisions(t *testing.T) {
	dir := t.TempDir()
	h := newHistory(dir, 50)
	now := time.Date(2024, 1, 1, 12, 0, 0, 0, time.UTC)
	base := now.UTC().Format(historyTimeLayout)

	if err := os.WriteFile(filepath.Join(dir, base+historyExt), []byte("a = 1\n"), 0o600); err != nil {
		t.Fatalf("seed base: %v", err)
	}
	for i := 1; i <= 10; i++ {
		id := fmt.Sprintf("%s_%d", base, i)
		if err := os.WriteFile(filepath.Join(dir, id+historyExt), []byte("a = 1\n"), 0o600); err != nil {
			t.Fatalf("seed %s: %v", id, err)
		}
	}

	id, _, err := h.nextSnapshotID(now)
	if err != nil {
		t.Fatalf("nextSnapshotID: %v", err)
	}
	if want := base + "_11"; id != want {
		t.Fatalf("id = %q, want %q", id, want)
	}
	if got := parseHistoryID(id); got.IsZero() {
		t.Fatalf("parseHistoryID(%q) returned the zero time", id)
	}
}

// TestHistoryNextSnapshotIDParsesAcrossThreeCollisions proves every id produced
// across three same-millisecond snapshots (base, _1, _2) parses back to the same
// non-zero timestamp, closing the nested-suffix zero-time regression end to end.
func TestHistoryNextSnapshotIDParsesAcrossThreeCollisions(t *testing.T) {
	dir := t.TempDir()
	h := newHistory(dir, 50)
	now := time.Date(2024, 1, 1, 12, 0, 0, 0, time.UTC)
	base := now.UTC().Format(historyTimeLayout)
	want := parseHistoryID(base)
	if want.IsZero() {
		t.Fatal("base timestamp did not parse")
	}

	for _, expect := range []string{base, base + "_1", base + "_2"} {
		id, path, err := h.nextSnapshotID(now)
		if err != nil {
			t.Fatalf("nextSnapshotID: %v", err)
		}
		if id != expect {
			t.Fatalf("id = %q, want %q", id, expect)
		}
		if got := parseHistoryID(id); !got.Equal(want) {
			t.Fatalf("parseHistoryID(%q) = %v, want %v", id, got, want)
		}
		if err := os.WriteFile(path, []byte("a = 1\n"), 0o600); err != nil {
			t.Fatalf("seed %s: %v", id, err)
		}
	}
}

// TestHistoryListParsesCollisionSuffix proves list() recovers the time for a
// snapshot carrying the "_N" collision suffix (previously zeroed by the old
// "-N" parser) and that newest-first ordering is preserved: the suffixed
// snapshot sorts after its unsuffixed sibling under the reverse-string sort.
func TestHistoryListParsesCollisionSuffix(t *testing.T) {
	dir := t.TempDir()
	h := newHistory(dir, 50)
	stamp := "20240101T120000.000Z"
	for _, name := range []string{stamp + historyExt, stamp + "_1" + historyExt} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("a = 1\n"), 0o600); err != nil {
			t.Fatalf("seed %s: %v", name, err)
		}
	}
	list, err := h.list()
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("list len = %d, want 2", len(list))
	}
	want, _ := time.Parse(historyTimeLayout, stamp)
	for _, e := range list {
		if !e.Time.Equal(want) {
			t.Errorf("entry %q time = %v, want %v (collision suffix must not zero the time)", e.ID, e.Time, want)
		}
	}
	if list[0].ID != stamp+"_1" {
		t.Errorf("newest = %q, want %q", list[0].ID, stamp+"_1")
	}
}
