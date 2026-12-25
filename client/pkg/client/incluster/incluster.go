// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at http://mozilla.org/MPL/2.0/.

// Package incluster gives the workloads of an Omni cluster access to the Omni API.
//
// A workload creates an omni.sidero.dev/v1alpha1 ServiceAccount resource in its namespace, and Omni writes a Secret
// with the same name: its ServiceAccountConfigKey key is an omniconfig with the Omni endpoint and the key
// of a service account which can only access that cluster. Omni rotates the key.
//
// Mount the Secret as a volume at ServiceAccountMountPath: the environment variables set from a Secret are not
// updated when the key is rotated. Then load the config and create the client with client.NewInCluster:
//
//	cfg, err := incluster.Load()
//	if err != nil {
//		return err
//	}
//
//	c, err := client.NewInCluster(cfg)
//
// The package doesn't depend on the Omni client, so Omni itself can write the config without linking the client.
//
// omnictl uses the mounted config too, when there is no user config.
package incluster

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"go.yaml.in/yaml/v4"

	"github.com/siderolabs/omni/client/pkg/omnictl/config"
)

const (
	// ServiceAccountMountPath is the directory where the Secret of a cluster service account is mounted inside a pod.
	ServiceAccountMountPath = config.ServiceAccountMountPath

	// ServiceAccountConfigKey is the key of the config in the Secret of a cluster service account.
	ServiceAccountConfigKey = config.ServiceAccountConfigKey

	// contextName is the name of the only context in the config, the same as in a talosconfig.
	contextName = "default"
)

// DefaultPath is the path of the config when the Secret is mounted at ServiceAccountMountPath.
var DefaultPath = filepath.Join(ServiceAccountMountPath, ServiceAccountConfigKey)

// Config is the content of the Secret of a cluster service account.
type Config struct {
	// Endpoint is the URL of the Omni API.
	Endpoint string
	// ServiceAccountKey is the key of the service account, in the format of the OMNI_SERVICE_ACCOUNT_KEY environment variable.
	ServiceAccountKey string
	// InsecureSkipTLSVerify disables the verification of the Omni API certificate.
	InsecureSkipTLSVerify bool
}

// Options is the options of Load.
type Options struct {
	path string
}

// Option is a functional option of Load.
type Option func(*Options)

// WithPath reads the config from the path instead of DefaultPath, e.g., when the Secret is mounted at another path.
func WithPath(path string) Option {
	return func(options *Options) {
		options.path = path
	}
}

// Load reads the config from the mounted Secret.
func Load(opts ...Option) (Config, error) {
	options := Options{
		path: DefaultPath,
	}

	for _, opt := range opts {
		opt(&options)
	}

	data, err := os.ReadFile(options.path)
	if err != nil {
		return Config{}, fmt.Errorf("failed to read the Omni service account config: %w", err)
	}

	cfg, err := Parse(data)
	if err != nil {
		return Config{}, fmt.Errorf("invalid Omni service account config %q: %w", options.path, err)
	}

	return cfg, nil
}

// Parse parses the config from the omniconfig in the Secret.
func Parse(data []byte) (Config, error) {
	var omniconfig config.Config

	if err := yaml.Unmarshal(data, &omniconfig); err != nil {
		return Config{}, err
	}

	cfgCtx, err := omniconfig.GetContext(omniconfig.Context)
	if err != nil {
		return Config{}, err
	}

	cfg := Config{
		Endpoint:              cfgCtx.URL,
		ServiceAccountKey:     cfgCtx.Auth.ServiceAccount.Key,
		InsecureSkipTLSVerify: cfgCtx.InsecureSkipTLSVerify,
	}

	return cfg, cfg.Validate()
}

// Marshal returns the config as an omniconfig, which can be used with omnictl.
func (cfg Config) Marshal() ([]byte, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}

	return yaml.Marshal(&config.Config{
		Context: contextName,
		Contexts: map[string]*config.Context{
			contextName: {
				URL: cfg.Endpoint,
				Auth: config.Auth{
					ServiceAccount: config.ServiceAccount{
						Key: cfg.ServiceAccountKey,
					},
				},
				InsecureSkipTLSVerify: cfg.InsecureSkipTLSVerify,
			},
		},
	})
}

// Validate checks that the config is complete.
func (cfg Config) Validate() error {
	var errs error

	if cfg.Endpoint == "" {
		errs = errors.Join(errs, errors.New("the endpoint is not set"))
	}

	if cfg.ServiceAccountKey == "" {
		errs = errors.Join(errs, errors.New("the service account key is not set"))
	}

	return errs
}
