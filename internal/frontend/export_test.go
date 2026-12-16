// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package frontend

import "io/fs"

// NewStaticHandlerFS creates a static handler which serves the files under dist/ in the given file system.
func NewStaticHandlerFS(dist fs.FS) (*StaticHandler, error) {
	return newStaticHandler(dist)
}
