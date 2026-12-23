package scenario

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/csfs-dev/csfs/validator"
	yaml "go.yaml.in/yaml/v3"
)

// ErrSuiteNotFound is wrapped into the error Evaluate returns when
// ONRISE_HOME/scenarios/<factory>/<suite>/suite.yaml, or a directory
// leading to it, does not exist or is not a readable regular file.
var ErrSuiteNotFound = errors.New("scenario: holdout suite not found")

// ErrSuiteInvalid is wrapped into the error Evaluate returns when the
// csfs validator reports a schema error for suite.yaml or a listed
// case file, or when a listed case's command is missing or blank
// (allowed by the schema, rejected by this package).
var ErrSuiteInvalid = errors.New("scenario: holdout suite failed validation")

// ErrCaseNotFound is wrapped into the error Evaluate returns when a
// case name listed in suite.yaml's cases has no corresponding, readable
// cases/<case>.yaml.
var ErrCaseNotFound = errors.New("scenario: holdout case not found")

// parsedCase is one case this package can run, extracted from a
// validated suite read.
type parsedCase struct {
	id      string
	command string
}

// rawSuite extracts the two fields readSuite needs from suite.yaml's
// raw YAML, independently of schema validation: cases, to know which
// case files to copy and validate, and minSatisfaction, trusted only
// once validation has passed.
type rawSuite struct {
	Cases           []string `yaml:"cases"`
	MinSatisfaction float64  `yaml:"minSatisfaction"`
}

// rawCase extracts the one field readSuite needs from a case's raw
// YAML after schema validation has passed: its command.
type rawCase struct {
	Command string `yaml:"command"`
}

// permFix is one path readSuite found with wider-than-required
// permissions, collected so every fix in one suite read is reported
// in exactly one aggregated warning (AC9).
type permFix struct {
	path string
	mode os.FileMode
}

// readSuite reads and validates the holdout suite named by factory
// and suite under ONRISE_HOME (root), returning every listed case
// usable to run plus the suite's own minSatisfaction. root is
// resolved and symlink-checked the same way ONRISE_HOME's scenarios
// subtree is everywhere else in this package (AC1, AC8, AC9, AC11).
func readSuite(root, factory, suite string, logger *slog.Logger) (cases []parsedCase, minSatisfaction float64, err error) {
	if err := validateComponent(factory); err != nil {
		return nil, 0, err
	}
	if err := validateComponent(suite); err != nil {
		return nil, 0, err
	}

	resolvedRoot, rerr := filepath.EvalSymlinks(root)
	if rerr != nil {
		if os.IsNotExist(rerr) {
			return nil, 0, fmt.Errorf("scenario: ONRISE_HOME %s: %w", root, ErrSuiteNotFound)
		}
		return nil, 0, fmt.Errorf("scenario: resolve %s: %w", root, rerr)
	}
	scenariosPath := filepath.Join(resolvedRoot, "scenarios")
	resolvedScenarios, rerr := filepath.EvalSymlinks(scenariosPath)
	if rerr != nil {
		if os.IsNotExist(rerr) {
			return nil, 0, fmt.Errorf("scenario: %s: %w", scenariosPath, ErrSuiteNotFound)
		}
		return nil, 0, fmt.Errorf("scenario: resolve %s: %w", scenariosPath, rerr)
	}

	scenariosRoot, rerr := os.OpenRoot(resolvedScenarios)
	if rerr != nil {
		return nil, 0, fmt.Errorf("scenario: open scenarios root %s: %w", resolvedScenarios, rerr)
	}
	defer func() { _ = scenariosRoot.Close() }()

	return readSuiteFromRoot(scenariosRoot, factory, suite, logger)
}

// lstatNoSymlink Lstats name under root and refuses it as
// ErrInvalidName if it is a symlink, following neither its own name
// nor any intermediate component's. Callers Lstat each path component
// one at a time (factory, then factory/suite, then
// factory/suite/cases, ...) because Root.Lstat on a multi-component
// name only reports the last component's own symlink-ness.
func lstatNoSymlink(root *os.Root, name string) (os.FileInfo, error) {
	info, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("scenario: %s is a symlink: %w", name, ErrInvalidName)
	}
	return info, nil
}

