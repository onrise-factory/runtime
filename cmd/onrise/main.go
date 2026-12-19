package main

import (
	"fmt"
	"io"
	"os"
)

var version = "dev"

const usage = "usage: onrise --version\n"

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 1 && args[0] == "--version" {
		if _, err := fmt.Fprintf(stdout, "onrise %s\n", version); err != nil {
			return 1
		}
		return 0
	}
	_, _ = fmt.Fprint(stderr, usage)
	return 2
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}
