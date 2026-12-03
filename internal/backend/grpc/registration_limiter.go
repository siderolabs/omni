// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package grpc

import (
	"context"
	"net/netip"
	"strings"
	"sync"
	"time"

	"golang.org/x/time/rate"
	"google.golang.org/grpc/metadata"
)

const (
	registrationBurst         = 100
	registrationInterval      = 6 * time.Second // 10 per minute
	registrationSweepInterval = time.Minute
	forwardedForMetadataKey   = "x-forwarded-for"
	ipv6SourcePrefixLength    = 64
)

// SourceLimiter limits requests per source address using a non-LRU map that only sweeps idle entries.
type SourceLimiter struct {
	sources   map[string]*rate.Limiter
	lastSweep time.Time
	mu        sync.Mutex
}

// Allow reports whether source is permitted a token at now.
func (l *SourceLimiter) Allow(source string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	if l.sources == nil {
		l.sources = map[string]*rate.Limiter{}
	}

	if now.Sub(l.lastSweep) > registrationSweepInterval {
		for addr, limiter := range l.sources {
			if limiter.TokensAt(now) >= registrationBurst { // same as a new one
				delete(l.sources, addr)
			}
		}

		l.lastSweep = now
	}

	limiter, ok := l.sources[source]
	if !ok {
		limiter = rate.NewLimiter(rate.Every(registrationInterval), registrationBurst)
		l.sources[source] = limiter
	}

	return limiter.AllowN(now, 1)
}

// sourceAddress returns the first X-Forwarded-For entry, which is the client address set by setClientAddress (the
// REST gateway appends the connection address after it).
func sourceAddress(ctx context.Context) string {
	md, _ := metadata.FromIncomingContext(ctx)

	values := md.Get(forwardedForMetadataKey)
	if len(values) == 0 {
		return ""
	}

	first, _, _ := strings.Cut(values[0], ",")

	return SourceKey(strings.TrimSpace(first))
}

// SourceKey normalizes an IP string for rate limiting.
//
// An IPv6 address is reduced to its /64 prefix. Unlike with IPv4, a network usually gets a whole /64, and every host
// in it can use any address from it, so limiting single addresses would be easy to get around.
func SourceKey(raw string) string {
	addr, err := netip.ParseAddr(raw)
	if err != nil {
		return ""
	}

	addr = addr.Unmap()
	if addr.Is6() {
		return netip.PrefixFrom(addr, ipv6SourcePrefixLength).Masked().String()
	}

	return addr.String()
}
