package main

import "testing"

// TestPanicsComeHome: a panic in each's or background's work reaches the goroutine that waits,
// where main's recover handles it, instead of ending the process from another goroutine.
func TestPanicsComeHome(t *testing.T) {
	caught := func(f func()) (p any) {
		defer func() { p = recover() }()
		f()
		return nil
	}
	if p := caught(func() {
		each(8, func(i int) {
			if i == 5 {
				panic("boom")
			}
		})
	}); p != "boom" {
		t.Fatalf("each: got %v", p)
	}
	wait := background(func() { panic(exitCode(3)) })
	if p := caught(wait); p != exitCode(3) {
		t.Fatalf("background: got %v", p)
	}
	n := 0
	if p := caught(func() { each(4, func(int) {}); background(func() { n = 1 })() }); p != nil || n != 1 {
		t.Fatalf("no panic: got %v, n=%d", p, n)
	}
}
