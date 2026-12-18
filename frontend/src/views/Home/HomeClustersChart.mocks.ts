// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.
import { createWatchStreamHandler } from '@mocks/helpers'

import { type ClusterStatusMetricsSpec, ClusterStatusSpecPhase } from '@/api/omni/specs/omni.pb'
import {
  ClusterStatusMetricsID,
  ClusterStatusMetricsType,
  EphemeralNamespace,
} from '@/api/resources'

function createHandlers(spec: ClusterStatusMetricsSpec) {
  return [
    createWatchStreamHandler<ClusterStatusMetricsSpec>({
      expectedOptions: {
        namespace: EphemeralNamespace,
        type: ClusterStatusMetricsType,
        id: ClusterStatusMetricsID,
      },
      initialResources: [
        {
          spec,
          metadata: {
            namespace: EphemeralNamespace,
            type: ClusterStatusMetricsType,
            id: ClusterStatusMetricsID,
          },
        },
      ],
    }).handler,
  ]
}

export const handlers = createHandlers({
  not_ready_count: 9,
  running_not_ready_count: 3,
  phases: {
    [ClusterStatusSpecPhase.DESTROYING]: 1,
    [ClusterStatusSpecPhase.RUNNING]: 24,
    [ClusterStatusSpecPhase.SCALING_DOWN]: 2,
    [ClusterStatusSpecPhase.SCALING_UP]: 3,
  },
})

export const destroyingOnlyHandlers = createHandlers({
  not_ready_count: 1,
  phases: {
    [ClusterStatusSpecPhase.DESTROYING]: 1,
  },
})
