package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"go.yaml.in/yaml/v3"
)

func TestLoad_CreatesDefaultsWhenMissing(t *testing.T) {
	dir := t.TempDir()

	store, err := Load(WithHome(dir))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	theme, err := store.Theme()
	if err != nil {
		t.Fatalf("Theme: %v", err)
	}
	if theme.ID != ThemeOnrise || theme.Mode != ModeSystem {
		t.Errorf("Theme = %+v, want {ID: %q, Mode: %q}", theme, ThemeOnrise, ModeSystem)
	}

	if _, err := os.Stat(filepath.Join(dir, "config.yaml")); err != nil {
		t.Errorf("config.yaml not created: %v", err)
	}
}

func TestLoad_ReadsExistingConfig(t *testing.T) {
	dir := t.TempDir()
	seed := []byte("theme:\n  id: onrise\n  mode: dark\n")
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), seed, 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	store, err := Load(WithHome(dir))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	theme, err := store.Theme()
	if err != nil {
		t.Fatalf("Theme: %v", err)
	}
	if theme.ID != ThemeOnrise || theme.Mode != ModeDark {
		t.Errorf("Theme = %+v, want {ID: %q, Mode: %q}", theme, ThemeOnrise, ModeDark)
	}

	got, err := os.ReadFile(filepath.Join(dir, "config.yaml")) //nolint:gosec // test-only: path built from t.TempDir(), no attacker-controlled input
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if string(got) != string(seed) {
		t.Errorf("config.yaml was overwritten: got %q, want %q", got, seed)
	}
}

func TestLoad_ParseErrorNamesFileAndWraps(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte("theme: [not-a-mapping"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	_, err := Load(WithHome(dir))
	if err == nil {
		t.Fatal("Load: want error, got nil")
	}
	if !strings.Contains(err.Error(), path) {
		t.Errorf("Load error %q does not name file path %q", err.Error(), path)
	}
	if errors.Unwrap(err) == nil {
		t.Errorf("Load error %v does not wrap an underlying error", err)
	}
}

func TestConfigFile_Permissions(t *testing.T) {
	dir := t.TempDir()

	if _, err := Load(WithHome(dir)); err != nil {
		t.Fatalf("Load: %v", err)
	}

	homeInfo, err := os.Stat(dir)
	if err != nil {
		t.Fatalf("Stat home: %v", err)
	}
	if perm := homeInfo.Mode().Perm(); perm != 0o700 {
		t.Errorf("home dir perm = %o, want %o", perm, 0o700)
	}

	fileInfo, err := os.Stat(filepath.Join(dir, "config.yaml"))
	if err != nil {
		t.Fatalf("Stat config.yaml: %v", err)
	}
	if perm := fileInfo.Mode().Perm(); perm != 0o600 {
		t.Errorf("config.yaml perm = %o, want %o", perm, 0o600)
	}
}

func TestStore_SetTheme_RejectsUnknownThemeID(t *testing.T) {
	dir := t.TempDir()
	store, err := Load(WithHome(dir))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	path := filepath.Join(dir, "config.yaml")
	before, err := os.ReadFile(path) //nolint:gosec // test-only: path built from t.TempDir(), no attacker-controlled input
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}

	err = store.SetTheme(Theme{ID: "nonexistent", Mode: ModeDark})
	if !errors.Is(err, ErrUnknownTheme) {
		t.Fatalf("SetTheme error = %v, want wrapping %v", err, ErrUnknownTheme)
	}

	after, err := os.ReadFile(path) //nolint:gosec // test-only: path built from t.TempDir(), no attacker-controlled input
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if string(after) != string(before) {
		t.Errorf("config.yaml changed: before %q, after %q", before, after)
	}
}

func TestStore_SetTheme_RejectsUnknownMode(t *testing.T) {
	dir := t.TempDir()
	store, err := Load(WithHome(dir))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	path := filepath.Join(dir, "config.yaml")
	before, err := os.ReadFile(path) //nolint:gosec // test-only: path built from t.TempDir(), no attacker-controlled input
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}

	err = store.SetTheme(Theme{ID: ThemeOnrise, Mode: "nonexistent"})
	if !errors.Is(err, ErrUnknownMode) {
		t.Fatalf("SetTheme error = %v, want wrapping %v", err, ErrUnknownMode)
	}

	after, err := os.ReadFile(path) //nolint:gosec // test-only: path built from t.TempDir(), no attacker-controlled input
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if string(after) != string(before) {
		t.Errorf("config.yaml changed: before %q, after %q", before, after)
	}
}

