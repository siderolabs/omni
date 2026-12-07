// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.
import type { Decorator } from '@storybook/vue3-vite'
import { getCurrentInstance } from 'vue'
import {
  createMemoryHistory,
  createRouter,
  type RouteRecordRaw,
  type RouterOptions,
} from 'vue-router'

interface VueRouterOptions {
  initialRoute?: string
  vueRouterOptions?: Partial<RouterOptions>
}

/**
 * Storybook decorator that provides a vue-router instance to the story.
 *
 * The first decorator to run installs the router on the app; later ones (e.g. a story's own
 * decorator under the global one) swap its routes for their own. Each story then navigates
 * to `initialRoute`.
 */
export function vueRouter(routes: RouteRecordRaw[] = [], options?: VueRouterOptions): Decorator {
  return () => ({
    setup() {
      const { app } = getCurrentInstance()!.appContext
      const storyRoutes = options?.vueRouterOptions?.routes ?? routes
      let router = app.config.globalProperties.$router

      if (!router) {
        router = createRouter({
          history: createMemoryHistory(),
          ...options?.vueRouterOptions,
          routes: storyRoutes,
        })

        app.use(router)
      } else {
        router.clearRoutes()
        storyRoutes.forEach((route) => router.addRoute(route))
      }

      router.replace(options?.initialRoute ?? '/')
    },
    template: '<story />',
  })
}
