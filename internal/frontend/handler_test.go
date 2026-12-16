// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package frontend_test

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/siderolabs/omni/internal/frontend"
)

func TestStaticHandler(t *testing.T) {
	t.Parallel()

	handler, err := frontend.NewStaticHandlerFS(fstest.MapFS{
		"dist/index.html":                    {Data: []byte(`<script nonce="{{.Nonce}}" src="/assets/oindex-abc123.js"></script>`)},
		"dist/favicon.ico":                   {Data: []byte("icon")},
		"dist/assets/oindex-abc123.js":       {Data: []byte("entry")},
		"dist/assets/o_machine_-def456.js":   {Data: []byte("chunk")},
		"dist/assets/oFont-ghi789.woff2":     {Data: []byte("font")},
		"dist/assets/nested/oThing-jkl0.css": {Data: []byte("css")},
	})
	require.NoError(t, err)

	const immutable = "public, max-age=31536000, immutable"

	for _, tt := range []struct {
		name         string
		path         string
		wantCache    string
		wantBody     string
		wantStatus   int
		wantNonce    bool
		wantNotFound bool
	}{
		{name: "entry", path: "/assets/oindex-abc123.js", wantStatus: http.StatusOK, wantCache: immutable, wantBody: "entry"},
		{name: "chunk named with underscores", path: "/assets/o_machine_-def456.js", wantStatus: http.StatusOK, wantCache: immutable, wantBody: "chunk"},
		{name: "font", path: "/assets/oFont-ghi789.woff2", wantStatus: http.StatusOK, wantCache: immutable, wantBody: "font"},
		{name: "nested asset", path: "/assets/nested/oThing-jkl0.css", wantStatus: http.StatusOK, wantCache: immutable, wantBody: "css"},
		{name: "public file", path: "/favicon.ico", wantStatus: http.StatusOK, wantCache: "no-cache", wantBody: "icon"},
		{name: "missing asset", path: "/assets/oindex-old000.js", wantStatus: http.StatusNotFound, wantNotFound: true},
		{name: "assets directory", path: "/assets/", wantStatus: http.StatusNotFound, wantNotFound: true},
		{name: "root", path: "/", wantStatus: http.StatusOK, wantCache: "no-cache", wantNonce: true},
		{name: "index", path: "/index.html", wantStatus: http.StatusOK, wantCache: "no-cache", wantNonce: true},
		{name: "frontend route", path: "/clusters/talos-default", wantStatus: http.StatusOK, wantCache: "no-cache", wantNonce: true},
		{name: "escape attempt", path: "/assets/../../frontend.go", wantStatus: http.StatusOK, wantCache: "no-cache", wantNonce: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			w := httptest.NewRecorder()

			handler.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, tt.path, nil))

			require.Equal(t, tt.wantStatus, w.Code)
			assert.Equal(t, "nosniff", w.Header().Get("X-Content-Type-Options"))
			assert.Empty(t, w.Header().Get("Vary"), "Vary is left to the compression handler")

			switch {
			case tt.wantNotFound:
				assert.Empty(t, w.Header().Get("Cache-Control"))
				assert.NotContains(t, w.Body.String(), "<script")
			case tt.wantNonce:
				assert.Equal(t, tt.wantCache, w.Header().Get("Cache-Control"))
				assert.Equal(t, "text/html; charset=utf-8", w.Header().Get("Content-Type"))
				assert.Empty(t, w.Header().Get("Last-Modified"), "index.html differs on every request, so it has no validator")
				assert.Empty(t, w.Header().Get("ETag"), "index.html differs on every request, so it has no validator")

				match := regexp.MustCompile(`nonce="([^"]+)"`).FindStringSubmatch(w.Body.String())
				require.Len(t, match, 2)
				assert.Contains(t, w.Header().Get("Content-Security-Policy"), "'nonce-"+match[1]+"'")
			default:
				assert.Equal(t, tt.wantCache, w.Header().Get("Cache-Control"))
				assert.Equal(t, tt.wantBody, w.Body.String())
			}
		})
	}
}

func TestStaticHandlerRevalidatesPublicFiles(t *testing.T) {
	t.Parallel()

	handler, err := frontend.NewStaticHandlerFS(fstest.MapFS{
		"dist/index.html":  {Data: []byte("index")},
		"dist/favicon.ico": {Data: []byte("icon")},
	})
	require.NoError(t, err)

	w := httptest.NewRecorder()

	handler.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/favicon.ico", nil))
	require.Equal(t, http.StatusOK, w.Code)
	require.NotEmpty(t, w.Header().Get("ETag"))

	r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/favicon.ico", nil)
	r.Header.Set("If-None-Match", w.Header().Get("ETag"))

	w = httptest.NewRecorder()

	handler.ServeHTTP(w, r)

	assert.Equal(t, http.StatusNotModified, w.Code)
	assert.Empty(t, w.Body.String())
}

func TestStaticHandlerIndexHead(t *testing.T) {
	t.Parallel()

	handler, err := frontend.NewStaticHandlerFS(fstest.MapFS{
		"dist/index.html": {Data: []byte(`<script nonce="{{.Nonce}}"></script>`)},
	})
	require.NoError(t, err)

	w := httptest.NewRecorder()

	handler.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodHead, "/clusters", nil))

	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "text/html; charset=utf-8", w.Header().Get("Content-Type"))
	assert.Contains(t, w.Header().Get("Content-Security-Policy"), "'nonce-")
	assert.Empty(t, w.Body.String())
}

func TestStaticHandlerChecksIndex(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name    string
		dist    fstest.MapFS
		wantErr string
	}{
		{name: "missing", dist: fstest.MapFS{}, wantErr: "failed to read"},
		{name: "invalid template", dist: fstest.MapFS{"dist/index.html": {Data: []byte("{{.Nonce")}}, wantErr: "failed to parse"},
		{name: "unknown field", dist: fstest.MapFS{"dist/index.html": {Data: []byte("{{.Config}}")}}, wantErr: "failed to render"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, err := frontend.NewStaticHandlerFS(tt.dist)
			assert.ErrorContains(t, err, tt.wantErr)
		})
	}
}
