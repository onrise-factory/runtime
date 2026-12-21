package srt

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/onrise-factory/runtime/internal/config"
)

type settings struct {
	Filesystem struct {
		AllowWrite []string `json:"allowWrite"`
		DenyWrite  []string `json:"denyWrite"`
		DenyRead   []string `json:"denyRead"`
		AllowRead  []string `json:"allowRead"`
	} `json:"filesystem"`
	Network struct {
		AllowedDomains []string `json:"allowedDomains"`
		DeniedDomains  []string `json:"deniedDomains"`
	} `json:"network"`
}

// resolveStateDir returns the directory srt's own sandbox policy treats as
// Claude Code's writable state root (CLAUDE_CONFIG_DIR, or ~/.claude if
// unset), created if missing and resolved to its canonical, symlink-free
// path. Both WriteSettings (which lists it in allowWrite) and Run (which
// derives a per-run CLAUDE_CODE_TMPDIR under it) call this so the policy
// and the temp directory are always anchored to the same real directory,
// never an unresolved path a symlinked ancestor could redirect.
// filepath.EvalSymlinks requires every path component to exist, so the
// directory is created first; if resolution still fails afterward, that
// is treated as an error rather than silently falling back to the
// unresolved path.
func resolveStateDir() (string, error) {
	state := os.Getenv("CLAUDE_CONFIG_DIR")
	if state == "" {
		user, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		state = filepath.Join(user, ".claude")
	}
	state, err := filepath.Abs(state)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(state, 0700); err != nil { //nolint:gosec // CLAUDE_CONFIG_DIR is an operator-set env var, same trust level as ONRISE_HOME elsewhere in this package
		return "", fmt.Errorf("srt: creating state dir %s: %w", state, err)
	}
	resolved, err := filepath.EvalSymlinks(state)
	if err != nil {
		return "", fmt.Errorf("srt: resolving state dir %s: %w", state, err)
	}
	return resolved, nil
}

func WriteSettings(home, runID, workDir string, domains []string) (string, error) {
	if err := config.ValidateSRTAllowedDomains(domains); err != nil {
		return "", err
	}
	if runID == "" || runID == "." || runID == ".." || strings.ContainsAny(runID, "/\\") {
		return "", fmt.Errorf("srt: invalid run ID")
	}
	root, err := filepath.EvalSymlinks(home)
	if err != nil {
		return "", err
	}
	work, err := filepath.EvalSymlinks(workDir)
	if err != nil {
		return "", err
	}
	expected := filepath.Join(root, "worktrees", runID)
	if work != expected {
		return "", fmt.Errorf("srt: worktree does not belong to run")
	}
	runDir := filepath.Join(root, "runs", runID)
	if info, err := os.Lstat(runDir); err == nil {
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("srt: run directory is redirected")
		}
	} else if !os.IsNotExist(err) {
		return "", err
	}
	if err := os.MkdirAll(runDir, 0700); err != nil {
		return "", err
	}
	if err := os.Chmod(runDir, 0700); err != nil { //nolint:gosec // run directory requires owner access
		return "", err
	}
	resolvedRun, err := filepath.EvalSymlinks(runDir)
	if err != nil || resolvedRun != runDir {
		return "", fmt.Errorf("srt: run directory is redirected")
	}
	path := filepath.Join(runDir, "srt-settings.json")
	state, err := resolveStateDir()
	if err != nil {
		return "", err
	}
	var cfg settings
	cfg.Filesystem.AllowWrite = []string{work, state}
	cfg.Filesystem.DenyWrite = []string{}
	cfg.Filesystem.AllowRead = []string{work}
	realHome := os.Getenv("ONRISE_HOME")
	if realHome == "" {
		userHome, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		realHome = filepath.Join(userHome, ".onrise")
	}
	if resolved, e := filepath.EvalSymlinks(realHome); e == nil {
		realHome = resolved
	}
	cfg.Filesystem.DenyRead = []string{filepath.Join(root, "scenarios"), filepath.Join(root, "keys"), filepath.Join(realHome, "scenarios"), filepath.Join(realHome, "keys"), filepath.Join(root, "worktrees")}
	cfg.Network.AllowedDomains = append([]string{}, domains...)
	cfg.Network.DeniedDomains = []string{}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return "", err
	}
	file, err := os.CreateTemp(runDir, ".srt-settings-*")
	if err != nil {
		return "", err
	}
	defer func() { _ = os.Remove(file.Name()) }()
	if err := file.Chmod(0600); err != nil {
		_ = file.Close()
		return "", err
	}
	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		return "", err
	}
	if err := file.Close(); err != nil {
		return "", err
	}
	if err := os.Rename(file.Name(), path); err != nil {
		return "", err
	}
	return path, nil
}
