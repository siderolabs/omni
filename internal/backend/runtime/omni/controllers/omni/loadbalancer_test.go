// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package omni_test

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/suite"
	"go.uber.org/zap"

	omniresources "github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni/internal/loadbalancer"
	"github.com/siderolabs/omni/internal/pkg/config"
	"github.com/siderolabs/omni/internal/pkg/siderolink"
)

type mockLoadBalancer struct {
	shutdownMethodCalled chan struct{}
	upstreamsCh          chan []string
}

func (lb *mockLoadBalancer) UpdateUpstreams(upstreams []string) error {
	// keep only the latest upstreams, so that the controller is never blocked
	select {
	case <-lb.upstreamsCh:
	default:
	}

	lb.upstreamsCh <- upstreams

	return nil
}

func (lb *mockLoadBalancer) Shutdown() error {
	go func() {
		lb.shutdownMethodCalled <- struct{}{}
	}()

	return nil
}

func (lb *mockLoadBalancer) Healthy() (bool, error) {
	return true, nil
}

type LoadBalancerSuite struct {
	OmniSuite
}

func TestLoadBalancerSuite(t *testing.T) {
	t.Parallel()

	suite.Run(t, new(LoadBalancerSuite))
}

func expectSignal[T comparable](suite *LoadBalancerSuite, signalChan <-chan T, expectedSignal T) {
	select {
	case receivedSignal := <-signalChan:
		suite.Assert().Equal(expectedSignal, receivedSignal)
	case <-time.After(3 * time.Second):
		suite.FailNow("expected Signal %#v on channel %#v", signalChan, expectedSignal)
	}
}

type newLoadBalancerSignature struct {
	bindAddress string
	bindPort    int
}

func (suite *LoadBalancerSuite) setupMock() (<-chan *mockLoadBalancer, <-chan newLoadBalancerSignature) {
	mockCh := make(chan *mockLoadBalancer)
	newLoadBalancerMethodCalled := make(chan newLoadBalancerSignature)

	newMockFunc := func(_ context.Context, bindAddress string, bindPort int, _ *zap.Logger, _ config.LoadBalancerService) (loadbalancer.LoadBalancer, error) {
		mock := &mockLoadBalancer{
			shutdownMethodCalled: make(chan struct{}),
			upstreamsCh:          make(chan []string, 1),
		}

		go func() {
			newLoadBalancerMethodCalled <- newLoadBalancerSignature{
				bindAddress: bindAddress,
				bindPort:    bindPort,
			}
		}()

		mockCh <- mock

		return mock, nil
	}

	suite.newLoadBalancerSetup(newMockFunc)

	return mockCh, newLoadBalancerMethodCalled
}

