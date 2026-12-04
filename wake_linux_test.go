//go:build linux

package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestWaker: it wakes for my entry being replaced and for the lock file being written, not for
// other entries, half-written files or a lock attempt that only opens and closes the file.
func TestWaker(t *testing.T) {
	dir := t.TempDir()
	lockf := filepath.Join(dir, "lock")
	os.WriteFile(lockf, nil, 0o644)
	mine := filepath.Join(dir, "me.json")
	w := newWaker(dir, []string{mine}, lockf)
	if w == nil {
		t.Fatal("no inotify")
	}
	defer w.close()
	took := func(do func()) time.Duration {
		go func() { time.Sleep(20 * time.Millisecond); do() }()
		start := time.Now()
		w.wait(400 * time.Millisecond)
		return time.Since(start)
	}
	replace := func(f string) func() {
		return func() {
			os.WriteFile(f+".123", []byte("{}"), 0o644)
			os.Rename(f+".123", f)
		}
	}
	if d := took(replace(filepath.Join(dir, "other.json"))); d < 350*time.Millisecond {
		t.Fatalf("woke for another entry after %v", d)
	}
	if d := took(func() { f, _ := os.OpenFile(lockf, os.O_RDWR, 0); f.Close() }); d < 350*time.Millisecond {
		t.Fatalf("woke for a lock attempt after %v", d)
	}
	if d := took(replace(mine)); d > 200*time.Millisecond {
		t.Fatalf("my entry changed, woke after %v", d)
	}
	if d := took(func() { os.Truncate(lockf, 0) }); d > 200*time.Millisecond {
		t.Fatalf("lock let go, woke after %v", d)
	}
	any := newWaker(dir, nil)
	defer any.close()
	go func() { time.Sleep(20 * time.Millisecond); os.Remove(filepath.Join(dir, "other.json")) }()
	start := time.Now()
	any.wait(400 * time.Millisecond)
	if d := time.Since(start); d > 200*time.Millisecond {
		t.Fatalf("an entry went, woke after %v", d)
	}
}
