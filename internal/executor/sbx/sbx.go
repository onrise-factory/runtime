package sbx

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/onrise-factory/runtime/internal/core"
)

var validID = regexp.MustCompile(`^[a-z0-9-]+$`)

type Executor struct {
	path  string
	blobs core.BlobStore
	store core.Store
	hosts []string
}

var _ core.Executor = (*Executor)(nil)

func New(blobs core.BlobStore, store core.Store, hosts []string) (*Executor, error) {
	path, err := exec.LookPath("sbx")
	if err != nil {
		return nil, err
	}
	return &Executor{path: path, blobs: blobs, store: store, hosts: append([]string(nil), hosts...)}, nil
}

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
		return fmt.Errorf("sbx %s: %w: %s", args[0], err, strings.TrimSpace(string(out)))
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
	if err := e.command(ctx, "run", "claude", input.WorkDir, "--detach", "--name", name, "--skills", "off"); err != nil {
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
	if err := e.command(ctx, "exec", name, "claude", "-p", "--output-format", "stream-json", "--verbose"); err != nil {
		if ctx.Err() != nil {
			return core.StepResult{Status: core.StepCancelled}, ctx.Err()
		}
		return core.StepResult{Status: core.StepFailed}, nil
	}
	return core.StepResult{Status: core.StepSucceeded}, nil
}
