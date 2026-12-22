//go:build linux || darwin

package procs

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"reflect"
	"sync"
	"syscall"
	"time"

	"github.com/onrise-factory/runtime/internal/ownership"
)

const launchParentArg = "--onrise-procs-launch-parent-v1"
const probeLimit = 5 * time.Second
const launchLimit = 10 * time.Second
const waitLimit = 5 * time.Second

var ErrUnsafeCommand = errors.New("procs: unsafe launch command")
var ErrProbeUnverified = errors.New("procs: probe was not observed and waited successfully")
var ErrLaunchUncertain = errors.New("procs: launch outcome uncertain; retain handle and resolve startup before using identity")
var ErrLaunchCommittedPending = fmt.Errorf("%w: agent start authorized; resolve startup on retained handle", ErrLaunchUncertain)

// LaunchHandle owns the caller's pipe ends. The dedicated launch parent is
// the sole waiter for the probe and agent. Close releases only local files;
// it never signals a process. PID remains available when identity capture
// failed, but is not authorization to signal that PID or its group.
type LaunchHandle struct {
	Stdin, Stdout, Stderr *os.File
	mu                    sync.RWMutex
	identity              Identity
	pid                   int
	startupReady          chan struct{}
	startupReply          launchReply
	exitReady             chan struct{}
	exitReply             launchReply
	exitOK                bool
	closeOnce             sync.Once
	stop                  *os.File
	stopOnce              sync.Once
}

func (h *LaunchHandle) Identity() Identity { h.mu.RLock(); defer h.mu.RUnlock(); return h.identity }
func (h *LaunchHandle) PID() int           { h.mu.RLock(); defer h.mu.RUnlock(); return h.pid }

// ResolveStartup obtains the eventual authoritative startup result after a
// bounded Launch return. Only a ready reply supplies a signalable identity.
func (h *LaunchHandle) ResolveStartup(ctx context.Context) (Identity, error) {
	waitCtx, cancel := context.WithTimeout(ctx, waitLimit)
	defer cancel()
	select {
	case <-waitCtx.Done():
		return Identity{}, waitCtx.Err()
	case <-h.startupReady:
	}
	h.mu.RLock()
	reply := h.startupReply
	h.mu.RUnlock()
	switch reply.Kind {
	case "ready":
		return reply.Identity, nil
	case "probe-error":
		return Identity{}, fmt.Errorf("%w: %s", ErrProbeUnverified, reply.Error)
	case "canceled":
		return Identity{}, context.Canceled
	default:
		return Identity{}, fmt.Errorf("%w: %s", ErrLaunchUncertain, reply.Error)
	}
}

func (h *LaunchHandle) recordStartup(reply launchReply) {
	h.mu.Lock()
	h.startupReply = reply
	if reply.Kind == "ready" || reply.Kind == "agent-error" {
		h.pid = reply.PID
	}
	if reply.Kind == "ready" {
		h.identity = reply.Identity
	}
	h.mu.Unlock()
	close(h.startupReady)
}

// Close releases only local files; it never itself signals a process,
// and never asks the launch parent to stop the agent either -- that
// remains Run's own, separate decision. A caller that wants the agent
// ended must call Run; Close alone leaves a still-running agent
// running, exactly as it always has.
func (h *LaunchHandle) Close() {
	h.closeOnce.Do(func() { closeLaunchFiles(h.Stdin, h.Stdout, h.Stderr) })
}

