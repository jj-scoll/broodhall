package main

import (
	"net"
	"net/http"
	"net/netip"
)

// sameUserOnly refuses UI requests that come from another user of this machine.
func sameUserOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		remote, err := netip.ParseAddrPort(r.RemoteAddr)
		local, ok := r.Context().Value(http.LocalAddrContextKey).(*net.TCPAddr)
		if err != nil || !ok || !peerAllowed(unmap(remote), unmap(local.AddrPort())) {
			http.Error(w, "forbidden: this memory belongs to another user", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func unmap(a netip.AddrPort) netip.AddrPort {
	return netip.AddrPortFrom(a.Addr().Unmap(), a.Port())
}
