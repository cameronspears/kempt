package main

// On Linux, read the kernel's tables directly: listening sockets from /proc/net/tcp and tcp6,
// then which process holds each one from /proc/<pid>/fd. lsof does the same walk over every open
// file of every process, twice, and takes about 3 ms plus two process starts.

import (
	"os"
	"sort"
	"strconv"
	"strings"
)

func listeners() []listener {
	ports := map[string][]string{} // socket inode -> its ports
	for _, f := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		s, _ := os.ReadFile(f)
		for _, l := range strings.Split(string(s), "\n")[1:] {
			x := strings.Fields(l)           // sl local_address rem_address st ... uid timeout inode
			if len(x) < 10 || x[3] != "0A" { // 0A: LISTEN
				continue
			}
			i := strings.LastIndexByte(x[1], ':')
			p, err := strconv.ParseUint(x[1][i+1:], 16, 32)
			if err != nil || p >= 49152 || x[9] == "0" {
				continue
			}
			if ps := strconv.FormatUint(p, 10); !contains(ports[x[9]], ps) {
				ports[x[9]] = append(ports[x[9]], ps)
			}
		}
	}
	if len(ports) == 0 {
		return nil
	}
	procs, _ := os.ReadDir("/proc")
	var pids []int
	for _, d := range procs {
		if n, err := strconv.Atoi(d.Name()); err == nil {
			pids = append(pids, n)
		}
	}
	sort.Ints(pids)
	var out []listener
	for _, n := range pids {
		pid := strconv.Itoa(n)
		fds, err := os.ReadDir("/proc/" + pid + "/fd")
		if err != nil {
			continue // not ours to see, or gone
		}
		var mine []string
		for _, fd := range fds {
			t, err := os.Readlink("/proc/" + pid + "/fd/" + fd.Name())
			if err != nil || !strings.HasPrefix(t, "socket:[") {
				continue
			}
			for _, p := range ports[t[8:len(t)-1]] {
				if !contains(mine, p) {
					mine = append(mine, p)
				}
			}
		}
		if len(mine) == 0 {
			continue
		}
		comm, _ := os.ReadFile("/proc/" + pid + "/comm")
		cwd, _ := os.Readlink("/proc/" + pid + "/cwd")
		out = append(out, listener{pid: pid, cmd: strings.TrimSpace(string(comm)), cwd: cwd, ports: mine})
	}
	return out
}
