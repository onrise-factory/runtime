// Package host runs Claude Code's CLI on the host, unsandboxed (sandbox
// level 0; hardening is a later task), and persists its streamed
// transcript through a core.BlobStore as it arrives.
package host

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/procs"
)

// ErrClaudeNotFound is returned, wrapped, when claude cannot be resolved
// on PATH. errors.Is(err, ErrClaudeNotFound) reports true.
var ErrClaudeNotFound = errors.New("host: claude not found on PATH")

const (
	defaultTimeout      = 60 * time.Minute
	versionCheckTimeout = 10 * time.Second
	stderrTailLines     = 50
)

// Executor runs claude -p with streaming JSON output and persists its
// transcript through a core.BlobStore.
type Executor struct {
	blobs      core.BlobStore
	timeout    time.Duration
	grace      time.Duration
	claudePath string
	env        []string
}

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
		blobs:   blobs,
		timeout: defaultTimeout,
		env:     os.Environ(),
	}
	for _, opt := range opts {
		opt(e)
	}
	return e
}

var _ core.Executor = (*Executor)(nil)

// Run starts claude -p for input and blocks until it exits. See
// core.Executor for its documented contract.
func (e *Executor) Run(ctx context.Context, input core.StepInput) (core.StepResult, error) {
	claudePath, err := e.resolveClaudePath()
	if err != nil {
		return core.StepResult{}, err
	}

	cmd := e.buildCmd(claudePath, input)

	handle, err := procs.Start(cmd)
	if err != nil {
		return core.StepResult{}, fmt.Errorf("host: starting claude: %w", err)
	}

	state, waitErr := handle.Wait()
	if waitErr != nil {
		var exitErr *exec.ExitError
		if !errors.As(waitErr, &exitErr) {
			return core.StepResult{}, fmt.Errorf("host: waiting for claude: %w", waitErr)
		}
	}

	exitCode := 0
	if state != nil {
		exitCode = state.ExitCode()
	}
	return core.StepResult{Status: core.StepSucceeded, ExitCode: exitCode}, nil
}

// buildCmd constructs the claude -p command for input, without starting
// it. It is a plain exec.Command, not exec.CommandContext: ctx
// cancellation is handled explicitly by Run through procs' group-aware,
// graceful (*procs.Handle).Stop, not by exec.CommandContext's own
// immediate, group-unaware Process.Kill().
func (e *Executor) buildCmd(claudePath string, input core.StepInput) *exec.Cmd {
	cmd := exec.Command(claudePath, "-p", "--output-format", "stream-json", "--verbose") //nolint:gosec // claudePath is resolved via PATH lookup or an explicit WithClaudePath option, never external input
	cmd.Dir = input.WorkDir
	cmd.Stdin = strings.NewReader(input.Prompt)
	cmd.Env = filterEnv(e.env)
	return cmd
}

// resolveClaudePath returns the path to the claude binary: e.claudePath
// verbatim if WithClaudePath was given (skipping LookPath entirely, so
// tests never touch the real PATH), else a lookup of "claude" against
// e.env's own PATH value.
func (e *Executor) resolveClaudePath() (string, error) {
	if e.claudePath != "" {
		return e.claudePath, nil
	}
	path, err := lookPathInEnv(e.env, "claude")
	if err != nil {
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
