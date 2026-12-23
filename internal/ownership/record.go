//go:build linux || darwin

// Package ownership holds inactive, attempt-scoped launch evidence. Its lock
// serializes writers and recovery readers; it never authorizes a signal.
package ownership

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"
)

const (
	Reserved     = "reserved"
	Launching    = "launching"
	RunningPhase = "running"
	Complete     = "complete"
	Fenced       = "fenced"
	lockName     = "ownership.lock"
	recordName   = "ownership.json"
)

var ErrTransition = errors.New("ownership: invalid state transition")

// Record binds one attempt generation and random launch nonce to the helper
// and (once known) its child. Completion is only a persisted claim; callers
// must independently establish cleanup before writing it.
type Record struct {
	Attempt     string `json:"attempt"`
	Generation  uint64 `json:"generation"`
	Nonce       string `json:"nonce"`
	HelperPID   int    `json:"helper_pid"`
	HelperStart int64  `json:"helper_start"`
	AgentPID    int    `json:"agent_pid,omitempty"`
	Phase       string `json:"phase"`
}

type Lock struct {
	file *os.File
	dir  string
}

// Acquire opens a stable lock inode. Context expiration only defers a caller;
// it never grants permission to overwrite state or act on a process.
func Acquire(ctx context.Context, dir string) (*Lock, error) {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
	}
	info, err := os.Lstat(dir) //nolint:gosec // caller-selected attempt directory; verified below
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, unix.ENOTDIR
	}
	path := filepath.Join(dir, lockName)
	fd, err := unix.Open(path, unix.O_CREAT|unix.O_RDWR|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), path)
	for {
		if err = ctx.Err(); err != nil {
			_ = f.Close()
			return nil, err
		}
		err = unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB)
		if err == nil {
			break
		}
		if !errors.Is(err, unix.EWOULDBLOCK) && !errors.Is(err, unix.EINTR) {
			_ = f.Close()
			return nil, err
		}
		select {
		case <-ctx.Done():
			_ = f.Close()
			return nil, ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
	current, err := os.Lstat(path) //nolint:gosec // lock inode is verified against the open descriptor
	opened, statErr := f.Stat()
	if err != nil || statErr != nil || !os.SameFile(opened, current) {
		_ = f.Close()
		return nil, errors.New("ownership: lock inode changed")
	}
	err = syncDirectory(dir)
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return &Lock{file: f, dir: dir}, nil
}

// Close releases the lock; the stable lock file remains in place.
func (l *Lock) Close() error { return l.file.Close() }

// HasRecord reports whether dir already holds a persisted record, via
// a read-only Lstat of recordName, creating or opening nothing --
// check this before Acquire, whose lock file open is O_CREAT and
// would otherwise create one on an empty or never-reserved directory
// as a side effect of a check that ultimately denies. Every write path
// opens the lock via Acquire before writing recordName, so recordName
// existing implies the lock file already does too.
func HasRecord(dir string) (bool, error) {
	if _, err := os.Lstat(filepath.Join(dir, recordName)); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

func (l *Lock) Read() (Record, error) {
	if _, err := l.file.Stat(); err != nil {
		return Record{}, err
	}
	fd, err := unix.Open(filepath.Join(l.dir, recordName), unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return Record{}, err
	}
	f := os.NewFile(uintptr(fd), recordName)
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, 4097))
	if err != nil {
		return Record{}, err
	}
	if len(data) > 4096 {
		return Record{}, errors.New("ownership: oversized record")
	}
	if err := validateRecordFields(data); err != nil {
		return Record{}, err
	}
	var r Record
	if err := json.Unmarshal(data, &r); err != nil {
		return Record{}, err
	}
	if !valid(r) || r.Attempt != filepath.Base(l.dir) {
		return Record{}, errors.New("ownership: invalid record")
	}
	return r, nil
}

// A second or unknown key can turn a claimed fence into replay permission.
// Reject both before decoding the record's values.
func validateRecordFields(data []byte) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	start, err := dec.Token()
	if err != nil || start != json.Delim('{') {
		return errors.New("ownership: invalid record object")
	}
	seen := make(map[string]bool)
	for dec.More() {
		token, err := dec.Token()
		if err != nil {
			return err
		}
		key, ok := token.(string)
		if !ok || seen[key] {
			return errors.New("ownership: duplicate record field")
		}
		seen[key] = true
		switch key {
		case "attempt", "generation", "nonce", "helper_pid", "helper_start", "agent_pid", "phase":
		default:
			return fmt.Errorf("ownership: unknown record field %q", key)
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return err
		}
	}
	if _, err := dec.Token(); err != nil {
		return err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("ownership: trailing record data")
	}
	return nil
}

// Fenced may carry AgentPID == 0 (never launched) or > 0 (FenceDrained's
// proven-drained record, kept as its audit trail) -- never negative.
func valid(r Record) bool {
	return r.Attempt != "" && r.Generation != 0 && r.Nonce != "" &&
		r.HelperPID > 0 && r.HelperStart != 0 &&
		((r.Phase == Reserved || r.Phase == Launching) && r.AgentPID == 0 ||
			(r.Phase == RunningPhase || r.Phase == Complete) && r.AgentPID > 0 ||
			r.Phase == Fenced && r.AgentPID >= 0)
}

func sameLaunch(a, b Record) bool {
	return a.Attempt == b.Attempt && a.Generation == b.Generation &&
		a.Nonce == b.Nonce && a.HelperPID == b.HelperPID && a.HelperStart == b.HelperStart
}

func (l *Lock) Begin(r Record) error {
	r.Phase = Launching
	return l.begin(r)
}

func (l *Lock) begin(r Record) error {
	if !valid(r) || r.Attempt != filepath.Base(l.dir) {
		return ErrTransition
	}
	_, err := l.Read()
	if err == nil {
		return ErrTransition
	}
	if !errors.Is(err, unix.ENOENT) {
		return err
	}
	return l.write(r)
}

func (l *Lock) Running(r Record) error  { return l.advance(r, Launching, RunningPhase) }
func (l *Lock) Complete(r Record) error { return l.advance(r, RunningPhase, Complete) }

func (l *Lock) advance(r Record, from, to string) error {
	old, err := l.Read()
	if err != nil {
		return err
	}
	r.Phase = to
	if !valid(r) || old.Phase != from || !sameLaunch(old, r) ||
		(from == RunningPhase && old.AgentPID != r.AgentPID) {
		return ErrTransition
	}
	return l.write(r)
}

func (l *Lock) write(r Record) (err error) {
	if _, err := l.file.Stat(); err != nil {
		return err
	}
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(l.dir, ".ownership-*")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = os.Remove(f.Name()) //nolint:gosec // path returned by CreateTemp in the attempt directory
		}
	}()
	if err = f.Chmod(0o600); err != nil {
		_ = f.Close()
		return err
	}
	if _, err = f.Write(append(data, '\n')); err != nil {
		_ = f.Close()
		return err
	}
	if err = f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	if err = os.Rename(f.Name(), filepath.Join(l.dir, recordName)); err != nil { //nolint:gosec // fixed record name under the locked attempt directory
		return err
	}
	return syncDirectory(l.dir)
}

func syncDirectory(dir string) error {
	fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return fmt.Errorf("ownership: open directory: %w", err)
	}
	defer func() { _ = unix.Close(fd) }()
	return unix.Fsync(fd)
}
