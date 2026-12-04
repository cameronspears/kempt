//go:build linux

package main

// Waiting without polling. A Go process that wakes every 5 ms to look at a file pays ~0.2 ms of CPU
// a wake on a shared VM (measured: 160 sleeps cost ~35 ms of CPU, against ~5 ms for Python), and in
// a landing rush 24 agents waiting that way take about a core from the leader. inotify wakes an
// agent only when a file it cares about changes.

import (
	"path/filepath"
	"syscall"
	"time"
	"unsafe"
)

type waker struct {
	fd    int
	dirWd int32
	names map[string]bool // names in the watched folder that matter; empty: any
	buf   []byte
}

// newWaker: wake when a file in dir is renamed into place or removed (only the given names, if
// any), or when one of files is written (truncated or rewritten). nil when the system can't.
func newWaker(dir string, names []string, files ...string) *waker {
	fd, err := syscall.InotifyInit1(syscall.IN_CLOEXEC | syscall.IN_NONBLOCK)
	if err != nil {
		return nil
	}
	wd, err := syscall.InotifyAddWatch(fd, dir, syscall.IN_MOVED_TO|syscall.IN_DELETE)
	if err != nil {
		syscall.Close(fd)
		return nil
	}
	for _, f := range files {
		if _, err := syscall.InotifyAddWatch(fd, f, syscall.IN_MODIFY); err != nil {
			syscall.Close(fd)
			return nil
		}
	}
	w := &waker{fd: fd, dirWd: int32(wd), names: map[string]bool{}, buf: make([]byte, 64<<10)}
	for _, n := range names {
		w.names[filepath.Base(n)] = true
	}
	return w
}

// wait: until something watched changes (true), or at most d (false). A nil waker just sleeps.
func (w *waker) wait(d time.Duration) bool {
	if w == nil {
		time.Sleep(d)
		return false
	}
	for end := time.Now().Add(d); ; {
		left := time.Until(end)
		if left <= 0 {
			return false
		}
		var set syscall.FdSet
		word := int(unsafe.Sizeof(set.Bits[0])) * 8 // 32 or 64 bits, by platform
		if w.fd >= len(set.Bits)*word {
			time.Sleep(left) // select can't watch an fd this high: sleep instead
			return false
		}
		set.Bits[w.fd/word] |= 1 << (uint(w.fd) % uint(word))
		tv := syscall.NsecToTimeval(left.Nanoseconds())
		n, err := syscall.Select(w.fd+1, &set, nil, nil, &tv)
		if err != nil && err != syscall.EINTR {
			time.Sleep(left) // can't wait on it: sleep instead
			return false
		}
		if n > 0 && w.drain() {
			return true
		}
	}
}

// drain reads every queued event; true if one matters.
func (w *waker) drain() bool {
	hit := false
	for {
		n, err := syscall.Read(w.fd, w.buf)
		if n <= 0 || err != nil {
			return hit
		}
		for off := 0; off+syscall.SizeofInotifyEvent <= n; {
			ev := (*syscall.InotifyEvent)(unsafe.Pointer(&w.buf[off]))
			name := w.buf[off+syscall.SizeofInotifyEvent : off+syscall.SizeofInotifyEvent+int(ev.Len)]
			for len(name) > 0 && name[len(name)-1] == 0 {
				name = name[:len(name)-1]
			}
			if ev.Wd != w.dirWd || len(w.names) == 0 || w.names[string(name)] || ev.Mask&syscall.IN_Q_OVERFLOW != 0 {
				hit = true
			}
			off += syscall.SizeofInotifyEvent + int(ev.Len)
		}
	}
}

func (w *waker) close() {
	if w != nil {
		syscall.Close(w.fd)
	}
}
