package sbx

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/onrise-factory/runtime/internal/core"
)

var validID = regexp.MustCompile(`^[a-z0-9-]+$`)

// sbxEnv returns the environment for a subprocess started by this package,
// with SSH_AUTH_SOCK dropped so Docker Sandboxes never forwards an SSH agent.
// Every other variable, including SSH_AUTH_SOCK_GATEWAY and SSH_AGENT_PID,
// passes through unfiltered.
func sbxEnv() []string {
	env := os.Environ()
	out := make([]string, 0, len(env))
	for _, kv := range env {
		if strings.HasPrefix(kv, "SSH_AUTH_SOCK=") {
			continue
		}
		out = append(out, kv)
	}
	return out
}

var ErrDependency = errors.New("sbx dependency unavailable")
var ErrNetworkDenied = errors.New("sbx network denied")

type DependencyError struct {
	Cause  error
	Detail string
}

func (e *DependencyError) Error() string {
	return fmt.Sprintf("%s: %s; install Docker Sandboxes and enable virtualization; run sbx login, sbx policy init <preset>, then /login inside the sandbox; run `onrise doctor`", ErrDependency, e.Detail)
}
func (e *DependencyError) Unwrap() error        { return errors.Join(ErrDependency, e.Cause) }
func (e *DependencyError) Is(target error) bool { return target == ErrDependency }
func (e *DependencyError) ExitCode() int        { return 2 }

func classify(stage string, cause error, output string) error {
	if strings.Contains(strings.ToLower(output), "hypervisor") || strings.Contains(strings.ToLower(output), "virtualization") {
		return &DependencyError{Cause: cause, Detail: output}
	}
	if strings.Contains(output, "403") && strings.Contains(output, "Approval required") {
		return fmt.Errorf("%w at %s: %s", ErrNetworkDenied, stage, output)
	}
	return fmt.Errorf("sbx %s: %w: %s", stage, cause, output)
}

type Executor struct {
	path    string
	blobs   core.BlobStore
	store   core.Store
	hosts   []string
	timeout time.Duration
}

var _ core.Executor = (*Executor)(nil)

func New(blobs core.BlobStore, store core.Store, hosts []string) (*Executor, error) {
	path, err := exec.LookPath("sbx")
	if err != nil {
		return nil, &DependencyError{Cause: err, Detail: "sbx binary not found"}
	}
	e := &Executor{path: path, blobs: blobs, store: store, hosts: append([]string(nil), hosts...), timeout: 60 * time.Minute}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "ls", "-q") //nolint:gosec // resolved sbx binary
	cmd.Env = sbxEnv()
	output, err := cmd.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return nil, classify("ls", err, strings.TrimSpace(string(exit.Stderr)))
		}
		return nil, fmt.Errorf("sbx startup sweep: %w", err)
	}
	for _, name := range strings.Fields(string(output)) {
		if strings.HasPrefix(name, "onrise-") {
			if err := e.command(ctx, "rm", "--force", name); err != nil {
				return nil, fmt.Errorf("sbx startup sweep: %w", err)
			}
		}
	}
	return e, nil
}

func (e *Executor) SetStepTimeout(timeout time.Duration) { e.timeout = timeout }

func sandboxName(input core.StepInput) (string, error) {
	run, attempt := strings.ToLower(input.RunID), strings.ToLower(input.AttemptID)
	if !validID.MatchString(run) || !validID.MatchString(attempt) {
		return "", fmt.Errorf("sbx: invalid run or attempt ID")
	}
	return "onrise-" + run + "-" + attempt, nil
}

func (e *Executor) command(ctx context.Context, args ...string) error {
	cmd := exec.CommandContext(ctx, e.path, args...) //nolint:gosec // trusted sbx path and separately supplied arguments
	cmd.Stdin = nil
	cmd.Env = sbxEnv()
	out, err := cmd.CombinedOutput()
	if err != nil {
		return classify(args[0], err, strings.TrimSpace(string(out)))
	}
	return nil
}

