// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package omni_test

import (
	"context"
	"fmt"
	"net/url"
	"testing"
	"time"

	"github.com/cosi-project/runtime/pkg/resource/rtestutils"
	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/suite"

	"github.com/siderolabs/omni/client/pkg/jointoken"
	"github.com/siderolabs/omni/client/pkg/omni/resources/infra"
	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	"github.com/siderolabs/omni/client/pkg/omni/resources/siderolink"
	omnictrl "github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni"
)

type ProviderJoinConfigSuite struct {
	OmniSuite
}

func (suite *ProviderJoinConfigSuite) TestReconcile() {
	suite.startRuntime()

	ctx, cancel := context.WithTimeout(suite.ctx, time.Second*15)

	defer cancel()

	suite.Require().NoError(suite.runtime.RegisterQController(omnictrl.NewProviderJoinConfigController()))

	apiConfig := siderolink.NewAPIConfig()
	apiConfig.TypedSpec().Value.EventsPort = 8091
	apiConfig.TypedSpec().Value.LogsPort = 8092
	apiConfig.TypedSpec().Value.MachineApiAdvertisedUrl = "http://127.0.0.1"
	apiConfig.TypedSpec().Value.TrustedRoots = "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----\n"

	defaultToken := siderolink.NewDefaultJoinToken()
	defaultToken.TypedSpec().Value.TokenId = "jtoken"

	suite.Require().NoError(suite.state.Create(suite.ctx, defaultToken))
	suite.Require().NoError(suite.state.Create(suite.ctx, apiConfig))

	provider := infra.NewProvider("testprovider")

	suite.Require().NoError(suite.state.Create(ctx, provider))

	other := infra.NewProvider("otherprovider")
	suite.Require().NoError(suite.state.Create(ctx, other))

	apiURL := apiConfig.TypedSpec().Value.MachineApiAdvertisedUrl
	secret, initial := suite.assertJoinConfig(ctx, provider, apiURL, "")
	otherSecret, _ := suite.assertJoinConfig(ctx, other, apiURL, "")

	setRequest := func(value string) {
		_, err := safe.StateUpdateWithConflicts(ctx, suite.state, provider.Metadata(), func(res *infra.Provider) error {
			res.Metadata().Annotations().Set(omni.RotateJoinToken, value)

			return nil
		})
		suite.Require().NoError(err)
	}

	// Wait for both providers to render a new URL before checking for unintended rotations.
	port := 9000
	checkStable := func(expectedSecret, applied string) {
		apiURL = fmt.Sprintf("http://127.0.0.1:%d", port)
		port++

		_, err := safe.StateUpdateWithConflicts(ctx, suite.state, apiConfig.Metadata(), func(res *siderolink.APIConfig) error {
			res.TypedSpec().Value.MachineApiAdvertisedUrl = apiURL

			return nil
		})
		suite.Require().NoError(err)

		current, _ := suite.assertJoinConfig(ctx, provider, apiURL, applied)
		suite.Require().True(current == expectedSecret)

		unchanged, _ := suite.assertJoinConfig(ctx, other, apiURL, "")
		suite.Require().True(unchanged == otherSecret)
	}

	setRequest("first")
	rotated, replacement := suite.assertJoinConfig(ctx, provider, apiURL, "first")
	suite.Require().True(rotated != secret)
	suite.Require().False(initial.IsValid(rotated))
	checkStable(rotated, "first")

	setRequest("")
	checkStable(rotated, "first")

	_, err := safe.StateUpdateWithConflicts(ctx, suite.state, provider.Metadata(), func(res *infra.Provider) error {
		res.Metadata().Annotations().Delete(omni.RotateJoinToken)

		return nil
	})
	suite.Require().NoError(err)
	checkStable(rotated, "first")

	setRequest("first")
	checkStable(rotated, "first")

	setRequest("second")
	second, _ := suite.assertJoinConfig(ctx, provider, apiURL, "second")
	suite.Require().True(second != rotated)
	suite.Require().False(replacement.IsValid(second))
	checkStable(second, "second")
}

func (suite *ProviderJoinConfigSuite) assertJoinConfig(ctx context.Context, provider *infra.Provider, apiURL, applied string) (string, jointoken.JoinToken) {
	suite.T().Helper()

	var res *siderolink.ProviderJoinConfig

	rtestutils.AssertResources(
		ctx, suite.T(), suite.state, []string{provider.Metadata().ID()},
		func(config *siderolink.ProviderJoinConfig, assert *assert.Assertions) {
			value, _ := config.Metadata().Annotations().Get(omni.RotateJoinToken)
			assert.Equal(applied, value)
			assert.NotEmpty(config.TypedSpec().Value.JoinToken)
			assert.Contains(config.TypedSpec().Value.Config.Config, "apiUrl: "+apiURL+"?")

			res = config
		},
	)

	token := res.TypedSpec().Value.JoinToken
	jt, err := jointoken.NewWithExtraData(token, jointoken.Version2, map[string]string{
		omni.LabelInfraProviderID: provider.Metadata().ID(),
	})

	suite.Require().NoError(err)

	expectedToken, err := jt.Encode()

	suite.Require().NoError(err)

	parsed, err := jointoken.Parse(expectedToken)
	suite.Require().NoError(err)
	suite.Require().True(parsed.IsValid(token))

	expectedToken = url.QueryEscape(expectedToken)

	expectedConfig := fmt.Sprintf(`apiVersion: v1alpha1
kind: SideroLinkConfig
apiUrl: %s?jointoken=%s
---
apiVersion: v1alpha1
kind: EventSinkConfig
endpoint: '[fdae:41e4:649b:9303::1]:8091'
---
apiVersion: v1alpha1
kind: KmsgLogConfig
name: omni-kmsg
url: tcp://[fdae:41e4:649b:9303::1]:8092
---
apiVersion: v1alpha1
kind: TrustedRootsConfig
name: omni-trusted-roots
certificates: |
    -----BEGIN CERTIFICATE-----
    MIIB
    -----END CERTIFICATE-----
`, apiURL, expectedToken)

	expectedKernelArgs := []string{
		fmt.Sprintf("siderolink.api=%s?jointoken=%s", apiURL, expectedToken),
		"talos.events.sink=[fdae:41e4:649b:9303::1]:8091",
		"talos.logging.kernel=tcp://[fdae:41e4:649b:9303::1]:8092",
	}

	suite.Require().Equal(expectedConfig, res.TypedSpec().Value.Config.Config)
	suite.Require().Equal(expectedKernelArgs, res.TypedSpec().Value.Config.KernelArgs)

	return token, parsed
}

func TestProviderJoinConfigSuite(t *testing.T) {
	t.Parallel()

	suite.Run(t, new(ProviderJoinConfigSuite))
}
