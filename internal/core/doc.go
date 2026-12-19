// Package core holds the domain model shared by every onrise-factory/runtime
// package — factory, run, stage, step, attempt, approval decision, check
// attempt and evidence — plus the five interfaces (Store, BlobStore,
// Executor, Signer, EventSource) that hide every infrastructure dependency
// behind this package. It imports only the standard library.
//
// Run state transitions:
//
//	queued ----------> running
//	queued ----------> cancelled
//	running ---------> waiting_approval
//	running ---------> blocked
//	running ---------> needs_reconcile
//	running ---------> succeeded
//	running ---------> failed
//	running ---------> cancelled
//	waiting_approval -> running
//	waiting_approval -> blocked
//	waiting_approval -> cancelled
//	needs_reconcile --> running
//	needs_reconcile --> cancelled
//	blocked ---------> cancelled
//
// succeeded, failed and cancelled are terminal: no transition leaves them.
// Every pair not listed above, including a state to itself, is disallowed.
package core
