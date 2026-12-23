// Package host runs Claude Code's CLI on the host (sandbox level 0),
// and persists its streamed transcript through a core.BlobStore as it
// arrives. With WithSettingsRoot given, each run is restricted to
// editing only its own worktree through a per-run Claude Code settings
// file; without it, the CLI runs with no permission restrictions of
// its own.
package host

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/engine"
	"github.com/onrise-factory/runtime/internal/ownership"
	"github.com/onrise-factory/runtime/internal/procs"
)

// ErrClaudeNotFound is returned, wrapped, when claude cannot be resolved
// on PATH. errors.Is(err, ErrClaudeNotFound) reports true.
var ErrClaudeNotFound = errors.New("host: claude not found on PATH")

// ErrCodexNotFound is returned, wrapped, when codex cannot be resolved.
var ErrCodexNotFound = errors.New("host: codex not found on PATH")

const (
	defaultTimeout      = 60 * time.Minute
	versionCheckTimeout = 10 * time.Second
	stderrTailLines     = 50

	// defaultStderrLineCap bounds how many bytes of any single stderr
	// line are kept in memory for the tail: the rest of an oversized
	// line is still read (so draining is never interrupted) and
	// discarded, never buffered.
	defaultStderrLineCap = 64 * 1024

	// defaultDrainGrace bounds how long Run waits for the stdout/stderr
	// drainers to finish once the direct process has exited, before
	// assuming a lingering grandchild is holding a pipe end open and
	// forcing the issue (stopping whatever remains of the process group
	// and closing the read ends itself).
	defaultDrainGrace = 2 * time.Second

	// defaultMaxTokensPerStep is the token watchdog's default limit
	// (input + cached input + output, summed across the step). Matches
	// the future config key executor.max_tokens_per_step.
	defaultMaxTokensPerStep int64 = 2_000_000

	// defaultIdleTimeout is the idle watchdog's default: a step that
	// produces no stdout line for this long is stopped. Matches the
	// future config key executor.idle_timeout.
	defaultIdleTimeout = 10 * time.Minute
)

// Executor runs claude -p with streaming JSON output and persists its
// transcript through a core.BlobStore.
type Executor struct {
	blobs            core.BlobStore
	cli              cliHooks
	timeout          time.Duration
	grace            time.Duration
	drainGrace       time.Duration
	claudePath       string
	codexPath        string
	env              []string
	maxLineSize      int
	stderrLineCap    int
	maxTokensPerStep int64
	idleTimeout      time.Duration
	settingsRoot     string
	commandWrapper   func(string, []string) (string, []string)
	fenced           *fencedLaunch
	fencedHome       string
	fencedHomeSet    bool
	managedHost      bool
}

type fencedLaunch struct {
	dir    string
	permit ownership.Record
	probe  func() *exec.Cmd
}

// ErrFencedStartup identifies a failed or unverified opt-in launch.
var ErrFencedStartup = errors.New("host: fenced startup failed")

// WithFencedLaunch is an internal, trusted-caller option. The permit,
// directory and probe must come from the runtime, never from agent input.
// It fixes dir and permit for every Run call; WithFencedHome is the
// production alternative that derives a fresh one per attempt/step.
func WithFencedLaunch(dir string, permit ownership.Record, probe func() *exec.Cmd) Option {
	return func(e *Executor) { e.fenced = &fencedLaunch{dir, permit, probe} }
}

// WithFencedHome turns on Factory #100's real fenced launch, rooted at
// home (an ONRISE_HOME-shaped directory), for every step this Executor
// runs: Run derives dir and permit fresh from each call's own
// input.AttemptID/StepID (never a value this Executor was constructed
// with), via the same ownership.LaunchDir/BindGeneration the engine's
// own managed-attempt admission reads back. The probe runs the same
// resolved CLI binary Run itself launches, with its own version flag --
// a safe, idempotent command, matching WithFencedLaunch's own trusted
// direct probe convention. This is distinct from WithFencedLaunch (static,
// used directly by tests): callers that already know a fixed dir/permit
// keep using that one instead. Never set both options on one Executor.
// An empty home is never silently treated as "fencing off": Run instead
// refuses to launch at all, since a caller that explicitly opted into
// fenced launches, but supplied no home to derive a trusted dir/permit
// from, almost certainly has a configuration bug, and launching unfenced
// anyway is precisely the downgrade this option exists to prevent.
func WithFencedHome(home string) Option {
	return func(e *Executor) { e.fencedHome = home; e.fencedHomeSet = true }
}

// WithManagedHost disables Run entirely: the only way to launch a step
// on an Executor configured with this option is RunAdmitted, which
// requires a genuine engine.Admission. WithFencedHome alone (every
// pre-existing caller of this package, including this file's own
// extensive Run-based test suite) keeps Run exactly as it has always
// behaved -- self-minting a generation and launching on its own
// authority is still correct for those callers, since none of them is
// the real, engine-coordinated production path. WithManagedHost is for
// the one production path that is: pipeline.NewManagedHostAgent's own
// construction, and nothing else, so that path can never be reached
// except through RunAdmitted, with no alternate or wrapped way to
// launch a managed host's step. Setting it without WithFencedHome is a
// caller error Run reports, not a silent downgrade.
func WithManagedHost() Option {
	return func(e *Executor) { e.managedHost = true }
}

// ErrManagedHost means Run was called on an Executor configured with
// WithManagedHost: this Executor only launches through RunAdmitted.
var ErrManagedHost = errors.New("host: this Executor is a managed host; call RunAdmitted, not Run")

// Option configures an Executor.
type Option func(*Executor)

// WithTimeout overrides the default 60-minute step timeout.
func WithTimeout(d time.Duration) Option {
	return func(e *Executor) { e.timeout = d }
}

// WithGrace overrides the grace period passed to procs.StopOptions when
// stopping the process tree on cancel or timeout. Zero means procs' own
// default.
func WithGrace(d time.Duration) Option {
	return func(e *Executor) { e.grace = d }
}

// WithClaudePath sets the path to the claude binary directly, skipping
// the PATH lookup. Tests use this to point at the fake binary.
func WithClaudePath(path string) Option {
	return func(e *Executor) { e.claudePath = path }
}

