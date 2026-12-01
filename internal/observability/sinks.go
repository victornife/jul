// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package observability

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"jul/internal/config"
	"jul/internal/logthrottle"
	"jul/internal/middleware"

	"gopkg.in/natefinch/lumberjack.v2"
)

// BuildAccessSinks assembles the access-log sink set from configuration. base is
// the server's structured logger, reused for the "stdout" sink so the standard
// access line keeps honoring [global].log_format. The "file" and "syslog" sinks
// write a dedicated copy encoded per cfg.Format ("text" or "json").
//
// The returned closers (the rotating file and the syslog connection) must be
// closed once the caller no longer needs this sink generation; the base logger
// is never closed here. Called once per handler generation — at startup and on
// every handler generation — so real config changes hot-apply (#98), while a
// proven semantic no-op retains the existing sinks. The caller stages the
// returned closers for generational teardown rather than closing them on
// shutdown directly. On any error every resource opened so far is closed
// before returning, and the real file/syslog target is never touched destructively:
// see probeWritableDir.
func BuildAccessSinks(cfg config.AccessLogConfig, base *slog.Logger) ([]middleware.AccessSink, []io.Closer, error) {
	return BuildAccessSinksContext(context.Background(), cfg, base)
}

// BuildAccessSinksContext is BuildAccessSinks bounded by ctx: a file path whose
// previous writer is still closing is reacquired only after that close, and
// the wait ends with an error when ctx does or after accessFileCloseWait.
func BuildAccessSinksContext(ctx context.Context, cfg config.AccessLogConfig, base *slog.Logger) (sinks []middleware.AccessSink, closers []io.Closer, err error) {
	if !cfg.IsEnabled() {
		return nil, nil, nil
	}
	defer func() {
		if err != nil {
			for _, c := range closers {
				_ = c.Close()
			}
			sinks, closers = nil, nil
		}
	}()

	names := cfg.Sinks
	if names == nil {
		// Defaults are normally applied by config.Parse; guard direct callers so
		// an omitted set still produces the standard access line.
		names = []string{"stdout"}
	} else if len(names) == 0 {
		return nil, nil, fmt.Errorf("access_log: enabled configuration requires at least one sink")
	}

	seen := make(map[string]bool, len(names))
	for _, name := range names {
		if seen[name] {
			continue
		}
		seen[name] = true

		switch name {
		case "stdout":
			sinks = append(sinks, middleware.NewSlogSink(base))
		case "file":
			if werr := probeWritableDir(cfg.File); werr != nil {
				err = fmt.Errorf("access_log file sink: %w", werr)
				return
			}
			lease, acquireErr := acquireAccessFile(ctx, cfg)
			if acquireErr != nil {
				err = acquireErr
				return
			}
			sinks = append(sinks, heldAccessSink{
				AccessSink: middleware.NewSlogSink(slog.New(accessHandler(&failureReportingWriter{w: lease, log: base, sink: "file", health: &lease.state.health}, cfg.Format))),
				lifetime:   &lease.lifetime,
			})
			closers = append(closers, lease)
		case "syslog":
			w, serr := syslogWriterFactory()
			if serr != nil {
				err = fmt.Errorf("access_log syslog sink: %w", serr)
				return
			}
			retirable := newRetirableWriter(w)
			sinks = append(sinks, retirable.sink(cfg.Format, base))
			closers = append(closers, retirable)
		default:
			err = fmt.Errorf("access_log: unknown sink %q", name)
			return
		}
	}
	return sinks, closers, nil
}

// accessFilePolicy is the rotation policy of one access-log generation.
type accessFilePolicy struct {
	maxSize    int
	maxBackups int
}

// accessFileState is the one writer for an access-log path, shared by every
// generation that logs there (#501, #502). Two writers on one path would keep
// separate offsets and rotation state and overwrite each other's records, so
// a rotation-policy change does not open a second writer: the newest
// generation's policy is adopted by replacing the writer under mu, on that
// generation's first record. A generation cannot write before it is published,
// so a prepared-then-aborted candidate never changes the serving policy or
// prunes backups, and an older generation draining after a newer one has
// written keeps using the newer policy rather than switching back.
type accessFileState struct {
	path string
	mu   sync.Mutex
	// writer, policy and policySeq are guarded by mu. Every writer call goes
	// through mu, and the policy is changed by replacing the writer, never by
	// mutating a live one: lumberjack's background pruning reads MaxBackups
	// without its own lock.
	writer    *lumberjack.Logger
	health    WriteHealth
	policy    accessFilePolicy
	policySeq uint64
	refs      int // guarded by accessFiles
	// closing is closed once the writer of a state whose last lease was
	// released has finished closing. Guarded by accessFiles; nil while live.
	closing chan struct{}
}

