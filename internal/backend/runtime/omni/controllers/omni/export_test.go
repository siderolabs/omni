// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package omni

import (
	"context"
	"time"

	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/siderolabs/talos/pkg/machinery/compatibility"
	"github.com/siderolabs/talos/pkg/machinery/config"
	"go.uber.org/zap"

	"github.com/siderolabs/omni/client/pkg/imagefactory"
	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	"github.com/siderolabs/omni/client/pkg/omni/resources/system"
)

func ForAllCompatibleVersions(
	talosVersions []string,
	k8sVersions []*compatibility.KubernetesVersion,
	fn func(talosVersion string, k8sVersions []string) error,
) error {
	return forAllCompatibleVersions(talosVersions, k8sVersions, fn)
}

func (ctrl *VersionsController) FilterKubernetesVersions(versions []string) []string {
	return ctrl.filterKubernetesVersions(versions)
}

func GetMachineSetNodeSortFunction(machineStatuses map[resource.ID]*system.ResourceLabels[*omni.MachineStatus]) func(a, b *omni.MachineSetNode) int {
	return getSortFunction(machineStatuses)
}

func StripTalosAPIAccessOSAdminRole(cfg config.Provider) (config.Provider, error) {
	return stripTalosAPIAccessOSAdminRole(cfg)
}

func FetchTalosVersions(
	ctx context.Context, imageFactoryClients *imagefactory.Clients, logger *zap.Logger,
) (versionToFactory map[string]talosVersionSource, failedFactoryURLs map[string]struct{}) {
	return fetchTalosVersions(ctx, imageFactoryClients, logger)
}

// SetDebounceDuration overrides the debounce duration of the controller.
func (ctrl *StripeMetricsReporterController) SetDebounceDuration(duration time.Duration) {
	ctrl.debounceDuration = duration
}
