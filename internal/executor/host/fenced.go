package host

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"time"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/procs"
)

// runFenced owns the caller ends of the launch pipes. The dedicated parent
// owns the child, and the single Run call below owns its whole lifecycle.
// fenced is this call's own dir/permit/probe -- either e.fenced (fixed at
// construction, WithFencedLaunch) or this call's own deriveFencedLaunch
// result (WithFencedHome) -- never read from e directly, so a fresh
// per-attempt derivation can never be confused with another call's.
//
// onAuthorized, when non-nil, runs exactly once procs.LaunchFenced's own
// ownership.Reserve has already authorized this call's launch as the
// sole, non-duplicate one for fenced.dir -- never before. RunGranted
// defers its metadata write to it: a rejected duplicate, or the losing
// side of a concurrent race, returns above before onAuthorized runs. If
// onAuthorized itself fails, the already-started launch is stopped.
func (e *Executor) runFenced(ctx context.Context, input core.StepInput, cmd *exec.Cmd, cliVersion string, fenced *fencedLaunch, onAuthorized func() error) (core.StepResult, error) {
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

	if onAuthorized != nil {
		if err := onAuthorized(); err != nil {
			stop()
			out := <-outcomeDone
			_ = h.Stdin.Close()
			_ = h.Stdout.Close()
			_ = h.Stderr.Close()
			return core.StepResult{}, errors.Join(fmt.Errorf("host: %w", err), out.CleanupErr, out.ExitErr)
		}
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
