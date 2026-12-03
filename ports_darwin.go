package main

// On macOS, read the kernel's process table directly (proc_info, the call lsof itself makes):
// lsof walks every open file of every process and takes about 60ms of CPU; asking for just the
// sockets takes a few.

import (
	"strconv"
	"syscall"
	"unsafe"
)

const (
	sysProcInfo   = 336      // SYS_proc_info
	callListPids  = 1        // PROC_INFO_CALL_LISTPIDS
	callPidInfo   = 2        // PROC_INFO_CALL_PIDINFO
	callPidFdInfo = 3        // PROC_INFO_CALL_PIDFDINFO
	allPids       = 1        // PROC_ALL_PIDS
	pidListFds    = 1        // PROC_PIDLISTFDS: proc_fdinfo {int32 fd; uint32 type}
	pidBsdInfo    = 3        // PROC_PIDTBSDINFO: proc_bsdinfo, 136 bytes
	pidVnodePath  = 9        // PROC_PIDVNODEPATHINFO: proc_vnodepathinfo, 2352 bytes
	fdSocketInfo  = 3        // PROC_PIDFDSOCKETINFO: socket_fdinfo, 792 bytes
	fdTypeSocket  = 2        // PROX_FDTYPE_SOCKET
	sockinfoTCP   = 2        // SOCKINFO_TCP
	tcpListen     = 1        // TSI_S_LISTEN
	offKind       = 24 + 232 // socket_fdinfo: proc_fileinfo (24) + socket_info.soi_kind
	offLport      = 24 + 244 // ... + soi_proto.pri_tcp.tcpsi_ini.insi_lport (network order)
	offTCPState   = 24 + 320 // ... + soi_proto.pri_tcp.tcpsi_state
	offComm       = 48       // proc_bsdinfo.pbi_comm[16]
	offName       = 64       // proc_bsdinfo.pbi_name[32]
	offCwd        = 152      // proc_vnodepathinfo.pvi_cdir.vip_path[1024]
)

func procInfo(call, pid, flavor int, arg uint64, buf []byte) int {
	var p unsafe.Pointer
	if len(buf) > 0 {
		p = unsafe.Pointer(&buf[0])
	}
	r, _, e := syscall.Syscall6(sysProcInfo, uintptr(call), uintptr(pid), uintptr(flavor), uintptr(arg), uintptr(p), uintptr(len(buf)))
	if e != 0 {
		return -1
	}
	return int(r)
}

func cstr(b []byte) string {
	for i, c := range b {
		if c == 0 {
			return string(b[:i])
		}
	}
	return string(b)
}

func listeners() []listener {
	n := procInfo(callListPids, allPids, 0, 0, nil)
	if n <= 0 {
		return listenersLsof()
	}
	pids := make([]byte, n+4096) // room for processes started meanwhile
	if n = procInfo(callListPids, allPids, 0, 0, pids); n <= 0 {
		return listenersLsof()
	}
	fds := make([]byte, 8*1024)
	si := make([]byte, 792)
	var out []listener
	for i := 0; i+4 <= n; i += 4 {
		pid := int(*(*int32)(unsafe.Pointer(&pids[i])))
		if pid <= 0 {
			continue
		}
		m := procInfo(callPidInfo, pid, pidListFds, 0, fds)
		for m == len(fds) { // more open files than fit: ask again with more room
			fds = make([]byte, 2*len(fds))
			m = procInfo(callPidInfo, pid, pidListFds, 0, fds)
		}
		var ports []string
		for j := 0; j+8 <= m; j += 8 {
			if *(*uint32)(unsafe.Pointer(&fds[j+4])) != fdTypeSocket {
				continue
			}
			fd := *(*int32)(unsafe.Pointer(&fds[j]))
			if procInfo(callPidFdInfo, pid, fdSocketInfo, uint64(fd), si) < len(si) ||
				*(*int32)(unsafe.Pointer(&si[offKind])) != sockinfoTCP || *(*int32)(unsafe.Pointer(&si[offTCPState])) != tcpListen {
				continue
			}
			lp := *(*int32)(unsafe.Pointer(&si[offLport]))
			port := strconv.Itoa(int(lp>>8&0xff | (lp&0xff)<<8))
			if atoiJS(port) < 49152 && !contains(ports, port) {
				ports = append(ports, port)
			}
		}
		if len(ports) == 0 {
			continue
		}
		bsd, vp := make([]byte, 136), make([]byte, 2352)
		l := listener{pid: strconv.Itoa(pid), ports: ports}
		if procInfo(callPidInfo, pid, pidBsdInfo, 0, bsd) == len(bsd) {
			if l.cmd = cstr(bsd[offName : offName+32]); l.cmd == "" {
				l.cmd = cstr(bsd[offComm : offComm+16])
			}
		}
		if procInfo(callPidInfo, pid, pidVnodePath, 0, vp) == len(vp) {
			l.cwd = cstr(vp[offCwd : offCwd+1024])
		}
		out = append(out, l)
	}
	return out
}
