// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at http://mozilla.org/MPL/2.0/.

package specs_test

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/klauspost/compress/zstd"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/siderolabs/omni/client/api/omni/specs"
	"github.com/siderolabs/omni/client/pkg/constants"
)

type countingBufferPool struct {
	gets  atomic.Int64
	frees atomic.Int64
}

func (p *countingBufferPool) Get(length int) specs.Buffer {
	p.gets.Add(1)

	buf := make([]byte, 0, length)

	return specs.NewBuffer(&buf, func() {
		p.frees.Add(1)
	})
}

func TestDecompressionLimits(t *testing.T) {
	t.Parallel()

	t.Run("rejects oversized declared FrameContentSize and frees on error", func(t *testing.T) {
		t.Parallel()

		// Frame_Header_Descriptor: 0xe0 (FCS_Field_Size=3 -> 8 bytes, Single_Segment=1).
		cases := []struct {
			name string
			raw  []byte
		}{
			{
				name: "65 MiB declared FCS",
				// Magic (little endian 0xFD2FB528) + FHD (0xe0) + 65 MiB LE uint64.
				raw: []byte{0x28, 0xb5, 0x2f, 0xfd, 0xe0, 0x00, 0x00, 0x10, 0x04, 0x00, 0x00, 0x00, 0x00},
			},
			{
				name: "max uint64 declared FCS",
				raw:  []byte{0x28, 0xb5, 0x2f, 0xfd, 0xe0, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff},
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()

				patch := &specs.ConfigPatchSpec{CompressedData: tc.raw}

				_, err := patch.GetUncompressedData()
				require.Error(t, err)
				assert.Contains(t, err.Error(), "exceeds maximum allowed size")
			})
		}

		// A truncated frame with a valid FCS must still free its pooled buffer on DecodeAll error.
		pool := &countingBufferPool{}
		cfg := specs.GetCompressionConfig()
		cfg.BufferPool = pool

		truncated1024 := []byte{0x28, 0xb5, 0x2f, 0xfd, 0xe0, 0x00, 0x04, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00}
		patch := &specs.ConfigPatchSpec{CompressedData: truncated1024}

		_, err := patch.GetUncompressedData(specs.WithConfigCompressionOption(cfg))
		require.Error(t, err)
		assert.Equal(t, int64(1), pool.gets.Load())
		assert.Equal(t, pool.gets.Load(), pool.frees.Load())
	})

	t.Run("rejects undeclared size frame exceeding MaxDecompressedSize", func(t *testing.T) {
		t.Parallel()

		var buf bytes.Buffer

		w, err := zstd.NewWriter(&buf)
		require.NoError(t, err)

		_, err = w.Write(bytes.Repeat([]byte("a"), constants.MaxDecompressedSize+1024))
		require.NoError(t, err)
		require.NoError(t, w.Close())

		patch := &specs.ConfigPatchSpec{CompressedData: buf.Bytes()}

		_, err = patch.GetUncompressedData()
		require.Error(t, err)
	})

	t.Run("rejects cumulative JSON patches above MaxDecompressedSize and frees buffers", func(t *testing.T) {
		t.Parallel()

		w, err := zstd.NewWriter(nil)
		require.NoError(t, err)

		defer w.Close() //nolint:errcheck

		chunk := w.EncodeAll(bytes.Repeat([]byte("b"), 25*1024*1024), nil)

		rawJSON, err := json.Marshal(map[string]any{
			"compressed_patches": [][]byte{chunk, chunk, chunk},
		})
		require.NoError(t, err)

		var target specs.ClusterMachineConfigPatchesSpec

		err = json.Unmarshal(rawJSON, &target)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "total decompressed patches size")

		oversizedList := &specs.ClusterMachineConfigPatchesSpec{
			CompressedPatches: [][]byte{chunk, chunk, chunk},
		}

		pool := &countingBufferPool{}
		cfg := specs.GetCompressionConfig()
		cfg.BufferPool = pool

		_, err = oversizedList.GetUncompressedData(specs.WithConfigCompressionOption(cfg))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "total decompressed patches size")
		assert.Equal(t, int64(3), pool.gets.Load())
		assert.Equal(t, pool.gets.Load(), pool.frees.Load())

		_, err = oversizedList.GetUncompressedPatches()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "total decompressed patches size")

		_, err = json.Marshal(oversizedList)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "total decompressed patches size")

		// A mid-list failure in GetUncompressedData frees all previously pooled buffers.
		pool = &countingBufferPool{}
		cfg = specs.GetCompressionConfig()
		cfg.BufferPool = pool

		badMidList := &specs.ClusterMachineConfigPatchesSpec{
			CompressedPatches: [][]byte{chunk, {0x00, 0x01, 0x02}},
		}

		_, err = badMidList.GetUncompressedData(specs.WithConfigCompressionOption(cfg))
		require.Error(t, err)
		assert.Equal(t, int64(1), pool.gets.Load())
		assert.Equal(t, pool.gets.Load(), pool.frees.Load())

		// Controller-style FromConfigPatches + GetUncompressedPatches still succeeds on valid patch sets.
		p1 := &specs.ConfigPatchSpec{}
		require.NoError(t, p1.SetUncompressedData([]byte(strings.Repeat("machine:\n  type: controlplane\n", 100))))

		combined := &specs.ClusterMachineConfigPatchesSpec{}
		require.NoError(t, combined.FromConfigPatches(slices.Values([]*specs.ConfigPatchSpec{p1}), specs.GetCompressionConfig()))

		patches, err := combined.GetUncompressedPatches()
		require.NoError(t, err)
		require.Len(t, patches, 1)
	})

	t.Run("empty compressed data falls back to data", func(t *testing.T) {
		t.Parallel()

		for _, spec := range []interface {
			GetUncompressedData(...specs.CompressionOption) (specs.Buffer, error)
		}{
			&specs.ConfigPatchSpec{Data: "data", CompressedData: []byte{}},
			&specs.ClusterMachineConfigSpec{Data: []byte("data"), CompressedData: []byte{}},
			&specs.RedactedClusterMachineConfigSpec{Data: "data", CompressedData: []byte{}},
			&specs.KubernetesManifestGroupSpec{Data: "data", CompressedData: []byte{}},
		} {
			buf, err := spec.GetUncompressedData()
			require.NoError(t, err)

			assert.Equal(t, "data", string(buf.Data()), "%T", spec)

			buf.Free()
		}
	})

	t.Run("round-trips valid data within limit", func(t *testing.T) {
		t.Parallel()

		payload := strings.Repeat("machine:\n  type: controlplane\n", 200)
		patch := &specs.ConfigPatchSpec{}
		require.NoError(t, patch.SetUncompressedData([]byte(payload)))

		buf, err := patch.GetUncompressedData()
		require.NoError(t, err)

		defer buf.Free()

		assert.Equal(t, payload, string(buf.Data()))
	})
}
