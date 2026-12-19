// Package sqlitesm implements harness.Engine directly on top of
// modernc.org/sqlite: a narrow, hand-written state machine for the
// runtime's linear pipelines (steps, attempts, intent records, and waits
// for approval), with no intermediate workflow-engine library and no
// general-purpose workflow features (no DAGs, retry policy, or scheduling).
//
// Schema (two tables, created by openDB):
//
//   - attempts: one row per (run_id, step, attempt_id). It is the attempt
//     intent record (base_commit, set at K1), the result record
//     (result_commit, set at K3), the posted-comment flag (posted, set at
//     K4), the run's own status (status, "waiting_approval" at K5), and
//     which build's finalize step, if any, ran after approval
//     (finalized_by, set at K6 — see finalize_fixture.go; the default
//     build's finalize is a no-op that never sets it).
//   - approvals: one row per (gate, attempt_id, approver), the durably
//     persisted approval decision (K6). Counting a decision exactly once
//     (I3) is decided separately, by the engine-neutral
//     harness.ApprovalCounted/RecordApprovalCounted file under Env.Home —
//     this table only persists the decision itself.
package sqlitesm
