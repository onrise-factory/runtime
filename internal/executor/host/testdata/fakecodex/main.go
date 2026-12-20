package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"
)

type script struct {
	Lines  []string `json:"lines"`
	Stderr []string `json:"stderr"`
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "--version" {
		fmt.Println("fakecodex-test-version")
		return
	}
	for key, value := range map[string]string{
		"FAKECODEX_ARGV_OUT": strings.Join(os.Args[1:], "\n"),
		"FAKECODEX_CWD_OUT":  cwd(),
		"FAKECODEX_ENV_OUT":  strings.Join(os.Environ(), "\n"),
	} {
		if path := os.Getenv(key); path != "" {
			_ = os.WriteFile(path, []byte(value), 0o600)
		}
	}
	if path := os.Getenv("FAKECODEX_STDIN_OUT"); path != "" {
		b, _ := io.ReadAll(os.Stdin)
		_ = os.WriteFile(path, b, 0o600)
	}
	if os.Getenv("FAKECODEX_SPAWN_CHILD") == "1" {
		cmd := exec.Command(os.Args[0], "child") //nolint:gosec // test-only executable
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		if err := cmd.Start(); err == nil {
			if path := os.Getenv("FAKECODEX_CHILD_PID_OUT"); path != "" {
				_ = os.WriteFile(path, []byte(fmt.Sprint(cmd.Process.Pid)), 0o600)
			}
			fmt.Printf("{\"type\":\"spawned_child\",\"pid\":%d}\n", cmd.Process.Pid)
		}
	}
	if len(os.Args) > 1 && os.Args[1] == "child" {
		time.Sleep(30 * time.Second)
		return
	}
	var s script
	if path := os.Getenv("FAKECODEX_SCRIPT"); path != "" {
		b, err := os.ReadFile(path) //nolint:gosec // test script
		if err != nil || json.Unmarshal(b, &s) != nil {
			os.Exit(2)
		}
	}
	if os.Getenv("FAKECODEX_STDERR_FIRST") == "1" {
		for _, line := range s.Stderr {
			fmt.Fprintln(os.Stderr, line)
		}
	}
	delay, _ := time.ParseDuration(os.Getenv("FAKECODEX_DELAY"))
	lineDelays := strings.Split(os.Getenv("FAKECODEX_LINE_DELAYS"), ",")
	for i, line := range s.Lines {
		if i < len(lineDelays) {
			if d, err := time.ParseDuration(lineDelays[i]); err == nil {
				time.Sleep(d)
			}
		}
		if delay > 0 {
			time.Sleep(delay)
		}
		fmt.Println(line)
	}
	if os.Getenv("FAKECODEX_STDERR_FIRST") != "1" {
		for _, line := range s.Stderr {
			fmt.Fprintln(os.Stderr, line)
		}
	}
	if sleep, err := time.ParseDuration(os.Getenv("FAKECODEX_SLEEP")); err == nil {
		time.Sleep(sleep)
	}
	if os.Getenv("FAKECODEX_EXIT_1") == "1" {
		os.Exit(1)
	}
}

func cwd() string { wd, _ := os.Getwd(); return wd }
