// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package config

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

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
