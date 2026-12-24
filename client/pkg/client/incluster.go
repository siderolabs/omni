// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at http://mozilla.org/MPL/2.0/.

package client

import (
	"github.com/siderolabs/omni/client/pkg/client/incluster"
)

// NewInCluster creates the client which authenticates as the cluster service account from the config of its Secret,
// see incluster.Load.
//
// The client keeps using the key it was created with: when the key is rotated, load the config again and create a new client.
func NewInCluster(cfg incluster.Config, opts ...Option) (*Client, error) {
	return New(cfg.Endpoint, append([]Option{
		WithServiceAccount(cfg.ServiceAccountKey),
		WithInsecureSkipTLSVerify(cfg.InsecureSkipTLSVerify),
	}, opts...)...)
}
