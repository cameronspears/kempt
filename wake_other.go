//go:build !linux

package main

import "time"

// waker: on Linux, inotify wakes a waiting agent when a file it cares about changes; elsewhere it
// looks again after the given time.
type waker struct{}

func newWaker(dir string, names []string, files ...string) *waker { return nil }
func (w *waker) wait(d time.Duration)                             { time.Sleep(d) }
func (w *waker) close()                                           {}