// Wait bounds the caller's wait while the dedicated parent remains the sole
// waiter. A timeout leaves the handle usable for another Wait call. Error
// and CleanupError are independent facts and both surface when both occur:
// the returned error matches errors.Is against ErrLaunchUncertain,
// ErrCleanupUncertain, or both, never losing one for the other.
func (h *LaunchHandle) Wait(ctx context.Context) (int, error) {
	waitCtx, cancel := context.WithTimeout(ctx, waitLimit)
	defer cancel()
	select {
	case <-waitCtx.Done():
		return -1, waitCtx.Err()
	case <-h.exitReady:
	}
	if !h.exitOK {
		return -1, ErrLaunchUncertain
	}
	code := h.exitReply.ExitCode
	var errs []error
	if h.exitReply.Error != "" {
		errs = append(errs, fmt.Errorf("%w: %s", ErrLaunchUncertain, h.exitReply.Error))
		code = -1
	}
	if h.exitReply.CleanupError != "" {
		errs = append(errs, fmt.Errorf("%w: %s", ErrCleanupUncertain, h.exitReply.CleanupError))
	}
	if len(errs) > 0 {
		return code, errors.Join(errs...)
	}
	return code, nil
}

type launchSpec struct {
	Path      string
	Args, Env []string
	Dir       string
}
type launchRequest struct {
	Probe, Agent           launchSpec
	Timeout                time.Duration
	IdentityReadFault      bool
	ReadyGatePath          string
	GroupGatePath          string
	GroupLookupFault       syscall.Errno
	FencedDir              string
	FencedPermit           ownership.Record
	SubreaperFault         bool
	DrainProofGrace        time.Duration
	OwnershipRunningFault  bool
	DrainProofFullCoverage bool
}

// Test injection is copied into the private launch request before re-exec.
var launchIdentityReadFault bool
var launchProbeTimeout = probeLimit
var launchReadyGatePath string
var launchGroupGatePath string
var launchGroupLookupFault syscall.Errno
var launchSubreaperFault bool
var launchOwnershipRunningFault bool
var beforeLaunchAuthorization func()

// The authorization decision is serialized by mu. The successful context
// check in grant is the commit point; committed records that decision before
// the grant byte is written. Cancellation that wins before the check writes
// a refusal byte. Later cancellation cannot revoke the grant and is pending.
type launchAuthorization struct {
	mu                 sync.Mutex
	control            *os.File
	committed, refused bool
}

func (a *launchAuthorization) cancel() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.committed {
		return true
	}
	if !a.refused {
		a.refused = true
		_, _ = a.control.Write([]byte{0})
		_ = a.control.Close()
	}
	return false
}

func (a *launchAuthorization) grant(ctx context.Context) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.refused || ctx.Err() != nil {
		return context.Canceled
	}
	a.committed = true
	_, err := a.control.Write([]byte{1})
	_ = a.control.Close()
	return err
}

type launchReply struct {
	Kind         string
	PID          int
	Identity     Identity
	ExitCode     int
	Error        string
	CleanupError string
	// Outcome is the authoritative, source-confirmed reason the agent's
	// lifecycle ended: "exited" (a confirmed natural exit observation),
	// "observation-failed" (ObserveChildExit itself errored), or
	// "stopped" (the stop pipe's own EOF won the race, regardless of
	// which caller, if any, caused it). Set only on a "exit" reply.
	Outcome string
	ExitAt  time.Time
}

// Launch starts a separate, dedicated wait parent. It resets SIGCHLD before
// starting a trusted direct probe and never changes that disposition again.
// An uncertain result after parent spawn returns a nonnil handle; callers
// must retain it and must not signal the unverified PID.
func Launch(ctx context.Context, probe, agent *exec.Cmd) (*LaunchHandle, error) {
	return launch(ctx, probe, agent, "", ownership.Record{})
}

// LaunchFenced opts this isolated helper into attempt-scoped ownership. The
// normal Launch path is unchanged. The caller supplies a fresh generation and
// nonce; this call binds them to the helper and reserves before authorization.
func LaunchFenced(ctx context.Context, probe, agent *exec.Cmd, dir string, permit ownership.Record) (*LaunchHandle, error) {
	if dir == "" {
		return nil, ownership.ErrTransition
	}
	return launch(ctx, probe, agent, dir, permit)
}

