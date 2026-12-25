// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package config

import (
	"context"
	"crypto/sha256"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestSHA256BoundedRegularFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rules.conf")
	data := []byte("SecRuleEngine On\n")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	want := sha256.Sum256(data)
	size := int64(len(data))
	got, err := SHA256BoundedRegularFile(t.Context(), path, resolved, size)
	if err != nil || string(got) != string(want[:]) {
		t.Fatalf("digest=%x error=%v; want %x", got, err, want)
	}
	for _, tc := range []struct {
		name, path, resolved string
		size                 int64
	}{
		{"invalid size", path, resolved, -1},
		{"missing path", path + ".missing", resolved, size},
		{"different resolved path", path, resolved + ".other", size},
		{"grew", path, resolved, size - 1},
		{"shrank", path, resolved, size + 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := SHA256BoundedRegularFile(t.Context(), tc.path, tc.resolved, tc.size)
			if got != nil || err == nil {
				t.Fatalf("digest=%x error=%v; want no digest and an error", got, err)
			}
		})
	}
}

func TestContextFileReaderStopsAfterCancellation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rules.conf")
	if err := os.WriteFile(path, []byte("SecRuleEngine On\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	reader := contextFileReader{ctx: canceledContext(t), file: file}
	if n, err := reader.Read(make([]byte, 1)); n != 0 || !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled file read returned %d bytes, err=%v", n, err)
	}
}

func TestBoundedFileReadReturnsOnDeadlineWhileIOIsBlocked(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	release := make(chan struct{})
	defer close(release)
	if data, err := runBoundedFileRead(ctx, make(chan struct{}, 1), func() ([]byte, error) {
		<-release
		return []byte("late data"), nil
	}); len(data) != 0 || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("blocked read returned data=%v err=%v", data, err)
	}
}

func TestBoundedFileReadRefusesNewWorkWhileWorkersAreOccupied(t *testing.T) {
	workers := make(chan struct{}, 1)
	entered := make(chan struct{})
	release := make(chan struct{})
	done := make(chan error, 1)
	defer func() {
		close(release)
		<-done
	}()
	go func() {
		_, err := runBoundedFileRead(t.Context(), workers, func() ([]byte, error) {
			close(entered)
			<-release
			return nil, nil
		})
		done <- err
	}()
	<-entered
	if _, err := runBoundedFileRead(t.Context(), workers, func() ([]byte, error) {
		return []byte("unexpected read"), nil
	}); err == nil {
		t.Fatal("reader accepted work while all workers were blocked")
	}
}

func TestBoundedRegularFileRefusesUnsupportedSourceAndInvalidCredential(t *testing.T) {
	dir := t.TempDir()
	if _, err := ReadBoundedRegularFile(t.Context(), dir, 32, true); err == nil {
		t.Fatal("directory accepted as file source")
	}
	path := filepath.Join(dir, "bad-secret")
	if err := os.WriteFile(path, []byte{0xff, '\n'}, 0o600); err != nil {
		t.Fatal(err)
	}
	if data, err := ResolveSecretReference(t.Context(), "${file:"+path+"}", 32); len(data) != 0 || err == nil {
		t.Fatal("invalid credential accepted")
	}
}

type errAfterReadContext struct {
	context.Context
	read chan struct{}
}

func (c errAfterReadContext) Done() <-chan struct{} { return nil }

func (c errAfterReadContext) Err() error {
	select {
	case <-c.read:
		return context.DeadlineExceeded
	default:
		return nil
	}
}

func TestBoundedFileReadRejectsDataWhenDeadlineExpiresDuringRead(t *testing.T) {
	if _, err := runBoundedFileRead(canceledContext(t), make(chan struct{}, 1), func() ([]byte, error) {
		t.Fatal("read started after cancellation")
		return nil, nil
	}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled context err=%v", err)
	}
	ctx := errAfterReadContext{Context: t.Context(), read: make(chan struct{})}
	data := []byte("late secret")
	got, err := runBoundedFileRead(ctx, make(chan struct{}, 1), func() ([]byte, error) {
		close(ctx.read)
		return data, nil
	})
	if len(got) != 0 || !errors.Is(err, context.DeadlineExceeded) || string(data) != string(make([]byte, len(data))) {
		t.Fatalf("late read returned data=%q err=%v buffer=%q", got, err, data)
	}
}

func TestBoundedRegularFileRefusesMissingUnreadableAndSharedFiles(t *testing.T) {
	dir := t.TempDir()
	if _, err := ReadBoundedRegularFile(t.Context(), filepath.Join(dir, "missing"), 32, false); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing file err=%v", err)
	}
	if runtime.GOOS == "windows" {
		return
	}
	shared := filepath.Join(dir, "shared")
	if err := os.WriteFile(shared, []byte("token"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadBoundedRegularFile(t.Context(), shared, 32, true); err == nil || !strings.Contains(err.Error(), "not private") {
		t.Fatalf("shared private file err=%v", err)
	}
	if os.Geteuid() == 0 {
		return
	}
	if err := os.Chmod(shared, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadBoundedRegularFile(t.Context(), shared, 32, false); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("unreadable file err=%v", err)
	}
}

// Linux procfs files report size 0, so these exercise the post-read limit and
// read-error branches that a regular file whose size changes would reach.
func TestBoundedRegularFileEnforcesLimitAndReadErrorsAfterStat(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("procfs is Linux-only")
	}
	if _, err := ReadBoundedRegularFile(t.Context(), "/proc/self/status", 8, false); err == nil || !strings.Contains(err.Error(), "limit") {
		t.Fatalf("oversized procfs read err=%v", err)
	}
	if _, err := resolveOneLimit("file", "/proc/self/status", 8); err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("oversized procfs secret err=%v", err)
	}
	if data, err := ReadBoundedRegularFile(t.Context(), "/proc/self/mem", 32, false); len(data) != 0 || err == nil {
		t.Fatalf("procfs mem read returned %d bytes err=%v", len(data), err)
	}
	resolved, err := filepath.EvalSymlinks("/proc/self/mem")
	if err != nil {
		t.Fatal(err)
	}
	if digest, err := SHA256BoundedRegularFile(t.Context(), "/proc/self/mem", resolved, 0); digest != nil || err == nil {
		t.Fatalf("procfs mem hash returned %x, err=%v", digest, err)
	}
}

func canceledContext(t *testing.T) context.Context {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	return ctx
}
