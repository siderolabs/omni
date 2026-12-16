// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

/**
 * The Shiki grammars the frontend can load: add one here before using it. Also stands in for `shiki/langs`
 * (see vite.config.ts), so `@pierre/diffs` doesn't bundle every grammar Shiki has.
 */
export const bundledLanguages = {
  shellscript: () => import('@shikijs/langs/shellscript'),
  yaml: () => import('@shikijs/langs/yaml'),
  json: () => import('@shikijs/langs/json'),
}