func launch(ctx context.Context, probe, agent *exec.Cmd, fencedDir string, permit ownership.Record) (*LaunchHandle, error) {
	launchCtx, cancelLaunch := context.WithTimeout(ctx, launchLimit)
	defer cancelLaunch()
	ps, err := prepareLaunchCommand(probe)
	if err != nil {
		return nil, err
	}
	as, err := prepareLaunchCommand(agent)
	if err != nil {
		return nil, err
	}
	if err := launchCtx.Err(); err != nil {
		return nil, err
	}
	configR, configW, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	statusR, statusW, err := os.Pipe()
	if err != nil {
		closeLaunchFiles(configR, configW)
		return nil, err
	}
	stdinR, stdinW, err := os.Pipe()
	if err != nil {
		closeLaunchFiles(configR, configW, statusR, statusW)
		return nil, err
	}
	stdoutR, stdoutW, err := os.Pipe()
	if err != nil {
		closeLaunchFiles(configR, configW, statusR, statusW, stdinR, stdinW)
		return nil, err
	}
	stderrR, stderrW, err := os.Pipe()
	if err != nil {
		closeLaunchFiles(configR, configW, statusR, statusW, stdinR, stdinW, stdoutR, stdoutW)
		return nil, err
	}
	controlR, controlW, err := os.Pipe()
	if err != nil {
		closeLaunchFiles(configR, configW, statusR, statusW, stdinR, stdinW, stdoutR, stdoutW, stderrR, stderrW)
		return nil, err
	}
	stopR, stopW, err := os.Pipe()
	if err != nil {
		closeLaunchFiles(configR, configW, statusR, statusW, stdinR, stdinW, stdoutR, stdoutW, stderrR, stderrW, controlR, controlW)
		return nil, err
	}
	exe, err := os.Executable()
	if err != nil {
		closeLaunchFiles(configR, configW, statusR, statusW, stdinR, stdinW, stdoutR, stdoutW, stderrR, stderrW, controlR, controlW, stopR, stopW)
		return nil, err
	}
	parent := exec.Command(exe, launchParentArg) //nolint:gosec // re-executes our own binary with a fixed argument
	parent.ExtraFiles = []*os.File{configR, statusW, stdinR, stdoutW, stderrW, controlR, stopR}
	if err := parent.Start(); err != nil {
		closeLaunchFiles(configR, configW, statusR, statusW, stdinR, stdinW, stdoutR, stdoutW, stderrR, stderrW, controlR, controlW, stopR, stopW)
		return nil, err
	}
	if fencedDir != "" {
		permit.HelperPID = parent.Process.Pid
		permit.HelperStart, err = readStartTime(parent.Process.Pid)
		if err != nil {
			closeLaunchFiles(configR, configW, statusR, statusW, stdinR, stdinW, stdoutR, stdoutW, stderrR, stderrW, controlR, controlW, stopR, stopW)
			_ = parent.Wait()
			return nil, fmt.Errorf("ownership: helper identity: %w", err)
		}
		permit.DrainSecret, err = randomDrainSecret()
		if err != nil {
			closeLaunchFiles(configR, configW, statusR, statusW, stdinR, stdinW, stdoutR, stdoutW, stderrR, stderrW, controlR, controlW, stopR, stopW)
			_ = parent.Wait()
			return nil, fmt.Errorf("ownership: drain secret: %w", err)
		}
	}
	closeLaunchFiles(configR, statusW, stdinR, stdoutW, stderrW, controlR, stopR)
	first := make(chan launchReply, 1)
	h := &LaunchHandle{Stdin: stdinW, Stdout: stdoutR, Stderr: stderrR, stop: stopW, startupReady: make(chan struct{}), exitReady: make(chan struct{})}
	go func() { _ = parent.Wait() }()
	go func() {
		// By the time this goroutine's single decode loop ends, on any
		// path, releasing stop is always safe: either the agent was
		// never started (decode failed before or at "prepared"), or the
		// launch parent already finished using it (it sent its own
		// final reply, or died, in which case nothing is left reading
		// the other end anyway). This is the only release a Wait-only
		// caller -- Run and Close never called -- or any early-failure
		// Launch return, ever gets.
		defer h.requestStop()
		defer close(first)
		defer close(h.exitReady)
		defer closeLaunchFiles(statusR)
		dec := json.NewDecoder(statusR)
		var reply launchReply
		if err := dec.Decode(&reply); err != nil {
			h.recordStartup(launchReply{Kind: "uncertain", Error: "launch parent closed before startup reply: " + err.Error()})
			return
		}
		first <- reply
		if reply.Kind != "prepared" {
			h.recordStartup(reply)
			return
		}
		if err := dec.Decode(&reply); err != nil {
			h.recordStartup(launchReply{Kind: "uncertain", Error: "launch parent closed after preparation: " + err.Error()})
			return
		}
		h.recordStartup(reply)
		if dec.Decode(&reply) == nil {
			h.exitReply, h.exitOK = reply, true
		}
	}()
	req := launchRequest{Probe: ps, Agent: as, Timeout: launchProbeTimeout, IdentityReadFault: launchIdentityReadFault, ReadyGatePath: launchReadyGatePath, GroupGatePath: launchGroupGatePath, GroupLookupFault: launchGroupLookupFault, FencedDir: fencedDir, FencedPermit: permit, SubreaperFault: launchSubreaperFault, DrainProofGrace: drainProofGrace, OwnershipRunningFault: launchOwnershipRunningFault, DrainProofFullCoverage: drainProofFullCoverage}
	go func() {
		_ = json.NewEncoder(configW).Encode(req)
		_ = configW.Close()
	}()
	authorization := &launchAuthorization{control: controlW}
	stopCancellation := context.AfterFunc(launchCtx, func() { authorization.cancel() })
	defer stopCancellation()
	select {
	case <-launchCtx.Done():
		authorization.cancel()
		return h, fmt.Errorf("%w: %w", ErrLaunchUncertain, launchCtx.Err())
	case reply, ok := <-first:
		if !ok {
			authorization.cancel()
			return h, ErrLaunchUncertain
		}
		if reply.Kind != "prepared" {
			authorization.cancel()
			_, err := h.ResolveStartup(context.Background())
			return h, err
		}
	}
	if fencedDir != "" {
		if err := ownership.Reserve(launchCtx, fencedDir, permit); err != nil {
			authorization.cancel()
			return h, fmt.Errorf("ownership: reserve: %w", err)
		}
	}
	if beforeLaunchAuthorization != nil {
		beforeLaunchAuthorization()
	}
	if err := authorization.grant(launchCtx); err != nil {
		authorization.cancel()
		return h, fmt.Errorf("%w: authorization: %v", ErrLaunchUncertain, err)
	}
	if err := launchCtx.Err(); err != nil {
		return h, fmt.Errorf("%w: %w", ErrLaunchCommittedPending, err)
	}
	select {
	case <-launchCtx.Done():
		return h, fmt.Errorf("%w: %w", ErrLaunchCommittedPending, launchCtx.Err())
	case <-h.startupReady:
		_, err := h.ResolveStartup(context.Background())
		return h, err
	}
}

