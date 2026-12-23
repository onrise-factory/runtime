//go:build linux || darwin

// Package drainpeer dials a drain-proof socket and verifies, via the
// kernel alone, that the connected peer is the exact process identity
// named -- never anything read from a durable record or claimed
// in-band. ownership.FenceDrained uses it to perform this check itself
// rather than trusting a caller's say-so; procs's own drain-proof dial
// path uses it too, so the two can never compute different addresses or
// disagree about what "verified" means. It has no dependency on
// ownership or procs, so either can import it without a cycle.
package drainpeer

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
)

// ErrPeerUnverified means a connection was made but the process on the
// other end is not, by the kernel's own report, the exact (PID, start
// time) identity named.
var ErrPeerUnverified = errors.New("drainpeer: connected peer is not the exact identity named")

// DialVerified dials addr and returns the connection only once the
// kernel-reported identity of the process on the other end matches
// wantPID/wantStart exactly -- not a reused PID, not an unrelated
// process bound to the same address, and never anything the peer
// claims in-band. A non-nil error means no verified connection exists
// either way: callers must treat it like no proof at all.
func DialVerified(ctx context.Context, addr string, wantPID int, wantStart int64) (*net.UnixConn, error) {
	var d net.Dialer
	rawConn, err := d.DialContext(ctx, "unix", addr)
	if err != nil {
		return nil, fmt.Errorf("drainpeer: dial: %w", err)
	}
	conn, ok := rawConn.(*net.UnixConn)
	if !ok {
		_ = rawConn.Close()
		return nil, fmt.Errorf("drainpeer: dial: unexpected connection type %T", rawConn)
	}
	pid, err := peerPID(conn)
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("drainpeer: peer identity: %w", err)
	}
	start, err := readStartTime(pid)
	if err != nil || pid != wantPID || start != wantStart {
		_ = conn.Close()
		return nil, ErrPeerUnverified
	}
	return conn, nil
}

// SelfStartTime reads this process's own start time, in the same
// opaque, OS-specific token DialVerified compares against. Exported
// only for tests that must stand in as a launch's own recorded helper,
// so the identity they set genuinely matches what the kernel reports.
func SelfStartTime() (int64, error) {
	return readStartTime(os.Getpid())
}
