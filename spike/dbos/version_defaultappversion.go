//go:build dbosdefaultversion

package dbos

// applicationVersionOverride is left empty here, letting DBOS compute its
// own default hash-of-source ApplicationVersion -- owner decision 2a's
// observation: a rebuild under this tag should NOT recover an earlier
// build's waiting workflow, since DBOS's Launch() skips workflows tagged
// with a different ApplicationVersion than the running binary's
// (research.md §2, "Behaviour on upgrade").
const applicationVersionOverride = ""
