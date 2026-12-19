package main

import (
	"path/filepath"
	"strings"
	"testing"
)

// A second acquire must report "already running" while the first holder is
// alive, and must succeed again as soon as it is released. This is the property
// the guard relies on in production: a duplicate guardian's child exits instead
// of running ResetRunningIntents against the live instance.
func TestInstanceLockIsExclusive(t *testing.T) {
	key := "test-exclusive-" + strings.Repeat("k", 8)

	release, already, err := acquireInstanceLock(key)
	if err != nil {
		t.Fatalf("first acquire: %v", err)
	}
	if already {
		t.Fatal("first acquire reported an already-running instance")
	}
	if release == nil {
		t.Fatal("first acquire returned nil release")
	}
	defer release()

	release2, already2, err := acquireInstanceLock(key)
	if err != nil {
		t.Fatalf("second acquire: %v", err)
	}
	if release2 != nil {
		t.Error("second acquire returned a release func for a lock it does not own")
		release2()
	}
	if !already2 {
		t.Fatal("second acquire did not detect the first holder")
	}
}

func TestInstanceLockReleasedAfterRelease(t *testing.T) {
	key := "test-release-" + strings.Repeat("r", 8)

	release, already, err := acquireInstanceLock(key)
	if err != nil || already {
		t.Fatalf("first acquire: already=%v err=%v", already, err)
	}
	release()

	release2, already2, err := acquireInstanceLock(key)
	if err != nil {
		t.Fatalf("re-acquire after release: %v", err)
	}
	if already2 {
		t.Fatal("lock still held after release")
	}
	if release2 != nil {
		release2()
	}
}

func TestInstanceLockDistinctKeysDoNotCollide(t *testing.T) {
	releaseA, alreadyA, errA := acquireInstanceLock("test-distinct-a")
	if errA != nil || alreadyA {
		t.Fatalf("acquire a: already=%v err=%v", alreadyA, errA)
	}
	defer releaseA()

	releaseB, alreadyB, errB := acquireInstanceLock("test-distinct-b")
	if errB != nil || alreadyB {
		t.Fatalf("acquire b: already=%v err=%v", alreadyB, errB)
	}
	defer releaseB()
}

// Credentials are not part of the deployment identity: two DSNs that point at
// the same host/port/database are the same ARTEX state, so they must share a
// key even when the user or password differs.
func TestInstanceKeyIgnoresCredentials(t *testing.T) {
	t.Setenv("ARTEX_PG_DSN", "postgres://alice:secret@127.0.0.1:5432/artex?sslmode=disable")
	a := instanceKey("data")
	t.Setenv("ARTEX_PG_DSN", "postgres://bob:other@127.0.0.1:5432/artex?sslmode=disable")
	b := instanceKey("data")
	if a != b {
		t.Fatalf("same database produced different keys:\n  %q\n  %q", a, b)
	}
	if strings.Contains(a, "secret") || strings.Contains(a, "alice") {
		t.Fatalf("key leaks credentials: %q", a)
	}

	// A different database is a different deployment even with the same binary,
	// data dir and credentials.
	t.Setenv("ARTEX_PG_DSN", "postgres://bob:other@127.0.0.1:5432/otherdb?sslmode=disable")
	if c := instanceKey("data"); c == a {
		t.Fatalf("different databases share key %q", a)
	}

	// The data dir is irrelevant when a database identifies the state.
	t.Setenv("ARTEX_PG_DSN", "postgres://bob:other@127.0.0.1:5432/artex?sslmode=disable")
	if d := instanceKey("somewhere-else"); d != a {
		t.Fatalf("data dir changed the key for the same database: %q vs %q", a, d)
	}
}

func TestInstanceKeyFallsBackToDataDir(t *testing.T) {
	t.Setenv("ARTEX_PG_DSN", "")
	t.Setenv("ARTEX_CONFIG", filepath.Join(t.TempDir(), "missing.json"))

	a := instanceKey("data-a")
	b := instanceKey("data-b")
	if a == b {
		t.Fatalf("different data dirs share key %q", a)
	}
	if !strings.HasPrefix(a, "data:") {
		t.Fatalf("fallback key has unexpected form: %q", a)
	}
}
