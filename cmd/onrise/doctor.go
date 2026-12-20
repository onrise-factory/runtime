package main

import (
	"context"
	"fmt"
	"io"

	"github.com/onrise-factory/runtime/internal/doctor"
)

// runDoctor implements onrise doctor: it runs every environment check
// and prints one line per check, or the same checks as JSON with
// --json. Both output modes return the Report's own exit code, so
// --json never disagrees with the text form about whether the run
// succeeded.
func runDoctor(args []string, stdout, stderr io.Writer) int {
	jsonOut := false
	for _, a := range args {
		if a != "--json" {
			_, _ = fmt.Fprint(stderr, usage)
			return 2
		}
		jsonOut = true
	}

	report := doctor.Run(context.Background())

	if jsonOut {
		if code := encodeJSON(stdout, report); code != 0 {
			return code
		}
		return report.Exit
	}

	for _, c := range report.Checks {
		_, _ = fmt.Fprintf(stdout, "%s %s: %s\n", c.Level, c.Name, c.Detail)
	}
	return report.Exit
}
