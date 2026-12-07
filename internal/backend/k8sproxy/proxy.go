// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package k8sproxy

import (
	"net"
	"net/http"
	"net/http/httputil"

	"go.uber.org/zap"

	"github.com/siderolabs/omni/internal/backend/logging"
	"github.com/siderolabs/omni/internal/pkg/ctxstore"
	"github.com/siderolabs/omni/internal/pkg/grpcutil/grpczap/ctxzap"
)

// proxyHandler implements the HTTP reverse proxy.
type proxyHandler struct {
	multiplexer *multiplexer
	proxy       *httputil.ReverseProxy
}

func newProxyHandler(m *multiplexer, logger *zap.Logger) *proxyHandler {
	p := &proxyHandler{
		multiplexer: m,
	}

	logger = logger.With(logging.Component("k8s_proxy"))

	p.proxy = &httputil.ReverseProxy{
		Rewrite:   p.rewrite,
		Transport: m,
		ErrorLog:  zap.NewStdLog(logger),
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			ctxzap.Error(r.Context(), "proxy handling error", zap.Error(err))

			http.Error(w, "proxy error", http.StatusBadGateway)
		},
	}

	return p
}

// rewrite sets the target URL and the headers for the reverse proxy.
func (p *proxyHandler) rewrite(req *httputil.ProxyRequest) {
	// read from the inbound request: a header the client lists in Connection is gone from the outbound one
	req.Out.Header = forwardHeaders(req.Out.Header, req.In.Header)

	setForwardedFor(req)

	clusterNameVal, ok := ctxstore.Value[clusterContextKey](req.In.Context())
	if !ok {
		ctxzap.Error(req.In.Context(), "cluster name not found in request context")

		return
	}

	connector, err := p.multiplexer.getClusterConnector(req.In.Context(), clusterNameVal.ClusterName)
	if err != nil {
		ctxzap.Error(req.In.Context(), "failed to get cluster connector", zap.Error(err))

		return
	}

	req.Out.URL.Scheme = "https"
	req.Out.URL.Host = connector.apiHost
}

// setForwardedFor sets X-Forwarded-For to the client address followed by the address that connected to Omni, so
// that the apiserver audit log has the client first in sourceIPs.
func setForwardedFor(req *httputil.ProxyRequest) {
	const header string = "X-Forwarded-For"

	defer req.SetXForwarded() // appends the hop

	client := req.In.Header.Get(header)
	// Don't worry about recording if we don't have the header.
	if client == "" {
		return
	}

	hop, _, err := net.SplitHostPort(req.In.RemoteAddr)

	// If we either: cannot parse the current remote address, or
	// the current client is not the same as the hop, then record.
	if err != nil || client != hop {
		req.Out.Header.Set(header, client)
	}
}

func (p *proxyHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.proxy.ServeHTTP(w, r)
}
