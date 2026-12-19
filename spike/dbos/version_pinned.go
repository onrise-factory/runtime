//go:build !dbosdefaultversion

package dbos

// applicationVersionOverride is pinned explicitly to pinnedApplicationVersion
// across the v1 -> v2 rebuild (owner decision 2a), so a kill at K5 under v1
// can be recovered by a v2 binary with changed step code without DBOS's
// Launch() treating the rebuild as an unrelated application version and
// skipping recovery entirely (research.md §2, "Behaviour on upgrade").
//
// This file and version_defaultappversion.go are a second, independent
// build-tag axis from version_v1.go/version_v2.go/version_v2_removedstep.go's
// agent-step-body axis: each axis gets its own pair/triple of files so the
// two combine freely (e.g. "dbosstepv2,dbosdefaultversion") without any
// file redeclaring a symbol another file already provides.
const applicationVersionOverride = pinnedApplicationVersion