// WithCodex selects Codex for this executor.
func WithCodex() Option { return func(e *Executor) { e.cli = codexCLI{} } }

// WithCodexPath sets the Codex executable without selecting it.
func WithCodexPath(path string) Option { return func(e *Executor) { e.codexPath = path } }

// WithDrainGrace overrides the default 2-second bound on how long Run
// waits for the stdout/stderr drainers once the direct process has
// exited, before forcing the issue. Tests use a small value so a
// lingering-grandchild scenario doesn't have to wait out the real
// default.
func WithDrainGrace(d time.Duration) Option {
	return func(e *Executor) { e.drainGrace = d }
}

// WithMaxLineSize overrides the maximum size, in bytes, of a single
// transcript stdout line. Zero (the default) means
// transcript.DefaultMaxLineSize. Tests use a small value to exercise
// the oversized-line path without constructing a multi-megabyte line.
func WithMaxLineSize(n int) Option {
	return func(e *Executor) { e.maxLineSize = n }
}

// WithStderrLineCap overrides the default 64 KiB bound on how many
// bytes of any single stderr line are kept in memory for the tail.
// Tests use a small value to exercise the cap without constructing a
// multi-kilobyte line.
func WithStderrLineCap(n int) Option {
	return func(e *Executor) { e.stderrLineCap = n }
}

// WithMaxTokensPerStep overrides the default 2,000,000-token limit
// (input + cached input + output, summed across the step) the token
// watchdog stops a step at. n <= 0 leaves the default in place: the
// watchdog cannot be turned off. Names the future config key
// executor.max_tokens_per_step.
func WithMaxTokensPerStep(n int64) Option {
	return func(e *Executor) {
		if n > 0 {
			e.maxTokensPerStep = n
		}
	}
}

// WithIdleTimeout overrides the default 10-minute idle watchdog: a step
// that produces no stdout line for this long is stopped. d <= 0 leaves
// the default in place. Names the future config key
// executor.idle_timeout.
func WithIdleTimeout(d time.Duration) Option {
	return func(e *Executor) {
		if d > 0 {
			e.idleTimeout = d
		}
	}
}

// WithSettingsRoot turns on level-0 hardening: before each Run, the
// executor writes a Claude Code settings JSON under
// filepath.Join(dir, input.RunID, "settings.json") and passes it with
// --settings. dir is never input.WorkDir (the worktree) -- callers pass
// an ONRISE_HOME-rooted directory. The zero value (option not given)
// keeps today's unrestricted argv, for every existing test.
func WithSettingsRoot(dir string) Option {
	return func(e *Executor) { e.settingsRoot = dir }
}

func WithCommandWrapper(wrap func(string, []string) (string, []string)) Option {
	return func(e *Executor) { e.commandWrapper = wrap }
}

// WithEnv overrides the base environment passed to the claude process.
// Default is os.Environ(). GITHUB_TOKEN and GH_TOKEN are always removed
// from it before starting claude, since the runtime pushes and opens
// pull requests itself and the agent does not need them.
func WithEnv(env []string) Option {
	return func(e *Executor) { e.env = env }
}

// New returns an Executor that persists transcripts through blobs.
func New(blobs core.BlobStore, opts ...Option) *Executor {
	e := &Executor{
		blobs:            blobs,
		cli:              claudeCLI{},
		timeout:          defaultTimeout,
		drainGrace:       defaultDrainGrace,
		stderrLineCap:    defaultStderrLineCap,
		maxTokensPerStep: defaultMaxTokensPerStep,
		idleTimeout:      defaultIdleTimeout,
		env:              os.Environ(),
	}
	for _, opt := range opts {
		opt(e)
	}
	return e
}

var _ core.Executor = (*Executor)(nil)

