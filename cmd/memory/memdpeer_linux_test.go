package main

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"testing"
)

func TestMemdUIAnswersOnlyItsOwnUser(t *testing.T) {
	srv := httptest.NewServer(sameUserOnly(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})))
	defer srv.Close()
	status := func() int {
		t.Helper()
		resp, err := http.Get(srv.URL)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if got := status(); got != http.StatusOK {
		t.Errorf("own user: status %d", got)
	}
	if os.Getuid() == 0 {
		t.Skip("root is always allowed")
	}
	// The kernel reports this process as the owner; the daemon now believes it runs as
	// someone else, which is what another user's connection looks like.
	own := memdOwnUID
	memdOwnUID = func() int { return own() + 1 }
	defer func() { memdOwnUID = own }()
	if got := status(); got != http.StatusForbidden {
		t.Errorf("another user: status %d", got)
	}
}

func TestMemdDaemonChecksWhoAsksTheUI(t *testing.T) {
	serveRoots(t, t.TempDir(), map[string]string{t.TempDir(): "a"})
	if os.Getuid() == 0 {
		t.Skip("root is always allowed")
	}
	if _, err := os.ReadFile("/proc/net/tcp"); err != nil {
		t.Skip("no /proc/net/tcp")
	}
	own := memdOwnUID
	memdOwnUID = func() int { return own() + 1 } // this test is now "another user"
	t.Cleanup(func() { memdOwnUID = own })
	var status int
	waitFor(t, "the UI", func() bool {
		resp, err := http.Get("http://" + memdUIAddr + "/")
		if err != nil {
			return false
		}
		resp.Body.Close()
		status = resp.StatusCode
		return true
	})
	if status != http.StatusForbidden {
		t.Errorf("the UI answered another user: status %d", status)
	}
}

func TestMemdSocketOwner(t *testing.T) {
	// Little-endian rows as Linux on amd64 and arm64 prints them.
	table := `  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 0100007F:2517 0100007F:D431 01 00000000:00000000 00:00000000 00000000  1000        0 1
   1: 0100007F:D431 0100007F:2517 01 00000000:00000000 00:00000000 00000000  1001        0 2
   2: 0000000000000000FFFF00000100007F:D432 0000000000000000FFFF00000100007F:2517 01 00000000:00000000 00:00000000 00000000  1002        0 3
`
	local := netip.MustParseAddrPort("127.0.0.1:9495")
	for port, want := range map[string]int{"127.0.0.1:54321": 1001, "127.0.0.1:54322": 1002} {
		got, ok := socketOwner(table, netip.MustParseAddrPort(port), local)
		if !ok || got != want {
			t.Errorf("%s: owner %d %v, want %d", port, got, ok, want)
		}
	}
	if _, ok := socketOwner(table, netip.MustParseAddrPort("127.0.0.1:1"), local); ok {
		t.Error("found a socket that is not there")
	}
}
