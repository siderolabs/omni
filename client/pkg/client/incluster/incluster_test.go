// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at http://mozilla.org/MPL/2.0/.

package incluster_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/siderolabs/omni/client/pkg/client/incluster"
	"github.com/siderolabs/omni/client/pkg/omnictl/config"
)

func TestRoundTrip(t *testing.T) {
	t.Parallel()

	cfg := incluster.Config{
		Endpoint:              "https://omni.example.org",
		ServiceAccountKey:     "a2V5",
		InsecureSkipTLSVerify: true,
	}

	data, err := cfg.Marshal()
	require.NoError(t, err)

	parsed, err := incluster.Parse(data)
	require.NoError(t, err)
	assert.Equal(t, cfg, parsed)

	// the Secret is a regular omniconfig, omnictl reads it from the mount path when there is no user config
	path := filepath.Join(t.TempDir(), incluster.ServiceAccountConfigKey)
	require.NoError(t, os.WriteFile(path, data, 0o600))

	omniconfig, err := config.Read(path)
	require.NoError(t, err)

	cfgCtx, err := omniconfig.GetContext(omniconfig.Context)
	require.NoError(t, err)
	assert.Equal(t, cfg.Endpoint, cfgCtx.URL)
	assert.Equal(t, cfg.ServiceAccountKey, cfgCtx.Auth.ServiceAccount.Key)
	assert.True(t, cfgCtx.InsecureSkipTLSVerify)

	loaded, err := incluster.Load(incluster.WithPath(path))
	require.NoError(t, err)
	assert.Equal(t, cfg, loaded)
}

func TestIncomplete(t *testing.T) {
	t.Parallel()

	_, err := incluster.Config{Endpoint: "https://omni.example.org"}.Marshal()
	require.ErrorContains(t, err, "the service account key is not set")

	_, err = incluster.Parse([]byte("context: default\ncontexts:\n  default:\n    url: https://omni.example.org\n"))
	require.ErrorContains(t, err, "the service account key is not set")

	_, err = incluster.Parse([]byte("context: missing\ncontexts: {}\n"))
	require.ErrorContains(t, err, "context not found")

	_, err = incluster.Load(incluster.WithPath(filepath.Join(t.TempDir(), "missing")))
	require.ErrorIs(t, err, os.ErrNotExist)
}