// Run starts claude -p for input and blocks until it exits, is stopped by
// ctx cancellation, or exceeds the executor's own timeout. See
// core.Executor for its documented contract. A step-owned timeout (as
// opposed to ctx cancellation) is reported as a StepResult with Status
// StepTimeout and a nil error, once the process tree has fully exited.
func (e *Executor) Run(ctx context.Context, input core.StepInput) (core.StepResult, error) {
	if e.managedHost {
		return core.StepResult{}, ErrManagedHost
	}
	claudePath, err := e.resolveClaudePath()
	if err != nil {
		return core.StepResult{}, err
	}

	cliVersion := e.captureVersion(ctx, claudePath)

	metaKey := metadataKey(input)
	metaBytes, err := json.Marshal(struct {
		CLIVersion string `json:"cli_version"`
	}{CLIVersion: cliVersion})
	if err != nil {
		return core.StepResult{}, fmt.Errorf("host: encoding metadata: %w", err)
	}
	if err := e.blobs.Put(ctx, metaKey, bytes.NewReader(metaBytes)); err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return core.StepResult{Status: core.StepCancelled}, fmt.Errorf("host: run cancelled: %w", cerr)
		}
		return core.StepResult{}, fmt.Errorf("host: writing metadata blob: %w", err)
	}

	cmd, err := e.buildCmd(claudePath, input)
	if err != nil {
		return core.StepResult{}, err
	}
	fenced := e.fenced
	if fenced == nil && e.fencedHomeSet {
		if e.fencedHome == "" {
			return core.StepResult{}, fmt.Errorf("%w: fenced home must not be empty", ErrFencedStartup)
		}
		if input.AttemptID == "" || input.StepID == "" {
			return core.StepResult{}, fmt.Errorf("%w: fenced launch requires an attempt and step id", ErrFencedStartup)
		}
		generation, genErr := ownership.BindGeneration(e.fencedHome, input.AttemptID)
		if genErr != nil {
			return core.StepResult{}, fmt.Errorf("%w: %w", ErrFencedStartup, genErr)
		}
		fenced, err = e.deriveFencedLaunch(input, claudePath, generation)
		if err != nil {
			return core.StepResult{}, err
		}
	}
	if fenced != nil {
		return e.runFenced(ctx, input, cmd, cliVersion, fenced, nil)
	}

	// Plain os.Pipe() pairs, owned entirely by us, rather than
	// cmd.StdoutPipe()/StderrPipe(): exec.Cmd.Wait's own documented
	// contract is that it closes a pipe cmd created that way as soon as
	// it sees the process exit, whoever calls Wait -- including
	// (*procs.Handle).Stop's own internal reaper goroutine on the
	// cancel/timeout paths below, which starts racing our drain the
	// moment Stop is called. That race can close the pipe while a
	// still-draining reader has not yet reached output emitted right up
	// to the process's death, silently losing it. Wait has no authority
	// to close an *os.File we assigned to cmd.Stdout/cmd.Stderr
	// ourselves, so this dependency does not exist for these pipes at
	// all, regardless of timing.
	stdoutR, stdoutW, err := os.Pipe()
	if err != nil {
		return core.StepResult{}, fmt.Errorf("host: stdout pipe: %w", err)
	}
	stderrR, stderrW, err := os.Pipe()
	if err != nil {
		_ = stdoutR.Close()
		_ = stdoutW.Close()
		return core.StepResult{}, fmt.Errorf("host: stderr pipe: %w", err)
	}
	cmd.Stdout = stdoutW
	cmd.Stderr = stderrW

	handle, err := procs.Start(cmd)
	// Close our copy of the write ends unconditionally: the child (on
	// success) keeps the pipe alive through its own inherited copy, and
	// we must drop ours so EOF can ever reach the read side once the
	// child's copy closes too.
	_ = stdoutW.Close()
	_ = stderrW.Close()
	if err != nil {
		_ = stdoutR.Close()
		_ = stderrR.Close()
		return core.StepResult{}, fmt.Errorf("host: starting claude: %w", err)
	}

	sink := newTranscriptSink(e.blobs, transcriptKey(input), e.maxLineSize, e.cli, e.maxTokensPerStep)
	idle := newIdleWatchdog(e.idleTimeout, time.Now())
	defer idle.stop()
	sink.onLine = func() { idle.onLine(time.Now()) }
	stdoutDone := make(chan struct{})
	go func() {
		defer close(stdoutDone)
		defer func() { _ = stdoutR.Close() }()
		sink.consume(stdoutR)
	}()

	tail := newStderrTail(stderrTailLines, e.stderrLineCap)
	stderrDone := make(chan struct{})
	go func() {
		defer close(stderrDone)
		defer func() { _ = stderrR.Close() }()
		tail.consume(stderrR)
	}()

	var state *os.ProcessState
	var exitTime time.Time
	waitDone := make(chan struct{})
	go func() {
		defer close(waitDone)
		state, _ = handle.Wait()
		// Recorded here, in real time, the instant Wait returns --
		// before close(waitDone) signals it to Run's own goroutine --
		// so it reflects when the process actually exited regardless
		// of how long Run's goroutine later takes to notice and act on
		// that. onProcessExited compares it against idle's own
		// independently-recorded fire time instead of trusting
		// whichever of the two a scheduling delay let it observe first.
		exitTime = time.Now()
	}()

	// timedOut closes exactly once, the moment e.timeout elapses. A
	// closed channel (unlike time.Timer.C's single delivered value) stays
	// readable forever after, which the classify-after-wake cascade below
	// relies on to re-check it idempotently regardless of which select
	// case actually woke the loop.
	timedOut := make(chan struct{})
	timeoutTimer := time.AfterFunc(e.timeout, func() { close(timedOut) })
	defer timeoutTimer.Stop()

	for {
		select {
		case <-waitDone:
			return e.onProcessExited(ctx, input, sink, tail, state, cliVersion, handle, idle, exitTime, stdoutR, stderrR, stdoutDone, stderrDone, timedOut)
		case <-ctx.Done():
		case <-timedOut:
		case <-sink.tokenLimitCh():
		case <-idle.woke():
		case <-sink.fatalCh():
		}

		// classify-after-wake: the select above only decided that the
		// process-still-running branch might need to stop; which single
		// case happened to wake it is not itself meaningful, since Go's
		// select picks uniformly at random among every case that is
		// ready at once, and by this point several of ctx.Done()/
		// timedOut/tokenLimitCh/idle's wake-up can be ready
		// simultaneously -- and idle's wake-up in particular can also be
		// a spurious nudge that does not mean idle genuinely tripped.
		// This fixed-order, non-blocking recheck decides *why*, if at
		// all, to report (design.md §6).
		//
		// The reason is frozen here, into reason, strictly before the
		// stop and drain below run: handle.Stop can block for up to
		// e.grace (a slow-to-terminate process ignoring SIGTERM), during
		// which the wall-clock timer can elapse or ctx can be cancelled
		// even though neither was the signal actually ready at wake
		// time. Classifying only after that wait, as an earlier version
		// of this code did, let a stop reason change out from under the
		// caller mid-shutdown; reason fixes the answer to what was true
		// at the moment Run decided to stop, which the reclassification
		// below must honor even if other signals have since also become
		// ready.
		now := time.Now()
		reason := classifyStopReason(ctx, timedOut, sink, idle, now)

		if reason == stopNone {
			// idle's wake-up fired, but trippedAt says the real deadline
			// has not actually elapsed (a line arrived after the timer's
			// prior schedule was set but before Run's goroutine noticed
			// the nudge): re-arm for whatever time remains and keep
			// waiting, rather than stop anything.
			idle.rearm(now)
			continue
		}

		_ = handle.Stop(context.Background(), procs.StopOptions{Grace: e.grace})
		<-waitDone
		e.waitDrainWithGrace(handle, stdoutR, stderrR, stdoutDone, stderrDone)

		switch reason {
		case stopCancelled:
			return core.StepResult{Status: core.StepCancelled}, fmt.Errorf("host: run cancelled: %w", ctx.Err())
		case stopTimedOut:
			return core.StepResult{Status: core.StepTimeout}, nil
		case stopTokenLimit:
			return e.watchdogResult(ctx, input, sink, tail, core.StepTokenLimit)
		case stopIdle:
			return e.watchdogResult(ctx, input, sink, tail, core.StepIdleTimeout)
		default: // stopFatal: the transcript capture hit something
			// (currently: an oversized line) that makes it untrustworthy,
			// and claude may still be writing with nothing draining it,
			// which can block it on a full pipe and leave it unable to
			// exit on its own; that is why this stop sequence ran
			// immediately rather than waiting for the step timeout to do
			// it instead.
			return core.StepResult{}, sink.err()
		}
	}
}

