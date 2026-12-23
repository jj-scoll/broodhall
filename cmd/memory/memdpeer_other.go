//go:build !linux

package main

import "net/netip"

// Outside Linux nothing checks who connects to the UI; docs/memory/ui-and-quack.md says so.
func peerAllowed(remote, local netip.AddrPort) bool { return true }
