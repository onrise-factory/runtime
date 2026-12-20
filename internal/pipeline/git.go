package pipeline

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
)

func git(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...) //nolint:gosec // arguments are passed to git directly, never through a shell
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("pipeline: git %s: %w", args[0], err)
	}
	return strings.TrimSpace(string(out)), nil
}

func stageCommitted(ctx context.Context, dir, attempt string, stage int) (bool, error) {
	log, err := git(ctx, dir, "log", "--format=%B%x00", "HEAD")
	if err != nil {
		return false, err
	}
	wantAttempt := "Onrise-Attempt: " + attempt
	wantStage := "Onrise-Stage: " + strconv.Itoa(stage)
	for _, commit := range strings.Split(log, "\x00") {
		var foundAttempt, foundStage bool
		for _, line := range strings.Split(commit, "\n") {
			line = strings.TrimSpace(line)
			foundAttempt = foundAttempt || line == wantAttempt
			foundStage = foundStage || line == wantStage
		}
		if foundAttempt && foundStage {
			return true, nil
		}
	}
	return false, nil
}

func commitStage(ctx context.Context, dir, attempt string, stage int, name string) error {
	if _, err := git(ctx, dir, "add", "-A"); err != nil {
		return err
	}
	message := fmt.Sprintf("Onrise-Attempt: %s\nOnrise-Stage: %d", attempt, stage)
	if _, err := git(ctx, dir, "-c", "user.name=ONRISE Runtime", "-c", "user.email=runtime@onrise.local", "commit", "-m", "onrise: "+name, "-m", message); err != nil {
		return err
	}
	committed, err := stageCommitted(ctx, dir, attempt, stage)
	if err != nil {
		return err
	}
	if !committed {
		return fmt.Errorf("pipeline: commit trailer missing for stage %d", stage)
	}
	return nil
}

func remoteTip(ctx context.Context, dir, branch string) (string, error) {
	out, err := git(ctx, dir, "ls-remote", "origin", "refs/heads/"+branch)
	if err != nil {
		return "", err
	}
	if out == "" {
		return strings.Repeat("0", 40), nil
	}
	fields := strings.Fields(out)
	if len(fields) != 2 || fields[1] != "refs/heads/"+branch {
		return "", fmt.Errorf("pipeline: invalid remote ref response")
	}
	return fields[0], nil
}
