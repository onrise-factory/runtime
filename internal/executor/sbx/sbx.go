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
	out, err := cmd.CombinedOutput()
	if err != nil {
		return classify(args[0], err, strings.TrimSpace(string(out)))
	}
	return nil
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
	for _, host := range e.hosts {
		if err := e.command(ctx, "policy", "allow", "network", host, "--sandbox", name); err != nil {
			return core.StepResult{}, err
		}
	}
	argv := []string{"exec", name}
	if agent == "codex" {
		argv = append(argv, "-e", "CODEX_HOME="+os.Getenv("CODEX_HOME"), "codex", "exec", "--json", "-C", input.WorkDir)
	} else {
		argv = append(argv, "claude", "-p", "--output-format", "stream-json", "--verbose")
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