func newAccessFileWriter(path string, p accessFilePolicy) *lumberjack.Logger {
	return &lumberjack.Logger{Filename: path, MaxSize: p.maxSize, MaxBackups: p.maxBackups, LocalTime: true}
}

// accessFileLease is one generation's handle on the shared writer. seq orders
// generations: a lease acquired later belongs to a newer candidate.
type accessFileLease struct {
	path   string
	state  *accessFileState
	policy accessFilePolicy
	seq    uint64
	// lifetime defers releasing the shared reference until every request
	// that held this generation's sink has emitted its record.
	lifetime sinkLifetime
}

var accessFiles = struct {
	sync.Mutex
	entries map[string]*accessFileState
	seq     uint64
}{entries: make(map[string]*accessFileState)}

var accessFileAbs = filepath.Abs

// accessFileCloseWait bounds how long acquiring a path waits for its previous
// writer to close when the caller's context has no earlier deadline.
var accessFileCloseWait = 5 * time.Second

func acquireAccessFile(ctx context.Context, cfg config.AccessLogConfig) (*accessFileLease, error) {
	path, err := accessFileAbs(cfg.File)
	if err != nil {
		return nil, fmt.Errorf("access_log file path: %w", err)
	}
	policy := accessFilePolicy{maxSize: cfg.RotateMaxMB, maxBackups: cfg.RotateKeep}
	var timeout <-chan time.Time
	accessFiles.Lock()
	// The path's previous writer may still be closing. A second writer opened
	// now would keep independent rotation state, so wait for it, without the
	// registry lock, bounded by the reload deadline.
	for state := accessFiles.entries[path]; state != nil && state.closing != nil; state = accessFiles.entries[path] {
		closing := state.closing
		accessFiles.Unlock()
		if timeout == nil {
			timer := time.NewTimer(accessFileCloseWait)
			defer timer.Stop()
			timeout = timer.C
		}
		select {
		case <-closing:
		case <-ctx.Done():
			return nil, fmt.Errorf("access_log file %q: previous writer still closing: %w", path, ctx.Err())
		case <-timeout:
			return nil, fmt.Errorf("access_log file %q: previous writer still closing after %s", path, accessFileCloseWait)
		}
		accessFiles.Lock()
	}
	defer accessFiles.Unlock()
	accessFiles.seq++
	state := accessFiles.entries[path]
	if state == nil {
		// Creating the writer opens nothing: lumberjack opens the file on the
		// first record.
		state = &accessFileState{path: path, writer: newAccessFileWriter(path, policy), policy: policy}
		accessFiles.entries[path] = state
	}
	state.refs++
	lease := &accessFileLease{path: path, state: state, policy: policy, seq: accessFiles.seq}
	lease.lifetime.release = lease.release
	return lease, nil
}

// Write appends one record through the shared writer. The first record of a
// generation newer than the one that set the current policy adopts its policy.
func (lease *accessFileLease) Write(p []byte) (int, error) {
	st := lease.state
	st.mu.Lock()
	defer st.mu.Unlock()
	return lease.writeLocked(p)
}

func (lease *accessFileLease) WriteWithHealth(p []byte, health *WriteHealth) (int, error) {
	st := lease.state
	st.mu.Lock()
	defer st.mu.Unlock()
	n, err := lease.writeLocked(p)
	if err == nil && n != len(p) {
		err = io.ErrShortWrite
	}
	// A retired lease's dropped record says nothing about the shared writer,
	// which a newer generation may still be using.
	if !errors.Is(err, errSinkRetired) {
		recordWriteHealth(health, err)
	}
	return n, err
}

func (lease *accessFileLease) writeLocked(p []byte) (int, error) {
	st := lease.state
	if lease.lifetime.released.Load() {
		return 0, errSinkRetired
	}
	if lease.seq > st.policySeq {
		if lease.policy != st.policy {
			// Close before reopening so only one handle ever appends; the
			// replacement reopens the same file and continues its size count.
			_ = st.writer.Close()
			st.writer = newAccessFileWriter(st.path, lease.policy)
			st.policy = lease.policy
		}
		st.policySeq = lease.seq
	}
	return st.writer.Write(p)
}

// Close releases this generation's reference once every request holding its
// sink has emitted its record, so neither forced retirement nor a late record
// can reopen a released file.
func (lease *accessFileLease) Close() error { return lease.lifetime.close() }

