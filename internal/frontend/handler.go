// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

// Package frontend contains embedded web files and static handler implementation.
package frontend

import (
	"compress/gzip"
	"crypto/rand"
	"errors"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strings"

	"github.com/siderolabs/omni/internal/version"
)

const (
	index = "/index.html"

	// assetsDir holds the hashed files Vite builds.
	assetsDir = "/assets"
)

// indexData is filled into index.html.
type indexData struct {
	Nonce string
}

// StaticHandler serves embedded frontend files.
type StaticHandler struct {
	dist  fs.FS
	index *template.Template
}

// NewStaticHandler creates new static handler.
func NewStaticHandler() (*StaticHandler, error) {
	return newStaticHandler(Dist)
}

func newStaticHandler(dist fs.FS) (*StaticHandler, error) {
	content, err := fs.ReadFile(dist, path.Join("dist", index))
	if err != nil {
		return nil, fmt.Errorf("failed to read the frontend index.html: %w", err)
	}

	tmpl, err := template.New("index.html").Parse(string(content))
	if err != nil {
		return nil, fmt.Errorf("failed to parse the frontend index.html: %w", err)
	}

	// Catch unknown fields at startup.
	if err = tmpl.Execute(io.Discard, indexData{}); err != nil {
		return nil, fmt.Errorf("failed to render the frontend index.html: %w", err)
	}

	return &StaticHandler{
		dist:  dist,
		index: tmpl,
	}, nil
}

// ServeHTTP implements http.Handler.
func (handler *StaticHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	const options = http.MethodOptions + ", " + http.MethodGet + ", " + http.MethodHead

	switch r.Method {
	case http.MethodGet, http.MethodHead:
		handler.serveFile(w, r)

	case http.MethodOptions:
		w.Header().Set("Allow", options)

	default:
		w.Header().Set("Allow", options)
		http.Error(w, "read-only", http.StatusMethodNotAllowed)
	}
}

func (handler *StaticHandler) serveFile(w http.ResponseWriter, r *http.Request) {
	name := path.Clean("/" + r.URL.Path)

	w.Header().Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
	w.Header().Set("X-Content-Type-Options", "nosniff")

	// index.html is a template, never served raw.
	if name != index {
		file := path.Join("dist", name)

		// Most built files are only embedded gzipped.
		if isAsset(name) && isFile(handler.dist, file+".gz") {
			file += ".gz"
		}

		switch info, err := fs.Stat(handler.dist, file); {
		case err == nil && info.Mode().IsRegular():
			handler.serveStatic(w, r, name, file)

			return
		case err != nil && !errors.Is(err, fs.ErrNotExist):
			http.Error(w, "500 Internal Server Error", http.StatusInternalServerError)

			return
		case isAsset(name):
			// Removed by an upgrade: a 404 makes lazy-loaded chunks fail, and the frontend reloads.
			http.NotFound(w, r)

			return
		}
	}

	// Anything else is a frontend route.
	handler.serveIndex(w, r)
}

// serveStatic serves a file of the build: name is its URL path, file its path in dist.
func (handler *StaticHandler) serveStatic(w http.ResponseWriter, r *http.Request, name, file string) {
	if isAsset(name) {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		// Files from frontend/public keep their names, so revalidate them once per release.
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("ETag", `"`+version.Tag+`"`)
	}

	if path.Ext(file) == ".gz" {
		w.Header().Set("Content-Type", mime.TypeByExtension(path.Ext(name)))
		w.Header().Set("Vary", "Accept-Encoding")

		if !strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
			handler.serveUncompressed(w, file)

			return
		}

		w.Header().Set("Content-Encoding", "gzip")
	}

	http.ServeFileFS(w, r, handler.dist, file)
}

// serveUncompressed decompresses a gzipped file for the rare client without gzip.
func (handler *StaticHandler) serveUncompressed(w http.ResponseWriter, file string) {
	f, err := handler.dist.Open(file)
	if err != nil {
		http.Error(w, "500 Internal Server Error", http.StatusInternalServerError)

		return
	}

	defer f.Close() //nolint:errcheck

	gz, err := gzip.NewReader(f)
	if err != nil {
		http.Error(w, "500 Internal Server Error", http.StatusInternalServerError)

		return
	}

	io.Copy(w, gz) //nolint:errcheck
}

// serveIndex serves index.html with a new nonce.
func (handler *StaticHandler) serveIndex(w http.ResponseWriter, r *http.Request) {
	nonce := rand.Text()

	SetIndexHeaders(w.Header(), nonce)

	if r.Method == http.MethodHead {
		return
	}

	// Checked at startup, so this only fails if the client is gone.
	handler.index.Execute(w, indexData{Nonce: nonce}) //nolint:errcheck
}

func isFile(fsys fs.FS, name string) bool {
	info, err := fs.Stat(fsys, name)

	return err == nil && info.Mode().IsRegular()
}

func isAsset(name string) bool {
	return name == assetsDir || strings.HasPrefix(name, assetsDir+"/")
}

// SetIndexHeaders sets the headers of index.html, embedded or from the dev server.
func SetIndexHeaders(header http.Header, nonce string) {
	header.Set("Content-Type", "text/html; charset=utf-8")
	header.Set("Cache-Control", "no-cache")
	header.Set("Referrer-Policy", "strict-origin-when-cross-origin")

	header.Set(
		"Content-Security-Policy",
		"upgrade-insecure-requests"+
			";default-src 'self'"+
			fmt.Sprintf(";script-src 'self' 'nonce-%s' https://*.userpilot.io https://*.posthog.com", nonce)+
			";media-src 'self' https://js.userpilot.io"+
			";img-src * data:"+
			";connect-src 'self' https://*.auth0.com https://*.userpilot.io wss://*.userpilot.io https://*.posthog.com"+
			";font-src 'self' data: https://fonts.googleapis.com https://fonts.gstatic.com https://fonts.userpilot.io"+
			// We are forced to use unsafe-inline for style-src due to monaco-editor https://github.com/microsoft/monaco-editor/issues/271
			";style-src 'self' 'unsafe-inline' data: https://fonts.googleapis.com"+
			";frame-src https://www.youtube.com/embed/ https://*.auth0.com",
	)

	header.Set("X-Frame-Options", "SAMEORIGIN")
	header.Set(
		"Permissions-Policy", strings.Join([]string{
			"accelerometer=()",
			"autoplay=()",
			"bluetooth=()",
			"camera=()",
			"clipboard-read=(self)",
			"clipboard-write=(self)",
			"cross-origin-isolated=()",
			"display-capture=()",
			"encrypted-media=()",
			"fullscreen=()",
			"geolocation=()",
			"gyroscope=()",
			"hid=()",
			"idle-detection=()",
			"magnetometer=()",
			"microphone=()",
			"midi=()",
			"payment=()",
			"picture-in-picture=()",
			"publickey-credentials-create=()",
			"publickey-credentials-get=()",
			"screen-wake-lock=()",
			"serial=()",
			"sync-xhr=()",
			"usb=()",
			"web-share=()",
			"window-management=()",
			"xr-spatial-tracking=()",
		}, ", "),
	)
}
