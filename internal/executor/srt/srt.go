package srt

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/onrise-factory/runtime/internal/config"
	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/executor/host"
)

type Executor struct {
	blobs   core.BlobStore
	home    string
	domains []string
	options []host.Option
	srtPath string
}

var _ core.Executor = (*Executor)(nil)

func New(blobs core.BlobStore, home string, domains []string, options ...host.Option) (*Executor, error) {
	if err := config.ValidateSRTAllowedDomains(domains); err != nil {
		return nil, err
	}
	if err := CheckDependencies(); err != nil {
		return nil, err
	}
	path, err := exec.LookPath("srt")
	if err != nil {
		return nil, &DependencyError{ErrSRTNotFound, "install @anthropic-ai/sandbox-runtime"}
	}
	return &Executor{blobs: blobs, home: home, domains: append([]string(nil), domains...), options: append([]host.Option(nil), options...), srtPath: path}, nil
}

func (e *Executor) Run(ctx context.Context, input core.StepInput) (core.StepResult, error) {
	settingsPath, err := WriteSettings(e.home, input.RunID, input.WorkDir, e.domains)
	if err != nil {
		return core.StepResult{}, err
	}
	options := make([]host.Option, 0, len(e.options)+3)
	cleanup := func() {}
	if os.Getenv("CLAUDE_CODE_TMPDIR") == "" {
		// Only inject a default when the operator hasn't already set
		// CLAUDE_CODE_TMPDIR in our own process env: appending our own
		// value to os.Environ() would otherwise win (Cmd.Env keeps the
		// last occurrence of a duplicate key), silently overriding a
		// path the operator owns and manages themselves. This default
		// goes first so any WithEnv already in e.options (a caller
		// intentionally supplying its own environment, as the real SRT
		// isolation tests do) still overrides it outright --
		// host.WithEnv's own contract is "override the base
		// environment", not "merge with it".
		claudeTmp, cleanupClaudeTmp, err := claudeCodeTmpdirDefault()
		if err != nil {
			return core.StepResult{}, err
		}
		cleanup = cleanupClaudeTmp
		options = append(options, host.WithEnv(append(os.Environ(), "CLAUDE_CODE_TMPDIR="+claudeTmp)))
	}
	defer cleanup()
	options = append(options, e.options...)
	options = append(options, host.WithSettingsRoot(filepath.Join(e.home, "runs")), host.WithCommandWrapper(func(path string, argv []string) (string, []string) {
		return e.srtPath, append([]string{"--settings", settingsPath, "--", path}, argv...)
	}))
	return host.New(e.blobs, options...).Run(ctx, input)
}

// claudeCodeTmpdirDefault creates a fresh, unpredictable, private
// directory directly under the state directory WriteSettings already
// lists in the sandbox's own allowWrite -- no settings/policy change --
// and returns the CLAUDE_CODE_TMPDIR value (code.claude.com/docs/en/
// env-vars; distinct from TMPDIR, which srt's own startup uses for its
// bridge sockets and must not be redirected) to set for this invocation,
// plus a cleanup func the caller must run once the process that needed
// it has exited. Claude Code's -p (print) mode unconditionally tries to
// mkdir a fixed /tmp/claude on startup; srt's generated policy leaves
// /tmp read-only, so without this override every -p run fails
// immediately with EROFS before producing any output (factory#99).
// os.MkdirTemp, not a fixed runID-derived path, avoids a predictable
// target that something else could pre-create or symlink before this
// call, and guarantees a fresh directory even if a prior run under the
// same runID left one behind.
func claudeCodeTmpdirDefault() (dir string, cleanup func(), err error) {
	state, err := resolveStateDir()
	if err != nil {
		return "", func() {}, err
	}
	dir, err = os.MkdirTemp(state, "claude-tmp-")
	if err != nil {
		return "", func() {}, fmt.Errorf("srt: creating CLAUDE_CODE_TMPDIR under %s: %w", state, err)
	}
	return dir, func() { _ = os.RemoveAll(dir) }, nil
}