func TestStore_SetTheme_PersistsAndTheme_ReadsItBack(t *testing.T) {
	dir := t.TempDir()
	store, err := Load(WithHome(dir))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	want := Theme{ID: ThemeOnrise, Mode: ModeDark}
	if err := store.SetTheme(want); err != nil {
		t.Fatalf("SetTheme: %v", err)
	}

	got, err := store.Theme()
	if err != nil {
		t.Fatalf("Theme: %v", err)
	}
	if got != want {
		t.Errorf("Theme = %+v, want %+v", got, want)
	}
}

func TestStore_ConcurrentSetTheme_RaceSafe(t *testing.T) {
	dir := t.TempDir()
	store, err := Load(WithHome(dir))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	modes := []string{ModeLight, ModeDark, ModeSystem}
	const n = 20

	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(mode string) {
			defer wg.Done()
			if err := store.SetTheme(Theme{ID: ThemeOnrise, Mode: mode}); err != nil {
				t.Errorf("SetTheme: %v", err)
			}
		}(modes[i%len(modes)])
	}
	wg.Wait()

	data, err := os.ReadFile(filepath.Join(dir, "config.yaml")) //nolint:gosec // test-only: path built from t.TempDir(), no attacker-controlled input
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	var cfg Config
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		t.Fatalf("config.yaml did not parse as valid YAML: %v\ncontent: %s", err, data)
	}
	if cfg.Theme.ID != ThemeOnrise {
		t.Errorf("Theme.ID = %q, want %q", cfg.Theme.ID, ThemeOnrise)
	}
	found := false
	for _, m := range modes {
		if cfg.Theme.Mode == m {
			found = true
		}
	}
	if !found {
		t.Errorf("Theme.Mode = %q, want one of %v", cfg.Theme.Mode, modes)
	}
}

func TestStore_SetTheme_FailureBeforeRenameLeavesPreviousValue(t *testing.T) {
	dir := t.TempDir()

	store, err := Load(WithHome(dir))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if err := store.SetTheme(Theme{ID: ThemeOnrise, Mode: ModeLight}); err != nil {
		t.Fatalf("SetTheme (seed): %v", err)
	}

	hookErr := errors.New("injected rename failure")
	failing, err := Load(WithHome(dir), withBeforeRenameHook(func() error { return hookErr }))
	if err != nil {
		t.Fatalf("Load (failing): %v", err)
	}

	err = failing.SetTheme(Theme{ID: ThemeOnrise, Mode: ModeDark})
	if !errors.Is(err, hookErr) {
		t.Fatalf("SetTheme error = %v, want wrapping %v", err, hookErr)
	}

	fresh, err := Load(WithHome(dir))
	if err != nil {
		t.Fatalf("Load (fresh): %v", err)
	}
	theme, err := fresh.Theme()
	if err != nil {
		t.Fatalf("Theme: %v", err)
	}
	if theme.Mode != ModeLight {
		t.Errorf("Theme.Mode = %q, want %q (previous value preserved)", theme.Mode, ModeLight)
	}
}

// TestStore_SetTheme_ReadWhilePausedBeforeRenameSeesOnlyWholeValues is
// TestAtomicWriteFile_ReadWhilePausedBeforeRenameSeesOnlyWholeValues'
// counterpart one layer up: it pauses a real SetTheme call just before
// its rename (via the same withBeforeRenameHook seam, wired through a
// *Store this time) and, while paused, reads config.yaml directly
// (bypassing both the paused Store's and any other Store's in-memory
// state) to assert the file is still byte-for-byte the previous
// complete theme, never partially written. Synchronized with
// channels, not sleeps.
func TestStore_SetTheme_ReadWhilePausedBeforeRenameSeesOnlyWholeValues(t *testing.T) {
	dir := t.TempDir()

	seed, err := Load(WithHome(dir))
	if err != nil {
		t.Fatalf("Load (seed): %v", err)
	}
	if err := seed.SetTheme(Theme{ID: ThemeOnrise, Mode: ModeLight}); err != nil {
		t.Fatalf("SetTheme (seed): %v", err)
	}

	paused := make(chan struct{})
	release := make(chan struct{})
	hook := func() error {
		close(paused)
		<-release
		return nil
	}

	hooked, err := Load(WithHome(dir), withBeforeRenameHook(hook))
	if err != nil {
		t.Fatalf("Load (hooked): %v", err)
	}

	errCh := make(chan error, 1)
	go func() {
		errCh <- hooked.SetTheme(Theme{ID: ThemeOnrise, Mode: ModeDark})
	}()

	<-paused // the writer has written+synced+closed the temp file and is now blocked just before the rename

	path := filepath.Join(dir, configFileName)
	duringWrite, rferr := os.ReadFile(path) //nolint:gosec // test-only: path built from t.TempDir(), no attacker-controlled input
	if rferr != nil {
		t.Fatalf("ReadFile (during write): %v", rferr)
	}
	var duringCfg Config
	if err := yaml.Unmarshal(duringWrite, &duringCfg); err != nil {
		t.Fatalf("config.yaml did not parse as valid YAML while paused before rename: %v\ncontent: %s", err, duringWrite)
	}
	if duringCfg.Theme.Mode != ModeLight {
		t.Errorf("Theme.Mode while paused before rename = %q, want unchanged previous value %q", duringCfg.Theme.Mode, ModeLight)
	}

	close(release)
	if err := <-errCh; err != nil {
		t.Fatalf("SetTheme: %v", err)
	}

	final, err := hooked.Theme()
	if err != nil {
		t.Fatalf("Theme: %v", err)
	}
	if final.Mode != ModeDark {
		t.Errorf("Theme.Mode after write = %q, want new value %q", final.Mode, ModeDark)
	}
}

