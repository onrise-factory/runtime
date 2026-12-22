package host

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/ownership"
	"github.com/onrise-factory/runtime/internal/procs"
)

// resolveFencedLaunch returns the fencedLaunch this Run call must use, or
// nil for the legacy unfenced path. e.fenced, an explicit override, always
// wins. Otherwise, with an ownership root configured and input carrying an
// AttemptID, it builds a fresh one for this attempt alone: Run never
// mutates e itself, so two concurrent Run calls sharing one Executor never
// race over which attempt's generation, nonce or directory is in effect.
func (e *Executor) resolveFencedLaunch(input core.StepInput) (*fencedLaunch, error) {
	if e.fenced != nil {
		return e.fenced, nil
	}
	if e.ownershipRoot == "" || input.AttemptID == "" {
		return nil, nil
	}
	return e.defaultFencedLaunch(input)
}

// defaultFencedLaunch mints this attempt's own generation -- once,
// durably, for the attempt's whole lifetime -- and this one launch's own
// nonce, creates this launch's own ownership directory under
// e.ownershipRoot, and uses procs.DefaultProbe as the trusted probe --
// the no-flag default launch configuration for every attempt once
// WithOwnershipRoot is configured, with no separate opt-in required per
// attempt or per launch.
func (e *Executor) defaultFencedLaunch(input core.StepInput) (*fencedLaunch, error) {
	generation, err := attemptGeneration(e.ownershipRoot, input.AttemptID)
	if err != nil {
		return nil, err
	}
	// A factory pipeline with more than one stage calls Agent.Run, and
	// so eventually this Run, more than once for the same AttemptID
	// (internal/pipeline/executor.go's own stage loop): stepID is what
	// already distinguishes those calls uniquely. A caller with no
	// StepID of its own (every existing direct host.Executor test, or
	// any attempt that only ever launches once) falls back to
	// AttemptID alone, preserving today's one-generation-one-launch
	// directory unchanged.
	stepID := input.StepID
	if stepID == "" {
		stepID = input.AttemptID
	}
	id, err := ownership.LaunchID(input.AttemptID, stepID)
	if err != nil {
		return nil, err
	}
	dir, err := ownership.LaunchDir(e.ownershipRoot, input.AttemptID, stepID)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil { //nolint:gosec // runtime-owned ownership directory, never agent input
		return nil, fmt.Errorf("host: prepare ownership directory: %w", err)
	}
	nonce, err := newOwnershipNonce()
	if err != nil {
		return nil, fmt.Errorf("host: mint ownership nonce: %w", err)
	}
	return &fencedLaunch{
		dir:    dir,
		permit: ownership.Record{Attempt: id, Generation: generation, Nonce: nonce},
		probe: func() *exec.Cmd {
			cmd, err := procs.DefaultProbe()
			if err != nil {
				return nil
			}
			return cmd
		},
	}, nil
}