func (suite *LoadBalancerSuite) TestLoadBalancers() {
	mockCh, newLoadBalancerMethodCalled := suite.setupMock()

	suite.startRuntime()

	createLoadBalancer := func(bindPort int) {
		loadBalancer := omniresources.NewLoadBalancerConfig(strconv.Itoa(bindPort))
		loadBalancer.TypedSpec().Value.BindPort = strconv.Itoa(bindPort)

		suite.Require().NoError(suite.state.Create(suite.ctx, loadBalancer))

		clusterStatus := omniresources.NewClusterStatus(strconv.Itoa(bindPort))
		clusterStatus.TypedSpec().Value.HasConnectedControlPlanes = true
		clusterStatus.TypedSpec().Value.KubernetesEnabled = true

		suite.Require().NoError(suite.state.Create(suite.ctx, clusterStatus))
	}

	bindPort1 := 20000
	bindPort2 := 12345
	bindPort3 := 11111

	createLoadBalancer(bindPort1)

	lb1 := <-mockCh

	expectSignal(suite, newLoadBalancerMethodCalled, newLoadBalancerSignature{
		bindAddress: siderolink.ListenHost,
		bindPort:    bindPort1,
	})

	createLoadBalancer(bindPort2)

	lb2 := <-mockCh

	expectSignal(suite, newLoadBalancerMethodCalled, newLoadBalancerSignature{
		bindAddress: siderolink.ListenHost,
		bindPort:    bindPort2,
	})

	createLoadBalancer(bindPort3)

	lb3 := <-mockCh

	expectSignal(suite, newLoadBalancerMethodCalled, newLoadBalancerSignature{
		bindAddress: siderolink.ListenHost,
		bindPort:    bindPort3,
	})

	suite.assertStatus(strconv.Itoa(bindPort1), true, false)
	suite.assertStatus(strconv.Itoa(bindPort2), true, false)
	suite.assertStatus(strconv.Itoa(bindPort3), true, false)

	// update cluster status to not have connected control planes
	clusterStatus1, err := safe.StateUpdateWithConflicts(
		suite.ctx, suite.state,
		omniresources.NewClusterStatus(strconv.Itoa(bindPort1)).Metadata(),
		func(r *omniresources.ClusterStatus) error {
			r.TypedSpec().Value.HasConnectedControlPlanes = false

			return nil
		},
	)
	suite.Require().NoError(err)

	// the loadbalancer should be stopped
	expectSignal(suite, lb1.shutdownMethodCalled, struct{}{})

	suite.assertStatus(strconv.Itoa(bindPort1), false, true)

	// update cluster status to have connected control planes again
	clusterStatus1.TypedSpec().Value.HasConnectedControlPlanes = true
	suite.Require().NoError(suite.state.Update(suite.ctx, clusterStatus1))

	// the loadbalancer should be started again
	lb1 = <-mockCh

	expectSignal(suite, newLoadBalancerMethodCalled, newLoadBalancerSignature{
		bindAddress: siderolink.ListenHost,
		bindPort:    bindPort1,
	})

	suite.assertStatus(strconv.Itoa(bindPort1), true, false)

	// a cluster without Kubernetes has no Kubernetes API to balance
	_, err = safe.StateUpdateWithConflicts(
		suite.ctx, suite.state,
		omniresources.NewClusterStatus(strconv.Itoa(bindPort1)).Metadata(),
		func(r *omniresources.ClusterStatus) error {
			r.TypedSpec().Value.KubernetesEnabled = false

			return nil
		},
	)
	suite.Require().NoError(err)

	expectSignal(suite, lb1.shutdownMethodCalled, struct{}{})

	suite.assertStatus(strconv.Itoa(bindPort1), false, true)

	suite.ctxCancel()
	suite.wg.Wait()

	expectSignal(suite, lb2.shutdownMethodCalled, struct{}{})
	expectSignal(suite, lb3.shutdownMethodCalled, struct{}{})
}

func (suite *LoadBalancerSuite) newLoadBalancerSetup(newLoadBalancerFunc loadbalancer.NewFunc) {
	suite.Require().NoError(
		suite.runtime.RegisterController(
			&omni.LoadBalancerController{
				NewLoadBalancer: newLoadBalancerFunc,
			},
		),
	)
}

func (suite *LoadBalancerSuite) assertStatus(id string, expectedHealthy, expectedStopped bool) {
	assertResource(
		&suite.OmniSuite,
		*omniresources.NewLoadBalancerStatus(id).Metadata(),
		func(res *omniresources.LoadBalancerStatus, assertions *assert.Assertions) {
			lbStatus := res.TypedSpec().Value
			assertions.Equal(expectedHealthy, lbStatus.Healthy)
			assertions.Equal(expectedStopped, lbStatus.Stopped)
		},
	)
}

