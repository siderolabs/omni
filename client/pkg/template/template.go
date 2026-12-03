// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at http://mozilla.org/MPL/2.0/.

// Package template provides conversion of cluster templates to Omni resources.
package template

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/cosi-project/runtime/pkg/state"
	"github.com/siderolabs/gen/xslices"
	"go.yaml.in/yaml/v4"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/siderolabs/omni/client/pkg/omni/resources"
	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	"github.com/siderolabs/omni/client/pkg/template/internal/models"
)

// Option configures a Template.
type Option func(*Template)

// WithRoot sets the root directory for file access restriction.
func WithRoot(root *os.Root) Option {
	return func(t *Template) {
		t.fc.Root = root
	}
}

// Template is a cluster template.
type Template struct {
	fc     models.FileContext
	models models.List
}

// named is implemented by readers backed by a path-like name (e.g. *os.File).
type named interface {
	Name() string
}

// dirFromReader returns the directory of the file backing the reader,
// or "." when the reader is not file-backed.
func dirFromReader(input io.Reader) (string, error) {
	if n, ok := input.(named); ok {
		if name := n.Name(); name != "" {
			dir := filepath.Dir(name)

			return filepath.Abs(dir)
		}
	}

	return ".", nil
}

// Load the template from input.
//
// When input is an *os.File, relative file paths in the template are resolved
// against the directory containing that file. Otherwise, paths are resolved
// against the current working directory.
func Load(input io.Reader, opts ...Option) (*Template, error) {
	dec := yaml.NewDecoder(input)

	dir, err := dirFromReader(input)
	if err != nil {
		return nil, fmt.Errorf("error determining directory from input: %w", err)
	}

	template := Template{
		fc: models.FileContext{Dir: dir},
	}

	for _, opt := range opts {
		opt(&template)
	}

	for {
		var docNode yaml.Node

		if err := dec.Decode(&docNode); err != nil {
			if errors.Is(err, io.EOF) {
				return &template, nil
			}

			return nil, fmt.Errorf("error decoding template: %w", err)
		}

		if docNode.Kind != yaml.DocumentNode {
			return nil, fmt.Errorf("unexpected node kind %v", docNode.Kind)
		}

		if len(docNode.Content) != 1 {
			return nil, fmt.Errorf("unexpected number of nodes %d", len(docNode.Content))
		}

		kind, err := findKind(docNode.Content[0])
		if err != nil {
			return nil, fmt.Errorf("error in document at line %d:%d: %w", docNode.Line, docNode.Column, err)
		}

		model, err := models.New(kind)
		if err != nil {
			return nil, fmt.Errorf("error in document at line %d:%d: %w", docNode.Line, docNode.Column, err)
		}

		// YAML decoder doesn't allow to decode with KnownFields: true from a Node
		// so we do a roundtrip to bytes and back :sigh:
		raw, err := yaml.Marshal(docNode.Content[0])
		if err != nil {
			return nil, fmt.Errorf("error marshaling document at line %d:%d: %w", docNode.Line, docNode.Column, err)
		}

		documentDecoder := yaml.NewDecoder(bytes.NewReader(raw))
		documentDecoder.KnownFields(true)

		if err = documentDecoder.Decode(model); err != nil {
			return nil, fmt.Errorf("error decoding document at line %d:%d: %w", docNode.Line, docNode.Column, err)
		}

		template.models = append(template.models, model)
	}
}

func findKind(node *yaml.Node) (string, error) {
	if node.Kind != yaml.MappingNode {
		return "", fmt.Errorf("unexpected node kind %v, expecting mapping", node.Kind)
	}

	for i := 0; i < len(node.Content); i += 2 {
		key := node.Content[i]
		value := node.Content[i+1]

		if key.Kind != yaml.ScalarNode {
			return "", fmt.Errorf("unexpected node kind %v", key.Kind)
		}

		if key.Value != "kind" {
			continue
		}

		if value.Kind != yaml.ScalarNode {
			return "", fmt.Errorf("unexpected value type for kind field %v", value.Kind)
		}

		return value.Value, nil
	}

	return "", fmt.Errorf("kind field not found")
}

