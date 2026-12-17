package pgdb

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
)

// MarkCreated records who made a copy or build database, in its COMMENT:
// "freshtestdb copy <unix ms> <machine fingerprint> <pid>". clean uses this to tell leftovers
// (their process is gone) from databases a running test is still using.
func MarkCreated(ctx context.Context, server, name, kind string) error {
	return ExecOnServer(ctx, server, fmt.Sprintf("COMMENT ON DATABASE %s IS 'freshtestdb %s %d %s %d'",
		pgx.Identifier{name}.Sanitize(), kind, time.Now().UnixMilli(), MachineFingerprint(), os.Getpid()))
}

// MachineFingerprint returns a short fingerprint of this machine's name, not the name itself: on
// laptops the hostname often reveals the network and IP address (e.g. a campus Wi-Fi name),
// and the note is visible to anyone who can list databases on the server.
// Being hex, it's also always safe inside the SQL string literal.
func MachineFingerprint() string {
	host, _ := os.Hostname()
	sum := sha256.Sum256([]byte(host))
	return hex.EncodeToString(sum[:4]) // 8 hex characters, e.g. "3fa9c2d1"
}

// Creator is what MarkCreated wrote, parsed back.
type Creator struct {
	Created time.Time
	Host    string
	PID     int
}

// ParseCreator reads a COMMENT written by MarkCreated. ok is false if there isn't one
// (e.g. a leftover from a version that didn't write notes), in which case age and owner are unknown.
func ParseCreator(comment string) (c Creator, ok bool) {
	var kind string
	var ms int64
	n, _ := fmt.Sscanf(comment, "freshtestdb %s %d %s %d", &kind, &ms, &c.Host, &c.PID)
	if n != 4 || (kind != "copy" && kind != "build") {
		return c, false
	}
	c.Created = time.UnixMilli(ms)
	return c, true
}

// ProcessGone reports whether the creator is provably dead: same machine, and no
// process with that PID exists. Signal 0 checks a process exists without affecting it.
func (c Creator) ProcessGone() bool {
	if c.Host != MachineFingerprint() {
		return false // another machine: we can't tell, so assume it may still be running
	}
	err := syscall.Kill(c.PID, 0)
	return err == syscall.ESRCH // "no such process"; EPERM would mean it exists but isn't ours
}