func (lease *accessFileLease) release() error {
	st := lease.state
	accessFiles.Lock()
	st.refs--
	if st.refs > 0 {
		accessFiles.Unlock()
		return nil
	}
	// Keep the entry, marked closing, until the writer has closed so the path
	// cannot gain a second writer meanwhile. Close outside the registry lock:
	// a stalled write holds st.mu and must not block other paths.
	st.closing = make(chan struct{})
	accessFiles.Unlock()
	st.mu.Lock()
	err := st.writer.Close()
	st.mu.Unlock()
	accessFiles.Lock()
	if accessFiles.entries[lease.path] == st {
		delete(accessFiles.entries, lease.path)
	}
	close(st.closing)
	accessFiles.Unlock()
	return err
}

// accessWriteFailureLogInterval is the minimum spacing of access-log write
// failure reports.
const accessWriteFailureLogInterval = 10 * time.Second

// failureReportingWriter makes a failing access-log sink visible. slog drops a
// handler's write error, so without it a full disk silently discarded every
// access line (#422 disk-pressure evidence). A failure is reported on the
// process log at most once per interval, with the running failure count.
type failureReportingWriter struct {
	w        io.Writer
	log      *slog.Logger
	sink     string
	limit    logthrottle.Limiter
	failures atomic.Int64
	// health, when set, tracks the physical sink whose write is being reported.
	health *WriteHealth
}

func (f *failureReportingWriter) Write(p []byte) (int, error) {
	var (
		n   int
		err error
	)
	if f.health != nil {
		if writer, ok := f.w.(interface {
			WriteWithHealth([]byte, *WriteHealth) (int, error)
		}); ok {
			n, err = writer.WriteWithHealth(p, f.health)
		} else {
			n, err = f.w.Write(p)
			if err == nil && n != len(p) {
				err = io.ErrShortWrite
			}
			recordWriteHealth(f.health, err)
		}
	} else {
		n, err = f.w.Write(p)
		if err == nil && n != len(p) {
			err = io.ErrShortWrite
		}
	}
	if err != nil {
		total := f.failures.Add(1)
		if f.log != nil && f.limit.Allow(accessWriteFailureLogInterval) {
			f.log.Error("access log write failed; access lines are being dropped", "sink", f.sink, "error", err, "failed_writes", total)
		}
	}
	return n, err
}

func recordWriteHealth(health *WriteHealth, err error) {
	if health == nil {
		return
	}
	if err != nil {
		health.Fail()
		return
	}
	health.OK()
}

// AccessLogWriteHealthForPath returns the state for the writer currently leased
// at path. A path with no active file sink has no observation.
func AccessLogWriteHealthForPath(path string) (failures int64, observed, failing bool) {
	abs, err := accessFileAbs(path)
	if err != nil {
		return 0, false, false
	}
	accessFiles.Lock()
	defer accessFiles.Unlock()
	state := accessFiles.entries[abs]
	if state == nil {
		return 0, false, false
	}
	observed, failing = state.health.State()
	return state.health.failures.Load(), observed, failing
}

// accessHandler builds an slog handler for a dedicated access-log sink. Access
// lines are always emitted at info level regardless of [global].log_level, so a
// quieter global level never suppresses a sink's own file or syslog output.
func accessHandler(w io.Writer, format string) slog.Handler {
	opts := &slog.HandlerOptions{Level: slog.LevelInfo}
	if format == "json" {
		return slog.NewJSONHandler(w, opts)
	}
	return slog.NewTextHandler(w, opts)
}

// probeCloseFile and probeRemoveFile are indirected so tests can force the
// rare close/remove failure paths in probeWritableDir deterministically —
// a real close or remove failure on a just-created temp file is impractical
// to trigger portably across platforms without this seam.
var (
	probeCloseFile  = (*os.File).Close
	probeRemoveFile = os.Remove
)

// probeWritableDir proves path's parent directory is writable by creating and
// immediately removing a temporary sentinel file, creating the directory first
// if it does not exist. It never touches path itself: a candidate access-sink
// build (#98) must be fully reversible on Abort, and the real file is created
// only by the writer's own first live write, which cannot happen before the
// candidate generation is committed. Rejects an empty path outright rather
// than probing the current working directory, and treats a failure to close
// or remove the sentinel as an error rather than leaving it behind silently.
func probeWritableDir(path string) error {
	if strings.TrimSpace(path) == "" {
		return errors.New("no path configured")
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("cannot create directory %q: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, ".access-log-probe-*")
	if err != nil {
		return fmt.Errorf("directory %q not writable: %w", dir, err)
	}
	name := tmp.Name()
	if err := probeCloseFile(tmp); err != nil {
		_ = probeRemoveFile(name)
		return fmt.Errorf("directory %q: closing writability probe: %w", dir, err)
	}
	if err := probeRemoveFile(name); err != nil {
		return fmt.Errorf("directory %q: removing writability probe: %w", dir, err)
	}
	return nil
}

// syslogWriterFactory is replaceable in tests.
var syslogWriterFactory = newSyslogWriter