// ErrAdmissionNotHonored means RunAdmitted refused before any side
// effect: no genuine engine was supplied, its own home does not
// match this Executor's WithFencedHome, this Executor is a managed
// host but this attempt has no durable managed row with a verified
// recovery binding, the engine's own AdmitStepLaunch itself refused
// (including a dispatch that has already ended, or a concurrent call
// for the same step that lost the engine's own one-use race, since
// that call re-verifies liveness and uniqueness every time), or this
// Executor was never configured with WithFencedHome at all. There is
// no weaker fallback RunAdmitted ever launches instead.
var ErrAdmissionNotHonored = errors.New("host: admission does not authorize this launch")

// RunAdmitted is Factory #100's activation: the one production entry
// point for a step launch this package itself never authorizes. eng
// must be the genuine, live *engine.Engine actually dispatching this
// attempt -- a concrete type, never engine.StepAdmitter or any other
// interface a caller could satisfy with a wrapper that fabricates,
// caches or retargets an Admission, since Admission's own fields are
// unexported and there is no way to construct a non-zero one outside
// package engine. RunAdmitted calls eng.AdmitStepLaunch itself, right
// here, using the exact ctx its own caller is already inside, for
// this exact input.RunID/AttemptID/StepID -- there is no separate
// Admission value for any caller to mint once and act on later. A
// dispatch that has already ended is refused by that same call, not
// a weaker proxy here: its dispatch-token/stepExecs checks
// (internal/engine/admission.go) run fresh against eng's own
// in-memory state every time -- a different, stale, or zero-value
// *engine.Engine shares none of it, so it can never admit anything --
// and eng.Home() must equal this Executor's own WithFencedHome first.
//
// AdmitStepLaunch's own se.claimedSteps is the one-use authority this
// call actually consumes, atomically, as its own last check before
// minting -- engine-owned, so two concurrent RunAdmitted calls for
// the same run/attempt/step, from two distinct *host.Executor
// instances or any other caller, can never both proceed, not only
// two funneled through one Executor's own state. ownership.Reserve,
// deep inside procs.LaunchFenced via runFenced, remains the only
// authority that ever actually launches a second process, and the
// first point genuinely available to it: ownership.valid
// (internal/ownership/record.go:193-198) requires a real
// HelperPID/HelperStart, which procs.launch only learns once its own
// wait-parent subprocess has started (internal/procs/launch.go:
// 292-294) -- no caller outside that package can Reserve before
// that, short of restructuring procs.launch into two phases or
// relaxing that invariant; neither is done here.
//
// When e.managedHost (host.WithManagedHost, NewManagedHostAgent's own
// construction), eng.AttemptManagedAndAdmitted must also report true
// first: AdmitStepLaunch admits a step regardless of managed status,
// so without this a managed host's fenced launch could run under a
// plain, unmanaged row with no crash-replay protection at all -- the
// very thing WithManagedHost exists to prevent. Wiring Pipeline.Run
// to produce a genuinely managed, admitted row is a separate,
// still-deferred activation (see pipeline.go); until then this
// refuses every unmanaged row outright, never silently launching one.
//
// Once the real process exits cleanly -- no cancellation, timeout,
// watchdog or fatal transcript error, the same outcome Run's own
// fenced path reports through finishWithExitCode -- this records
// genuine completion (recordStepComplete): ownership.Lock.Complete on
// this exact step's own launch directory, using the record this
// launch's own Launching/Running transitions already wrote, re-read
// fresh rather than reconstructed from input, so the next step's own
// AdmitStepLaunch can find real evidence instead of none. A Complete
// record is not itself proof nothing crashed: it only means this
// process's own, independently-confirmed cleanup (killAndConfirmAgent)
// already ran and found the process group gone.
func (e *Executor) RunAdmitted(ctx context.Context, input core.StepInput, eng *engine.Engine, baseCommit string) (core.StepResult, error) {
	if err := ctx.Err(); err != nil {
		return core.StepResult{}, fmt.Errorf("host: run cancelled before admission could be honored: %w", err)
	}
	if !e.fencedHomeSet || e.fencedHome == "" {
		return core.StepResult{}, fmt.Errorf("%w: WithFencedHome was never configured", ErrAdmissionNotHonored)
	}
	if eng == nil {
		return core.StepResult{}, fmt.Errorf("%w: no genuine engine supplied", ErrAdmissionNotHonored)
	}
	if eng.Home() != e.fencedHome {
		return core.StepResult{}, fmt.Errorf("%w: engine home %q does not match this executor's fenced home %q", ErrAdmissionNotHonored, eng.Home(), e.fencedHome)
	}
	if e.managedHost {
		managed, err := eng.AttemptManagedAndAdmitted(input.AttemptID)
		if err != nil {
			return core.StepResult{}, fmt.Errorf("%w: checking managed attempt binding: %v", ErrAdmissionNotHonored, err)
		}
		if !managed {
			return core.StepResult{}, fmt.Errorf("%w: this attempt has no durable managed row with a verified recovery binding", ErrAdmissionNotHonored)
		}
	}
	admission, err := eng.AdmitStepLaunch(ctx, input.RunID, input.AttemptID, baseCommit, input.StepID)
	if err != nil {
		return core.StepResult{}, fmt.Errorf("%w: %w", ErrAdmissionNotHonored, err)
	}
	if admission.Generation() == 0 {
		return core.StepResult{}, fmt.Errorf("%w: zero generation", ErrAdmissionNotHonored)
	}
	claudePath, err := e.resolveClaudePath()
	if err != nil {
		return core.StepResult{}, err
	}
	cliVersion := e.captureVersion(ctx, claudePath)
	metaBytes, err := json.Marshal(struct {
		CLIVersion string `json:"cli_version"`
	}{CLIVersion: cliVersion})
	if err != nil {
		return core.StepResult{}, fmt.Errorf("host: encoding metadata: %w", err)
	}
	if err := e.blobs.Put(ctx, metadataKey(input), bytes.NewReader(metaBytes)); err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return core.StepResult{Status: core.StepCancelled}, fmt.Errorf("host: run cancelled: %w", cerr)
		}
		return core.StepResult{}, fmt.Errorf("host: writing metadata blob: %w", err)
	}
	cmd, err := e.buildCmd(claudePath, input)
	if err != nil {
		return core.StepResult{}, err
	}
	fenced, err := e.deriveFencedLaunch(input, claudePath, admission.Generation())
	if err != nil {
		return core.StepResult{}, err
	}
	return e.runFenced(ctx, input, cmd, cliVersion, fenced, recordStepComplete)
}

