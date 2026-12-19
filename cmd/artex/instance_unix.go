//go:build !windows

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// acquireInstanceLock takes an exclusive flock on a file in the temp directory.
// The kernel drops the lock when the descriptor closes (including on a crash),
// so there is no stale state to recover from.
func acquireInstanceLock(key string) (release func(), already bool, err error) {
	sum := sha256.Sum256([]byte(key))
	path := filepath.Join(os.TempDir(), "artex-"+hex.EncodeToString(sum[:12])+".lock")

	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o666)
	if err != nil {
		// A lock file created by another user may not be writable; flock only
		// needs the descriptor, so a read-only open is still authoritative.
		f, err = os.Open(path)
	}
	if err != nil {
		return nil, false, fmt.Errorf("open lock %s: %w", path, err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if err == syscall.EWOULDBLOCK || err == syscall.EAGAIN {
			return nil, true, nil
		}
		return nil, false, fmt.Errorf("flock %s: %w", path, err)
	}
	// Best-effort owner pid for humans debugging "who holds the lock".
	pid := []byte(fmt.Sprintf("%d\n", os.Getpid()))
	if _, err := f.WriteAt(pid, 0); err == nil {
		_ = f.Truncate(int64(len(pid)))
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}, false, nil
}
