//go:build linux || darwin

package procs

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestHelperWaitability(t *testing.T) {
	for _, tc := range []struct{ name, mode, want string }{
		{"normal and fast exit", "waitability-probe", "observed and waited"},
		{"uncertain identity", "waitability-uncertain", "uncertain and waited"},
		{"explicit SIGCHLD ignore", "waitability-ignore", "uncertain and auto-reaped"},
		{"inherited SIGCHLD boundary", "waitability-inherit", "observed and waited\nparent auto-reaped child"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := helperCommand(tc.mode).CombinedOutput()
			if err != nil || strings.TrimSpace(string(out)) != tc.want {
				t.Fatalf("helper: output %q, error %v; want %q", out, err, tc.want)
			}
		})
	}
}

func runWaitabilityHelper(mode string) int {
	switch mode {
	case "waitability-child-fast":
		return 0
	case "waitability-child-delay":
		time.Sleep(200 * time.Millisecond)
		return 0
	case "waitability-ignore":
		signal.Ignore(syscall.SIGCHLD)
	case "waitability-inherit":
		signal.Ignore(syscall.SIGCHLD)
		child := helperCommand("waitability-probe")
		child.Stdout, child.Stderr = os.Stdout, os.Stderr
		if err := child.Run(); !errors.Is(err, syscall.ECHILD) {
			fmt.Fprintf(os.Stderr, "parent wait: %v\n", err)
			return 1
		}
		_, _ = fmt.Fprintln(os.Stdout, "parent auto-reaped child")
		return 0
	}
	for _, childMode := range []string{"waitability-child-delay", "waitability-child-fast"} {
		if mode == "waitability-uncertain" || mode == "waitability-ignore" {
			childMode = "waitability-child-delay"
		}
		exe, err := os.Executable()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		child := exec.Command(exe, "-test.run=^TestHelperProcess$") //nolint:gosec // test binary's own executable and fixed args
		child.Env = append(os.Environ(), helperModeEnv+"="+childMode)
		if err := child.Start(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		start, err := readStartTime(child.Process.Pid)
		if err != nil {
			_, _ = child.Process.Wait()
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		if childMode == "waitability-child-fast" {
			time.Sleep(20 * time.Millisecond)
		}
		if mode == "waitability-uncertain" {
			start++
		}
		// A race-instrumented test child spends about a second exiting.
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		exited, observedErr := ObserveChildExit(ctx, child.Process.Pid, start)
		cancel()
		waitErr := child.Wait()
		if mode == "waitability-ignore" {
			uncertain := errors.Is(observedErr, syscall.ECHILD) || errors.Is(observedErr, syscall.ESRCH) || errors.Is(observedErr, os.ErrNotExist)
			// Darwin's kqueue observer reports unexpected EV_ERROR as EIO.
			// EIO is uncertainty; only the separate ECHILD wait establishes auto-reap.
			if runtime.GOOS == "darwin" && errors.Is(observedErr, syscall.EIO) {
				uncertain = true
			}
			if exited || !uncertain || !errors.Is(waitErr, syscall.ECHILD) {
				fmt.Fprintf(os.Stderr, "ignored SIGCHLD: observed=%v observation=%v wait=%v\n", exited, observedErr, waitErr)
				return 1
			}
			_, _ = fmt.Fprintln(os.Stdout, "uncertain and auto-reaped")
			return 0
		}
		if mode == "waitability-uncertain" {
			uncertain := errors.Is(observedErr, syscall.ESTALE) || errors.Is(observedErr, syscall.ECHILD)
			if exited || !uncertain || waitErr != nil {
				fmt.Fprintf(os.Stderr, "uncertain: observed=%v observation=%v wait=%v\n", exited, observedErr, waitErr)
				return 1
			}
			_, _ = fmt.Fprintln(os.Stdout, "uncertain and waited")
			return 0
		}
		if observedErr != nil || !exited || waitErr != nil {
			fmt.Fprintf(os.Stderr, "%s: observed=%v observation=%v wait=%v\n", childMode, exited, observedErr, waitErr)
			return 1
		}
	}
	_, _ = fmt.Fprintln(os.Stdout, "observed and waited")
	return 0
}