func TestLoad_ExecutorSandboxDefaultsToZero(t *testing.T) {
	dir := t.TempDir()

	store, err := Load(WithHome(dir))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	got, err := store.ExecutorSandbox()
	if err != nil {
		t.Fatalf("ExecutorSandbox: %v", err)
	}
	if got != 0 {
		t.Errorf("ExecutorSandbox = %d, want 0 (absent executor.sandbox)", got)
	}
}

func TestLoad_ExecutorSandboxAcceptsZeroOneTwo(t *testing.T) {
	for _, level := range []int{0, 1, 2} {
		t.Run(fmt.Sprintf("level=%d", level), func(t *testing.T) {
			dir := t.TempDir()
			seed := []byte(fmt.Sprintf("executor:\n  sandbox: %d\n", level))
			if err := os.WriteFile(filepath.Join(dir, "config.yaml"), seed, 0o600); err != nil {
				t.Fatalf("WriteFile: %v", err)
			}

			store, err := Load(WithHome(dir))
			if err != nil {
				t.Fatalf("Load: %v", err)
			}

			got, err := store.ExecutorSandbox()
			if err != nil {
				t.Fatalf("ExecutorSandbox: %v", err)
			}
			if got != level {
				t.Errorf("ExecutorSandbox = %d, want %d", got, level)
			}
		})
	}
}

// badSandboxYAMLs are the executor.sandbox shapes AC2 (and the
// explicit-null/empty follow-up) name as invalid: a quoted string, a
// float, an out-of-range int, and an explicitly present null or empty
// value. An absent executor.sandbox key is handled separately (it
// means 0, not an error) by TestLoad_ExecutorSandboxDefaultsToZero.
var badSandboxYAMLs = map[string]string{
	"quoted string": "executor:\n  sandbox: \"1\"\n",
	"float":         "executor:\n  sandbox: 1.5\n",
	"negative":      "executor:\n  sandbox: -1\n",
	"out of range":  "executor:\n  sandbox: 3\n",
	"explicit null": "executor:\n  sandbox: null\n",
	"tilde null":    "executor:\n  sandbox: ~\n",
	"empty value":   "executor:\n  sandbox:\n",
}

// badExecutorBlockYAMLs are executor-block shapes the round-2 review
// flagged as a regression in ExecutorConfig.UnmarshalYAML: a
// non-mapping executor value, and a duplicate sandbox key. Neither
// produces ErrInvalidSandbox -- they are generic YAML decode errors,
// exactly as every other malformed config.yaml already fails -- so
// they get their own table rather than badSandboxYAMLs, which asserts
// the "0, 1, 2" wording specific to a rejected sandbox value.
var badExecutorBlockYAMLs = map[string]string{
	"non-mapping sequence": "executor: []\n",
	"non-mapping string":   "executor: \"bad\"\n",
	"duplicate sandbox key": "executor:\n" +
		"  sandbox: 0\n" +
		"  sandbox: 3\n",
}

