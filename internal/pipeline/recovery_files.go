package pipeline

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/procs"
)

const (
	stepFile           = "interrupted-step.json"
	identitiesFile     = "identities.json"
	stepInProgress     = "in_progress"
	stepResetDone      = "reset_done"
	stepNeedsReconcile = "needs_reconcile"
)

type interruptedStep struct {
	Stage  string        `json:"stage"`
	Kind   core.StepKind `json:"kind"`
	Status string        `json:"status"`
	// LaunchID is the real ownership.LaunchDir stepID (e.g. "0/run_agent")
	// this StepRunAgent step's own real managed launch would use, persisted
	// here at original dispatch -- never reconstructed later from the
	// factory's current, possibly since-renamed or reordered stage list.
	// Empty on a step record written before this field existed, or on any
	// non-launching step kind.
	LaunchID  string   `json:"launch_id,omitempty"`
	Reason    string   `json:"reason,omitempty"`
	Changed   []string `json:"changed,omitempty"`
	Untracked []string `json:"untracked,omitempty"`
}

func validPart(s string) bool {
	return s != "" && s != "." && s != ".." && !strings.ContainsAny(s, "/\\\x00\r\n") && filepath.Base(s) == s
}

func attemptFile(home, runID, attemptID, name string) (string, error) {
	if !validPart(runID) || !validPart(attemptID) || (name != stepFile && name != identitiesFile) {
		return "", errors.New("pipeline: invalid attempt path")
	}
	dir := filepath.Join(home, "runs", runID, "attempts", attemptID)
	// Refuse links in every existing component of the private attempt path.
	current := filepath.Clean(home)
	for _, part := range []string{"runs", runID, "attempts", attemptID} {
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if err == nil && !info.IsDir() {
			return "", fmt.Errorf("pipeline: unsafe attempt directory %s", current)
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
	}
	return filepath.Join(dir, name), nil
}

func atomicRecord(path string, data []byte) (err error) {
	if err = os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".record-*")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = os.Remove(f.Name())
		}
	}()
	if err = f.Chmod(0o600); err != nil {
		_ = f.Close()
		return err
	}
	if _, err = f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err = f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

func writeStep(home, runID, attemptID string, step interruptedStep) error {
	path, err := attemptFile(home, runID, attemptID, stepFile)
	if err != nil {
		return err
	}
	data, err := json.Marshal(step)
	if err != nil {
		return err
	}
	return atomicRecord(path, append(data, '\n'))
}

func readStep(home, runID, attemptID string) (interruptedStep, error) {
	path, err := attemptFile(home, runID, attemptID, stepFile)
	if err != nil {
		return interruptedStep{}, err
	}
	data, err := os.ReadFile(path) //nolint:gosec // path uses validated IDs and checked private attempt directory
	if err != nil {
		return interruptedStep{}, err
	}
	var step interruptedStep
	if err := json.Unmarshal(data, &step); err != nil {
		return step, err
	}
	if step.Stage == "" || step.Kind == "" || (step.Status != stepInProgress && step.Status != stepResetDone && step.Status != stepNeedsReconcile) {
		return step, errors.New("pipeline: invalid interrupted step")
	}
	return step, nil
}

func saveIdentity(home, runID, attemptID string, id procs.Identity) error {
	path, err := attemptFile(home, runID, attemptID, identitiesFile)
	if err != nil {
		return err
	}
	var buf bytes.Buffer
	if err := procs.SaveIdentities(&buf, []procs.Identity{id}); err != nil {
		return err
	}
	return atomicRecord(path, buf.Bytes())
}