// recordStepComplete writes genuine completion evidence at dir, so a
// later Engine.AdmitStepLaunch for the next step in this same
// attempt's canonical order can find real evidence this step actually
// ran, instead of none. It never invents a record: the one read back
// here is exactly what this launch's own Launching/Running
// transitions already wrote (ownership.Launch, inside
// procs.LaunchFenced), and ownership.Lock.Complete itself refuses
// unless that record is still genuinely in the Running phase this
// call's own caller just confirmed a clean exit from -- never this
// call's own say-so.
func recordStepComplete(ctx context.Context, dir string) error {
	lock, err := ownership.Acquire(ctx, dir)
	if err != nil {
		return fmt.Errorf("host: acquire launch lock for completion: %w", err)
	}
	defer func() { _ = lock.Close() }()
	record, err := lock.Read()
	if err != nil {
		return fmt.Errorf("host: read launch record for completion: %w", err)
	}
	if err := lock.Complete(record); err != nil {
		return fmt.Errorf("host: record genuine completion: %w", err)
	}
	return nil
}

// onProcessExited handles every return path once the direct process has
// already exited on its own (waitDone fired first in Run's main select).
// A grandchild that inherited a pipe end can still be holding it open, in
// which case the read side never sees EOF by itself; this keeps honoring
// ctx and the step timer while waiting to drain, and if none of those
// settle it within a short bounded grace either, forces the issue by
// stopping whatever remains of the process group and closing the read
// ends.
//
// Idle is disarmed immediately, before any of that drain-time delay: idle
// only applies while the process is alive, and once it has exited, slow
// transcript persistence or stderr draining must never be able to
// retroactively turn a completed step into an idle timeout. Whether idle
// counts as tripped is decided by idle.trippedAt(exitTime) -- the same
// pure function of timestamps the still-running cascade uses, just
// judged against the process's own recorded exit time instead of now --
// never by whether wake() happened to run, or stop() happened to win a
// race against it, before this call.
func (e *Executor) onProcessExited(
	ctx context.Context,
	input core.StepInput,
	sink *transcriptSink,
	tail *stderrTail,
	state *os.ProcessState,
	cliVersion string,
	handle *procs.Handle,
	idle *idleWatchdog,
	exitTime time.Time,
	stdoutR, stderrR *os.File,
	stdoutDone, stderrDone <-chan struct{},
	timedOut <-chan struct{},
) (core.StepResult, error) {
	if hook := testHookOnProcessExited.Load(); hook != nil {
		(*hook)()
	}
	idle.stop()
	idleTrippedBeforeExit := idle.trippedAt(exitTime)

	select {
	case <-drained(stdoutDone, stderrDone):
		return e.exitOutcome(ctx, input, sink, tail, state, cliVersion, handle, idleTrippedBeforeExit)
	case <-ctx.Done():
		e.forceStopAndClose(handle, stdoutR, stderrR, stdoutDone, stderrDone)
		return core.StepResult{Status: core.StepCancelled}, fmt.Errorf("host: run cancelled: %w", ctx.Err())
	case <-timedOut:
		e.forceStopAndClose(handle, stdoutR, stderrR, stdoutDone, stderrDone)
		return core.StepResult{Status: core.StepTimeout}, nil
	case <-time.After(e.drainGrace):
		e.forceStopAndClose(handle, stdoutR, stderrR, stdoutDone, stderrDone)
		return e.exitOutcome(ctx, input, sink, tail, state, cliVersion, handle, idleTrippedBeforeExit)
	}
}

// exitOutcome is the single reporting path for every case where the
// direct process has already exited and its pipes are now fully drained
// (whether drained() closed on its own or forceStopAndClose was needed
// first): it checks sink.err() first, applies the token-over-idle
// precedence the still-running cascade also uses, stops the whole
// process group before reporting a watchdog status (a grandchild that
// closed its own stdout/stderr right away would otherwise outlive the
// step, violating AC3), and persists the stderr tail through
// watchdogResult where the contract requires it. A plain, otherwise-
// successful exit still goes through finish() unchanged.
func (e *Executor) exitOutcome(ctx context.Context, input core.StepInput, sink *transcriptSink, tail *stderrTail, state *os.ProcessState, cliVersion string, handle *procs.Handle, idleTrippedBeforeExit bool) (core.StepResult, error) {
	if err := sink.err(); err != nil {
		return core.StepResult{}, err
	}
	switch {
	case isClosed(sink.tokenLimitCh()):
		_ = handle.Stop(context.Background(), procs.StopOptions{Grace: e.grace})
		return e.watchdogResult(ctx, input, sink, tail, core.StepTokenLimit)
	case idleTrippedBeforeExit:
		_ = handle.Stop(context.Background(), procs.StopOptions{Grace: e.grace})
		return e.watchdogResult(ctx, input, sink, tail, core.StepIdleTimeout)
	default:
		return e.finish(ctx, input, sink, tail, state, cliVersion)
	}
}

// stopReason is the frozen answer to *why* Run is stopping the process,
// decided once at the moment the select loop woke (classifyStopReason),
// before the stop/drain sequence that follows can take long enough for
// other signals to also become ready. stopNone means none of them
// actually apply yet: idle's wake-up nudge fired, but trippedAt says
// idle has not genuinely elapsed (a line arrived in the meantime), so
// Run must re-arm it and keep waiting rather than stop anything.
type stopReason int

const (
	stopNone stopReason = iota
	stopCancelled
	stopTimedOut
	stopTokenLimit
	stopIdle
	stopFatal
)

