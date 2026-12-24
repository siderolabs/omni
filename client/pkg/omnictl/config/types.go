// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at http://mozilla.org/MPL/2.0/.

package config

// Config represents the omni configuration.
type Config struct {
	Contexts map[string]*Context `yaml:"contexts"`
	Context  string              `yaml:"context"`
	Path     string              `yaml:"-"`
}

// Context represents a context in the config.
type Context struct {
	URL  string `yaml:"url"`
	Auth Auth   `yaml:"auth,omitempty"`
	// InsecureSkipTLSVerify disables the verification of the Omni API certificate.
	InsecureSkipTLSVerify bool `yaml:"insecure-skip-tls-verify,omitempty"`
}

// Auth contains the authentication configuration for a context.
type Auth struct {
	SideroV1       SideroV1       `yaml:"siderov1,omitempty"`
	ServiceAccount ServiceAccount `yaml:"serviceaccount,omitempty"`
}

// ServiceAccount is the service account authentication.
//
// It takes precedence over SideroV1, the OMNI_SERVICE_ACCOUNT_KEY environment variable takes precedence over it.
type ServiceAccount struct {
	// Key is the service account key, in the format of the OMNI_SERVICE_ACCOUNT_KEY environment variable.
	Key string `yaml:"key,omitempty"`
}

// SideroV1 is the auth configuration v1.
type SideroV1 struct {
	Identity string `yaml:"identity,omitempty"`
}

// PlaceholderURL is a placeholder url.
const PlaceholderURL = "<placeholder_url>"
