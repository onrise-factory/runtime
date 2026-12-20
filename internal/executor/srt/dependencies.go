package srt

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"time"
)

var (
	ErrSRTNotFound     = errors.New("srt not found")
	ErrNodeUnavailable = errors.New("node >=22.12.0 unavailable")
	ErrBwrapNotFound   = errors.New("bwrap not found")
	ErrSocatNotFound   = errors.New("socat not found")
	ErrRGNotFound      = errors.New("rg not found")
)

type DependencyError struct {
	Cause  error
	Detail string
}

func (e *DependencyError) Error() string {
	return fmt.Sprintf("srt: %s: %s; run `onrise doctor`", e.Cause, e.Detail)
}
func (e *DependencyError) Unwrap() error { return e.Cause }
func (e *DependencyError) ExitCode() int { return 2 }

func CheckDependencies() error {
	for _, tool := range []struct {
		name     string
		sentinel error
		hint     string
	}{{"srt", ErrSRTNotFound, "install @anthropic-ai/sandbox-runtime"}, {"node", ErrNodeUnavailable, "install Node >=22.12.0"}} {
		if _, err := exec.LookPath(tool.name); err != nil {
			return &DependencyError{tool.sentinel, tool.hint}
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "node", "--version").Output() //nolint:gosec // fixed tool and argument
	if err != nil || !nodeSupported(strings.TrimSpace(string(out))) {
		return &DependencyError{ErrNodeUnavailable, "install Node >=22.12.0"}
	}
	if runtime.GOOS == "linux" {
		for _, tool := range []struct {
			name     string
			sentinel error
		}{{"bwrap", ErrBwrapNotFound}, {"socat", ErrSocatNotFound}, {"rg", ErrRGNotFound}} {
			if _, err := exec.LookPath(tool.name); err != nil {
				return &DependencyError{tool.sentinel, "install " + tool.name}
			}
		}
	}
	return nil
}

func nodeSupported(version string) bool {
	if !strings.HasPrefix(version, "v") {
		return false
	}
	parts := strings.Split(strings.TrimPrefix(version, "v"), ".")
	if len(parts) != 3 {
		return false
	}
	vals := make([]int, 3)
	for i, p := range parts {
		v, err := strconv.Atoi(p)
		if err != nil || v < 0 {
			return false
		}
		vals[i] = v
	}
	return vals[0] > 22 || vals[0] == 22 && (vals[1] > 12 || vals[1] == 12 && vals[2] >= 0)
}
