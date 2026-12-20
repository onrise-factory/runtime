package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
)

func main() {
	args := os.Args[1:]
	if len(args) < 4 || args[0] != "--settings" || args[2] != "--" {
		fmt.Fprintln(os.Stderr, "invalid wrapper argv")
		os.Exit(2)
	}
	data, err := os.ReadFile(args[1])
	if err != nil || !json.Valid(data) {
		fmt.Fprintln(os.Stderr, "settings unavailable")
		os.Exit(2)
	}
	if path := os.Getenv("FAKESRT_ARGV_OUT"); path != "" {
		encoded, _ := json.Marshal(args)
		if err := os.WriteFile(path, encoded, 0600); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
	}
	cmd := exec.Command(args[3], args[4:]...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Env = os.Environ()
	cmd.Dir = "."
	if err := cmd.Run(); err != nil {
		if exit, ok := err.(*exec.ExitError); ok {
			os.Exit(exit.ExitCode())
		}
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
}