// randomDrainSecret generates ownership.Record.DrainSecret: unpredictable,
// known only in this parent's memory and whatever it threads to the launch
// parent over its own config pipe -- never derivable from any identity
// field RecoverAuthorized returns, so only a genuine DrainProofReply from
// that exact live helper can ever echo it back.
func randomDrainSecret() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("procs: reading random drain secret: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}

func prepareLaunchCommand(cmd *exec.Cmd) (launchSpec, error) {
	if cmd == nil || cmd.Path == "" || len(cmd.Args) == 0 || cmd.Process != nil || cmd.ProcessState != nil || cmd.Err != nil || cmd.Stdin != nil || cmd.Stdout != nil || cmd.Stderr != nil || len(cmd.ExtraFiles) != 0 || cmd.Cancel != nil || cmd.WaitDelay != 0 || (cmd.SysProcAttr != nil && !reflect.DeepEqual(*cmd.SysProcAttr, syscall.SysProcAttr{})) {
		return launchSpec{}, ErrUnsafeCommand
	}
	return launchSpec{Path: cmd.Path, Args: append([]string(nil), cmd.Args...), Env: append([]string(nil), cmd.Environ()...), Dir: cmd.Dir}, nil
}

func closeLaunchFiles(files ...*os.File) {
	for _, f := range files {
		if f != nil {
			_ = f.Close()
		}
	}
}

// init runs before a binary's main or TestMain, giving the wait parent a
// private execution path without requiring runtime activation or main wiring.
func init() {
	if len(os.Args) != 2 || os.Args[1] != launchParentArg {
		return
	}
	os.Exit(runLaunchParent())
}

func runLaunchParent() int {
	signal.Reset(syscall.SIGCHLD)
	config := os.NewFile(3, "launch-config")
	status := os.NewFile(4, "launch-status")
	stdin := os.NewFile(5, "agent-stdin")
	stdout := os.NewFile(6, "agent-stdout")
	stderr := os.NewFile(7, "agent-stderr")
	control := os.NewFile(8, "launch-control")
	stop := os.NewFile(9, "launch-stop")
	defer closeLaunchFiles(config, status, stdin, stdout, stderr, control, stop)
	enc := json.NewEncoder(status)
	var req launchRequest
	if err := json.NewDecoder(io.LimitReader(config, 1<<20)).Decode(&req); err != nil {
		_ = enc.Encode(launchReply{Kind: "probe-error", Error: err.Error()})
		return 1
	}
	// Established before starting any child: a descendant that later
	// calls setsid(2) and loses its immediate parent must reparent here,
	// never all the way to PID 1, or reapAdoptedDescendants could never
	// find it. A real failure (or the injected test fault) must abort
	// the launch outright rather than proceed without this guarantee and
	// implicitly claim a safety this process can no longer prove.
	if err := becomeChildSubreaper(); err != nil {
		_ = enc.Encode(launchReply{Kind: "probe-error", Error: "subreaper: " + err.Error()})
		return 1
	}
	if req.SubreaperFault {
		_ = enc.Encode(launchReply{Kind: "probe-error", Error: "subreaper: injected failure"})
		return 1
	}
	drainSrv, stopDrainProof := startDrainProofServer(req.FencedDir, req.FencedPermit, req.DrainProofFullCoverage)
	defer stopDrainProof()
	probe := commandFromSpec(req.Probe)
	if err := probe.Start(); err != nil {
		_ = enc.Encode(launchReply{Kind: "probe-error", Error: err.Error()})
		return 1
	}
	probeID, err := readStartTime(probe.Process.Pid)
	if err != nil {
		_ = enc.Encode(launchReply{Kind: "probe-error", PID: probe.Process.Pid, Error: err.Error()})
		_ = probe.Wait()
		return 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), req.Timeout)
	defer cancel()
	exited, obsErr := ObserveChildExit(ctx, probe.Process.Pid, probeID)
	if obsErr != nil || !exited {
		_ = enc.Encode(launchReply{Kind: "probe-error", PID: probe.Process.Pid, Error: fmt.Sprintf("observation: exited=%v error=%v", exited, obsErr)})
		_ = probe.Wait()
		return 1
	}
	if err := probe.Wait(); err != nil || probe.ProcessState == nil || !probe.ProcessState.Success() {
		_ = enc.Encode(launchReply{Kind: "probe-error", PID: probe.Process.Pid, Error: fmt.Sprintf("wait: %v", err)})
		return 1
	}
	if err := ctx.Err(); err != nil {
		_ = enc.Encode(launchReply{Kind: "probe-error", Error: "launch canceled: " + err.Error()})
		return 1
	}
	if err := enc.Encode(launchReply{Kind: "prepared"}); err != nil {
		return 1
	}
	var decision [1]byte
	n, err := control.Read(decision[:])
	if err != nil || n != 1 || decision[0] != 1 {
		_ = enc.Encode(launchReply{Kind: "canceled", Error: "agent start was not authorized"})
		return 1
	}
	agent := commandFromSpec(req.Agent)
	agent.Stdin, agent.Stdout, agent.Stderr = stdin, stdout, stderr
	agent.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var startErr error
	if req.FencedDir != "" {
		startErr = ownership.Launch(context.Background(), req.FencedDir, req.FencedPermit, func() (int, error) {
			if err := agent.Start(); err != nil {
				return 0, err
			}
			if req.OwnershipRunningFault {
				// Test-only: simulate ownership.Launch's post-spawn
				// Running-phase write failing despite a genuine spawn.
				_ = os.Remove(filepath.Join(req.FencedDir, "ownership.json"))
			}
			return agent.Process.Pid, nil
		})
	} else {
		startErr = agent.Start()
	}
	if startErr != nil && agent.Process == nil {
		_ = enc.Encode(launchReply{Kind: "agent-error", Error: startErr.Error()})
		return 1
	}
	closeLaunchFiles(stdin, stdout, stderr)
	pid := agent.Process.Pid
	start, err := readStartTime(pid)
	if req.IdentityReadFault {
		err = errors.New("injected identity read failure")
	}
	if err != nil {
		_ = enc.Encode(launchReply{Kind: "agent-error", PID: pid, Error: "agent identity unreadable: " + err.Error()})
		_ = agent.Wait()
		_ = enc.Encode(launchReply{Kind: "exit", PID: pid, ExitCode: agent.ProcessState.ExitCode()})
		return 1
	}
	if req.GroupGatePath != "" {
		deadline := time.Now().Add(5 * time.Second)
		for {
			if _, err := os.Stat(req.GroupGatePath); err == nil {
				break
			} //nolint:gosec // test-only gate path
			if time.Now().After(deadline) {
				_ = agent.Wait()
				return 1
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	group, err := processGroupID(pid)
	if req.GroupLookupFault != 0 {
		group, err = 0, req.GroupLookupFault
	}
	if errors.Is(err, syscall.ESRCH) {
		// Darwin may reject Getpgid for an exited, still-waitable child.
		// Only a matching zombie's process-table group settles that race.
		group, err = exitedChildGroup(pid, start)
	}
	if err != nil || group != pid {
		_ = enc.Encode(launchReply{Kind: "agent-error", PID: pid, Error: fmt.Sprintf("agent group unverified: group=%d error=%v", group, err)})
		_ = agent.Wait()
		_ = enc.Encode(launchReply{Kind: "exit", PID: pid, ExitCode: agent.ProcessState.ExitCode()})
		return 1
	}
	if req.ReadyGatePath != "" {
		deadline := time.Now().Add(5 * time.Second)
		for {
			//nolint:gosec // test-only gate path supplied within this package
			if _, err := os.Stat(req.ReadyGatePath); err == nil {
				break
			}
			if time.Now().After(deadline) {
				_ = enc.Encode(launchReply{Kind: "agent-error", PID: pid, Error: "ready gate timed out"})
				_ = agent.Wait()
				_ = enc.Encode(launchReply{Kind: "exit", PID: pid, ExitCode: agent.ProcessState.ExitCode()})
				return 1
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	drainSrv.setAgent(Identity{PID: pid, StartTime: start, GroupID: group}, startErr != nil)
	if startErr != nil {
		_ = enc.Encode(launchReply{Kind: "agent-error", PID: pid, Error: "ownership registration: " + startErr.Error()})
	} else {
		_ = enc.Encode(launchReply{Kind: "ready", PID: pid, Identity: Identity{PID: pid, StartTime: start, GroupID: group}})
	}
	runAgentLifecycle(enc, agent, Identity{PID: pid, StartTime: start, GroupID: group}, stop, drainSrv)
	if drainSrv != nil {
		time.Sleep(req.DrainProofGrace)
	}
	return 0
}

func commandFromSpec(s launchSpec) *exec.Cmd {
	return &exec.Cmd{Path: s.Path, Args: s.Args, Env: s.Env, Dir: s.Dir}
}
func waitErrorExceptExit(err error) string {
	var exit *exec.ExitError
	if err == nil || errors.As(err, &exit) {
		return ""
	}
	return err.Error()
}
