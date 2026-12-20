package host

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// claudeSettings is the shape of the per-run Claude Code settings file
// WithSettingsRoot turns on.
type claudeSettings struct {
	Permissions claudePermissions `json:"permissions"`
}

// claudePermissions holds Claude Code's own permission rule lists.
// Per the Claude Code permissions model, rules are evaluated deny, then
// ask, then allow, and an allow rule cannot carve an exception out of a
// matching deny rule; file-write permissions are checked only against
// Edit(path) rules (Edit covers Write, MultiEdit and NotebookEdit), so a
// Write(path) rule never matches anything.
type claudePermissions struct {
	Deny  []string `json:"deny"`
	Allow []string `json:"allow"`
}

// validateRunID rejects any runID that could resolve outside
// settingsRoot once joined into a path: empty, ".", "..", anything
// containing a path separator (which also catches an absolute-looking
// value, since it must start with "/"), and -- as a final
// defense-in-depth check -- anything whose cleaned join with
// settingsRoot is not settingsRoot's own direct child under that exact
// name. On success it returns the joined run directory
// (settingsRoot/runID), not yet created.
func validateRunID(settingsRoot, runID string) (string, error) {
	switch {
	case runID == "":
		return "", fmt.Errorf("host: empty RunID")
	case runID == ".", runID == "..":
		return "", fmt.Errorf("host: invalid RunID %q", runID)
	case strings.ContainsAny(runID, "/\\"):
		return "", fmt.Errorf("host: invalid RunID %q: must not contain a path separator", runID)
	}

	joined := filepath.Join(settingsRoot, runID)
	if filepath.Dir(joined) != filepath.Clean(settingsRoot) || filepath.Base(joined) != runID {
		return "", fmt.Errorf("host: invalid RunID %q: does not resolve to a direct child of the settings root", runID)
	}
	return joined, nil
}

// writeSettingsFile writes, at path, a settings JSON that allows Edit
// only under workDir (Claude's one writable root for this step) and
// denies it under the resolved run directory (path's own parent), so
// the agent cannot rewrite its own per-run settings or run directory.
// There is no broad Edit(**) deny: edits outside workDir are refused
// because nothing allows them, not because a deny rule matches them
// (the host executor runs claude -p with no permission-mode or
// skip-permissions flag, and in non-interactive mode an unapproved
// tool call is denied).
//
// Symlink safety: the run directory (path's parent) must be a real
// directory, never a symlink -- a symlinked run directory is refused
// outright, since resolving it could redirect the write anywhere. The
// settings file itself is never written through a symlink either: it
// is written to a temp file inside the (already-verified-real) run
// directory and moved into place with os.Rename, which replaces
// whatever directory entry currently sits at the destination --
// including a symlink -- without ever following it. The same rename
// also means the final file's mode always comes from the freshly
// created temp file (0600), never from whatever mode an existing
// destination had, and the run directory's own mode is tightened to
// 0700 even if it already existed wider. Finally, once the run
// directory is resolved, the settings path it implies must not fall
// inside the resolved worktree (guarding against a misconfigured or
// symlinked settings root), or the write is refused.
//
// A single leading "/" in a path pattern anchors at the settings
// source, not the filesystem root; an absolute path needs "//", e.g.
// Edit(//home/u/wt/**) for /home/u/wt/**.
func writeSettingsFile(path, workDir string) error {
	resolvedWorkDir, err := filepath.EvalSymlinks(workDir)
	if err != nil {
		return fmt.Errorf("host: resolving workDir %s: %w", workDir, err)
	}

	runDir := filepath.Dir(path)
	if err := ensureRunDir(runDir); err != nil {
		return err
	}

	resolvedRunDir, err := filepath.EvalSymlinks(runDir)
	if err != nil {
		return fmt.Errorf("host: resolving run directory %s: %w", runDir, err)
	}
	settingsPath := filepath.Join(resolvedRunDir, filepath.Base(path))

	if isWithinDir(settingsPath, resolvedWorkDir) {
		return fmt.Errorf("host: resolved settings path %s is inside the worktree %s", settingsPath, resolvedWorkDir)
	}

	settings := claudeSettings{Permissions: claudePermissions{
		Allow: []string{"Edit(//" + toSettingsPattern(resolvedWorkDir) + "/**)"},
		Deny:  []string{"Edit(//" + toSettingsPattern(resolvedRunDir) + "/**)"},
	}}

	data, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return fmt.Errorf("host: marshaling settings: %w", err)
	}
	return writeFileNoSymlinkFollow(settingsPath, data)
}

// ensureRunDir creates dir at mode 0700 if missing, and tightens it to
// exactly 0700 if it already existed with a wider mode. It refuses if
// dir already exists as a symlink: the run directory must be a real
// directory, never a redirect somewhere else.
func ensureRunDir(dir string) error {
	info, err := os.Lstat(dir)
	switch {
	case err == nil:
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("host: run directory %s is a symlink, refusing to write settings through it", dir)
		}
		if !info.IsDir() {
			return fmt.Errorf("host: run directory %s exists and is not a directory", dir)
		}
		if info.Mode().Perm() != 0o700 {
			if err := os.Chmod(dir, 0o700); err != nil { //nolint:gosec // 0700 is the directory's own target mode (owner-only), not world-writable
				return fmt.Errorf("host: tightening run directory %s: %w", dir, err)
			}
		}
		return nil
	case os.IsNotExist(err):
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fmt.Errorf("host: creating run directory %s: %w", dir, err)
		}
		return nil
	default:
		return fmt.Errorf("host: checking run directory %s: %w", dir, err)
	}
}

// writeFileNoSymlinkFollow writes data to path by creating a temp file
// in path's directory at mode 0600 and renaming it over path.
// rename(2) replaces whatever directory entry currently sits at path
// -- a symlink included -- without ever following it, so a
// pre-existing settings.json that is a symlink pointing elsewhere (for
// example, into the worktree) is replaced outright rather than
// written through. The rename also means the final file's mode always
// comes from the freshly created temp file, never from whatever mode
// an existing destination had.
func writeFileNoSymlinkFollow(path string, data []byte) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".settings-*.tmp")
	if err != nil {
		return fmt.Errorf("host: creating temp settings file: %w", err)
	}
	tmpPath := tmp.Name()
	defer func() { _ = os.Remove(tmpPath) }() // no-op once the rename below has succeeded

	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("host: setting temp settings file mode: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("host: writing temp settings file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("host: closing temp settings file: %w", err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return fmt.Errorf("host: renaming settings file into place: %w", err)
	}
	return nil
}

// isWithinDir reports whether path is dir itself or lies under it.
// Both arguments must already be resolved (filepath.EvalSymlinks) and
// absolute for this to be meaningful.
func isWithinDir(path, dir string) bool {
	if path == dir {
		return true
	}
	return strings.HasPrefix(path, dir+string(filepath.Separator))
}

// toSettingsPattern strips a leading "/" from an absolute path, for use
// after the "//" anchor prefix a path pattern needs to match an
// absolute path.
func toSettingsPattern(absPath string) string {
	return strings.TrimPrefix(absPath, "/")
}
