package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"text/template"

	"github.com/onrise-factory/runtime/internal/csfs/templates"
)

const sampleFactoryName = "sample-factory"

// runInit implements onrise init: it writes the embedded sample CSFS
// tree at the current git repository's root, refusing to overwrite any
// existing target file unless --force is given.
func runInit(args []string, stdout, stderr io.Writer) int {
	force := false
	for _, a := range args {
		if a != "--force" {
			_, _ = fmt.Fprint(stderr, usage)
			return 2
		}
		force = true
	}

	root, found, err := findGitRoot(".")
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err.Error())
		return 2
	}
	if !found {
		_, _ = fmt.Fprintln(stderr, "not inside a git repository")
		return 2
	}

	owner, name, ok := repoFromOrigin(root)
	if !ok {
		owner, name = "your-org", "your-repo"
	}
	factoryYAML, err := renderFactory(owner, name, ok)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err.Error())
		return 1
	}

	type writeItem struct {
		dest string
		data []byte
	}
	items := make([]writeItem, len(templates.Files))
	for i, f := range templates.Files {
		if f.Dest == "software-factory.yaml" {
			items[i] = writeItem{dest: f.Dest, data: factoryYAML}
			continue
		}
		data, err := templates.FS.ReadFile(f.Src)
		if err != nil {
			_, _ = fmt.Fprintln(stderr, err.Error())
			return 1
		}
		items[i] = writeItem{dest: f.Dest, data: data}
	}

	// Check phase: every target, and every existing path component
	// between root and it, is validated before anything is written,
	// so the first failure aborts with nothing written so far or
	// after.
	for _, item := range items {
		if badRel, err := checkParentDirs(root, item.dest); err != nil {
			_, _ = fmt.Fprintln(stderr, err.Error())
			return 1
		} else if badRel != "" {
			_, _ = fmt.Fprintf(stderr, "%s is a symlink or not a directory, refusing to write through it\n", badRel)
			return 1
		}

		target := filepath.Join(root, item.dest)
		info, statErr := os.Lstat(target)
		switch {
		case statErr != nil && os.IsNotExist(statErr):
			continue
		case statErr != nil:
			_, _ = fmt.Fprintln(stderr, statErr.Error())
			return 1
		case info.Mode()&os.ModeSymlink != 0 || info.IsDir():
			_, _ = fmt.Fprintf(stderr, "%s is a symlink or a directory, refusing to write through it\n", item.dest)
			return 1
		case !force:
			_, _ = fmt.Fprintf(stderr, "%s already exists (use --force to overwrite)\n", item.dest)
			return 1
		}
	}

	// Write phase: only entered once every target has passed its
	// check above. openInitTarget still guards the window between
	// that check and this open: without --force, O_EXCL refuses to
	// truncate a file that appeared since; with --force, the
	// platform's no-follow flag refuses to write through a symlink
	// swapped in since.
	for _, item := range items {
		target := filepath.Join(root, item.dest)
		if err := os.MkdirAll(filepath.Dir(target), 0o750); err != nil {
			_, _ = fmt.Fprintln(stderr, err.Error())
			return 1
		}
		f, err := openInitTarget(target, force)
		if err != nil {
			_, _ = fmt.Fprintln(stderr, err.Error())
			return 1
		}
		if _, err := f.Write(item.data); err != nil {
			_ = f.Close()
			_, _ = fmt.Fprintln(stderr, err.Error())
			return 1
		}
		if err := f.Close(); err != nil {
			_, _ = fmt.Fprintln(stderr, err.Error())
			return 1
		}
	}

	_, _ = fmt.Fprintln(stdout, root)
	for _, item := range items {
		_, _ = fmt.Fprintln(stdout, item.dest)
	}
	_, _ = fmt.Fprintln(stdout, "holdout suites go in ONRISE_HOME/scenarios/"+sampleFactoryName+"/")
	return 0
}

