// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.
import { fileURLToPath, URL } from 'node:url'

import tailwindcss from '@tailwindcss/vite'
import Vue from '@vitejs/plugin-vue'
import dotenv from 'dotenv'
import { defineConfig, type UserConfig } from 'vite'
import vueDevTools from 'vite-plugin-vue-devtools'
import { configDefaults } from 'vitest/config'
import VueRouter from 'vue-router/vite'

import { DevServerNonce } from './src/api/resources.ts'
import { precompress } from './vite-precompress.ts'
import { themeInit } from './vite-theme-init.ts'

dotenv.config({ quiet: true })

// https://vitejs.dev/config/
export default defineConfig(({ command }) => {
  const isTest = process.env.NODE_ENV === 'test' || process.env.VITEST

  const config: UserConfig = {
    plugins: [VueRouter(), Vue(), tailwindcss(), themeInit(), precompress()],
    build: {
      rolldownOptions: {
        output: {
          // The backend caches /assets/ as immutable.
          // The 'o' prefix: go:embed skips files starting with '_', which rolldown chunks may.
          chunkFileNames: 'assets/o[name]-[hash].js',
          assetFileNames: 'assets/o[name]-[hash][extname]',
          entryFileNames: 'assets/o[name]-[hash].js',
        },
      },
    },
    // Pages are only reached through the vue-router/auto-routes virtual module, which the dependency scanner can't
    // follow. Scanning the sources finds their dependencies up front, rather than reloading mid-run on a cold cache.
    // Tests, stories and mocks are skipped: they aren't part of the app and import @mocks, which only they alias.
    optimizeDeps: {
      entries: ['index.html', 'src/**/*.{vue,ts}', '!src/**/*.{spec,stories,mocks}.ts'],
    },
    resolve: {
      alias: [
        { find: '@', replacement: fileURLToPath(new URL('./src', import.meta.url)) },
        // @pierre/diffs loads grammars from shiki/langs, which would bundle every grammar Shiki has.
        {
          find: /^shiki\/langs$/,
          replacement: fileURLToPath(new URL('./src/lib/shiki-grammars.ts', import.meta.url)),
        },
        // The lightweight package can't get resolved in tests
        ...(isTest ? [{ find: 'openpgp/lightweight', replacement: 'openpgp' }] : []),
        // monaco-editor 0.56+ only exposes `monaco-editor/*` (mapped to `esm/vs/*`) through its exports map, but
        // monaco-worker-manager (used by monaco-yaml's worker) still imports the old `monaco-editor/esm/vs/*` paths.
        { find: /^monaco-editor\/esm\/vs\/(.*)$/, replacement: 'monaco-editor/$1' },
      ],
    },
    test: {
      setupFiles: ['vitest.setup.ts'],
      environment: 'jsdom',
      exclude: [...configDefaults.exclude, 'e2e/**'],
      root: fileURLToPath(new URL('./', import.meta.url)),
      alias: {
        '@mocks': fileURLToPath(new URL('./mocks', import.meta.url)),
      },
    },
    server: {
      port: 8121,
      // Set HOST env to "true" or 0.0.0.0 to listen on all interfaces
      host: process.env.HOST === 'true' || process.env.HOST || '127.0.0.1',
      forwardConsole: true,
      // See customizing the dev server in the readme for allowedHosts
    },
  }

  if (process.env.ENABLE_DEVTOOLS) {
    config.plugins?.push(vueDevTools())
  }

  // Omni proxies the dev server and sets its CSP with this fixed nonce.
  if (command === 'serve') {
    config.html ||= {}
    config.html.cspNonce = DevServerNonce

    config.plugins ||= []
    config.plugins.push({
      // Injects nonce into the placeholder as the backend handler usually would.
      name: 'transformIndexHtml',
      transformIndexHtml: (html) => html.replaceAll('{{.Nonce}}', DevServerNonce),
    })
  }

  return config
})