// classifyStopReason reports, in fixed precedence order (cancel > wall-
// clock timeout > token limit > idle > fatal), which of these signals
// genuinely applies right now. Every channel it checks (other than
// idle's wake-up nudge) closes at most once and stays readable forever
// after, so a non-blocking recheck here is safe regardless of which one
// woke the caller's own select. Idle is judged by trippedAt(now), a
// pure function of timestamps, never by whether its wake-up channel
// happened to be the one that fired.
func classifyStopReason(ctx context.Context, timedOut <-chan struct{}, sink *transcriptSink, idle *idleWatchdog, now time.Time) stopReason {
	switch {
	case isClosed(ctx.Done()):
		return stopCancelled
	case isClosed(timedOut):
		return stopTimedOut
	case isClosed(sink.tokenLimitCh()):
		return stopTokenLimit
	case idle.trippedAt(now):
		return stopIdle
	case isClosed(sink.fatalCh()):
		return stopFatal
	default:
		return stopNone
	}
}

// isClosed reports whether ch is ready without blocking.
func isClosed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

// watchdogResult builds the StepResult for a stop attributed to the
// token or idle watchdog. It checks sink.err() first: a transcript
// write failure takes precedence over reporting a clean watchdog stop,
// the same way finish() already favors sink.err() over a parsed result
// event. It then persists the stderr tail (AC7) before reporting status.
func (e *Executor) watchdogResult(ctx context.Context, input core.StepInput, sink *transcriptSink, tail *stderrTail, status core.StepStatus) (core.StepResult, error) {
	if err := sink.err(); err != nil {
		return core.StepResult{}, err
	}
	if err := e.blobs.Put(ctx, stderrTailKey(input), strings.NewReader(tail.text())); err != nil {
		return core.StepResult{}, fmt.Errorf("host: writing stderr-tail blob: %w", err)
	}
	result := core.StepResult{Status: status}
	if status == core.StepTokenLimit {
		counts := sink.usage()
		result.InputTokens = counts.Input
		result.CachedTokens = counts.Cached
		result.OutputTokens = counts.Output
	}
	return result, nil
}

// testHookOnProcessExited, when non-nil, runs synchronously as the very
// first step of onProcessExited, after the direct process has already
// exited but before idle is consulted. It exists only so an internal
// test in this package can make deterministic a delay in Run's own
// handling of a normal exit, well past the idle deadline, and confirm
// the exit path still reports success when idle had genuinely not
// tripped before the process exited. An atomic.Pointer, not a plain
// var: every idleWatchdog's AfterFunc callback can still be in flight,
// in its own goroutine, after the test that armed it has already moved
// on to asserting and tearing down, so an unsynchronized var here would
// race against that leftover goroutine's read.
var testHookOnProcessExited atomic.Pointer[func()]

// testHookIdleWake, when non-nil, runs synchronously at the very start
// of idleWatchdog.wake -- the AfterFunc callback itself -- before it
// notifies anyone that idle may have tripped. It exists only so an
// internal test can make deterministic the mirror case: idle's wake-up
// notification delayed well past the moment the process happens to
// exit on its own, while the genuine idle deadline had already elapsed
// before that exit. The exit path must still report idle_timeout, since
// its verdict never depends on when (or whether) this notification
// arrives. An atomic.Pointer for the same reason as
// testHookOnProcessExited above.
var testHookIdleWake atomic.Pointer[func()]

// idleWatchdog's timer is only ever a wake-up nudge for Run's select:
// whether idle has genuinely tripped is always decided afterward, as a
// pure function of two independently-recorded timestamps -- lastLine
// (the most recent stdout activity, or process start if none yet) and
// whatever moment the caller is judging against (now, for the
// still-running path, or the process's own recorded exit time, for the
// exit path) -- so the verdict can never depend on how promptly any
// goroutine reacts to the timer firing, nor on time.Timer.Stop's own
// documented race with an AfterFunc callback already in flight (Stop
// can return false after the callback has started but before it has
// finished, which a version of this code once mistook for proof the
// deadline had elapsed before some other event it was compared against).
type idleWatchdog struct {
	d time.Duration

	mu       sync.Mutex
	lastLine time.Time

	timer *time.Timer
	ch    chan struct{}
}

// newIdleWatchdog starts counting from start (callers pass the moment
// the process started, so a step with no stdout line at all still
// trips after d).
func newIdleWatchdog(d time.Duration, start time.Time) *idleWatchdog {
	w := &idleWatchdog{d: d, lastLine: start, ch: make(chan struct{}, 1)}
	w.timer = time.AfterFunc(d, w.wake)
	return w
}

// wake is the timer's only callback: a non-blocking, buffered nudge
// that carries no verdict of its own -- a receive on woke() means only
// "it may be time to check idle again," never "idle has tripped."
func (w *idleWatchdog) wake() {
	if hook := testHookIdleWake.Load(); hook != nil {
		(*hook)()
	}
	select {
	case w.ch <- struct{}{}:
	default:
	}
}

// woke returns the channel Run's select waits on to be nudged into
// re-checking idle.
func (w *idleWatchdog) woke() <-chan struct{} { return w.ch }

// onLine records now as the most recent stdout activity and pushes the
// wake-up timer out to fire d after it.
func (w *idleWatchdog) onLine(now time.Time) {
	w.mu.Lock()
	w.lastLine = now
	w.mu.Unlock()
	w.timer.Reset(w.d)
}

// lastLineAt returns the most recently recorded stdout-activity
// timestamp (or process start, if none yet).
func (w *idleWatchdog) lastLineAt() time.Time {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.lastLine
}

// idleTripped is the single pure function behind every idle verdict in
// this package, on both the still-running and the exit path: whether at
// least d has passed between lastLine and now. It takes no lock, starts
// no timer and touches no shared state, so it can be exercised directly
// with arbitrary timestamps, with no risk of racing any idleWatchdog
// instance's own timer goroutine.
func idleTripped(lastLine, now time.Time, d time.Duration) bool {
	return now.Sub(lastLine) >= d
}

// trippedAt reports whether idle has genuinely elapsed as of now, via
// idleTripped. This is the single source of truth for whether idle
// tripped; nothing about wake() having run, or stop() having been
// called, factors into it.
func (w *idleWatchdog) trippedAt(now time.Time) bool {
	return idleTripped(w.lastLineAt(), now, w.d)
}