// WithCluster creates an empty template which contains only cluster model.
//
// Such template can be used for reading a cluster status, deleting a cluster, etc.
func WithCluster(clusterName string) *Template {
	return &Template{
		models: models.List{
			&models.Cluster{
				Kind: models.KindCluster,
				Name: clusterName,
			},
		},
	}
}

// Validate the template.
func (t *Template) Validate() error {
	return t.models.Validate(models.ValidateOptions{
		FileContext: t.fc,
	})
}

// Translate the template into resources.
func (t *Template) Translate() ([]resource.Resource, error) {
	return t.models.Translate(t.fc)
}

// ClusterName returns the name of the cluster associated with the template.
func (t *Template) ClusterName() (string, error) {
	return t.models.ClusterName()
}

// actualResources returns a list of resources in the state related to the cluster template.
//
//nolint:gocognit,gocyclo,cyclop
func (t *Template) actualResources(ctx context.Context, st state.State, expectedResources []resource.Resource) ([]resource.Resource, error) {
	clusterName, err := t.models.ClusterName()
	if err != nil {
		return nil, err
	}

	var actualResources []resource.Resource

	clusterResource, err := st.Get(ctx, resource.NewMetadata(resources.DefaultNamespace, omni.ClusterType, clusterName, resource.VersionUndefined))
	if err != nil {
		if !state.IsNotFoundError(err) {
			return nil, err
		}
	} else {
		actualResources = append(actualResources, clusterResource)
	}

	versionContractResource, err := FindResource(ctx, st, *omni.NewClusterConfigVersionContract(clusterName).Metadata())
	if err != nil {
		return nil, err
	}

	if versionContractResource != nil {
		actualResources = append(actualResources, versionContractResource)
	}

	for _, resourceType := range []resource.Type{
		omni.MachineSetType,
		omni.MachineSetNodeType,
		omni.ConfigPatchType,
		omni.ExtensionsConfigurationType,
		omni.KubernetesManifestGroupType,
		omni.KubernetesHealthCheckType,
	} {
		items, err := st.List(
			ctx,
			resource.NewMetadata(resources.DefaultNamespace, resourceType, "", resource.VersionUndefined),
			state.WithLabelQuery(resource.LabelEqual(omni.LabelCluster, clusterName)),
		)
		if err != nil {
			return nil, err
		}

		filteredItems := xslices.Filter(
			items.Items,
			func(r resource.Resource) bool {
				_, programmaticallyCreatedMachineSetNode := r.Metadata().Labels().Get(omni.LabelManagedByMachineSetNodeController)

				return !programmaticallyCreatedMachineSetNode && r.Metadata().Owner() == ""
			},
		)
		actualResources = append(actualResources, filteredItems...)

		if resourceType == omni.MachineSetNodeType {
			for _, node := range filteredItems {
				// machine-scoped resources carry no cluster label, discover them by the node ID
				for _, machineScoped := range []*resource.Metadata{
					omni.NewKernelArgs(node.Metadata().ID()).Metadata(),
					omni.NewMachineInstallDiskConfig(node.Metadata().ID()).Metadata(),
				} {
					machineScopedResource, getErr := FindResource(ctx, st, *machineScoped)
					if getErr != nil {
						return nil, getErr
					}

					if machineScopedResource != nil {
						actualResources = append(actualResources, machineScopedResource)
					}
				}
			}
		}
	}

	// In the code below, we make sure that we check each expected resource from the template, in case
	// it was not found by the previous queries (e.g., because it doesn't have the cluster label).
	// This ensures that resources like KernelArgs are also included in the actual resources.

	for _, expectedResource := range expectedResources {
		alreadyAdded := slices.ContainsFunc(actualResources, func(res resource.Resource) bool {
			return metadataKey(*res.Metadata()) == metadataKey(*expectedResource.Metadata())
		})
		if alreadyAdded {
			continue
		}

		// The resources with the cluster label were listed above. One which is not in that list does not exist, or belongs to
		// another cluster, and then it must not be updated by this template.
		if _, inCluster := expectedResource.Metadata().Labels().Get(omni.LabelCluster); inCluster {
			continue
		}

		// What remains is the cluster itself, its version contract and the settings of a machine, e.g., its kernel args. When the read of such a setting
		// is refused, its write is refused as well, so the sync must fail here, before the machine is added to the cluster.
		actual, getErr := st.Get(ctx, *expectedResource.Metadata())
		if getErr != nil && !state.IsNotFoundError(getErr) {
			return nil, getErr
		}

		if actual != nil && actual.Metadata().Owner() == "" {
			actualResources = append(actualResources, actual)
		}
	}

	return actualResources, nil
}

