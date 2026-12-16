// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.
import { readFile, rm, writeFile } from 'node:fs/promises'
import { join } from 'node:path'
import { promisify } from 'node:util'
import { constants, gzip } from 'node:zlib'

import type { Plugin } from 'vite'

const gzipAsync = promisify(gzip)

// File types worth compressing, and whose Content-Type the backend knows from the extension alone.
const compressible = /\.(js|css|svg|json|wasm)$/

/**
 * Replaces the compressible files under assets/ with gzipped copies (`*.gz`), which the backend serves as they are.
 * See ../internal/frontend/handler.go.
 */
export function precompress(): Plugin {
  return {
    name: 'precompress',
    apply: 'build',
    async writeBundle({ dir = 'dist' }, bundle) {
      const jobs = Object.keys(bundle)
        .filter((name) => name.startsWith('assets/') && compressible.test(name))
        .map((name) => compressFile(join(dir, name)))

      await Promise.all(jobs)
    },
  }
}

async function compressFile(file: string) {
  const fileContents = await readFile(file)
  const compressedContents = await gzipAsync(fileContents, { level: constants.Z_BEST_COMPRESSION })

  await writeFile(`${file}.gz`, compressedContents)
  await rm(file)
}