// rearm re-schedules the wake-up timer for whatever time remains until
// idle would next genuinely trip, given the most recently recorded
// activity as of now. Used when a wake turns out to be spurious: a line
// arrived, pushing the real deadline out, after the timer's prior
// schedule had already been set but before Run's goroutine got around
// to noticing the nudge.
func (w *idleWatchdog) rearm(now time.Time) {
	remaining := w.d - now.Sub(w.lastLineAt())
	if remaining <= 0 {
		remaining = time.Nanosecond
	}
	w.timer.Reset(remaining)
}

func (w *idleWatchdog) stop() { w.timer.Stop() }

// drained returns a channel that closes once both stdoutDone and
// stderrDone have closed.
func drained(stdoutDone, stderrDone <-chan struct{}) <-chan struct{} {
	c := make(chan struct{})
	go func() {
		defer close(c)
		<-stdoutDone
		<-stderrDone
	}()
	return c
}

// waitDrainWithGrace waits for the drainers to finish, but only for a
// short bounded grace, before forcing the issue the same way
// forceStopAndClose does. Used on the cancel/timeout paths, where the
// process group has already been signaled to stop: this is a second
// safety net for the same lingering-grandchild scenario, in case that
// signal did not reach every holder of a pipe end.
func (e *Executor) waitDrainWithGrace(handle *procs.Handle, stdoutR, stderrR *os.File, stdoutDone, stderrDone <-chan struct{}) {
	select {
	case <-drained(stdoutDone, stderrDone):
	case <-time.After(e.drainGrace):
		e.forceStopAndClose(handle, stdoutR, stderrR, stdoutDone, stderrDone)
	}
}

// forceStopAndClose stops whatever remains of the process group and
// force-closes the read ends of both pipes, then waits for the
// drainers to see that and finish. Closing a pipe's read end while a
// goroutine is blocked reading it makes that read return an error
// immediately, which is what guarantees the drainers end here even if
// a lingering grandchild never gives up its copy of the write end.
func (e *Executor) forceStopAndClose(handle *procs.Handle, stdoutR, stderrR *os.File, stdoutDone, stderrDone <-chan struct{}) {
	_ = handle.Stop(context.Background(), procs.StopOptions{Grace: e.grace})
	_ = stdoutR.Close()
	_ = stderrR.Close()
	<-drained(stdoutDone, stderrDone)
}

// finish builds the StepResult for a process that exited on its own
// (not via cancellation or timeout): from the transcript sink's last seen
// "result" event if there was one, or from the process's exit code plus
// a persisted stderr tail if there wasn't (AC5).
func (e *Executor) finish(ctx context.Context, input core.StepInput, sink *transcriptSink, tail *stderrTail, state *os.ProcessState, cliVersion string) (core.StepResult, error) {
	exitCode := 0
	if state != nil {
		exitCode = state.ExitCode()
	}
	return e.finishWithExitCode(ctx, input, sink, tail, exitCode, cliVersion)
}

func (e *Executor) finishWithExitCode(ctx context.Context, input core.StepInput, sink *transcriptSink, tail *stderrTail, exitCode int, cliVersion string) (core.StepResult, error) {
	if err := sink.err(); err != nil {
		return core.StepResult{}, err
	}
	if err := e.blobs.Put(ctx, stderrTailKey(input), strings.NewReader(tail.text())); err != nil {
		return core.StepResult{}, fmt.Errorf("host: writing stderr-tail blob: %w", err)
	}

	ev, ok := sink.lastResult()
	if !ok {
		return core.StepResult{Status: core.StepFailed, ExitCode: exitCode, CLIVersion: cliVersion}, nil
	}

	status := core.StepSucceeded
	if ev.Failed {
		status = core.StepFailed
	}
	return core.StepResult{
		Status:       status,
		InputTokens:  ev.InputTokens,
		CachedTokens: ev.CachedTokens,
		OutputTokens: ev.OutputTokens,
		CostUSD:      ev.CostUSD,
		FinalText:    ev.FinalText,
		SessionID:    ev.SessionID,
		CLIVersion:   cliVersion,
		ExitCode:     exitCode,
	}, nil
}

// captureVersion runs claude --version on a context derived from ctx,
// capped at versionCheckTimeout so it is cancelled together with the step
// and never outlives Run. If it fails, CLIVersion is reported as
// "unknown" and the step continues.
func (e *Executor) captureVersion(ctx context.Context, claudePath string) string {
	vctx, cancel := context.WithTimeout(ctx, versionCheckTimeout)
	defer cancel()
	cmd := exec.CommandContext(vctx, claudePath, e.cli.versionArgs()...) //nolint:gosec // claudePath is resolved via PATH lookup or an explicit WithClaudePath option, never external input
	cmd.Env = filterEnv(e.env)
	out, err := cmd.Output()
	if err != nil {
		return "unknown"
	}
	return strings.TrimSpace(string(out))
}

// transcriptKey, metadataKey and stderrTailKey are the per-attempt blob
// keys this package writes to. <run>/<step>/<attempt> are input's
// RunID/StepID/AttemptID verbatim: callers are internal, not untrusted
// input (core.Executor's own doc comment already says callers are
// trusted).
func transcriptKey(input core.StepInput) string {
	return fmt.Sprintf("runs/%s/steps/%s/attempts/%s/transcript.jsonl", input.RunID, input.StepID, input.AttemptID)
}

func metadataKey(input core.StepInput) string {
	return fmt.Sprintf("runs/%s/steps/%s/attempts/%s/metadata.json", input.RunID, input.StepID, input.AttemptID)
}

func stderrTailKey(input core.StepInput) string {
	return fmt.Sprintf("runs/%s/steps/%s/attempts/%s/stderr-tail.txt", input.RunID, input.StepID, input.AttemptID)
}

