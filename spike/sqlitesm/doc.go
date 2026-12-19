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
//     K4), and the run's own status, which moves running ->
//     waiting_approval (K5) -> approved (K6, once the decision is stored
//     and counted) -> completed (once the post-approval step has
//     actually run, finalize_ran=1 — whether that step did real work, in
//     a build-tagged finalize fixture, or nothing at all, in the default
//     build's no-op: either way "completed"+finalize_ran=1 is a recorded
//     outcome, never confused with "hasn't run yet"). finalized_by names
//     which build's finalize step ran, if any (see finalize_v1.go/
//     finalize_v2.go; the default build's no-op never sets it).
//   - approvals: one row per (gate, attempt_id, approver), the durably
//     persisted approval decision (K6). Counting a decision exactly once
//     (I3) is decided separately, by the engine-neutral
//     harness.ApprovalCounted/RecordApprovalCounted file under Env.Home —
//     this table only persists the decision itself.
package sqlitesm
