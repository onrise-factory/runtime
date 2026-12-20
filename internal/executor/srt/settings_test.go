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
	claude := filepath.Join(t.TempDir(), "claude")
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
