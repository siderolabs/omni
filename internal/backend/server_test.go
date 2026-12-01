// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package backend_test

import (
	"testing"

	"github.com/cosi-project/runtime/api/v1alpha1"
	"github.com/stretchr/testify/assert"

	resapi "github.com/siderolabs/omni/client/api/omni/resources"
	omnires "github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	"github.com/siderolabs/omni/internal/backend"
)

func TestIsSensitiveResourceTypeOnly(t *testing.T) {
	t.Parallel()

	assert.False(t, backend.IsSensitiveSpec(nil))
	assert.False(t, backend.IsSensitiveResource(nil))

	assert.True(t, backend.IsSensitiveSpec(&resapi.Resource{}))
	assert.True(t, backend.IsSensitiveResource(&v1alpha1.Resource{}))

	assert.True(t, backend.IsSensitiveSpec(&resapi.Resource{
		Metadata: &v1alpha1.Metadata{Type: "unknown.omni.sidero.dev"},
	}))
	assert.True(t, backend.IsSensitiveResource(&v1alpha1.Resource{
		Metadata: &v1alpha1.Metadata{Type: "unknown.omni.sidero.dev"},
	}))

	assert.True(t, backend.IsSensitiveSpec(&resapi.Resource{
		Metadata: &v1alpha1.Metadata{Type: omnires.EtcdBackupS3ConfType},
	}))
	assert.True(t, backend.IsSensitiveResource(&v1alpha1.Resource{
		Metadata: &v1alpha1.Metadata{Type: omnires.EtcdBackupS3ConfType},
	}))

	assert.True(t, backend.IsSensitiveSpec(&resapi.Resource{
		Metadata: &v1alpha1.Metadata{Type: omnires.ConfigPatchType},
		Spec:     "{not-valid-json",
	}))
	assert.True(t, backend.IsSensitiveResource(&v1alpha1.Resource{
		Metadata: &v1alpha1.Metadata{Type: omnires.ConfigPatchType},
		Spec:     &v1alpha1.Spec{ProtoSpec: []byte("not-valid-proto")},
	}))

	// Invalid payloads on non-sensitive types must not be decoded or treated as sensitive.
	assert.False(t, backend.IsSensitiveSpec(&resapi.Resource{
		Metadata: &v1alpha1.Metadata{Type: omnires.ClusterType},
		Spec:     "{not-valid-json",
	}))
	assert.False(t, backend.IsSensitiveResource(&v1alpha1.Resource{
		Metadata: &v1alpha1.Metadata{Type: omnires.ClusterType},
		Spec:     &v1alpha1.Spec{ProtoSpec: []byte("not-valid-proto")},
	}))
}