// checkParentDirs verifies every existing path component strictly
// between root and dest's directory (dest itself excluded) is a real
// directory, not a symlink: a symlinked agents, agents/lead or stages
// would otherwise let MkdirAll and the final open follow it and write
// outside root. It returns the first bad component's path relative to
// root, or "" if every existing component is a real directory. A
// missing component ends the check early, since MkdirAll creates it,
// and everything below it, fresh.
func checkParentDirs(root, dest string) (badRel string, err error) {
	dir := filepath.Dir(dest)
	if dir == "." {
		return "", nil
	}

	rel := ""
	for _, part := range strings.Split(dir, "/") {
		if rel == "" {
			rel = part
		} else {
			rel = rel + "/" + part
		}

		info, statErr := os.Lstat(filepath.Join(root, rel))
		switch {
		case statErr != nil && os.IsNotExist(statErr):
			return "", nil
		case statErr != nil:
			return "", statErr
		case info.Mode()&os.ModeSymlink != 0 || !info.IsDir():
			return rel, nil
		}
	}
	return "", nil
}

// openInitTarget opens target the way the write phase needs to,
// guarding the window between the check phase and this call: without
// force, O_EXCL refuses to open if anything now exists at target (a
// file or a symlink), so an existing file is never truncated; with
// force, O_TRUNC plus the platform's no-follow flag (noFollowFlag)
// refuses to open through a symlink, so one swapped in after the
// check is never written through.
func openInitTarget(target string, force bool) (*os.File, error) {
	flags := os.O_WRONLY | os.O_CREATE
	if force {
		flags |= os.O_TRUNC | noFollowFlag
	} else {
		flags |= os.O_EXCL
	}
	return os.OpenFile(target, flags, 0o644) //nolint:gosec // target is validated by the check phase above to stay inside root
}

// renderFactory renders software-factory.yaml.tmpl with the given
// owner/name, showing the replace-me comment only when fromOrigin is
// false (owner/name came from the your-org/your-repo placeholder, not
// a real GitHub origin remote).
func renderFactory(owner, name string, fromOrigin bool) ([]byte, error) {
	data, err := templates.FS.ReadFile("software-factory.yaml.tmpl")
	if err != nil {
		return nil, err
	}
	tmpl, err := template.New("software-factory.yaml").Parse(string(data))
	if err != nil {
		return nil, err
	}

	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, struct {
		Owner      string
		Name       string
		FromOrigin bool
	}{Owner: owner, Name: name, FromOrigin: fromOrigin}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

var (
	sshOriginRe   = regexp.MustCompile(`^git@github\.com:([^/]+)/(.+?)(\.git)?$`)
	httpsOriginRe = regexp.MustCompile(`^https://github\.com/([^/]+)/(.+?)(\.git)?$`)
	githubNameRe  = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
)

// repoFromOrigin reads root's git "origin" remote and, when it is a
// GitHub URL in SSH or HTTPS form with an owner and name made only of
// GitHub's allowed path-segment characters, returns that owner and
// name. Any other case (no git binary, no origin remote, a non-GitHub
// host, or characters outside [A-Za-z0-9._-]) returns ok == false: a
// crafted remote URL can never inject anything beyond those characters
// into the rendered software-factory.yaml.
func repoFromOrigin(root string) (owner, name string, ok bool) {
	cmd := exec.Command("git", "-C", root, "remote", "get-url", "origin") //nolint:gosec // root is an absolute path already resolved by findGitRoot, not external input
	out, err := cmd.Output()
	if err != nil {
		return "", "", false
	}

	url := strings.TrimSpace(string(out))

	match := sshOriginRe.FindStringSubmatch(url)
	if match == nil {
		match = httpsOriginRe.FindStringSubmatch(url)
	}
	if match == nil {
		return "", "", false
	}

	owner, name = match[1], match[2]
	if !githubNameRe.MatchString(owner) || !githubNameRe.MatchString(name) {
		return "", "", false
	}
	return owner, name, true
}

// findGitRoot walks up from start looking for a .git entry (a directory
// in a normal checkout, or a file in a worktree), the same way
// csfs.FindRoot walks up for software-factory.yaml. It returns
// ("", false, nil) when it reaches the filesystem root without finding
// one, never an error for that case: the caller turns that into the
// exit-2 "not inside a git repository" message.
func findGitRoot(start string) (string, bool, error) {
	abs, err := filepath.Abs(start)
	if err != nil {
		return "", false, err
	}

	dir := abs
	for {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			return dir, true, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", false, nil
		}
		dir = parent
	}
}
