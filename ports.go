package main

// Dev servers: processes listening on a TCP port (below 49152: ports the system hands out at
// random aren't a server someone chose), with the folder each one runs in.

import (
	"context"
	"os/exec"
	"strings"
	"time"
)

type listener struct {
	pid, cmd, cwd string
	ports         []string
}

// listenersLsof asks lsof (two calls: who listens, then where those processes run).
func listenersLsof() []listener {
	lsof := func(a ...string) string {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second) // a hung mount can stall lsof
		defer cancel()
		defer traced(append([]string{"lsof"}, a...)...)()
		b, _ := exec.CommandContext(ctx, "lsof", append([]string{"-nP", "-w"}, a...)...).Output()
		return string(b)
	}
	byPid := map[string]*listener{}
	var order []*listener
	var cur *listener
	for _, l := range lines(lsof("-iTCP", "-sTCP:LISTEN", "-Fpcn")) {
		switch l[0] {
		case 'p':
			if cur = byPid[l[1:]]; cur == nil {
				cur = &listener{pid: l[1:]}
				byPid[l[1:]] = cur
				order = append(order, cur)
			}
		case 'c':
			cur.cmd = l[1:]
		case 'n':
			if i := strings.LastIndexByte(l, ':'); i >= 0 && atoiJS(l[i+1:]) < 49152 && !contains(cur.ports, l[i+1:]) {
				cur.ports = append(cur.ports, l[i+1:])
			}
		}
	}
	var pids []string
	var out []listener
	for _, x := range order {
		if len(x.ports) > 0 {
			pids = append(pids, x.pid)
		}
	}
	if len(pids) == 0 {
		return nil
	}
	pid := ""
	for _, l := range lines(lsof("-a", "-p", strings.Join(pids, ","), "-d", "cwd", "-Fpn")) {
		if l[0] == 'p' {
			pid = l[1:]
		} else if l[0] == 'n' && byPid[pid] != nil {
			byPid[pid].cwd = l[1:]
		}
	}
	for _, x := range order {
		if len(x.ports) > 0 {
			out = append(out, *x)
		}
	}
	return out
}
