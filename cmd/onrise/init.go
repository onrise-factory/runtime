package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"text/template"

	"github.com/onrise-factory/runtime/internal/csfs/templates"
)

const sampleFactoryName = "sample-factory"

// writeItem is one file onrise init writes: dest is its path relative
// to the repository root (always "/"-separated, matching
// templates.Files), data is its content.
type writeItem struct {
	dest string
	data []byte
}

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
	items, err := buildWriteItems(owner, name, ok)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err.Error())
		return 1
	}

	// Check phase: every target, and every existing path component
	// between root and it, is validated before anything is written,
	// so the ordinary case (nothing raced in since) fails with
	// nothing written and a friendly message. The write phase below
	// re-validates every path itself through os.Root, which is what
	// actually guards against a change racing in after this check.
	if code := checkWriteTargets(root, items, force, stderr); code != 0 {
		return code
	}
	if code := writeItems(root, items, force, stderr); code != 0 {
		return code
	}

	_, _ = fmt.Fprintln(stdout, root)
	for _, item := range items {
		_, _ = fmt.Fprintln(stdout, item.dest)
	}
	_, _ = fmt.Fprintln(stdout, "holdout suites go in ONRISE_HOME/scenarios/"+sampleFactoryName+"/")
	return 0
}

// buildWriteItems renders software-factory.yaml and loads the rest of
// the embedded sample tree into the writeItems runInit writes.
func buildWriteItems(owner, name string, fromOrigin bool) ([]writeItem, error) {
	factoryYAML, err := renderFactory(owner, name, fromOrigin)
	if err != nil {
		return nil, err
	}

	items := make([]writeItem, len(templates.Files))
	for i, f := range templates.Files {
		if f.Dest == "software-factory.yaml" {
			items[i] = writeItem{dest: f.Dest, data: factoryYAML}
			continue
		}
		data, err := templates.FS.ReadFile(f.Src)
		if err != nil {
			return nil, err
		}
		items[i] = writeItem{dest: f.Dest, data: data}
	}
	return items, nil
}

// checkWriteTargets refuses up front, with a friendly message, any
// target (or parent directory) that is a symlink or a directory, or
// (without force) already exists. It writes nothing itself; it exists
// so the ordinary case gets a clear message before the write phase
// (writeItems) even starts.
func checkWriteTargets(root string, items []writeItem, force bool, stderr io.Writer) int {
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
	return 0
}

// writeItems is the write phase: it opens root once with os.OpenRoot
// and performs every directory creation and file open through that
// Root, never through a plain OS path. A Root refuses to resolve any
// name that would escape it through a symlink or "..", in a parent
// component or in a target itself, however late that symlink appears
// — including in the window between checkWriteTargets above and this
// call, which a plain os.MkdirAll/os.OpenFile pair cannot guard. On
// any failure it removes every file and directory it created so far
// (deepest directories last) before returning, so a refusal here
// changes nothing, the same guarantee checkWriteTargets gives in the
// ordinary case. With --force, a target that already existed is
// overwritten in place and is not tracked for rollback: the user
// asked for that file to be replaced, so an already-overwritten
// template file is not restored if a later target then fails.
func writeItems(root string, items []writeItem, force bool, stderr io.Writer) int {
	rt, err := os.OpenRoot(root)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err.Error())
		return 1
	}
	defer func() { _ = rt.Close() }()

	var createdFiles, createdDirs []string
	fail := func(dest string, err error) int {
		rollbackWrite(rt, createdFiles, createdDirs)
		switch {
		case isRootEscapeError(err):
			_, _ = fmt.Fprintf(stderr, "%s is a symlink or not a directory, refusing to write through it\n", dest)
		case errors.Is(err, fs.ErrExist):
			_, _ = fmt.Fprintf(stderr, "%s already exists (use --force to overwrite)\n", dest)
		default:
			_, _ = fmt.Fprintln(stderr, err.Error())
		}
		return 1
	}

	for _, item := range items {
		newDirs, err := mkdirAllTracked(rt, path.Dir(item.dest))
		createdDirs = append(createdDirs, newDirs...)
		if err != nil {
			return fail(item.dest, err)
		}

		_, statErr := rt.Lstat(item.dest)
		isFresh := errors.Is(statErr, fs.ErrNotExist)

		f, err := openInitTarget(rt, item.dest, force)
		if err != nil {
			return fail(item.dest, err)
		}
		if isFresh {
			createdFiles = append(createdFiles, item.dest)
		}
		if _, err := f.Write(item.data); err != nil {
			_ = f.Close()
			return fail(item.dest, err)
		}
		if err := f.Close(); err != nil {
			return fail(item.dest, err)
		}
	}
	return 0
}

// mkdirAllTracked creates dir (slash-separated, relative to rt) and
// any missing parents, the way os.Root.MkdirAll would, but records
// each directory level it actually created — as opposed to one that
// already existed — so the caller can remove exactly those on
// rollback and no others.
func mkdirAllTracked(rt *os.Root, dir string) (created []string, err error) {
	if dir == "." || dir == "" {
		return nil, nil
	}

	var parts []string
	for d := dir; d != "." && d != ""; d = path.Dir(d) {
		parts = append(parts, d)
	}
	for i, j := 0, len(parts)-1; i < j; i, j = i+1, j-1 {
		parts[i], parts[j] = parts[j], parts[i]
	}

	for _, p := range parts {
		if mkErr := rt.Mkdir(p, 0o750); mkErr != nil {
			if errors.Is(mkErr, fs.ErrExist) {
				continue
			}
			return created, mkErr
		}
		created = append(created, p)
	}
	return created, nil
}

// rollbackWrite removes, best-effort, every path writeItems created
// before a failure: files first (in any order), then directories
// deepest-first, so a directory is only removed once whatever
// writeItems put inside it is already gone.
func rollbackWrite(rt *os.Root, files, dirs []string) {
	for _, f := range files {
		_ = rt.Remove(f)
	}
	for i := len(dirs) - 1; i >= 0; i-- {
		_ = rt.Remove(dirs[i])
	}
}

// isRootEscapeError reports whether err is the error os.Root returns
// when a name — directly, or by following a symlink — would resolve
// outside the Root. The stdlib does not export this as a sentinel
// (it is an unexported errors.New value in package os), so this
// matches on its documented, stable error text instead.
func isRootEscapeError(err error) bool {
	return err != nil && strings.Contains(err.Error(), "escapes from parent")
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

// openInitTarget opens rel (relative to rt) the way the write phase
// needs to: without force, O_EXCL refuses to open if anything now
// exists at rel (a file or a symlink), so an existing file is never
// truncated; with force, O_TRUNC allows overwriting an existing file,
// and rt itself — not a flag — is what refuses to resolve rel through
// a symlink that would escape the repository root, however late that
// symlink appeared.
func openInitTarget(rt *os.Root, rel string, force bool) (*os.File, error) {
	flags := os.O_WRONLY | os.O_CREATE
	if force {
		flags |= os.O_TRUNC
	} else {
		flags |= os.O_EXCL
	}
	return rt.OpenFile(rel, flags, 0o644)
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