// attemptGeneration mints and durably persists a generation once per
// attempt, at ownership.GenerationFile under its own ownership.AttemptDir,
// reused by every later launch of the same attempt: Factory #100 Gate 2
// binds one generation to an attempt's whole lifetime, never to each
// individual launch inside it -- a launch's own nonce is what stays
// unique per launch instead (newOwnershipNonce). The value is minted and
// fsynced into a private temp file first and only ever published at the
// final path by linking that already-complete file into place: the path
// a concurrent caller's own O_EXCL-equivalent Link can observe therefore
// never holds a partially written or unsynced value, and a failed mint
// here never removes an already-published path -- only its own unlinked
// temp file -- so a write or sync failure here can never let a second,
// disagreeing generation be reminted once one has truly been published.
// Two racing first launches of the same brand-new attempt still agree on
// exactly one generation: the loser's Link fails with ErrExist and it
// reads back whatever the winner published instead of minting its own.
func attemptGeneration(root, attempt string) (uint64, error) {
	dir := ownership.AttemptDir(root, attempt)
	if err := ensureOwnershipDir(root, dir); err != nil {
		return 0, fmt.Errorf("host: prepare ownership directory: %w", err)
	}
	path := ownership.GenerationFile(root, attempt)

	generation, genErr := newOwnershipGeneration()
	if genErr != nil {
		return 0, fmt.Errorf("host: mint ownership generation: %w", genErr)
	}
	tmp, err := os.CreateTemp(dir, "generation.tmp-*") //nolint:gosec // runtime-owned ownership directory, never agent input
	if err != nil {
		return 0, fmt.Errorf("host: create ownership generation marker: %w", err)
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, writeErr := tmp.WriteString(strconv.FormatUint(generation, 10)); writeErr != nil {
		_ = tmp.Close()
		return 0, fmt.Errorf("host: persist ownership generation: %w", writeErr)
	}
	// fsync the content before it is ever linked to path: Close alone
	// guarantees nothing, and an unsynced value becoming visible at path
	// is exactly the race this whole temp-then-link scheme exists to
	// close.
	if syncErr := tmp.Sync(); syncErr != nil {
		_ = tmp.Close()
		return 0, fmt.Errorf("host: sync ownership generation: %w", syncErr)
	}
	if closeErr := tmp.Close(); closeErr != nil {
		return 0, fmt.Errorf("host: persist ownership generation: %w", closeErr)
	}

	if linkErr := os.Link(tmp.Name(), path); linkErr != nil {
		if !errors.Is(linkErr, os.ErrExist) {
			return 0, fmt.Errorf("host: publish ownership generation marker: %w", linkErr)
		}
		data, readErr := os.ReadFile(path) //nolint:gosec // runtime-owned ownership directory, never agent input
		if readErr != nil {
			return 0, fmt.Errorf("host: read ownership generation marker: %w", readErr)
		}
		// A prior mint can have published this marker but still failed
		// its own directory sync below: retry that sync here rather
		// than let this read silently report success for unconfirmed
		// durability.
		if syncErr := syncDirFunc(dir); syncErr != nil {
			return 0, fmt.Errorf("host: sync ownership directory: %w", syncErr)
		}
		return parseGenerationMarker(path, data)
	}
	if syncErr := syncDirFunc(dir); syncErr != nil {
		return 0, fmt.Errorf("host: sync ownership directory: %w", syncErr)
	}
	return generation, nil
}

// parseGenerationMarker parses the durable value already published at
// path: zero or unparseable is corrupt, never a legacy sentinel to treat
// specially.
func parseGenerationMarker(path string, data []byte) (uint64, error) {
	generation, err := strconv.ParseUint(strings.TrimSpace(string(data)), 10, 64)
	if err != nil || generation == 0 {
		return 0, fmt.Errorf("host: corrupt ownership generation marker %q", path)
	}
	return generation, nil
}

// ensureOwnershipDir is os.MkdirAll(dir, 0o700), plus fsyncing every
// directory level between root (assumed already durable) and dir,
// inclusive of dir's own parent. It resyncs every level on every call,
// never skipping one just because os.Stat already finds it: MkdirAll
// itself can have already created a level on an earlier call whose
// return from this exact loop then failed, and a retry that only synced
// newly-created directories would silently skip retrying that
// confirmation forever.
func ensureOwnershipDir(root, dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil { //nolint:gosec // runtime-owned ownership directory, never agent input
		return err
	}
	for cur := dir; cur != root; {
		parent := filepath.Dir(cur)
		if err := syncDirFunc(parent); err != nil {
			return err
		}
		if parent == cur {
			break
		}
		cur = parent
	}
	return nil
}

// syncDirFunc is syncDir, indirected so a test can deterministically
// inject a sync failure for a chosen directory -- a real fsync failure
// (ENOSPC, a remounted-read-only volume, a failing block device) is not
// something a unit test can reliably provoke by picking a path.
var syncDirFunc = syncDir

// syncDir fsyncs dir itself, so an entry just created in it is as durable
// against a crash as the entry's own fsynced contents.
func syncDir(dir string) error {
	d, err := os.Open(dir) //nolint:gosec // runtime-owned ownership directory, never agent input
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	return d.Sync()
}

// newOwnershipGeneration mints a fresh, non-zero generation:
// ownership.Record's own contract treats zero as missing proof, never as
// a legacy attempt, so a zero result here is retried rather than used.
func newOwnershipGeneration() (uint64, error) {
	var b [8]byte
	for range 8 {
		if _, err := rand.Read(b[:]); err != nil {
			return 0, err
		}
		if g := binary.BigEndian.Uint64(b[:]); g != 0 {
			return g, nil
		}
	}
	return 0, errors.New("host: failed to mint a non-zero ownership generation")
}

// newOwnershipNonce mints a fresh, unpredictable nonce for one launch.
func newOwnershipNonce() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// runFenced owns the caller ends of the launch pipes. The dedicated parent
// owns the child, and the single Run call below owns its whole lifecycle.
// fenced is never e.fenced directly: Run resolves it fresh per call (either
// the caller's explicit override or this attempt's own default), so no
// Run call ever mutates Executor state another concurrent Run call shares.
func (e *Executor) runFenced(ctx context.Context, input core.StepInput, cmd *exec.Cmd, cliVersion string, fenced *fencedLaunch) (core.StepResult, error) {
	if fenced.dir == "" || fenced.probe == nil {
		return core.StepResult{}, fmt.Errorf("%w: missing trusted launch configuration", ErrFencedStartup)
	}
	probe := fenced.probe()
	if probe == nil {
		return core.StepResult{}, fmt.Errorf("%w: nil trusted probe", ErrFencedStartup)
	}
	// LaunchFenced rejects attached streams. It constructs its own pipe pairs
	// and returns the caller ends only after the prepared command is frozen.
	cmd.Stdin = nil
	h, startErr := procs.LaunchFenced(ctx, probe, cmd, fenced.dir, fenced.permit)
	if h == nil {
		return core.StepResult{}, fmt.Errorf("%w: %w", ErrFencedStartup, startErr)
	}
	defer h.Close()
	lifecycleCtx, stop := context.WithCancel(context.Background())
	defer stop()
	outcomeDone := make(chan procs.LifecycleOutcome, 1)
	go func() { outcomeDone <- h.Run(lifecycleCtx, nil) }()
	if errors.Is(startErr, procs.ErrLaunchCommittedPending) {
		if _, err := h.ResolveStartup(context.Background()); err == nil {
			startErr = nil
		} else {
			startErr = errors.Join(startErr, err)
		}
	}
	if startErr != nil {
		stop()
		out := <-outcomeDone
		if _, err := h.ResolveStartup(context.Background()); errors.Is(err, context.Canceled) || errors.Is(err, procs.ErrProbeUnverified) {
			return core.StepResult{}, fmt.Errorf("%w: %w", ErrFencedStartup, startErr)
		}
		return core.StepResult{}, errors.Join(fmt.Errorf("%w: %w", ErrFencedStartup, startErr), out.CleanupErr, out.ExitErr)
	}

	stdinDone := make(chan struct{})
	go func() {
		defer close(stdinDone)
		_, _ = io.WriteString(h.Stdin, input.Prompt)
		_ = h.Stdin.Close() // EOF is required for CLI prompt consumption.
	}()
	defer func() { _ = h.Stdin.Close(); <-stdinDone }()

	sink := newTranscriptSink(e.blobs, transcriptKey(input), e.maxLineSize, e.cli, e.maxTokensPerStep)
	idle := newIdleWatchdog(e.idleTimeout, time.Now())
	defer idle.stop()
	sink.onLine = func() { idle.onLine(time.Now()) }
	stdoutDone := make(chan struct{})
	go func() { defer close(stdoutDone); defer func() { _ = h.Stdout.Close() }(); sink.consume(h.Stdout) }()
	tail := newStderrTail(stderrTailLines, e.stderrLineCap)
	stderrDone := make(chan struct{})
	go func() { defer close(stderrDone); defer func() { _ = h.Stderr.Close() }(); tail.consume(h.Stderr) }()
	allDrained := drained(stdoutDone, stderrDone)

	timedOut := make(chan struct{})
	timer := time.AfterFunc(e.timeout, func() { close(timedOut) })
	defer timer.Stop()
	var out procs.LifecycleOutcome
	var reason stopReason
	var exitTime time.Time
	for {
		select {
		case out = <-outcomeDone:
			exitTime = out.ExitAt
			goto exited
		case <-ctx.Done():
		case <-timedOut:
		case <-sink.tokenLimitCh():
		case <-idle.woke():
		case <-sink.fatalCh():
		}
		reason = classifyStopReason(ctx, timedOut, sink, idle, time.Now())
		if reason == stopNone {
			idle.rearm(time.Now())
			continue
		}
		stop()
		out = <-outcomeDone
		exitTime = out.ExitAt
		break
	}
exited:
	idle.stop()
	idleTrippedBeforeExit := idle.trippedAt(exitTime)
	// Even a direct leader exit is not completion until the parent has
	// finished group cleanup. Never mask uncertain cleanup with a status.
	if out.Cause == "observation-failed" && out.CleanupErr == nil {
		out.CleanupErr = procs.ErrLaunchUncertain
	}
	if reason == stopNone && out.Cause != "exited" && out.CleanupErr == nil {
		out.CleanupErr = procs.ErrLaunchUncertain
	}
	if err := errors.Join(out.CleanupErr, out.ExitErr); err != nil {
		closeFencedReaders(h, allDrained)
		return core.StepResult{}, fmt.Errorf("host: fenced lifecycle: %w", err)
	}
	if reason != stopNone {
		select {
		case <-allDrained:
		case <-time.After(e.drainGrace):
			closeFencedReaders(h, allDrained)
		}
	} else {
		select {
		case <-allDrained:
		case <-ctx.Done():
			closeFencedReaders(h, allDrained)
			reason = stopCancelled
		case <-timedOut:
			closeFencedReaders(h, allDrained)
			reason = stopTimedOut
		case <-time.After(e.drainGrace):
			closeFencedReaders(h, allDrained)
		}
	}
	if reason == stopNone {
		if sink.err() != nil {
			return core.StepResult{}, sink.err()
		}
		if isClosed(sink.tokenLimitCh()) {
			reason = stopTokenLimit
		}
		if reason == stopNone && idleTrippedBeforeExit {
			reason = stopIdle
		}
	}
	switch reason {
	case stopCancelled:
		return core.StepResult{Status: core.StepCancelled}, fmt.Errorf("host: run cancelled: %w", ctx.Err())
	case stopTimedOut:
		return core.StepResult{Status: core.StepTimeout}, nil
	case stopTokenLimit:
		return e.watchdogResult(ctx, input, sink, tail, core.StepTokenLimit)
	case stopIdle:
		return e.watchdogResult(ctx, input, sink, tail, core.StepIdleTimeout)
	case stopFatal:
		return core.StepResult{}, sink.err()
	default:
		return e.finishWithExitCode(ctx, input, sink, tail, out.ExitCode, cliVersion)
	}
}

func closeFencedReaders(h *procs.LaunchHandle, done <-chan struct{}) {
	_ = h.Stdout.Close()
	_ = h.Stderr.Close()
	<-done
}
