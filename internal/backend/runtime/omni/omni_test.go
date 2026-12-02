// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package omni_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/cosi-project/runtime/api/v1alpha1"
	"github.com/cosi-project/runtime/pkg/state"
	"github.com/cosi-project/runtime/pkg/state/impl/inmem"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/suite"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest"
	"golang.org/x/sync/errgroup"

	"github.com/siderolabs/omni/client/api/omni/resources"
	"github.com/siderolabs/omni/client/api/omni/specs"
	authres "github.com/siderolabs/omni/client/pkg/omni/resources/auth"
	"github.com/siderolabs/omni/internal/backend/dns"
	"github.com/siderolabs/omni/internal/backend/logging"
	"github.com/siderolabs/omni/internal/backend/runtime"
	"github.com/siderolabs/omni/internal/backend/runtime/kubernetes"
	omniruntime "github.com/siderolabs/omni/internal/backend/runtime/omni"
	"github.com/siderolabs/omni/internal/backend/runtime/talos"
	"github.com/siderolabs/omni/internal/backend/services/workloadproxy"
	"github.com/siderolabs/omni/internal/pkg/auth/actor"
	"github.com/siderolabs/omni/internal/pkg/config"
)

const testResourceType = authres.AuthConfigType

func newTestResource(t *testing.T, ns, id string, spec *specs.AuthConfigSpec) *resources.Resource {
	t.Helper()

	rawSpec, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}

	return &resources.Resource{
		Metadata: &v1alpha1.Metadata{
			Namespace: ns,
			Type:      testResourceType,
			Id:        id,
			Labels:    map[string]string{},
		},
		Spec: string(rawSpec),
	}
}

type OmniRuntimeSuite struct {
	suite.Suite

	runtime   *omniruntime.Runtime
	ctx       context.Context //nolint:containedctx
	ctxCancel context.CancelFunc
	eg        errgroup.Group
}

func (suite *OmniRuntimeSuite) SetupTest() {
	suite.ctx, suite.ctxCancel = context.WithTimeout(suite.T().Context(), 3*time.Minute)

	suite.ctx = actor.MarkContextAsInternalActor(suite.ctx)

	var err error

	resourceState := state.WrapCore(inmem.NewState())
	logger := zaptest.NewLogger(suite.T())
	clientFactory := talos.NewClientFactory(resourceState, logger)
	dnsService := dns.NewService(resourceState, logger)
	discoveryClientCache := &discoveryClientCacheMock{}
	workloadProxyReconciler := workloadproxy.NewReconciler(logger, zapcore.InfoLevel, 30*time.Second)

	kubernetesRuntime := kubernetes.New(resourceState, logger, "", "", "")

	mockState, err := omniruntime.NewMockState(resourceState)
	suite.Require().NoError(err)

	suite.runtime, err = omniruntime.NewRuntime(config.Default(), clientFactory, dnsService, workloadProxyReconciler, nil,
		nil, nil, nil, nil, nil, mockState, prometheus.NewRegistry(),
		discoveryClientCache, kubernetesRuntime, nil, nil, logging.IncreaseLevel(logger, zap.InfoLevel))

	suite.Require().NoError(err)

	suite.startRuntime()
}

func (suite *OmniRuntimeSuite) startRuntime() {
	suite.runtime.Run(actor.MarkContextAsInternalActor(suite.ctx), &suite.eg)
}

func (suite *OmniRuntimeSuite) TestCrud() {
	id := "test"
	namespace := "test"

	testRes := newTestResource(suite.T(), namespace, id, &specs.AuthConfigSpec{
		Auth0: &specs.AuthConfigSpec_Auth0{Enabled: true, Domain: "test"},
	})

	testRes.Metadata.Labels["label1"] = ""
	testRes.Metadata.Labels["label2"] = "something"

	suite.Require().NoError(suite.runtime.Create(suite.ctx, testRes))

	for _, tt := range []struct {
		labels      []string
		expectedLen int
	}{
		{
			[]string{"label1", "label2"},
			1,
		},
		{
			[]string{"!label1"},
			0,
		},
		{
			[]string{"!label3"},
			1,
		},
		{
			[]string{"label2=nope"},
			0,
		},
		{
			[]string{"label2=something"},
			1,
		},
	} {
		list, err := suite.runtime.List(
			suite.ctx,
			runtime.WithResource(testResourceType),
			runtime.WithNamespace(namespace),
			runtime.WithLabelSelectors(tt.labels...),
		)
		suite.Require().NoError(err)
		suite.Require().Len(list.Items, tt.expectedLen)
	}

	getResource := func() *runtime.Resource {
		resp, err := suite.runtime.Get(suite.ctx, runtime.WithName(id), runtime.WithNamespace(namespace), runtime.WithResource(testResourceType))
		suite.Require().NoError(err)

		resourceResponse, ok := resp.(*runtime.Resource)
		suite.Require().True(ok)

		return resourceResponse
	}

	r := getResource()

	spec, ok := r.Spec.(*specs.AuthConfigSpec)
	suite.Require().True(ok)

	suite.Require().True(spec.Auth0.Enabled)
	suite.Require().Equal("test", spec.Auth0.Domain)

	testRes = newTestResource(suite.T(), namespace, id, &specs.AuthConfigSpec{
		Auth0: &specs.AuthConfigSpec_Auth0{Enabled: true, Domain: "test2"},
	})

	suite.Require().NoError(suite.runtime.Update(suite.ctx, testRes))

	r = getResource()

	spec, ok = r.Spec.(*specs.AuthConfigSpec)
	suite.Require().True(ok)

	suite.Require().Equal("test2", spec.Auth0.Domain)

	suite.Require().NoError(suite.runtime.Delete(suite.ctx, runtime.WithName(id), runtime.WithNamespace(namespace), runtime.WithResource(testResourceType)))

	_, err := suite.runtime.Get(suite.ctx, runtime.WithName(id), runtime.WithNamespace(id), runtime.WithResource(testResourceType))
	suite.Require().Error(err)
}

func (suite *OmniRuntimeSuite) TearDownTest() {
	suite.T().Log("tear down")

	suite.ctxCancel()

	suite.Require().NoError(suite.eg.Wait())
}

func TestOmniRuntimeSuite(t *testing.T) {
	suite.Run(t, new(OmniRuntimeSuite))
}

type discoveryClientCacheMock struct{}

// AffiliateDelete deletes an affiliate.
func (d *discoveryClientCacheMock) AffiliateDelete(context.Context, string, string, string) error {
	return nil
}
