package srt

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestWriteSettings_PathsAndPermissions(t *testing.T) {
	home := t.TempDir()
	real := t.TempDir()
	var err error
	home, err = filepath.EvalSymlinks(home)
	if err != nil {
		t.Fatal(err)
	}
	real, err = filepath.EvalSymlinks(real)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("ONRISE_HOME", real)
	// resolveStateDir canonicalizes CLAUDE_CONFIG_DIR (EvalSymlinks after
	// creating it), which on macOS resolves /var -> /private/var; without
	// resolving this test's own expectation the same way first, the two
	// disagree there even though both are correct.
	claudeRoot, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	claude := filepath.Join(claudeRoot, "claude")
	t.Setenv("CLAUDE_CONFIG_DIR", claude)
	work := filepath.Join(home, "worktrees", "one")
	for _, p := range []string{work, filepath.Join(home, "worktrees", "two"), filepath.Join(home, "runs")} {
		if err := os.MkdirAll(p, 0700); err != nil {
			t.Fatal(err)
		}
	}
	path, err := WriteSettings(home, "one", work, []string{"api.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path) //nolint:gosec // path came from WriteSettings in this test
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Filesystem struct{ AllowWrite, AllowRead, DenyRead []string } `json:"filesystem"`
		Network    struct {
			AllowedDomains []string `json:"allowedDomains"`
		} `json:"network"`
	}
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.Filesystem.AllowWrite, []string{work, claude}) || !reflect.DeepEqual(got.Filesystem.AllowRead, []string{work}) || !reflect.DeepEqual(got.Network.AllowedDomains, []string{"api.example.com"}) {
		t.Fatalf("settings: %+v", got)
	}
	for _, p := range []string{filepath.Join(home, "scenarios"), filepath.Join(home, "keys"), filepath.Join(real, "scenarios"), filepath.Join(real, "keys"), filepath.Join(home, "worktrees")} {
		found := false
		for _, v := range got.Filesystem.DenyRead {
			if v == p {
				found = true
			}
		}
		if !found {
			t.Errorf("missing denial %s", p)
		}
	}
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatal(err)
	}
	if _, ok := raw["allowLocalBinding"]; ok {
		t.Fatal("local binding enabled")
	}
	if _, ok := raw["allowLocalPorts"]; ok {
		t.Fatal("local ports enabled")
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("settings mode %v", info.Mode())
	}
	info, err = os.Stat(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0700 {
		t.Fatalf("run mode %v", info.Mode())
	}
}

func TestWriteSettings_RequiredEmptyDenials(t *testing.T) {
	for _, tc := range []struct {
		name    string
		domains []string
	}{
		{name: "empty domains"},
		{name: "populated domains", domains: []string{"api.example.com", "git.example.com"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			real, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("ONRISE_HOME", real)
			// See the matching comment in TestWriteSettings_PathsAndPermissions:
			// resolveStateDir canonicalizes CLAUDE_CONFIG_DIR, so this
			// expectation must start from an already-resolved root too.
			stateRoot, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			state := filepath.Join(stateRoot, "claude")
			t.Setenv("CLAUDE_CONFIG_DIR", state)
			work := filepath.Join(home, "worktrees", "one")
			if err := os.MkdirAll(work, 0700); err != nil {
				t.Fatal(err)
			}
			path, err := WriteSettings(home, "one", work, tc.domains)
			if err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(path) //nolint:gosec // path came from WriteSettings in this test
			if err != nil {
				t.Fatal(err)
			}
			var raw map[string]map[string]json.RawMessage
			if err := json.Unmarshal(data, &raw); err != nil {
				t.Fatal(err)
			}
			for _, field := range []struct{ section, name string }{
				{section: "filesystem", name: "denyWrite"},
				{section: "network", name: "deniedDomains"},
			} {
				value, ok := raw[field.section][field.name]
				if !ok {
					t.Errorf("%s.%s is missing, want []", field.section, field.name)
				} else if string(value) != "[]" {
					t.Errorf("%s.%s = %s, want []", field.section, field.name, value)
				}
			}
			var got struct {
				Filesystem struct {
					AllowWrite []string `json:"allowWrite"`
					AllowRead  []string `json:"allowRead"`
					DenyRead   []string `json:"denyRead"`
				} `json:"filesystem"`
				Network struct {
					AllowedDomains []string `json:"allowedDomains"`
				} `json:"network"`
			}
			if err := json.Unmarshal(data, &got); err != nil {
				t.Fatal(err)
			}
			wantDomains := append([]string{}, tc.domains...)
			for _, list := range []struct {
				name string
				got  []string
				want []string
			}{
				{name: "filesystem.allowWrite", got: got.Filesystem.AllowWrite, want: []string{work, state}},
				{name: "filesystem.allowRead", got: got.Filesystem.AllowRead, want: []string{work}},
				{name: "filesystem.denyRead", got: got.Filesystem.DenyRead, want: []string{filepath.Join(home, "scenarios"), filepath.Join(home, "keys"), filepath.Join(real, "scenarios"), filepath.Join(real, "keys"), filepath.Join(home, "worktrees")}},
				{name: "network.allowedDomains", got: got.Network.AllowedDomains, want: wantDomains},
			} {
				if !reflect.DeepEqual(list.got, list.want) {
					t.Errorf("%s = %v, want %v", list.name, list.got, list.want)
				}
			}
		})
	}
}