func splitResourcesToDelete(toDelete []resource.Resource) [][]resource.Resource {
	phases := make([][]resource.Resource, 2)

	for _, r := range deduplicateDeletion(toDelete) {
		switch r.Metadata().Type() {
		case omni.MachineSetNodeType, omni.MachineSetType:
			phases[0] = append(phases[0], r)
		default:
			phases[1] = append(phases[1], r)
		}
	}

	for i := range phases {
		sortResources(phases[i], func(r resource.Resource) resource.Metadata { return *r.Metadata() })
	}

	return phases
}

// Delete returns a sync result which lists what needs to be deleted from state to remove template from the cluster.
func (t *Template) Delete(ctx context.Context, st state.State) (*SyncResult, error) {
	actualResources, err := t.actualResources(ctx, st, nil)
	if err != nil {
		return nil, err
	}

	clusterName, err := t.models.ClusterName()
	if err != nil {
		return nil, err
	}

	toDelete := make([]resource.Resource, 0, len(actualResources))
	toUpdate := make([]UpdateChange, 0, len(actualResources))

	for _, actualResource := range actualResources {
		updateChange, destroyRes, handleErr := getOperationForNoMoreExpectedResource(actualResource, clusterName, nil)
		if handleErr != nil {
			return nil, handleErr
		}

		switch {
		case updateChange != nil:
			toUpdate = append(toUpdate, *updateChange)
		case destroyRes != nil:
			toDelete = append(toDelete, destroyRes)
		}
	}

	if err = checkClusterDeletable(actualResources); err != nil {
		return nil, err
	}

	syncResult := SyncResult{
		Update:  toUpdate,
		Destroy: splitResourcesToDelete(toDelete),
	}

	return &syncResult, nil
}

// checkClusterDeletable fails before any write, as Omni rejects removing the machine sets and machine set nodes of a locked cluster.
func checkClusterDeletable(actualResources []resource.Resource) error {
	cluster := findCluster(actualResources)
	if cluster == nil {
		return nil
	}

	if _, locked := cluster.Metadata().Annotations().Get(omni.ClusterLocked); locked {
		return fmt.Errorf("the cluster %q is locked, unlock it before deleting it", cluster.Metadata().ID())
	}

	return nil
}

// CheckClusterLock returns an error when the sync result has changes that Omni rejects on a locked cluster, so that the sync fails before any write.
func (t *Template) CheckClusterLock(syncResult *SyncResult) error {
	if !t.models.ClusterLocked() {
		return nil
	}

	clusterName, err := t.models.ClusterName()
	if err != nil {
		return err
	}

	if slices.ContainsFunc(syncResult.Create, func(r resource.Resource) bool { return r.Metadata().Type() == omni.ClusterType }) {
		return fmt.Errorf("the cluster %q cannot be created locked, sync it without \"locked: true\" first", clusterName)
	}

	var changed []string

	collect := func(r resource.Resource) {
		switch r.Metadata().Type() {
		case omni.MachineSetType, omni.MachineSetNodeType:
			changed = append(changed, resource.String(r))
		}
	}

	for _, r := range syncResult.Create {
		collect(r)
	}

	for _, u := range syncResult.Update {
		if u.New.Metadata().Type() == omni.ClusterType {
			if _, wasLocked := u.Old.Metadata().Annotations().Get(omni.ClusterLocked); wasLocked {
				changed = append(changed, resource.String(u.New))
			}

			continue
		}

		collect(u.New)
	}

	for _, phase := range syncResult.Destroy {
		for _, r := range phase {
			collect(r)
		}
	}

	if len(changed) == 0 {
		return nil
	}

	return fmt.Errorf("the cluster %q is locked, unlock it before changing the cluster, machine sets and machine set nodes: %s", clusterName, strings.Join(changed, ", "))
}

func findCluster(resources []resource.Resource) resource.Resource {
	for _, r := range resources {
		if r.Metadata().Type() == omni.ClusterType {
			return r
		}
	}

	return nil
}

