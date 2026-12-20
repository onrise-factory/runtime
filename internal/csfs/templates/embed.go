// Package templates embeds the files onrise init writes into a new
// CSFS tree.
package templates

import "embed"

//go:embed software-factory.yaml.tmpl agents/lead/agent.md stages/draft.md stages/review.md
var FS embed.FS

// Files lists the embedded paths, served path -> embed path, in the
// fixed write order onrise init prints them in.
var Files = []struct{ Dest, Src string }{
	{"software-factory.yaml", "software-factory.yaml.tmpl"},
	{"agents/lead/agent.md", "agents/lead/agent.md"},
	{"stages/draft.md", "stages/draft.md"},
	{"stages/review.md", "stages/review.md"},
}
