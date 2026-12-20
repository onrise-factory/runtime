// Package csfs loads a CSFS tree into the runtime's core model, validating
// it with the pinned csfs validator and the runtime's own supported-subset
// rejection on top.
//
// Recognized harness.type values are exactly "claude-code" (Claude Code)
// and "codex" (Codex). A bare model beginning with "claude-" selects
// Claude Code; one beginning with "gpt-" or "codex-" selects Codex.
// Other values return an UnsupportedError. Matching is case-sensitive
// and does not trim whitespace. A nested harness.model is passed through
// without this value check.
package csfs

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/csfs-dev/csfs/validator"
	yaml "go.yaml.in/yaml/v3"
)

// RootNotFoundError is returned by FindRoot and Load when no
// software-factory.yaml exists at or above the given path.
type RootNotFoundError struct{ Path string }

func (e *RootNotFoundError) Error() string {
	return "no software-factory.yaml at " + e.Path
}

// FindRoot walks up from path to find the directory holding
// software-factory.yaml, mirroring how onrise validate's default "."
// argument is resolved.
func FindRoot(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}

	dir := abs
	for {
		if _, err := os.Stat(filepath.Join(dir, "software-factory.yaml")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", &RootNotFoundError{Path: path}
		}
		dir = parent
	}
}

// Load finds the CSFS root at or above path, validates it with the pinned
// csfs validator plus the runtime's own subset rejection, and maps it into
// a Factory. onriseHome is the resolved ONRISE_HOME, used to find holdout
// suites and to reject an in-repo scenarios/ directory.
//
// Load returns exactly one of:
//   - (Factory, nil, nil, nil) — tree is valid and in-subset.
//   - (Factory{}, Errors, nil, nil) — tree is CSFS-invalid; Errors is
//     never empty.
//   - (Factory{}, nil, unsupported, nil) — tree is CSFS-valid but uses an
//     unsupported construct; unsupported is never empty.
//   - (Factory{}, nil, nil, err) — the root could not be found, or a
//     filesystem/holdout-lookup error occurred.
func Load(path, onriseHome string) (Factory, Errors, []UnsupportedError, error) {
	root, err := FindRoot(path)
	if err != nil {
		return Factory{}, nil, nil, err
	}

	verrs, err := validator.ValidateTree(root)
	if err != nil {
		return Factory{}, nil, nil, err
	}
	if len(verrs) > 0 {
		return Factory{}, translateErrors(verrs), nil, nil
	}

	data, err := os.ReadFile(filepath.Join(root, rootDocFile)) //nolint:gosec // root comes from FindRoot's own filesystem walk, not external input
	if err != nil {
		return Factory{}, nil, nil, err
	}
	doc, err := parseYAMLDocument(data)
	if err != nil {
		return Factory{}, nil, nil, err
	}

	factoryName := decodeString(mappingChild(doc, "name"))

	var unsupported []UnsupportedError
	if isRejected("in-repo scenarios/ directory") && scenariosDirExists(root) {
		unsupported = append(unsupported, scenariosInRepoError(factoryName))
	}
	unsupported = append(unsupported, unsupportedIn(root, doc)...)

	holdoutUnsupported, err := unsupportedHoldoutSuites(onriseHome, factoryName, doc)
	if err != nil {
		return Factory{}, nil, nil, err
	}
	unsupported = append(unsupported, holdoutUnsupported...)

	if len(unsupported) > 0 {
		return Factory{}, nil, unsupported, nil
	}

	factory, err := mapFactory(root, doc)
	if err != nil {
		return Factory{}, nil, nil, err
	}
	return factory, nil, nil, nil
}

// scenariosDirExists reports whether root has a scenarios/ entry
// directly under it: holdout suites belong under ONRISE_HOME instead
// (D6), never inside the repository the agent works on.
func scenariosDirExists(root string) bool {
	info, err := os.Stat(filepath.Join(root, "scenarios"))
	return err == nil && info.IsDir()
}

// pathComponentSafe reports whether s is safe to use as one path segment
// under ONRISE_HOME: non-empty, with no path separator or ".." that
// could let a factory's own name or holdout.suite (plain strings the
// schema does not otherwise constrain) escape the scenarios directory.
func pathComponentSafe(s string) bool {
	return s != "" && s != ".." && !strings.ContainsAny(s, "/\\")
}

func scenariosInRepoError(factoryName string) UnsupportedError {
	return UnsupportedError{
		File: "scenarios",
		Field: "in-repo scenarios/ directory; holdout suites belong in ONRISE_HOME/scenarios/" +
			factoryName + "/",
	}
}

