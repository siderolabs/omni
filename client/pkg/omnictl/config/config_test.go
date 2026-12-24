// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at http://mozilla.org/MPL/2.0/.

package config_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/adrg/xdg"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/siderolabs/omni/client/pkg/omnictl/config"
)

func TestReadPath(t *testing.T) {
	home := t.TempDir()
	t.Setenv("TALOS_HOME", home)
	t.Setenv(config.OmniConfigEnvVar, "")

	// don't use the config of the user who runs the test
	configHome := xdg.ConfigHome
	xdg.ConfigHome = t.TempDir()

	t.Cleanup(func() { xdg.ConfigHome = configHome })

	mounted := filepath.Join(t.TempDir(), "config")
	require.NoError(t, os.WriteFile(mounted, nil, 0o600))

	path, err := config.ReadPath(mounted)
	require.NoError(t, err)
	assert.Equal(t, mounted, path, "there is no user config")

	missing := filepath.Join(home, "missing")
	t.Setenv(config.OmniConfigEnvVar, missing)

	path, err = config.ReadPath(mounted)
	require.NoError(t, err)
	assert.Equal(t, missing, path, "the path from the environment is never replaced")

	t.Setenv(config.OmniConfigEnvVar, "")

	userConfig := filepath.Join(home, "omni", "config")
	require.NoError(t, os.MkdirAll(filepath.Dir(userConfig), 0o700))
	require.NoError(t, os.WriteFile(userConfig, nil, 0o600))

	path, err = config.ReadPath(mounted)
	require.NoError(t, err)
	assert.Equal(t, userConfig, path)
}
