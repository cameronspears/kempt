package main

// KEMPT_TRACE=<file>: append one line per process kempt starts (and per marked step), for timing
// where a command spends its time: "<pid> <start, µs since epoch> <µs taken> <what>". Off unless set.

import (
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"
)

var traceFile = os.Getenv("KEMPT_TRACE")

// traced: call at the start of something worth timing; call what it returns at the end.
func traced(what ...string) func() {
	if traceFile == "" {
		return func() {}
	}
	t := time.Now()
	return func() { traceLine(t, time.Since(t), strings.Join(what, " ")) }
}

// traceMark: a point in time ("lock taken").
func traceMark(what string) {
	if traceFile != "" {
		traceLine(time.Now(), 0, "# "+what)
	}
}

// traceCPU: at exit, the CPU this process and the processes it waited for used.
func traceCPU() {
	if traceFile == "" {
		return
	}
	var me, kids syscall.Rusage
	_ = syscall.Getrusage(syscall.RUSAGE_SELF, &me)
	_ = syscall.Getrusage(syscall.RUSAGE_CHILDREN, &kids)
	ms := func(t syscall.Timeval) string {
		return strconv.FormatFloat(float64(t.Sec)*1e3+float64(t.Usec)/1e3, 'f', 1, 64)
	}
	traceMark("cpu kempt " + ms(me.Utime) + " + " + ms(me.Stime) + " sys, children " + ms(kids.Utime) + " + " + ms(kids.Stime) + " sys")
}

func traceLine(t time.Time, d time.Duration, what string) {
	if len(what) > 200 {
		what = what[:200]
	}
	l := strconv.Itoa(os.Getpid()) + " " + strconv.FormatInt(t.UnixMicro(), 10) + " " + strconv.FormatInt(d.Microseconds(), 10) + " " + strings.ReplaceAll(what, "\n", " ") + "\n"
	if f, err := os.OpenFile(traceFile, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
		_, _ = f.WriteString(l)
		f.Close()
	}
}
