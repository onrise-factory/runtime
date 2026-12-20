//go:build darwin

package procs

// groupMembersAllZombieOrGone always reports that it cannot confirm a
// zombie-only group as empty on Darwin (ok false), which makes
// groupIsEmptyAfterKill behave exactly like the strict, pre-SIGKILL
// check on this platform -- the same behavior this package had before
// the zombie-aware scan existed at all, so there is no regression.
//
// Unlike Linux (see groupIsEmptyAfterKill's comment in group_unix.go),
// XNU's group-signal path collects the group's members before signaling
// them, and its fork path does not treat a pending SIGKILL as a reason
// to kill a child that process creates concurrently. A child can
// therefore miss the group's SIGKILL entirely, appear after a
// kern.proc.pgrp sysctl snapshot was taken, and still be alive while the
// snapshot shows only zombies -- the fork-safety argument that makes the
// scan safe on Linux once SIGKILL has been sent does not hold here. The
// flakes this package was originally built to fix were observed on
// Linux; Darwin deliberately keeps its original, strict-only timing.
func groupMembersAllZombieOrGone(_ int) (allZombie, ok bool) {
	return false, false
}
