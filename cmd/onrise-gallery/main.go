//go:build dev

// Command onrise-gallery serves the UI component gallery for manual
// inspection during development. It is never built into the onrise binary.
package main

import (
	"flag"
	"fmt"
	"log"
	"net/http"

	"github.com/onrise-factory/runtime/internal/web/gallery"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:7899", "address to listen on")
	flag.Parse()

	fmt.Println("listening on " + *addr)
	if err := http.ListenAndServe(*addr, gallery.Handler()); err != nil { //nolint:gosec // dev-only tool, no need for timeouts
		log.Fatal(err)
	}
}
