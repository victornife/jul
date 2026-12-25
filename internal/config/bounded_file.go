// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package config

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"runtime"
)

var boundedFileWorkers = make(chan struct{}, 4)

// ErrBoundedFileReaderBusy means all bounded file workers are occupied.
var ErrBoundedFileReaderBusy = errors.New("bounded file reader busy")

// ReadBoundedRegularFile bounds caller latency and leaves at most four workers
// behind if the filesystem blocks in an OS call that Go cannot interrupt.
func ReadBoundedRegularFile(ctx context.Context, path string, maxBytes int, private bool) ([]byte, error) {
	return runBoundedFileRead(ctx, boundedFileWorkers, func() ([]byte, error) {
		file, err := openBoundedRegularFile(path, int64(maxBytes), private)
		if err != nil {
			return nil, err
		}
		defer file.Close()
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

// SHA256BoundedRegularFile hashes an asset of the exact recorded size, keeping
// only a fixed-size working buffer. Path resolution shares the file worker
// limit because it too can block in the filesystem.
func SHA256BoundedRegularFile(ctx context.Context, path, resolvedPath string, size int64) ([]byte, error) {
	if size < 0 || size == math.MaxInt64 {
		return nil, errors.New("invalid source size")
	}
	return runBoundedFileRead(ctx, boundedFileWorkers, func() ([]byte, error) {
		path, err := filepath.Abs(path)
		if err != nil {
			return nil, err
		}
		checkPath := func() error {
			if err := ctx.Err(); err != nil {
				return err
			}
			resolved, err := filepath.EvalSymlinks(path)
			if err != nil {
				return err
			}
			if resolved != resolvedPath {
				return errors.New("source resolved path changed")
			}
			return ctx.Err()
		}
		if err := checkPath(); err != nil {
			return nil, err
		}
		file, err := openBoundedRegularFile(path, max(1, size), false)
		if err != nil {
			return nil, err
		}
		defer file.Close()
		before, err := file.Stat()
		if err != nil {
			return nil, err
		}
		h := sha256.New()
		buf := make([]byte, 32<<10)
		defer clear(buf)
		n, err := io.CopyBuffer(h, io.LimitReader(contextFileReader{ctx, file}, size+1), buf)
		if err != nil {
			return nil, err
		}
		if n != size {
			return nil, errors.New("source size changed")
		}
		if err := checkPath(); err != nil {
			return nil, err
		}
		after, err := os.Stat(path)
		if err != nil {
			return nil, err
		}
		if !os.SameFile(before, after) || after.Size() != size || !before.ModTime().Equal(after.ModTime()) {
			return nil, errors.New("source changed while hashing")
		}
		return h.Sum(nil), nil
	})
}

type contextFileReader struct {
	ctx  context.Context
	file *os.File
}

func (r contextFileReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.file.Read(p)
}

func openBoundedRegularFile(path string, maxBytes int64, private bool) (*os.File, error) {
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
	if info, err = file.Stat(); err == nil {
		switch {
		case !info.Mode().IsRegular():
			err = errors.New("source must be a regular file")
		case private && runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0:
			err = errors.New("source file permissions are not private")
		case maxBytes <= 0 || info.Size() > maxBytes:
			err = fmt.Errorf("source exceeds the %d-byte limit", maxBytes)
		}
	}
	if err != nil {
		file.Close()
		return nil, err
	}
	return file, nil
}

func runBoundedFileRead(ctx context.Context, workers chan struct{}, read func() ([]byte, error)) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	select {
	case workers <- struct{}{}:
	default:
		return nil, ErrBoundedFileReaderBusy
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