func TestWriteSettings_RejectsRedirects(t *testing.T) {
	home := t.TempDir()
	var err error
	home, err = filepath.EvalSymlinks(home)
	if err != nil {
		t.Fatal(err)
	}
	work := filepath.Join(home, "worktrees", "one")
	if err := os.MkdirAll(work, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := WriteSettings(home, "../two", work, nil); err == nil {
		t.Fatal("traversal accepted")
	}
	if _, err := WriteSettings(home, "one", t.TempDir(), nil); err == nil {
		t.Fatal("outside worktree accepted")
	}
	if err := os.MkdirAll(filepath.Join(home, "runs"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(home, "runs", "one")); err != nil {
		t.Fatal(err)
	}
	if _, err := WriteSettings(home, "one", work, nil); err == nil {
		t.Fatal("run symlink accepted")
	}
}

// TestResolveStateDir_ResolvesMissingDirUnderSymlinkedParent is a
// factory#99 review-round-1 regression test: when CLAUDE_CONFIG_DIR's
// leaf directory doesn't exist yet but a parent path component is a
// symlink, resolveStateDir must still return the canonical path under
// the symlink's real target, not the unresolved symlinked path --
// otherwise the sandbox policy and the CLAUDE_CODE_TMPDIR directory
// created under it would be anchored to a path a symlinked ancestor
// could redirect.
func TestResolveStateDir_ResolvesMissingDirUnderSymlinkedParent(t *testing.T) {
	target, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	parent := t.TempDir()
	link := filepath.Join(parent, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(link, "state") // leaf missing; "link" is a symlink
	t.Setenv("CLAUDE_CONFIG_DIR", cfg)

	got, err := resolveStateDir()
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(target, "state")
	if got != want {
		t.Fatalf("resolveStateDir: got %q, want canonical %q (not the unresolved symlinked path)", got, want)
	}
	if info, err := os.Stat(got); err != nil || !info.IsDir() {
		t.Fatalf("resolveStateDir did not create the directory: %v", err)
	}
}

// TestResolveStateDir_FailsClosedWhenUnresolvable is the negative
// counterpart: if the configured state dir cannot be created or
// resolved at all, resolveStateDir must return an error rather than
// silently falling back to an unresolved path.
func TestResolveStateDir_FailsClosedWhenUnresolvable(t *testing.T) {
	blocker := filepath.Join(t.TempDir(), "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(blocker, "state") // "blocker" is a file: MkdirAll through it must fail
	t.Setenv("CLAUDE_CONFIG_DIR", cfg)

	if _, err := resolveStateDir(); err == nil {
		t.Fatal("resolveStateDir: expected an error when the state dir cannot be created/resolved, got nil")
	}
}
