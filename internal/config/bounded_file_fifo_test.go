// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build linux || darwin

package config

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestBoundedFileRejectsFIFOWithoutWaitingForWriter(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pipe")
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	data, err := ResolveSecretReference(ctx, "${file:"+path+"}", 32)
	if len(data) != 0 || err == nil || errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "regular file") {
		t.Fatalf("FIFO returned %d bytes, err=%v", len(data), err)
	}
}
