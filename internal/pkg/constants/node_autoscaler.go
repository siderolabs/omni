// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package constants

// NodeAutoscalerImage is the default image of the omni-node-autoscaler container which runs next to the cluster autoscaler.
//
// It is released from https://github.com/siderolabs/omni-node-autoscaler, bump the tag with its releases.
const NodeAutoscalerImage = "ghcr.io/siderolabs/omni-node-autoscaler:v0.1.0"