func metadataKey(md resource.Metadata) string {
	return fmt.Sprintf("%s/%s/%s", md.Namespace(), md.Type(), md.ID())
}

// Sync the template against the resource state.
func (t *Template) Sync(ctx context.Context, st state.State) (*SyncResult, error) {
	clusterName, err := t.models.ClusterName()
	if err != nil {
		return nil, err
	}

	expectedResources, err := t.Translate()
	if err != nil {
		return nil, err
	}

	actualResources, err := t.actualResources(ctx, st, expectedResources)
	if err != nil {
		return nil, err
	}

	expectedResourceMap := xslices.ToMap(expectedResources, func(r resource.Resource) (string, resource.Resource) {
		return metadataKey(*r.Metadata()), r
	})

	expectedMachineSetNodeIDs := map[resource.ID]struct{}{}

	for _, expectedResource := range expectedResources {
		if expectedResource.Metadata().Type() == omni.MachineSetNodeType {
			expectedMachineSetNodeIDs[expectedResource.Metadata().ID()] = struct{}{}
		}
	}

	var (
		syncResult SyncResult
		toDelete   []resource.Resource
	)

	for _, actualResource := range actualResources {
		if expectedResource, ok := expectedResourceMap[metadataKey(*actualResource.Metadata())]; ok {
			// copy some metadata to minimize the diff
			expectedResource.Metadata().SetVersion(actualResource.Metadata().Version())
			expectedResource.Metadata().SetUpdated(actualResource.Metadata().Updated())
			expectedResource.Metadata().SetCreated(actualResource.Metadata().Created())
			expectedResource.Metadata().Finalizers().Set(*actualResource.Metadata().Finalizers())

			if !resource.Equal(actualResource, expectedResource) {
				syncResult.Update = append(syncResult.Update, UpdateChange{Old: actualResource, New: expectedResource})
			}
		} else {
			updateRes, destroyRes, handleErr := getOperationForNoMoreExpectedResource(actualResource, clusterName, expectedMachineSetNodeIDs)
			if handleErr != nil {
				return nil, handleErr
			}

			switch {
			case updateRes != nil:
				syncResult.Update = append(syncResult.Update, *updateRes)
			case destroyRes != nil:
				toDelete = append(toDelete, destroyRes)
			}
		}

		delete(expectedResourceMap, metadataKey(*actualResource.Metadata()))
	}

	for _, expectedResource := range expectedResourceMap {
		if _, ok := expectedResourceMap[metadataKey(*expectedResource.Metadata())]; ok {
			if err = validateNoResourceConflictOnCreate(ctx, st, expectedResource); err != nil {
				return nil, err
			}

			syncResult.Create = append(syncResult.Create, expectedResource)
		}
	}

	sortResources(syncResult.Create, func(r resource.Resource) resource.Metadata { return *r.Metadata() })
	sortResources(syncResult.Update, func(u UpdateChange) resource.Metadata { return *u.New.Metadata() })
	syncResult.Destroy = splitResourcesToDelete(toDelete)

	return &syncResult, nil
}

