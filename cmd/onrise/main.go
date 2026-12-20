package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"

	"github.com/onrise-factory/runtime/internal/config"
	"github.com/onrise-factory/runtime/internal/csfs"
)

var version = "dev"

const usage = "usage: onrise --version | onrise validate [path] [--json] [--supported] | onrise init [--force] | onrise key public [--json] | onrise doctor [--json] | onrise verify <file> --key <path> [--commit <sha>]\n"

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 1 && args[0] == "--version" {
		if _, err := fmt.Fprintf(stdout, "onrise %s\n", version); err != nil {
			return 1
		}
		return 0
	}
	if len(args) >= 1 && args[0] == "validate" {
		return runValidate(args[1:], stdout, stderr)
	}
	if len(args) >= 1 && args[0] == "init" {
		return runInit(args[1:], stdout, stderr)
	}
	if len(args) >= 2 && args[0] == "key" && args[1] == "public" {
		return runKeyPublic(stdout, stderr, args[2:])
	}
	if len(args) >= 1 && args[0] == "verify" {
		return runVerify(stdout, stderr, args[1:])
	}
	if len(args) >= 1 && args[0] == "doctor" {
		return runDoctor(args[1:], stdout, stderr)
	}
	_, _ = fmt.Fprint(stderr, usage)
	return 2
}

func runValidate(args []string, stdout, stderr io.Writer) int {
	jsonOut := false
	supported := false
	path := ""

	for _, a := range args {
		switch {
		case a == "--json":
			jsonOut = true
		case a == "--supported":
			supported = true
		case len(a) > 0 && a[0] == '-':
			_, _ = fmt.Fprint(stderr, usage)
			return 2
		case path == "":
			path = a
		default:
			_, _ = fmt.Fprint(stderr, usage)
			return 2
		}
	}
	if path == "" {
		path = "."
	}

	if supported {
		return printSupported(stdout, jsonOut)
	}

	if code, bad := checkExecutorSandbox(stderr); bad {
		return code
	}

	home, err := csfs.ONRISEHome()
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err.Error())
		return 2
	}

	_, errs, unsupported, err := csfs.Load(path, home)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err.Error())
		return 2
	}
	if len(errs) > 0 {
		return printErrs(stdout, errs, jsonOut)
	}
	if len(unsupported) > 0 {
		return printUnsupported(stdout, unsupported, jsonOut)
	}
	return 0
}

func printSupported(stdout io.Writer, jsonOut bool) int {
	if jsonOut {
		type item struct {
			Name      string `json:"name"`
			Supported bool   `json:"supported"`
			Field     string `json:"field"`
		}
		items := make([]item, len(csfs.SupportedSubset))
		for i, s := range csfs.SupportedSubset {
			items[i] = item{Name: s.Name, Supported: s.Supported, Field: s.Field}
		}
		return encodeJSON(stdout, items)
	}

	_, _ = fmt.Fprintln(stdout, "Supported:")
	for _, s := range csfs.SupportedSubset {
		if s.Supported {
			_, _ = fmt.Fprintln(stdout, "  - "+s.Name)
		}
	}
	_, _ = fmt.Fprintln(stdout, "Rejected:")
	for _, s := range csfs.SupportedSubset {
		if !s.Supported {
			_, _ = fmt.Fprintln(stdout, "  - "+s.Name)
		}
	}
	return 0
}

func printErrs(stdout io.Writer, errs csfs.Errors, jsonOut bool) int {
	if jsonOut {
		type item struct {
			File         string `json:"file"`
			InstancePath string `json:"instancePath"`
			Message      string `json:"message"`
		}
		items := make([]item, len(errs))
		for i, e := range errs {
			items[i] = item{File: e.File, InstancePath: e.InstancePath, Message: e.Message}
		}
		if code := encodeJSON(stdout, items); code != 0 {
			return code
		}
		return 1
	}

	for _, e := range errs {
		_, _ = fmt.Fprintln(stdout, e.String())
	}
	return 1
}

func printUnsupported(stdout io.Writer, unsupported []csfs.UnsupportedError, jsonOut bool) int {
	if jsonOut {
		type item struct {
			File  string `json:"file"`
			Field string `json:"field"`
		}
		items := make([]item, len(unsupported))
		for i, u := range unsupported {
			items[i] = item{File: u.File, Field: u.Field}
		}
		if code := encodeJSON(stdout, items); code != 0 {
			return code
		}
		return 1
	}

	for _, u := range unsupported {
		_, _ = fmt.Fprintln(stdout, u.String())
	}
	return 1
}

// checkExecutorSandbox reports (via stderr and exit code 2) an invalid
// executor.sandbox in ONRISE_HOME's config.yaml. Called only from the
// two subcommands that already resolve ONRISE_HOME for real work --
// validate's non- --supported path, and key public -- never from
// --version, the no/unknown-args paths, "validate --supported", or
// init (which does not resolve ONRISE_HOME today), so none of those
// gain a new filesystem dependency.
func checkExecutorSandbox(stderr io.Writer) (code int, bad bool) {
	if err := config.CheckExecutorSandbox(); err != nil {
		_, _ = fmt.Fprintln(stderr, err.Error())
		return 2, true
	}
	return 0, false
}

func encodeJSON(w io.Writer, v any) int {
	b, err := json.Marshal(v)
	if err != nil {
		return 1
	}
	if _, err := w.Write(append(b, '\n')); err != nil {
		return 1
	}
	return 0
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}
