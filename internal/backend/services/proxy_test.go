// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package services_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"

	"github.com/siderolabs/omni/internal/backend/services"
	"github.com/siderolabs/omni/internal/pkg/config"
)

func TestFrontendHandler(t *testing.T) {
	t.Parallel()

	devServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/src/main.ts":
			w.Header().Set("Content-Type", "text/javascript")
			io.WriteString(w, "console.log('main')") //nolint:errcheck
		default:
			// Vite serves index.html for page routes.
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, `<script type="module" src="/@vite/client" nonce="`+services.DevServerNonce+`"></script>`) //nolint:errcheck
		}
	}))
	t.Cleanup(devServer.Close)

	var proxyConfig config.DevServerProxyService

	proxyConfig.SetProxyTo(devServer.URL)

	handler, err := services.NewFrontendHandler(proxyConfig, zaptest.NewLogger(t))
	require.NoError(t, err)

	t.Run("page", func(t *testing.T) {
		t.Parallel()

		w := httptest.NewRecorder()

		handler.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/clusters/talos-default", nil))

		require.Equal(t, http.StatusOK, w.Code)
		assert.Equal(t, "text/html; charset=utf-8", w.Header().Get("Content-Type"))
		assert.Equal(t, "no-cache", w.Header().Get("Cache-Control"))
		assert.Equal(t, "SAMEORIGIN", w.Header().Get("X-Frame-Options"))
		assert.NotEmpty(t, w.Header().Get("Permissions-Policy"))
		assert.Contains(t, w.Header().Get("Content-Security-Policy"), "'nonce-"+services.DevServerNonce+"'")
	})

	t.Run("module", func(t *testing.T) {
		t.Parallel()

		w := httptest.NewRecorder()

		handler.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/src/main.ts", nil))

		require.Equal(t, http.StatusOK, w.Code)
		assert.Equal(t, "console.log('main')", w.Body.String())
		assert.Empty(t, w.Header().Get("Content-Security-Policy"))
		assert.Empty(t, w.Header().Get("Permissions-Policy"))
	})
}