func getOperationForNoMoreExpectedResource(actualResource resource.Resource, clusterName string, expectedMachineSetNodeIDs map[resource.ID]struct{}) (
	update *UpdateChange, destroy resource.Resource, err error,
) {
	switch actualResource.Metadata().Type() {
	case omni.KernelArgsType:
		_, hasManagedByTemplatesAnnotation := actualResource.Metadata().Annotations().Get(omni.ResourceManagedByClusterTemplates)
		if !hasManagedByTemplatesAnnotation {
			return nil, nil, nil
		}

		expectedKernelArgs := actualResource.DeepCopy()
		expectedKernelArgs.Metadata().Annotations().Delete(omni.ResourceManagedByClusterTemplates)

		return &UpdateChange{Old: actualResource, New: expectedKernelArgs}, nil, nil
	case omni.MachineInstallDiskConfigType:
		_, hasManagedByTemplatesAnnotation := actualResource.Metadata().Annotations().Get(omni.ResourceManagedByClusterTemplates)
		if !hasManagedByTemplatesAnnotation {
			return nil, nil, nil
		}

		// The install section was removed while the machine stays in the template. This means the
		// author asked to return to automatic disk selection, which only deleting the resource
		// can express.
		if _, machineStillExpected := expectedMachineSetNodeIDs[actualResource.Metadata().ID()]; machineStillExpected {
			return nil, actualResource, nil
		}

		// The machine left the template, or the template is being deleted. Release the ownership
		// and keep the resource, as the selection is a machine property that survives the cluster
		// membership.
		released := actualResource.DeepCopy()
		released.Metadata().Annotations().Delete(omni.ResourceManagedByClusterTemplates)

		return &UpdateChange{Old: actualResource, New: released}, nil, nil
	default:
		// check that actual resource belongs to the cluster to avoid removing resources from other clusters, the ones with the cluster ID belong to it
		if actualResource.Metadata().Type() != omni.ClusterType && actualResource.Metadata().Type() != omni.ClusterConfigVersionContractType {
			if clusterLabel, _ := actualResource.Metadata().Labels().Get(omni.LabelCluster); clusterLabel != clusterName {
				return nil, nil, fmt.Errorf("resource %s belongs to cluster %q, but template is for cluster %q", resource.String(actualResource), clusterLabel, clusterName)
			}
		}

		return nil, actualResource, nil
	}
}

// validateNoResourceConflictOnCreate checks that creating expectedResource will not conflict with existing resources in the state.
func validateNoResourceConflictOnCreate(ctx context.Context, st state.State, expectedResource resource.Resource) error {
	switch expectedResource.Metadata().Type() {
	case omni.KernelArgsType, omni.MachineInstallDiskConfigType: // no cluster relation, nothing to check
		return nil
	}

	actualResource, err := FindResource(ctx, st, *expectedResource.Metadata())
	if err != nil {
		return err
	}

	if actualResource == nil { // doesn't exist, all good
		return nil
	}

	// unexpected resource

	clusterLabel, _ := actualResource.Metadata().Labels().Get(omni.LabelCluster)

	return fmt.Errorf("resource %s already exists for cluster %q, cannot create a conflicting resource for a different cluster", resource.String(actualResource), clusterLabel)
}

// FindResource returns the resource, or nil when it does not exist or the caller cannot read it.
//
// A caller with access to a single cluster cannot tell the two apart: Omni also refuses the read of a resource
// which does not exist, as it cannot tell which cluster the resource would belong to.
// The sync does not update or delete a resource which it cannot read, and creating one which exists fails.
func FindResource(ctx context.Context, st state.State, md resource.Metadata) (resource.Resource, error) {
	res, err := st.Get(ctx, md)
	if state.IsNotFoundError(err) || status.Code(err) == codes.PermissionDenied {
		return nil, nil //nolint:nilnil
	}

	return res, err
}

func deduplicateDeletion(toDelete []resource.Resource) []resource.Resource {
	toDeleteMap := xslices.ToMap(toDelete, func(r resource.Resource) (string, resource.Resource) {
		return metadataKey(*r.Metadata()), r
	})

	r := xslices.Filter(toDelete, func(r resource.Resource) bool {
		switch r.Metadata().Type() {
		case omni.ClusterType:
			return true
		case omni.ClusterConfigVersionContractType:
			// Omni removes it together with the cluster, an explicit destroy would be validated against a cluster which is going away
			_, clusterDeleted := toDeleteMap[metadataKey(resource.NewMetadata(resources.DefaultNamespace, omni.ClusterType, r.Metadata().ID(), resource.VersionUndefined))]

			return !clusterDeleted
		case omni.MachineSetNodeType:
			machineSetName, ok := r.Metadata().Labels().Get(omni.LabelMachineSet)
			if !ok {
				return true
			}

			if _, ok := toDeleteMap[metadataKey(resource.NewMetadata(resources.DefaultNamespace, omni.MachineSetType, machineSetName, resource.VersionUndefined))]; ok {
				return false
			}
		default:
			clusterName, ok := r.Metadata().Labels().Get(omni.LabelCluster)
			if !ok {
				return true
			}

			if _, ok := toDeleteMap[metadataKey(resource.NewMetadata(resources.DefaultNamespace, omni.ClusterType, clusterName, resource.VersionUndefined))]; ok {
				return false
			}
		}

		return true
	})

	return r
}