// unsupportedHoldoutSuites checks every stage that declares holdout
// against ONRISE_HOME/scenarios/<factory>/<suite>/suite.yaml, regardless
// of any other subset violation already found, so a missing suite is
// always caught before a stage could run (criterion 9). suite.yaml, and
// every path component leading to it, must resolve (after symlinks) to
// a regular file that stays inside ONRISE_HOME/scenarios/<factory>/: a
// directory, a missing file, or anything reached only by a symlinked
// ancestor (the factory directory, the suite directory, or a cases
// directory) escaping that boundary is treated the same as a missing
// suite rather than read.
func unsupportedHoldoutSuites(onriseHome, factoryName string, doc *yaml.Node) ([]UnsupportedError, error) {
	stages := mappingChild(mappingChild(doc, "pipeline"), "stages")

	// Resolve only the shared ONRISE_HOME/scenarios parent, not the
	// factory directory itself: the boundary every file must stay
	// inside is this resolved parent plus the factory name taken
	// literally, so a <factory> directory that is itself a symlink is
	// caught the same way a symlinked <suite> or cases directory is,
	// instead of quietly becoming the new trusted root.
	var scenariosParentResolved string
	var scenariosParentOK bool
	if pathComponentSafe(factoryName) {
		resolved, err := filepath.EvalSymlinks(filepath.Join(onriseHome, "scenarios"))
		switch {
		case err == nil:
			scenariosParentResolved, scenariosParentOK = resolved, true
		case os.IsNotExist(err):
			// No suites at all under ONRISE_HOME yet; every
			// binding below falls through to "missing".
		default:
			return nil, err
		}
	}

	var out []UnsupportedError
	for _, name := range mappingKeys(stages) {
		holdout := mappingChild(mappingChild(stages, name), "holdout")
		if holdout == nil {
			continue
		}
		suite := decodeString(mappingChild(holdout, "suite"))

		found := false
		if scenariosParentOK && pathComponentSafe(suite) {
			factoryBoundary := filepath.Join(scenariosParentResolved, factoryName)
			suitePath := filepath.Join(factoryBoundary, suite, "suite.yaml")
			regular, err := regularFileWithinBoundary(factoryBoundary, suitePath)
			if err != nil {
				return nil, err
			}
			if regular {
				caseErrs, usable, err := unsupportedHoldoutCases(factoryBoundary, suitePath, suite)
				if err != nil {
					return nil, err
				}
				if usable {
					found = true
					out = append(out, caseErrs...)
				}
			}
		}

		if !found {
			out = append(out, UnsupportedError{
				File: rootDocFile,
				Field: fmt.Sprintf(
					"stages/%s/holdout/suite: holdout suite %q not found in ONRISE_HOME/scenarios/%s/",
					name, suite, factoryName,
				),
			})
		}
	}
	return out, nil
}

// regularFileWithinBoundary reports whether path, once every symlink in
// it is resolved, is a regular file that stays inside boundary (an
// unresolved, literal path: the comparison is against what boundary
// says, not against where boundary itself might resolve to, since
// boundary can itself be a symlinked directory under attack). A
// missing path, or one that resolves outside boundary through any
// symlinked ancestor, is reported as false rather than as an error:
// both are "not usable", for the same reason a plain missing file is.
func regularFileWithinBoundary(boundary, path string) (bool, error) {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	if resolved != boundary && !strings.HasPrefix(resolved, boundary+string(filepath.Separator)) {
		return false, nil
	}

	info, err := os.Lstat(resolved) //nolint:gosec // resolved is the fully symlink-resolved form of path, already confirmed to stay inside boundary
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	return info.Mode().IsRegular(), nil
}

// unsupportedHoldoutCases reads suitePath's cases (a list of case
// slugs; each case's own content lives in a sibling
// cases/<case>.yaml) and reports one UnsupportedError per case whose
// file is missing, not a regular file, or has no non-empty string
// command. usable is false when suitePath has no non-empty cases list
// at all (schema-invalid on its own), in which case the suite as a
// whole is not usable and errs is always nil: the caller reports the
// suite itself as missing instead.
func unsupportedHoldoutCases(factoryBoundary, suitePath, suite string) (errs []UnsupportedError, usable bool, err error) {
	data, err := os.ReadFile(suitePath) //nolint:gosec // suitePath is confirmed by regularFileWithinBoundary to be a regular file inside factoryBoundary
	if err != nil {
		return nil, false, err
	}
	suiteDoc, err := parseYAMLDocument(data)
	if err != nil {
		return nil, false, err
	}

	casesNode := mappingChild(suiteDoc, "cases")
	if casesNode == nil || casesNode.Kind != yaml.SequenceNode || len(casesNode.Content) == 0 {
		return nil, false, nil
	}
	if !isRejected("holdout cases without command") {
		return nil, true, nil
	}

	suiteDir := filepath.Dir(suitePath)
	var out []UnsupportedError
	for _, item := range casesNode.Content {
		caseName := decodeString(item)
		field := "scenarios/" + suite + "/cases/" + caseName + "/command"

		if !pathComponentSafe(caseName) {
			out = append(out, UnsupportedError{File: rootDocFile, Field: field})
			continue
		}

		casePath := filepath.Join(suiteDir, "cases", caseName+".yaml")
		regular, err := regularFileWithinBoundary(factoryBoundary, casePath)
		if err != nil {
			return nil, false, err
		}
		if !regular {
			out = append(out, UnsupportedError{File: rootDocFile, Field: field})
			continue
		}

		caseData, err := os.ReadFile(casePath) //nolint:gosec // casePath is confirmed by regularFileWithinBoundary to be a regular file inside factoryBoundary
		if err != nil {
			return nil, false, err
		}
		caseDoc, err := parseYAMLDocument(caseData)
		if err != nil {
			return nil, false, err
		}

		cmd := mappingChild(caseDoc, "command")
		if !isYAMLString(cmd) || !hasNonWhitespace(cmd.Value) {
			out = append(out, UnsupportedError{File: rootDocFile, Field: field})
		}
	}
	return out, true, nil
}

// ONRISEHome returns the ONRISE_HOME directory: the ONRISE_HOME
// environment variable if set and non-empty, otherwise "~/.onrise". It
// does not create the directory or check it exists.
func ONRISEHome() (string, error) {
	if home := os.Getenv("ONRISE_HOME"); home != "" {
		return home, nil
	}
	dir, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, ".onrise"), nil
}

// translateErrors converts the validator's own Errors (which carry a
// SchemaPath and Keyword this package's CLI line has no place for) into
// this package's Errors.
func translateErrors(verrs validator.Errors) Errors {
	errs := make(Errors, len(verrs))
	for i, v := range verrs {
		errs[i] = Error{
			File:         filepath.ToSlash(v.File),
			InstancePath: v.InstancePath,
			Message:      v.Message,
		}
	}
	return errs
}
