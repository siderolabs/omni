// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package frontend_test

import (
	"bytes"
	"compress/gzip"
	"io"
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
		"dist/index.html":                       {Data: []byte(`<script nonce="{{.Nonce}}" src="/assets/oindex-abc123.js"></script>`)},
		"dist/favicon.ico":                      {Data: []byte("icon")},
		"dist/assets/oindex-abc123.js.gz":       {Data: gzipped(t, "entry")},
		"dist/assets/o_machine_-def456.js.gz":   {Data: gzipped(t, "chunk")},
		"dist/assets/oFont-ghi789.woff2":        {Data: []byte("font")},
		"dist/assets/nested/oThing-jkl0.css.gz": {Data: gzipped(t, "css")},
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

func TestStaticHandlerGzip(t *testing.T) {
	t.Parallel()

	handler, err := frontend.NewStaticHandlerFS(fstest.MapFS{
		"dist/index.html":                 {Data: []byte("index")},
		"dist/assets/oindex-abc123.js.gz": {Data: gzipped(t, "entry")},
	})
	require.NoError(t, err)

	for _, tt := range []struct {
		name           string
		acceptEncoding string
		wantBody       string
		wantGzip       bool
	}{
		{name: "gzip", acceptEncoding: "gzip, deflate, br", wantGzip: true, wantBody: "entry"},
		{name: "no encoding", wantBody: "entry"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/assets/oindex-abc123.js", nil)
			r.Header.Set("Accept-Encoding", tt.acceptEncoding)

			w := httptest.NewRecorder()

			handler.ServeHTTP(w, r)

			require.Equal(t, http.StatusOK, w.Code)
			assert.Equal(t, "text/javascript; charset=utf-8", w.Header().Get("Content-Type"))
			assert.Equal(t, "Accept-Encoding", w.Header().Get("Vary"))
			assert.Equal(t, "public, max-age=31536000, immutable", w.Header().Get("Cache-Control"))

			body := w.Body.Bytes()

			if tt.wantGzip {
				assert.Equal(t, "gzip", w.Header().Get("Content-Encoding"))

				gz, err := gzip.NewReader(bytes.NewReader(body))
				require.NoError(t, err)

				body, err = io.ReadAll(gz)
				require.NoError(t, err)
			} else {
				assert.Empty(t, w.Header().Get("Content-Encoding"))
			}

			assert.Equal(t, tt.wantBody, string(body))
		})
	}
}

func gzipped(t *testing.T, content string) []byte {
	t.Helper()

	var b bytes.Buffer

	gz := gzip.NewWriter(&b)

	_, err := gz.Write([]byte(content))
	require.NoError(t, err)
	require.NoError(t, gz.Close())

	return b.Bytes()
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