func readSuiteFromRoot(scenariosRoot *os.Root, factory, suite string, logger *slog.Logger) (cases []parsedCase, minSatisfaction float64, err error) {
	var fixes []permFix

	factoryPath := factory
	factoryInfo, ferr := lstatNoSymlink(scenariosRoot, factoryPath)
	if ferr != nil {
		if errors.Is(ferr, ErrInvalidName) {
			return nil, 0, ferr
		}
		if os.IsNotExist(ferr) {
			return nil, 0, fmt.Errorf("scenario: factory %s not found: %w", factory, ErrSuiteNotFound)
		}
		return nil, 0, fmt.Errorf("scenario: lstat %s: %w", factoryPath, ferr)
	}
	if !factoryInfo.IsDir() {
		return nil, 0, fmt.Errorf("scenario: %s is not a directory: %w", factoryPath, ErrSuiteNotFound)
	}

	suitePath := filepath.Join(factory, suite)
	suiteDirInfo, serr := lstatNoSymlink(scenariosRoot, suitePath)
	if serr != nil {
		if errors.Is(serr, ErrInvalidName) {
			return nil, 0, serr
		}
		if os.IsNotExist(serr) {
			return nil, 0, fmt.Errorf("scenario: suite %s not found: %w", suite, ErrSuiteNotFound)
		}
		return nil, 0, fmt.Errorf("scenario: lstat %s: %w", suitePath, serr)
	}
	if !suiteDirInfo.IsDir() {
		return nil, 0, fmt.Errorf("scenario: %s is not a directory: %w", suitePath, ErrSuiteNotFound)
	}
	if perm := suiteDirInfo.Mode().Perm(); perm&^0o700 != 0 {
		fixes = append(fixes, permFix{path: suitePath, mode: 0o700})
	}

	casesDirPath := filepath.Join(factory, suite, "cases")
	casesDirInfo, cerr := lstatNoSymlink(scenariosRoot, casesDirPath)
	if cerr != nil {
		if errors.Is(cerr, ErrInvalidName) {
			return nil, 0, cerr
		}
		if os.IsNotExist(cerr) {
			return nil, 0, fmt.Errorf("scenario: cases directory for suite %s not found: %w", suite, ErrSuiteNotFound)
		}
		return nil, 0, fmt.Errorf("scenario: lstat %s: %w", casesDirPath, cerr)
	}
	if !casesDirInfo.IsDir() {
		return nil, 0, fmt.Errorf("scenario: %s is not a directory: %w", casesDirPath, ErrSuiteNotFound)
	}
	if perm := casesDirInfo.Mode().Perm(); perm&^0o700 != 0 {
		fixes = append(fixes, permFix{path: casesDirPath, mode: 0o700})
	}

	suiteYAMLPath := filepath.Join(factory, suite, "suite.yaml")
	suiteYAMLInfo, yerr := lstatNoSymlink(scenariosRoot, suiteYAMLPath)
	if yerr != nil {
		if errors.Is(yerr, ErrInvalidName) {
			return nil, 0, yerr
		}
		if os.IsNotExist(yerr) {
			return nil, 0, fmt.Errorf("scenario: %s not found: %w", suiteYAMLPath, ErrSuiteNotFound)
		}
		return nil, 0, fmt.Errorf("scenario: lstat %s: %w", suiteYAMLPath, yerr)
	}
	if !suiteYAMLInfo.Mode().IsRegular() {
		return nil, 0, fmt.Errorf("scenario: %s is not a regular file: %w", suiteYAMLPath, ErrSuiteNotFound)
	}
	if perm := suiteYAMLInfo.Mode().Perm(); perm&^0o600 != 0 {
		fixes = append(fixes, permFix{path: suiteYAMLPath, mode: 0o600})
	}

	suiteBytes, rerr := scenariosRoot.ReadFile(suiteYAMLPath)
	if rerr != nil {
		return nil, 0, fmt.Errorf("scenario: %s not found: %w", suiteYAMLPath, ErrSuiteNotFound)
	}

	var raw rawSuite
	_ = yaml.Unmarshal(suiteBytes, &raw) // a parse failure leaves raw.Cases empty; validation below reports what is wrong with suite.yaml itself

	suffix, rerr := randomCheckSuffix()
	if rerr != nil {
		return nil, 0, fmt.Errorf("scenario: generate validation directory name: %w", rerr)
	}
	checkName := ".check-" + suffix
	checkSuiteDir := filepath.Join(checkName, "scenarios", suite)
	if err := scenariosRoot.MkdirAll(checkSuiteDir, 0o700); err != nil {
		return nil, 0, fmt.Errorf("scenario: create validation directory %s: %w", checkSuiteDir, err)
	}
	defer func() {
		if rmErr := scenariosRoot.RemoveAll(checkName); rmErr != nil {
			err = errors.Join(err, fmt.Errorf("scenario: remove validation copy %s: %w", checkName, rmErr))
			cases, minSatisfaction = nil, 0
		}
	}()

	if err := scenariosRoot.WriteFile(filepath.Join(checkSuiteDir, "suite.yaml"), suiteBytes, 0o600); err != nil {
		return nil, 0, fmt.Errorf("scenario: write validation copy of suite.yaml: %w", err)
	}

	type copiedCase struct {
		id   string
		data []byte
	}
	var copied []copiedCase
	if len(raw.Cases) > 0 {
		checkCasesDir := filepath.Join(checkSuiteDir, "cases")
		if err := scenariosRoot.MkdirAll(checkCasesDir, 0o700); err != nil {
			return nil, 0, fmt.Errorf("scenario: create validation cases directory %s: %w", checkCasesDir, err)
		}
		for _, caseName := range raw.Cases {
			if err := validateComponent(caseName); err != nil {
				return nil, 0, err
			}

			caseFileName := caseName + ".yaml"
			casePath := filepath.Join(factory, suite, "cases", caseFileName)
			caseInfo, lerr := lstatNoSymlink(scenariosRoot, casePath)
			if lerr != nil {
				if errors.Is(lerr, ErrInvalidName) {
					return nil, 0, lerr
				}
				return nil, 0, fmt.Errorf("scenario: case %s: %w", caseName, ErrCaseNotFound)
			}
			if !caseInfo.Mode().IsRegular() {
				return nil, 0, fmt.Errorf("scenario: case %s is not a regular file: %w", caseName, ErrCaseNotFound)
			}
			if perm := caseInfo.Mode().Perm(); perm&^0o600 != 0 {
				fixes = append(fixes, permFix{path: casePath, mode: 0o600})
			}

			caseBytes, rerr := scenariosRoot.ReadFile(casePath)
			if rerr != nil {
				return nil, 0, fmt.Errorf("scenario: case %s: %w", caseName, ErrCaseNotFound)
			}

			if err := scenariosRoot.WriteFile(filepath.Join(checkCasesDir, caseFileName), caseBytes, 0o600); err != nil {
				return nil, 0, fmt.Errorf("scenario: write validation copy of case %s: %w", caseName, err)
			}
			copied = append(copied, copiedCase{id: caseName, data: caseBytes})
		}
	}

	checkTreeRoot := filepath.Join(scenariosRoot.Name(), checkName)
	verrs, verr := validator.ValidateTree(checkTreeRoot)
	if verr != nil {
		return nil, 0, fmt.Errorf("scenario: validate suite %s: %w", suite, verr)
	}
	if len(verrs) > 0 {
		return nil, 0, fmt.Errorf("scenario: suite %s: %w: %w", suite, verrs, ErrSuiteInvalid)
	}

	parsed := make([]parsedCase, 0, len(copied))
	for _, c := range copied {
		var rc rawCase
		if err := yaml.Unmarshal(c.data, &rc); err != nil {
			return nil, 0, fmt.Errorf("scenario: case %s: parse command: %w: %w", c.id, err, ErrSuiteInvalid)
		}
		command := trimSpace(rc.Command)
		if command == "" {
			return nil, 0, fmt.Errorf("scenario: case %s has no command: %w", c.id, ErrSuiteInvalid)
		}
		parsed = append(parsed, parsedCase{id: c.id, command: rc.Command})
	}

	if len(fixes) > 0 {
		paths := make([]string, len(fixes))
		for i, f := range fixes {
			paths[i] = f.path
			if err := scenariosRoot.Chmod(f.path, f.mode); err != nil { //nolint:gosec // f.mode is this path's own target mode (0700 dir / 0600 file), not world-writable
				return nil, 0, fmt.Errorf("scenario: chmod %s: %w", f.path, err)
			}
		}
		logger.Warn("tightening holdout suite permissions", "paths", paths)
	}

	return parsed, raw.MinSatisfaction, nil
}

// randomCheckSuffix returns 16 random hex characters for a private
// validation directory name, unique enough that a caller running
// Evaluate concurrently for the same suite never collides.
func randomCheckSuffix() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// trimSpace reports s with its ASCII leading/trailing whitespace
// removed, enough to tell a blank command from a real one without
// pulling in strings just for this.
func trimSpace(s string) string {
	start := 0
	for start < len(s) && isSpace(s[start]) {
		start++
	}
	end := len(s)
	for end > start && isSpace(s[end-1]) {
		end--
	}
	return s[start:end]
}

func isSpace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r'
}
