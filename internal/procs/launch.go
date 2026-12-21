//go:build linux || darwin

package procs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"reflect"
	"sync"
	"syscall"
	"time"
)

const launchParentArg = "--onrise-procs-launch-parent-v1"
const probeLimit = 5 * time.Second
const launchLimit = 10 * time.Second
const waitLimit = 5 * time.Second

var ErrUnsafeCommand = errors.New("procs: unsafe launch command")
var ErrProbeUnverified = errors.New("procs: probe was not observed and waited successfully")
var ErrLaunchUncertain = errors.New("procs: launch outcome uncertain; retain handle and inspect PID")

// LaunchHandle owns the caller's pipe ends. The dedicated launch parent is
// the sole waiter for the probe and agent. Close releases only local files;
// it never signals a process. PID remains available when identity capture
// failed, but is not authorization to signal that PID or its group.
type LaunchHandle struct {
	Stdin, Stdout, Stderr *os.File
	identity              Identity
	pid                   int
	exitReady             chan struct{}
	exitReply             launchReply
	exitOK                bool
	closeOnce             sync.Once
}

func (h *LaunchHandle) Identity() Identity { return h.identity }
func (h *LaunchHandle) PID() int           { return h.pid }

func (h *LaunchHandle) Close() {
	h.closeOnce.Do(func() { closeLaunchFiles(h.Stdin, h.Stdout, h.Stderr) })
}

// Wait bounds the caller's wait while the dedicated parent remains the sole
// waiter. A timeout leaves the handle usable for another Wait call.
func (h *LaunchHandle) Wait(ctx context.Context) (int, error) {
	waitCtx, cancel := context.WithTimeout(ctx, waitLimit)
	defer cancel()
	select {
	case <-waitCtx.Done():
		return -1, waitCtx.Err()
	case <-h.exitReady:
		if !h.exitOK {
			return -1, ErrLaunchUncertain
		}
		if h.exitReply.Error != "" {
			return -1, fmt.Errorf("%w: %s", ErrLaunchUncertain, h.exitReply.Error)
		}
		return h.exitReply.ExitCode, nil
	}
}

type launchSpec struct {
	Path      string
	Args, Env []string
	Dir       string
}
type launchRequest struct {
	Probe, Agent      launchSpec
	Timeout           time.Duration
	IdentityReadFault bool
}

// Test injection is copied into the private launch request before re-exec.
var launchIdentityReadFault bool
var launchProbeTimeout = probeLimit

type launchReply struct {
	Kind     string
	PID      int
	Identity Identity
	ExitCode int
	Error    string
}

// Launch starts a separate, dedicated wait parent. It resets SIGCHLD before
// starting a trusted direct probe and never changes that disposition again.
// An uncertain result after parent spawn returns a nonnil handle; callers
// must retain it and must not signal the unverified PID.
func Launch(ctx context.Context, probe, agent *exec.Cmd) (*LaunchHandle, error) {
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
	exe, err := os.Executable()
	if err != nil {
		closeLaunchFiles(configR, configW, statusR, statusW, stdinR, stdinW, stdoutR, stdoutW, stderrR, stderrW, controlR, controlW)
		return nil, err
	}
	parent := exec.Command(exe, launchParentArg) //nolint:gosec // re-executes our own binary with a fixed argument
	parent.ExtraFiles = []*os.File{configR, statusW, stdinR, stdoutW, stderrW, controlR}
	if err := parent.Start(); err != nil {
		closeLaunchFiles(configR, configW, statusR, statusW, stdinR, stdinW, stdoutR, stdoutW, stderrR, stderrW, controlR, controlW)
		return nil, err
	}
	closeLaunchFiles(configR, statusW, stdinR, stdoutW, stderrW, controlR)
	first := make(chan launchReply, 1)
	h := &LaunchHandle{Stdin: stdinW, Stdout: stdoutR, Stderr: stderrR, exitReady: make(chan struct{})}
	go func() { _ = parent.Wait() }()
	go func() {
		defer close(first)
		defer close(h.exitReady)
		defer closeLaunchFiles(statusR)
		dec := json.NewDecoder(statusR)
		var reply launchReply
		if dec.Decode(&reply) != nil {
			return
		}
		first <- reply
		if dec.Decode(&reply) == nil {
			h.exitReply, h.exitOK = reply, true
		}
	}()
	req := launchRequest{Probe: ps, Agent: as, Timeout: launchProbeTimeout, IdentityReadFault: launchIdentityReadFault}
	go func() {
		_ = json.NewEncoder(configW).Encode(req)
		_ = configW.Close()
	}()
	launchDone := make(chan struct{})
	defer close(launchDone)
	defer closeLaunchFiles(controlW)
	go func() {
		select {
		case <-launchCtx.Done():
			_ = controlW.Close()
		case <-launchDone:
		}
	}()
	select {
	case <-launchCtx.Done():
		return h, fmt.Errorf("%w: %w", ErrLaunchUncertain, launchCtx.Err())
	case reply, ok := <-first:
		if !ok {
			return h, ErrLaunchUncertain
		}
		h.pid, h.identity = reply.PID, reply.Identity
		if reply.Kind == "probe-error" {
			return h, fmt.Errorf("%w: %s", ErrProbeUnverified, reply.Error)
		}
		if reply.Kind != "ready" {
			return h, fmt.Errorf("%w: %s", ErrLaunchUncertain, reply.Error)
		}
		return h, nil
	}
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
	defer closeLaunchFiles(config, status, stdin, stdout, stderr, control)
	enc := json.NewEncoder(status)
	var req launchRequest
	if err := json.NewDecoder(io.LimitReader(config, 1<<20)).Decode(&req); err != nil {
		_ = enc.Encode(launchReply{Kind: "probe-error", Error: err.Error()})
		return 1
	}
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
	go func() { _, _ = io.Copy(io.Discard, control); cancel() }()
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
	cancel()
	agent := commandFromSpec(req.Agent)
	agent.Stdin, agent.Stdout, agent.Stderr = stdin, stdout, stderr
	agent.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := agent.Start(); err != nil {
		_ = enc.Encode(launchReply{Kind: "agent-error", Error: err.Error()})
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
	group, err := processGroupID(pid)
	if err != nil || group != pid {
		_ = enc.Encode(launchReply{Kind: "agent-error", PID: pid, Error: fmt.Sprintf("agent group unverified: group=%d error=%v", group, err)})
		_ = agent.Wait()
		_ = enc.Encode(launchReply{Kind: "exit", PID: pid, ExitCode: agent.ProcessState.ExitCode()})
		return 1
	}
	_ = enc.Encode(launchReply{Kind: "ready", PID: pid, Identity: Identity{PID: pid, StartTime: start, GroupID: group}})
	err = agent.Wait()
	code := agent.ProcessState.ExitCode()
	_ = enc.Encode(launchReply{Kind: "exit", PID: pid, ExitCode: code, Error: waitErrorExceptExit(err)})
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
