//go:build !unix

package main

// noFollowFlag is 0 on any GOOS outside the unix build tag:
// O_NOFOLLOW has no portable equivalent here, so the open-time
// symlink guard is skipped on --force (reviewed, not tested, per the
// issue's "otherwise by review"); the check phase's Lstat still
// refuses a pre-existing symlink target either way.
const noFollowFlag = 0
