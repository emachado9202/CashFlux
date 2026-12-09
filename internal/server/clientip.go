// SPDX-License-Identifier: MIT

//go:build !js || !wasm

package server

import (
	"context"
	"net/http"
	"strings"

	"google.golang.org/grpc/peer"
)

// rpcClientIPKey is the context key under which withRPCClientIP stores the
// rate-limit client address of a gRPC-over-WebSocket connection.
type rpcClientIPKey struct{}

// unknownRPCClientIP is the shared bucket for calls whose address cannot be
// determined. It is never derived from caller input.
const unknownRPCClientIP = "unknown"

// withRPCClientIP records the client address of the WebSocket upgrade
// request in its context before the gRPC tunnel takes over. The tunnel
// serves every RPC on that connection under the upgrade request's context,
// so pre-auth handlers can rate limit by address through rpcClientIP. The
// address comes from rateLimitClientIP, which honours forwarding headers
// only from configured trusted proxies.
func withRPCClientIP(cfg Config, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ip := rateLimitClientIP(r, cfg)
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), rpcClientIPKey{}, ip)))
	})
}

// rpcClientIP returns the rate-limit address of the caller behind ctx: the
// address withRPCClientIP recorded, else the gRPC peer's host, else a fixed
// shared bucket.
func rpcClientIP(ctx context.Context) string {
	if ip, ok := ctx.Value(rpcClientIPKey{}).(string); ok && strings.TrimSpace(ip) != "" {
		return ip
	}
	if p, ok := peer.FromContext(ctx); ok && p.Addr != nil {
		if host := remoteHost(p.Addr.String()); host != "" && host != "unknown" {
			return host
		}
	}
	return unknownRPCClientIP
}
