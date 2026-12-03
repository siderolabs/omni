// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package backend

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/hashicorp/go-cleanhttp"

	grpcomni "github.com/siderolabs/omni/internal/backend/grpc"
)

const (
	oidcMaxRequestBytes     = 16 << 10 // 16 KiB
	oidcProviderHTTPTimeout = 30 * time.Second
	oidcJWKSCacheTTL        = time.Minute
	oidcMaxResponseBytes    = 1 << 20 // 1 MiB
)

func wrapOIDCHandler(next http.Handler) http.Handler {
	return wrapOIDCRequestLimits(next, func(req *http.Request) bool {
		return req.URL.Path == "/authorize"
	})
}

func wrapOIDCConsumeHandler(next http.Handler) http.Handler {
	return wrapOIDCRequestLimits(next, func(*http.Request) bool {
		return true
	})
}

func wrapOIDCRequestLimits(next http.Handler, shouldLimit func(*http.Request) bool) http.Handler {
	var limiter grpcomni.SourceLimiter

	limited := http.MaxBytesHandler(next, oidcMaxRequestBytes)

	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if len(req.URL.RawQuery) > oidcMaxRequestBytes {
			http.Error(w, "request query too large", http.StatusRequestURITooLong)

			return
		}

		if shouldLimit(req) && !limiter.Allow(oidcSourceKey(req), time.Now()) {
			http.Error(w, "too many authorization requests, try again later", http.StatusTooManyRequests)

			return
		}

		limited.ServeHTTP(w, req)
	})
}

func oidcSourceKey(req *http.Request) string {
	return grpcomni.SourceKey(req.Header.Get(forwardedForHeader))
}

type cachedHTTPResponse struct {
	expiresAt time.Time
	header    http.Header
	url       string
	body      []byte
}

type oidcCachedTransport struct {
	base   http.RoundTripper
	now    func() time.Time
	cached cachedHTTPResponse
	mu     sync.Mutex
}

func newOIDCProviderHTTPClient(now func() time.Time) *http.Client {
	if now == nil {
		now = time.Now
	}

	return &http.Client{
		Timeout: oidcProviderHTTPTimeout,
		Transport: &oidcCachedTransport{
			base: cleanhttp.DefaultTransport(),
			now:  now,
		},
	}
}

func (t *oidcCachedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method != http.MethodGet {
		return t.base.RoundTrip(req)
	}

	key := req.URL.String()

	if entry, ok := t.getCached(key); ok {
		return buildCachedResponse(req, entry), nil
	}

	resp, err := t.base.RoundTrip(req)
	if err != nil {
		return nil, err
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, oidcMaxResponseBytes+1))
	resp.Body.Close() //nolint:errcheck

	if err != nil {
		return nil, err
	}

	if len(body) > oidcMaxResponseBytes {
		return nil, fmt.Errorf("oidc provider response exceeds %d bytes", oidcMaxResponseBytes)
	}

	if resp.StatusCode != http.StatusOK {
		resp.Body = io.NopCloser(bytes.NewReader(body))
		resp.ContentLength = int64(len(body))

		return resp, nil
	}

	entry := cachedHTTPResponse{
		expiresAt: t.now().Add(oidcJWKSCacheTTL),
		header:    resp.Header,
		url:       key,
		body:      body,
	}

	t.mu.Lock()
	t.cached = entry
	t.mu.Unlock()

	return buildCachedResponse(req, entry), nil
}

func (t *oidcCachedTransport) getCached(key string) (cachedHTTPResponse, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()

	if t.cached.url != key || !t.now().Before(t.cached.expiresAt) {
		return cachedHTTPResponse{}, false
	}

	return t.cached, true
}

func buildCachedResponse(req *http.Request, entry cachedHTTPResponse) *http.Response {
	return &http.Response{
		StatusCode:    http.StatusOK,
		Status:        "200 OK",
		Proto:         "HTTP/1.1",
		ProtoMajor:    1,
		ProtoMinor:    1,
		Header:        entry.header.Clone(),
		Body:          io.NopCloser(bytes.NewReader(entry.body)),
		ContentLength: int64(len(entry.body)),
		Request:       req,
	}
}
