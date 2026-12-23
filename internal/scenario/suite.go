package scenario

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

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

// readSuite reads and validates the holdout suite named by factory
// and suite under ONRISE_HOME (root), returning every listed case
// usable to run plus the suite's own minSatisfaction.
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

// checkEntry Lstats name under root (refusing a symlink as
// ErrInvalidName) and requires it be a directory (wantDir) or a
// regular file; a missing, wrong-typed or otherwise unreadable entry
// is wrapped as notFoundErr. It reports whether the entry's own
// permissions are wider than mode, without changing them.
func checkEntry(root *os.Root, name string, wantDir bool, mode os.FileMode, notFoundErr error) (needsFix bool, err error) {
	info, err := lstatNoSymlink(root, name)
	if err != nil {
		if errors.Is(err, ErrInvalidName) {
			return false, err
		}
		return false, fmt.Errorf("scenario: %s: %w", name, notFoundErr)
	}
	ok := info.IsDir()
	if !wantDir {
		ok = info.Mode().IsRegular()
	}
	if !ok {
		return false, fmt.Errorf("scenario: %s: %w", name, notFoundErr)
	}
	return info.Mode().Perm()&^mode != 0, nil
}

func readSuiteFromRoot(scenariosRoot *os.Root, factory, suite string, logger *slog.Logger) (cases []parsedCase, minSatisfaction float64, err error) {
	// Every entry found wider than required is tightened the moment
	// it is checked, not deferred until validation succeeds: an
	// invalid suite, or one with a missing case, must not keep wide
	// permissions just because the read goes on to fail. All of them
	// are still reported in exactly one aggregated warning, logged
	// here on every return path (success or failure) rather than
	// only on a clean one.
	var tightened []string
	defer func() {
		if len(tightened) > 0 {
			logger.Warn("tightening holdout suite permissions", "paths", tightened)
		}
	}()
	tighten := func(path string, mode os.FileMode, needsFix bool) error {
		if !needsFix {
			return nil
		}
		if err := scenariosRoot.Chmod(path, mode); err != nil { //nolint:gosec // mode is this path's own target mode (0700 dir / 0600 file), not world-writable
			return fmt.Errorf("scenario: chmod %s: %w", path, err)
		}
		tightened = append(tightened, path)
		return nil
	}

	// The factory directory's own permissions are never tightened:
	// only the suite directory, cases directory, suite.yaml and each
	// listed case file are.
	if _, err := checkEntry(scenariosRoot, factory, true, 0o700, ErrSuiteNotFound); err != nil {
		return nil, 0, err
	}

	suitePath := filepath.Join(factory, suite)
	fix, err := checkEntry(scenariosRoot, suitePath, true, 0o700, ErrSuiteNotFound)
	if err != nil {
		return nil, 0, err
	}
	if err := tighten(suitePath, 0o700, fix); err != nil {
		return nil, 0, err
	}

	casesDirPath := filepath.Join(suitePath, "cases")
	fix, err = checkEntry(scenariosRoot, casesDirPath, true, 0o700, ErrSuiteNotFound)
	if err != nil {
		return nil, 0, err
	}
	if err := tighten(casesDirPath, 0o700, fix); err != nil {
		return nil, 0, err
	}

	suiteYAMLPath := filepath.Join(suitePath, "suite.yaml")
	fix, err = checkEntry(scenariosRoot, suiteYAMLPath, false, 0o600, ErrSuiteNotFound)
	if err != nil {
		return nil, 0, err
	}
	if err := tighten(suiteYAMLPath, 0o600, fix); err != nil {
		return nil, 0, err
	}

	suiteBytes, rerr := scenariosRoot.ReadFile(suiteYAMLPath)
	if rerr != nil {
		return nil, 0, fmt.Errorf("scenario: %s: %w", suiteYAMLPath, ErrSuiteNotFound)
	}

	var raw rawSuite
	_ = yaml.Unmarshal(suiteBytes, &raw) // a parse failure leaves raw.Cases empty; validation below reports what is wrong with suite.yaml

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
			casePath := filepath.Join(casesDirPath, caseFileName)
			fix, err := checkEntry(scenariosRoot, casePath, false, 0o600, ErrCaseNotFound)
			if err != nil {
				return nil, 0, err
			}
			if err := tighten(casePath, 0o600, fix); err != nil {
				return nil, 0, err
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
		if strings.TrimSpace(rc.Command) == "" {
			return nil, 0, fmt.Errorf("scenario: case %s has no command: %w", c.id, ErrSuiteInvalid)
		}
		parsed = append(parsed, parsedCase{id: c.id, command: rc.Command})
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