func TestLoad_InvalidExecutorSandbox_NamesFileKeyAndAllowedValues(t *testing.T) {
	for name, seed := range badSandboxYAMLs {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "config.yaml")
			if err := os.WriteFile(path, []byte(seed), 0o600); err != nil {
				t.Fatalf("WriteFile: %v", err)
			}

			_, err := Load(WithHome(dir))
			if err == nil {
				t.Fatal("Load: want error, got nil")
			}
			if !errors.Is(err, ErrInvalidSandbox) {
				t.Errorf("Load error = %v, want errors.Is(err, ErrInvalidSandbox)", err)
			}
			got := err.Error()
			for _, want := range []string{path, "executor.sandbox", "0, 1, 2"} {
				if !strings.Contains(got, want) {
					t.Errorf("Load error = %q, want it to contain %q", got, want)
				}
			}
		})
	}
}

func TestLoad_CheckExecutorSandbox_InvalidValueNamesFileKeyAndAllowedValues(t *testing.T) {
	for name, seed := range badSandboxYAMLs {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "config.yaml")
			if err := os.WriteFile(path, []byte(seed), 0o600); err != nil {
				t.Fatalf("WriteFile: %v", err)
			}

			err := CheckExecutorSandbox(WithHome(dir))
			if err == nil {
				t.Fatal("CheckExecutorSandbox: want error, got nil")
			}
			if !errors.Is(err, ErrInvalidSandbox) {
				t.Errorf("CheckExecutorSandbox error = %v, want errors.Is(err, ErrInvalidSandbox)", err)
			}
			got := err.Error()
			for _, want := range []string{path, "executor.sandbox", "0, 1, 2"} {
				if !strings.Contains(got, want) {
					t.Errorf("CheckExecutorSandbox error = %q, want it to contain %q", got, want)
				}
			}
		})
	}
}

// TestLoad_InvalidExecutorBlock_NamesFilePath covers the round-2
// review fix: a non-mapping executor value, or a duplicate sandbox
// key, must still be rejected -- ExecutorConfig.UnmarshalYAML must not
// silently succeed on either just because it added its own null
// pre-check.
func TestLoad_InvalidExecutorBlock_NamesFilePath(t *testing.T) {
	for name, seed := range badExecutorBlockYAMLs {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "config.yaml")
			if err := os.WriteFile(path, []byte(seed), 0o600); err != nil {
				t.Fatalf("WriteFile: %v", err)
			}

			_, err := Load(WithHome(dir))
			if err == nil {
				t.Fatal("Load: want error, got nil")
			}
			if !strings.Contains(err.Error(), path) {
				t.Errorf("Load error = %q, want it to contain the config path %q", err.Error(), path)
			}
		})
	}
}

// TestLoad_CheckExecutorSandbox_InvalidExecutorBlock_NamesFilePath is
// TestLoad_InvalidExecutorBlock_NamesFilePath's CheckExecutorSandbox
// counterpart.
func TestLoad_CheckExecutorSandbox_InvalidExecutorBlock_NamesFilePath(t *testing.T) {
	for name, seed := range badExecutorBlockYAMLs {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "config.yaml")
			if err := os.WriteFile(path, []byte(seed), 0o600); err != nil {
				t.Fatalf("WriteFile: %v", err)
			}

			err := CheckExecutorSandbox(WithHome(dir))
			if err == nil {
				t.Fatal("CheckExecutorSandbox: want error, got nil")
			}
			if !strings.Contains(err.Error(), path) {
				t.Errorf("CheckExecutorSandbox error = %q, want it to contain the config path %q", err.Error(), path)
			}
		})
	}
}

func TestCheckExecutorSandbox_AbsentConfigReturnsNilWithoutCreatingAnything(t *testing.T) {
	dir := t.TempDir()

	if err := CheckExecutorSandbox(WithHome(dir)); err != nil {
		t.Fatalf("CheckExecutorSandbox: %v, want nil", err)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != 0 {
		t.Errorf("dir has %d entries after CheckExecutorSandbox, want 0 (nothing created): %v", len(entries), entries)
	}
}

func TestCheckExecutorSandbox_ValidValueReturnsNil(t *testing.T) {
	for _, level := range []int{0, 1, 2} {
		t.Run(fmt.Sprintf("level=%d", level), func(t *testing.T) {
			dir := t.TempDir()
			seed := []byte(fmt.Sprintf("executor:\n  sandbox: %d\n", level))
			if err := os.WriteFile(filepath.Join(dir, "config.yaml"), seed, 0o600); err != nil {
				t.Fatalf("WriteFile: %v", err)
			}

			if err := CheckExecutorSandbox(WithHome(dir)); err != nil {
				t.Errorf("CheckExecutorSandbox: %v, want nil", err)
			}
		})
	}
}
