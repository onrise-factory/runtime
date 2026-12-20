//go:build unix

package main

import "syscall"

// noFollowFlag is OR'd into a --force write's open flags so a symlink
// swapped in after the check phase is never followed.
const noFollowFlag = syscall.O_NOFOLLOW