// commandOutput runs a sbx command whose stdout is meaningful, such as the
// agent-forwarding check, and returns it trimmed. Unlike command, it never
// includes the subprocess's output in a returned error: a failed check may
// print a socket path, and that text must not reach a log or an error
// message.
func (e *Executor) commandOutput(ctx context.Context, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, e.path, args...) //nolint:gosec // trusted sbx path and separately supplied arguments
	cmd.Stdin = nil
	cmd.Env = sbxEnv()
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func (e *Executor) Run(ctx context.Context, input core.StepInput) (result core.StepResult, err error) {
	name, err := sandboxName(input)
	if err != nil {
		return core.StepResult{}, err
	}
	if input.WorkDir == "" {
		return core.StepResult{}, errors.New("sbx: empty worktree")
	}
	if e.store == nil {
		return core.StepResult{}, errors.New("sbx: store required")
	}
	agent := "claude"
	if len(input.Args) != 0 && input.Args[0] == "codex" {
		agent = "codex"
	}
	if err := e.command(ctx, "run", agent, input.WorkDir, "--detach", "--name", name, "--skills", "off"); err != nil {
		return core.StepResult{}, err
	}
	defer func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if removeErr := e.command(cleanupCtx, "rm", "--force", name); removeErr != nil {
			err = errors.Join(err, removeErr)
		}
	}()
	started := time.Now().UTC()
	if err := e.store.WithTx(context.Background(), func(tx core.StoreTx) error {
		return tx.SetSandboxStartedAt(context.Background(), input.AttemptID, started)
	}); err != nil {
		return core.StepResult{}, err
	}
	if err := e.checkNoAgent(ctx, name); err != nil {
		if ctx.Err() != nil {
			return core.StepResult{Status: core.StepCancelled}, ctx.Err()
		}
		return core.StepResult{}, err
	}
	if err := e.checkGithubSecret(ctx, name); err != nil {
		if ctx.Err() != nil {
			return core.StepResult{Status: core.StepCancelled}, ctx.Err()
		}
		return core.StepResult{}, err
	}
	for _, host := range e.hosts {
		if err := e.command(ctx, "policy", "allow", "network", host, "--sandbox", name); err != nil {
			return core.StepResult{}, err
		}
	}
	var argv []string
	if agent == "codex" {
		argv = []string{"exec", "-e", "CODEX_HOME=" + os.Getenv("CODEX_HOME"), name, "env", "-u", "GH_TOKEN", "-u", "GITHUB_TOKEN", "codex", "exec", "--json", "-C", input.WorkDir}
	} else {
		argv = []string{"exec", name, "env", "-u", "GH_TOKEN", "-u", "GITHUB_TOKEN", "claude", "-p", "--output-format", "stream-json", "--verbose"}
	}
	if input.Prompt != "" {
		argv = append(argv, input.Prompt)
	}
	stepCtx, stop := context.WithTimeout(ctx, e.timeout)
	defer stop()
	if err := e.stream(stepCtx, input, argv); err != nil {
		if ctx.Err() != nil {
			return core.StepResult{Status: core.StepCancelled}, ctx.Err()
		}
		if errors.Is(stepCtx.Err(), context.DeadlineExceeded) {
			return core.StepResult{Status: core.StepTimeout}, nil
		}
		if errors.Is(err, ErrNetworkDenied) || errors.Is(err, ErrDependency) {
			return core.StepResult{}, err
		}
		return core.StepResult{Status: core.StepFailed}, nil
	}
	return core.StepResult{Status: core.StepSucceeded}, nil
}

func (e *Executor) stream(ctx context.Context, input core.StepInput, args []string) error {
	cmd := exec.CommandContext(ctx, e.path, args...) //nolint:gosec // trusted sbx path and separate argv
	cmd.Stdin = nil
	cmd.Env = sbxEnv()
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return err
	}
	key := fmt.Sprintf("runs/%s/steps/%s/attempts/%s/transcript.jsonl", input.RunID, input.StepID, input.AttemptID)
	var transcript []byte
	reader := bufio.NewReader(stdout)
	var readErr error
	for {
		line, err := reader.ReadBytes('\n')
		if err == nil {
			transcript = append(transcript, line...)
			if e.blobs != nil {
				if putErr := e.blobs.Put(context.Background(), key, bytes.NewReader(transcript)); putErr != nil {
					readErr = putErr
					break
				}
			}
			if input.Transcript != nil {
				if _, writeErr := input.Transcript.Write(line); writeErr != nil {
					readErr = writeErr
					break
				}
			}
			continue
		}
		if !errors.Is(err, io.EOF) {
			readErr = err
		}
		break
	}
	waitErr := cmd.Wait()
	if readErr != nil {
		return fmt.Errorf("sbx transcript: %w", readErr)
	}
	if waitErr != nil {
		return classify("exec", waitErr, strings.TrimSpace(stderr.String()))
	}
	return nil
}
