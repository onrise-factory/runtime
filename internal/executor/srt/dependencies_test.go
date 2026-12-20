package srt

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func fakeTools(t *testing.T, missing, version string) {
	t.Helper()
	dir := t.TempDir()
	tools := []string{"srt", "node", "bwrap", "socat", "rg"}
	for _, name := range tools {
		if name == missing {
			continue
		}
		body := "#!/bin/sh\nexit 0\n"
		if name == "node" {
			body = "#!/bin/sh\necho '" + version + "'\n"
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0700); err != nil { //nolint:gosec // test executable
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir)
}

func checkDependencyError(t *testing.T, want error) {
	t.Helper()
	err := CheckDependencies()
	if !errors.Is(err, want) {
		t.Fatalf("error %v, want %v", err, want)
	}
	var dep *DependencyError
	if !errors.As(err, &dep) || dep.ExitCode() != 2 || !strings.HasSuffix(err.Error(), "run `onrise doctor`") {
		t.Fatalf("bad dependency error: %v", err)
	}
}

func TestCheckDependencies_MissingSRT(t *testing.T) {
	fakeTools(t, "srt", "v22.12.0")
	checkDependencyError(t, ErrSRTNotFound)
}
func TestCheckDependencies_Node(t *testing.T) {
	for _, tc := range []struct {
		missing, version string
		fail             bool
	}{{"node", "", true}, {"", "v22.11.9", true}, {"", "garbage", true}, {"", "v22.12.0", false}} {
		t.Run(tc.missing+tc.version, func(t *testing.T) {
			fakeTools(t, tc.missing, tc.version)
			if tc.fail {
				checkDependencyError(t, ErrNodeUnavailable)
			} else if err := CheckDependencies(); err != nil {
				t.Fatal(err)
			}
		})
	}
}
func TestCheckDependencies_LinuxTools(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux helpers")
	}
	for _, tc := range []struct {
		name     string
		sentinel error
	}{{"bwrap", ErrBwrapNotFound}, {"socat", ErrSocatNotFound}, {"rg", ErrRGNotFound}} {
		t.Run(tc.name, func(t *testing.T) { fakeTools(t, tc.name, "v22.12.0"); checkDependencyError(t, tc.sentinel) })
	}
}