func (suite *LoadBalancerSuite) TestChangeAddress() {
	mockCh, newLoadBalancerMethodCalled := suite.setupMock()

	suite.startRuntime()

	const testID = ""

	loadBalancer := omniresources.NewLoadBalancerConfig(testID)
	expectedBindPort := 20000
	loadBalancer.TypedSpec().Value.BindPort = strconv.Itoa(expectedBindPort)
	suite.Require().NoError(suite.state.Create(suite.ctx, loadBalancer))

	clusterStatus := omniresources.NewClusterStatus(testID)
	clusterStatus.TypedSpec().Value.HasConnectedControlPlanes = true
	clusterStatus.TypedSpec().Value.KubernetesEnabled = true

	suite.Require().NoError(suite.state.Create(suite.ctx, clusterStatus))

	mock := <-mockCh

	expectSignal(suite, newLoadBalancerMethodCalled, newLoadBalancerSignature{
		bindAddress: siderolink.ListenHost,
		bindPort:    expectedBindPort,
	})
	suite.assertStatus(testID, true, false)

	newExpectedBindPort := 123123

	_, err := safe.StateUpdateWithConflicts(suite.ctx, suite.state, loadBalancer.Metadata(), func(r *omniresources.LoadBalancerConfig) error {
		spec := r.TypedSpec().Value
		spec.BindPort = strconv.Itoa(newExpectedBindPort)

		return nil
	})
	suite.Require().NoError(err)

	expectSignal(suite, mock.shutdownMethodCalled, struct{}{})

	mock = <-mockCh

	expectSignal(suite, newLoadBalancerMethodCalled, newLoadBalancerSignature{
		bindAddress: siderolink.ListenHost,
		bindPort:    newExpectedBindPort,
	})

	assertResource(
		&suite.OmniSuite,
		*omniresources.NewLoadBalancerStatus(testID).Metadata(),
		func(res *omniresources.LoadBalancerStatus, assertions *assert.Assertions) {
			lbStatus := res.TypedSpec().Value

			assertions.True(lbStatus.Healthy)
		},
	)

	suite.ctxCancel()
	suite.wg.Wait()

	expectSignal(suite, mock.shutdownMethodCalled, struct{}{})
}

func (suite *LoadBalancerSuite) TestStopLoadBalancer() {
	mockCh, _ := suite.setupMock()

	suite.startRuntime()

	const testID = ""

	loadBalancer := omniresources.NewLoadBalancerConfig(testID)
	expectedBindPort := 20000
	loadBalancer.TypedSpec().Value.BindPort = strconv.Itoa(expectedBindPort)
	suite.Require().NoError(suite.state.Create(suite.ctx, loadBalancer))

	clusterStatus := omniresources.NewClusterStatus(testID)
	clusterStatus.TypedSpec().Value.HasConnectedControlPlanes = true
	clusterStatus.TypedSpec().Value.KubernetesEnabled = true

	suite.Require().NoError(suite.state.Create(suite.ctx, clusterStatus))

	mock := <-mockCh

	suite.assertStatus(testID, true, false)

	suite.Assert().NoError(suite.state.Destroy(suite.ctx, loadBalancer.Metadata()))

	expectSignal(suite, mock.shutdownMethodCalled, struct{}{})

	suite.assertNoResource(*omniresources.NewLoadBalancerStatus(testID).Metadata())
}

func (suite *LoadBalancerSuite) TestUpdateUpstreams() {
	mockCh, _ := suite.setupMock()

	suite.startRuntime()

	const testID = ""

	loadBalancer := omniresources.NewLoadBalancerConfig(testID)
	expectedBindPort := 20000
	loadBalancer.TypedSpec().Value.BindPort = strconv.Itoa(expectedBindPort)
	loadBalancer.TypedSpec().Value.Endpoints = []string{
		"testEndpoint",
	}
	suite.Require().NoError(suite.state.Create(suite.ctx, loadBalancer))

	clusterStatus := omniresources.NewClusterStatus(testID)
	clusterStatus.TypedSpec().Value.HasConnectedControlPlanes = true
	clusterStatus.TypedSpec().Value.KubernetesEnabled = true

	suite.Require().NoError(suite.state.Create(suite.ctx, clusterStatus))

	mock := <-mockCh
	assertUpstreams := func(expectedUpstreams ...string) {
		for {
			select {
			case <-time.After(time.Second):
				suite.FailNow("timeout")
			case upstreamList := <-mock.upstreamsCh:
				if len(upstreamList) != len(expectedUpstreams) {
					continue
				}

				for i, value := range upstreamList {
					if expectedUpstreams[i] != value {
						continue
					}
				}

				return
			}
		}
	}

	assertUpstreams("testEndpoint")

	suite.assertStatus(testID, true, false)

	_, err := safe.StateUpdateWithConflicts(suite.ctx, suite.state, loadBalancer.Metadata(), func(r *omniresources.LoadBalancerConfig) error {
		spec := r.TypedSpec().Value
		spec.Endpoints = append(spec.Endpoints, "newEndpoint")

		return nil
	})
	suite.Require().NoError(err)

	assertUpstreams("testEndpoint", "newEndpoint")

	suite.ctxCancel()
	suite.wg.Wait()
}
