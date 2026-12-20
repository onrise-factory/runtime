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

// writeSettingsFile writes, at path, a settings JSON that allows Edit
// only under workDir (Claude's one writable root for this step) and
// denies it under path's own parent directory, so the agent cannot
// rewrite its own per-run settings or run directory. There is no broad
// Edit(**) deny: edits outside workDir are refused because nothing
// allows them, not because a deny rule matches them (the host executor
// runs claude -p with no permission-mode or skip-permissions flag, and
// in non-interactive mode an unapproved tool call is denied).
//
// A single leading "/" in a path pattern anchors at the settings
// source, not the filesystem root; an absolute path needs "//", e.g.
// Edit(//home/u/wt/**) for /home/u/wt/**.
func writeSettingsFile(path, workDir string) error {
	resolvedWorkDir, err := filepath.EvalSymlinks(workDir)
	if err != nil {
		return fmt.Errorf("host: resolving workDir %s: %w", workDir, err)
	}
	denyRoot := filepath.Dir(path)

	settings := claudeSettings{Permissions: claudePermissions{
		Allow: []string{"Edit(//" + toSettingsPattern(resolvedWorkDir) + "/**)"},
		Deny:  []string{"Edit(//" + toSettingsPattern(denyRoot) + "/**)"},
	}}

	data, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return fmt.Errorf("host: marshaling settings: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("host: creating settings directory: %w", err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil { //nolint:gosec // path is settingsRoot (an ONRISE_HOME-rooted dir, never external input) joined with input.RunID and the fixed "settings.json" name
		return fmt.Errorf("host: writing settings file: %w", err)
	}
	return nil
}

// toSettingsPattern strips a leading "/" from an absolute path, for use
// after the "//" anchor prefix a path pattern needs to match an
// absolute path.
func toSettingsPattern(absPath string) string {
	return strings.TrimPrefix(absPath, "/")
}
