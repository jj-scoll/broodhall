package main

// The UI has no login. On Linux the kernel says which user owns the other end of a loopback
// connection, so the UI answers only that user (and root, who can read the files anyway).

import (
	"encoding/binary"
	"fmt"
	"log"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"sync"
)

var (
	memdProcNet = []string{"/proc/net/tcp", "/proc/net/tcp6"}
	memdOwnUID  = os.Getuid
	// WSL can hand the daemon connections from Windows that have no Linux socket to look up.
	memdIsWSL = sync.OnceValue(func() bool {
		b, _ := os.ReadFile("/proc/sys/kernel/osrelease")
		return strings.Contains(strings.ToLower(string(b)), "microsoft")
	})
	memdNoPeerCheck sync.Once
)

// peerAllowed reports whether the client at remote, connected to local, may read the UI.
func peerAllowed(remote, local netip.AddrPort) bool {
	readable := false
	for range 3 { // the table is not read atomically, so a busy one can miss a row
		for _, path := range memdProcNet {
			b, err := os.ReadFile(path)
			if err != nil {
				continue
			}
			readable = true
			if uid, ok := socketOwner(string(b), remote, local); ok {
				return uid == memdOwnUID() || uid == 0
			}
		}
	}
	if !readable {
		memdNoPeerCheck.Do(func() { log.Print("memory ui: cannot read /proc/net/tcp; not checking who connects") })
		return true
	}
	return memdIsWSL()
}

// socketOwner finds the uid of the socket whose own address is remote and whose peer is local.
func socketOwner(table string, remote, local netip.AddrPort) (int, bool) {
	for _, line := range strings.Split(table, "\n") {
		f := strings.Fields(line)
		if len(f) < 8 {
			continue
		}
		a, okA := procAddr(f[1])
		b, okB := procAddr(f[2])
		if !okA || !okB || a != remote || b != local {
			continue
		}
		uid, err := strconv.Atoi(f[7])
		return uid, err == nil
	}
	return 0, false
}

// procAddr parses "0100007F:2517": the address as native-endian 32-bit words, then the port.
func procAddr(s string) (netip.AddrPort, bool) {
	host, port, ok := strings.Cut(s, ":")
	p, err := strconv.ParseUint(port, 16, 16)
	if !ok || err != nil || (len(host) != 8 && len(host) != 32) {
		return netip.AddrPort{}, false
	}
	var raw []byte
	for i := 0; i < len(host); i += 8 {
		var w uint32
		if _, err := fmt.Sscanf(host[i:i+8], "%08X", &w); err != nil {
			return netip.AddrPort{}, false
		}
		raw = binary.NativeEndian.AppendUint32(raw, w)
	}
	addr, ok := netip.AddrFromSlice(raw)
	return netip.AddrPortFrom(addr.Unmap(), uint16(p)), ok
}
