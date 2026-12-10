// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package config

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
)

var boundedFileWorkers = make(chan struct{}, 4)

// ReadBoundedRegularFile bounds caller latency and leaves at most four workers
// behind if the filesystem blocks in an OS call that Go cannot interrupt.
func ReadBoundedRegularFile(ctx context.Context, path string, maxBytes int, private bool) ([]byte, error) {
	return runBoundedFileRead(ctx, boundedFileWorkers, func() ([]byte, error) {
		info, err := os.Stat(path)
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() {
			return nil, errors.New("source must be a regular file")
		}
		file, err := os.OpenFile(path, os.O_RDONLY|regularFileOpenFlags, 0)
		if err != nil {
			return nil, err
		}
		defer file.Close()
		info, err = file.Stat()
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() {
			return nil, errors.New("source must be a regular file")
		}
		if private && runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
			return nil, errors.New("source file permissions are not private")
		}
		if maxBytes <= 0 || info.Size() > int64(maxBytes) {
			return nil, fmt.Errorf("source exceeds the %d-byte limit", maxBytes)
		}
		data, err := io.ReadAll(io.LimitReader(file, int64(maxBytes)+1))
		if err == nil && len(data) > maxBytes {
			err = fmt.Errorf("source exceeds the %d-byte limit", maxBytes)
		}
		if err != nil {
			clear(data)
			return nil, err
		}
		return data, nil
	})
}

func runBoundedFileRead(ctx context.Context, workers chan struct{}, read func() ([]byte, error)) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	select {
	case workers <- struct{}{}:
	default:
		return nil, errors.New("bounded file reader busy")
	}
	type result struct {
		data []byte
		err  error
	}
	done := make(chan result)
	go func() {
		data, err := read()
		<-workers
		select {
		case done <- result{data, err}:
		case <-ctx.Done():
			clear(data)
		}
	}()
	select {
	case got := <-done:
		if err := ctx.Err(); err != nil {
			clear(got.data)
			return nil, err
		}
		return got.data, got.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