// buildCmd constructs the claude -p command for input, without starting
// it. It is a plain exec.Command, not exec.CommandContext: ctx
// cancellation is handled explicitly by Run through procs' group-aware,
// graceful (*procs.Handle).Stop, not by exec.CommandContext's own
// immediate, group-unaware Process.Kill(). When e.settingsRoot is set
// (WithSettingsRoot), it first writes a per-run Claude Code settings
// file and appends "--settings <path>" as the argv's last two entries.
func (e *Executor) buildCmd(claudePath string, input core.StepInput) (*exec.Cmd, error) {
	argv := e.cli.buildArgv(input)
	if e.settingsRoot != "" && e.cli.binaryName() == "claude" {
		runDir, err := validateRunID(e.settingsRoot, input.RunID)
		if err != nil {
			return nil, err
		}
		settingsPath := filepath.Join(runDir, "settings.json")
		if err := writeSettingsFile(settingsPath, input.WorkDir); err != nil {
			return nil, fmt.Errorf("host: writing settings file: %w", err)
		}
		argv = append(argv, "--settings", settingsPath)
	}
	if e.commandWrapper != nil {
		claudePath, argv = e.commandWrapper(claudePath, argv)
	}
	cmd := exec.Command(claudePath, argv...) //nolint:gosec // path is resolved or provided by the trusted wrapper option
	cmd.Dir = input.WorkDir
	cmd.Stdin = strings.NewReader(input.Prompt)
	cmd.Env = filterEnv(e.env)
	return cmd, nil
}

// deriveFencedLaunch builds this call's own fencedLaunch under
// e.fencedHome: dir and permit are never reused across calls, since they
// are derived fresh from input's own AttemptID/StepID (ownership.LaunchDir,
// matching what the engine's own managed-attempt admission reads back)
// and from generation, which this call only ever reads into the
// returned permit, never mints or rebinds itself -- Run's own fenced
// path passes its own freshly-minted ownership.BindGeneration value;
// RunAdmitted passes the engine-verified value its own Admission
// argument already carried, read-only. dir must exist before
// procs.LaunchFenced's own ownership.Reserve call.
func (e *Executor) deriveFencedLaunch(input core.StepInput, claudePath string, generation uint64) (*fencedLaunch, error) {
	if input.AttemptID == "" || input.StepID == "" {
		return nil, fmt.Errorf("%w: fenced launch requires an attempt and step id", ErrFencedStartup)
	}
	if generation == 0 {
		return nil, fmt.Errorf("%w: fenced launch requires a non-zero generation", ErrFencedStartup)
	}
	dir, err := ownership.LaunchDir(e.fencedHome, input.AttemptID, input.StepID)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrFencedStartup, err)
	}
	// ownership.EnsureDir durably syncs every new directory entry this
	// creates, including dir's own parent hierarchy, and guards every
	// level against a symlink before Reserve ever authorizes anything
	// here -- a plain os.MkdirAll does neither.
	if err := ownership.EnsureDir(e.fencedHome, dir); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrFencedStartup, err)
	}
	nonce, err := randomNonce()
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrFencedStartup, err)
	}
	probePath, probeArgs := claudePath, e.cli.versionArgs()
	if e.commandWrapper != nil {
		probePath, probeArgs = e.commandWrapper(probePath, probeArgs)
	}
	env := filterEnv(e.env)
	probe := func() *exec.Cmd {
		p := exec.Command(probePath, probeArgs...) //nolint:gosec // same resolved trusted CLI binary Run itself launches
		p.Env = env
		return p
	}
	return &fencedLaunch{
		dir: dir,
		// Record.Attempt is a self-consistency check against the launch
		// directory's own basename (ownership.Lock.begin/Read both compare
		// it to filepath.Base(dir)), not the engine's attempt ID: dir is
		// this *launch's* own per-step directory, so its basename is the
		// launch id ownership.LaunchDir derived, which already encodes
		// AttemptID and StepID together.
		permit: ownership.Record{Attempt: filepath.Base(dir), Generation: generation, Nonce: nonce},
		probe:  probe,
	}, nil
}

// randomNonce returns an unpredictable, per-launch token for
// ownership.Record.Nonce: it only has to distinguish this launch from any
// other the helper or ownership lock might otherwise confuse, never to be
// durable or reproducible.
func randomNonce() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("host: reading random nonce: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}

// resolveClaudePath returns the path to the claude binary: e.claudePath
// verbatim if WithClaudePath was given (skipping LookPath entirely, so
// tests never touch the real PATH), else a lookup of "claude" against
// e.env's own PATH value.
func (e *Executor) resolveClaudePath() (string, error) {
	name := e.cli.binaryName()
	if name == "codex" {
		if e.codexPath != "" {
			return e.codexPath, nil
		}
	} else if e.claudePath != "" {
		return e.claudePath, nil
	}
	path, err := lookPathInEnv(e.env, name)
	if err != nil {
		if name == "codex" {
			return "", fmt.Errorf("%w: run `onrise doctor`", ErrCodexNotFound)
		}
		return "", fmt.Errorf("%w: run `onrise doctor`", ErrClaudeNotFound)
	}
	return path, nil
}

// lookPathInEnv looks up file against the PATH value found in env,
// rather than the current process's real PATH, so a test can control
// resolution deterministically via WithEnv.
func lookPathInEnv(env []string, file string) (string, error) {
	pathVal := envValue(env, "PATH")
	for _, dir := range filepath.SplitList(pathVal) {
		if dir == "" {
			dir = "."
		}
		candidate := filepath.Join(dir, file)
		info, err := os.Stat(candidate)
		if err != nil || info.IsDir() {
			continue
		}
		if info.Mode()&0o111 != 0 {
			return candidate, nil
		}
	}
	return "", &exec.Error{Name: file, Err: exec.ErrNotFound}
}

// envValue returns the value of key in env ("KEY=VALUE" pairs), or "" if
// not present.
func envValue(env []string, key string) string {
	for _, kv := range env {
		if k, v, ok := strings.Cut(kv, "="); ok && k == key {
			return v
		}
	}
	return ""
}

// filterEnv returns env with GITHUB_TOKEN and GH_TOKEN removed
// (case-sensitive, matching how os.Environ() reports keys); every other
// entry passes through unchanged, so the CLI can still find its own
// login.
func filterEnv(env []string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		key, _, ok := strings.Cut(kv, "=")
		if ok && (key == "GITHUB_TOKEN" || key == "GH_TOKEN") {
			continue
		}
		out = append(out, kv)
	}
	return out
}
