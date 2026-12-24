// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package clusterserviceaccount

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/cosi-project/runtime/pkg/controller"
	"github.com/cosi-project/runtime/pkg/controller/generic"
	"github.com/cosi-project/runtime/pkg/controller/generic/qtransform"
	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/cosi-project/runtime/pkg/state"
	"github.com/google/uuid"
	"github.com/siderolabs/gen/xerrors"
	"github.com/siderolabs/go-api-signature/pkg/pgp"
	"github.com/siderolabs/go-api-signature/pkg/serviceaccount"
	"go.uber.org/zap"
	"google.golang.org/protobuf/types/known/timestamppb"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/siderolabs/omni/client/api/omni/specs"
	"github.com/siderolabs/omni/client/pkg/access"
	"github.com/siderolabs/omni/client/pkg/access/role"
	"github.com/siderolabs/omni/client/pkg/client/incluster"
	authres "github.com/siderolabs/omni/client/pkg/omni/resources/auth"
	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/helpers"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/omni/cluster"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/controllers/uncached"
	"github.com/siderolabs/omni/internal/pkg/authz"
)

// ControllerName is the name of the Controller, it owns the Omni service accounts of the ClusterServiceAccount resources.
const ControllerName = "ClusterServiceAccountController"

const (
	// KeyLifetime is the lifetime of the keys Omni writes to the Secrets.
	KeyLifetime = 24 * time.Hour
	// KeyRotationInterval is how often the key is replaced. A replaced key stays valid for the same time,
	// so the workloads have time to pick up the new key.
	KeyRotationInterval = KeyLifetime / 2

	// secretCheckInterval is how often the Secret is checked: the controller is not notified when it is changed or removed in the cluster.
	secretCheckInterval = 5 * time.Minute

	// kubernetesCallTimeout is how long a cluster may take to answer: the workers of the controller are shared by all clusters.
	kubernetesCallTimeout = 10 * time.Second

	serviceAccountNamePrefix = "k8s-"
)

// ServiceAccountName returns the name of the Omni service account of the ClusterServiceAccount.
//
// The hash is 128 bits: the IDs of the role bindings are the name and the role, and they must fit into a DNS label.
func ServiceAccountName(clusterServiceAccountID resource.ID) string {
	sum := sha256.Sum256([]byte(clusterServiceAccountID))

	return serviceAccountNamePrefix + hex.EncodeToString(sum[:16])
}

// ID returns the ID of the ClusterServiceAccount of the ServiceAccount.omni.sidero.dev resource.
func ID(clusterID, namespace, name string) resource.ID {
	return clusterID + "/" + namespace + "/" + name
}

// Controller creates the Omni service accounts of the ClusterServiceAccount resources, writes their keys to the
// Secrets in the clusters and rotates the keys.
//
// The controller owns the service accounts and their keys, so they can't be changed or removed by the users:
// they are removed with the ServiceAccount resource in the cluster.
type Controller = qtransform.QController[*omni.ClusterServiceAccount, *omni.ClusterServiceAccountStatus]

type clusterServiceAccountController struct {
	clientFactory ClientFactory
	now           func() time.Time
	endpoint      string
	insecure      bool
}

// Options configures the Controller.
type Options struct {
	// Now returns the current time, it is replaced in the tests.
	Now func() time.Time
	// Endpoint is the URL of the Omni API the workloads connect to.
	Endpoint string
	// InsecureSkipTLSVerify makes the workloads skip the verification of the Omni API certificate.
	InsecureSkipTLSVerify bool
}

// NewController creates a new Controller.
func NewController(clientFactory ClientFactory, opts Options) *Controller {
	ctrl := &clusterServiceAccountController{
		clientFactory: clientFactory,
		endpoint:      opts.Endpoint,
		insecure:      opts.InsecureSkipTLSVerify,
		now:           opts.Now,
	}

	if ctrl.now == nil {
		ctrl.now = time.Now
	}

	mapByLabel := qtransform.MapExtractLabelValue[*omni.ClusterServiceAccount](omni.LabelClusterServiceAccount)

	return qtransform.NewQController(
		qtransform.Settings[*omni.ClusterServiceAccount, *omni.ClusterServiceAccountStatus]{
			Name: ControllerName,
			MapMetadataFunc: func(res *omni.ClusterServiceAccount) *omni.ClusterServiceAccountStatus {
				return omni.NewClusterServiceAccountStatus(res.Metadata().ID())
			},
			UnmapMetadataFunc: func(res *omni.ClusterServiceAccountStatus) *omni.ClusterServiceAccount {
				return omni.NewClusterServiceAccount(res.Metadata().ID())
			},
			TransformExtraOutputFunc:        ctrl.transform,
			FinalizerRemovalExtraOutputFunc: ctrl.finalizerRemoval,
		},
		qtransform.WithExtraMappedInput[*omni.Cluster](
			qtransform.MapperFuncFromTyped[*omni.Cluster](func(ctx context.Context, _ *zap.Logger, r controller.QRuntime, res *omni.Cluster) ([]resource.Pointer, error) {
				return mapCluster(ctx, r, res.Metadata().ID())
			}),
		),
		// the service accounts of an unreachable cluster wait until it is reachable again
		qtransform.WithExtraMappedInput[*omni.LoadBalancerStatus](
			qtransform.MapperFuncFromTyped[*omni.LoadBalancerStatus](func(ctx context.Context, _ *zap.Logger, r controller.QRuntime, res *omni.LoadBalancerStatus) ([]resource.Pointer, error) {
				return mapCluster(ctx, r, res.Metadata().ID())
			}),
		),
		// a cluster with autoscaled machine sets allows the service account of the cluster autoscaler
		qtransform.WithExtraMappedInput[*omni.MachineSet](
			qtransform.MapperFuncFromTyped[*omni.MachineSet](func(ctx context.Context, _ *zap.Logger, r controller.QRuntime, res *omni.MachineSet) ([]resource.Pointer, error) {
				clusterID, ok := res.Metadata().Labels().Get(omni.LabelCluster)
				if !ok {
					return nil, nil
				}

				return mapCluster(ctx, r, clusterID)
			}),
		),
		// the other controllers keep finalizers on these resources, so the teardown takes several passes
		//
		// the identities and the role bindings are mapped by the name: the ones which were not created by the controller
		// have no label, and a service account rejected because of them can be created when they are gone
		qtransform.WithExtraMappedDestroyReadyInput[*authres.Identity](mapByName),
		qtransform.WithExtraMappedDestroyReadyInput[*authres.User](mapByLabel),
		qtransform.WithExtraMappedDestroyReadyInput[*authres.PublicKey](mapByLabel),
		qtransform.WithExtraMappedDestroyReadyInput[*authres.RoleBinding](mapByName),
		qtransform.WithExtraOutputs(
			controller.Output{Type: authres.IdentityType, Kind: controller.OutputShared},
			controller.Output{Type: authres.IdentityLastActiveType, Kind: controller.OutputShared},
			controller.Output{Type: authres.UserType, Kind: controller.OutputShared},
			controller.Output{Type: authres.PublicKeyType, Kind: controller.OutputShared},
			controller.Output{Type: authres.RoleBindingType, Kind: controller.OutputShared},
		),
		qtransform.WithConcurrency(4),
	)
}

// mapCluster returns the service accounts requested from the cluster.
func mapCluster(ctx context.Context, r controller.Reader, clusterID resource.ID) ([]resource.Pointer, error) {
	serviceAccounts, err := safe.ReaderListAll[*omni.ClusterServiceAccount](ctx, r, state.WithLabelQuery(resource.LabelEqual(omni.LabelCluster, clusterID)))
	if err != nil {
		return nil, err
	}

	return slices.Collect(serviceAccounts.Pointers()), nil
}

func (ctrl *clusterServiceAccountController) transform(ctx context.Context, r controller.ReaderWriter, logger *zap.Logger,
	input *omni.ClusterServiceAccount, status *omni.ClusterServiceAccountStatus,
) error {
	spec := input.TypedSpec().Value

	clusterID, ok := input.Metadata().Labels().Get(omni.LabelCluster)
	if !ok {
		return fmt.Errorf("the cluster service account %q has no cluster label", input.Metadata().ID())
	}

	status.Metadata().Labels().Set(omni.LabelCluster, clusterID)

	policy, err := ctrl.policy(ctx, r, clusterID)
	if err != nil {
		return err
	}

	if err = policy.Check(spec.Namespace, spec.Name, spec.Roles); err != nil {
		return ctrl.reject(ctx, r, clusterID, input, status, err.Error(), logger)
	}

	name := ServiceAccountName(input.Metadata().ID())

	collision, err := findCollision(ctx, r, input, name)
	if err != nil {
		return err
	}

	if collision != nil {
		// it is not retried: the controller is notified when the other resource is gone
		return ctrl.reject(ctx, r, clusterID, input, status,
			fmt.Sprintf("%s %q already exists and is not managed by this service account", collision.Type(), collision.ID()), logger)
	}

	client, err := ctrl.getClient(ctx, r, clusterID)
	if err != nil {
		return err
	}

	// it is checked before anything is created, the same way as the collisions
	secret, err := getSecret(ctx, client, spec.Namespace, spec.Name)
	if err != nil {
		return err
	}

	if secret != nil && !isManagedSecret(secret) {
		if err = ctrl.reject(ctx, r, clusterID, input, status, foreignSecretMessage(spec.Name), logger); err != nil {
			return err
		}

		return controller.NewRequeueInterval(secretCheckInterval)
	}

	if err = ctrl.finishTeardown(ctx, r, input); err != nil {
		return err
	}

	identity, err := ctrl.ensureServiceAccount(ctx, r, input, clusterID, name)
	if err != nil {
		return err
	}

	if err = adoptKey(ctx, r, secret, input, status); err != nil {
		return err
	}

	if err = ctrl.revokeUnusedKeys(ctx, r, input, status); err != nil {
		return err
	}

	keyValid, err := ctrl.currentKeyValid(ctx, r, secret, input, status)
	if err != nil {
		return err
	}

	if !keyValid {
		if err = ctrl.rotateKey(ctx, r, client, input, status, identity, name, logger); err != nil {
			return err
		}
	}

	if status.TypedSpec().Value.Error != "" {
		if err = setStatusMessage(ctx, client, spec.Namespace, spec.Name, ""); err != nil {
			return err
		}
	}

	status.TypedSpec().Value.ServiceAccount = name
	status.TypedSpec().Value.Error = ""

	rotateAt := status.TypedSpec().Value.KeyIssued.AsTime().Add(KeyRotationInterval)

	return controller.NewRequeueInterval(min(max(rotateAt.Sub(ctrl.now()), time.Second), secretCheckInterval))
}

// getClient returns the Kubernetes client of the cluster.
//
// The reconcile is skipped if the cluster is unreachable: a call to it would only block a worker shared by all clusters.
// The controller is notified when the cluster is reachable again.
func (ctrl *clusterServiceAccountController) getClient(ctx context.Context, r controller.Reader, clusterID string) (ClusterClient, error) { //nolint:ireturn
	reachable, err := isReachable(ctx, r, clusterID)
	if err != nil {
		return nil, err
	}

	if !reachable {
		return nil, xerrors.NewTaggedf[qtransform.SkipReconcileTag]("the cluster %q is not reachable", clusterID)
	}

	ctx, cancel := context.WithTimeout(ctx, kubernetesCallTimeout)
	defer cancel()

	client, err := ctrl.clientFactory.GetClient(ctx, clusterID)
	if err != nil {
		return nil, fmt.Errorf("failed to get the Kubernetes client of the cluster %q: %w", clusterID, err)
	}

	return client, nil
}

func (ctrl *clusterServiceAccountController) policy(ctx context.Context, r controller.Reader, clusterID string) (cluster.OmniAPIAccessPolicy, error) {
	clusterRes, err := safe.ReaderGetByID[*omni.Cluster](ctx, r, clusterID)
	if err != nil {
		if state.IsNotFoundError(err) {
			return cluster.OmniAPIAccessPolicy{}, nil
		}

		return cluster.OmniAPIAccessPolicy{}, err
	}

	return cluster.LoadOmniAPIAccessPolicy(ctx, r, clusterRes)
}

// adoptKey makes the key in the Secret the current one, if the status doesn't know about it.
//
// The status is saved only when the whole reconcile succeeds. If something fails after the Secret was written,
// the workload may already use the key, so it must not be replaced and revoked by the next try.
func adoptKey(ctx context.Context, r controller.Reader, secret *corev1.Secret, input *omni.ClusterServiceAccount, status *omni.ClusterServiceAccountStatus) error {
	if secret == nil {
		return nil
	}

	keyID := secret.Annotations[PublicKeyIDAnnotation]

	if keyID == "" || keyID == status.TypedSpec().Value.PublicKeyId {
		return nil
	}

	// a previous key is in the Secret only if someone restored the old Secret
	if slices.ContainsFunc(status.TypedSpec().Value.PreviousKeys, func(key *specs.ClusterServiceAccountStatusSpec_PreviousKey) bool {
		return key.PublicKeyId == keyID
	}) {
		return nil
	}

	publicKey, err := safe.ReaderGetByID[*authres.PublicKey](ctx, uncached.Reader(r), keyID)
	if err != nil {
		if state.IsNotFoundError(err) {
			return nil
		}

		return err
	}

	if !isOwned(publicKey, input) || publicKey.Metadata().Phase() != resource.PhaseRunning {
		return nil
	}

	setCurrentKey(status, keyID, publicKey.TypedSpec().Value.Expiration.AsTime().Add(-KeyLifetime))

	return nil
}

// setCurrentKey makes the key the current one, the key it replaces becomes one of the previous keys.
func setCurrentKey(status *omni.ClusterServiceAccountStatus, keyID string, issued time.Time) {
	spec := status.TypedSpec().Value

	if spec.PublicKeyId != "" {
		spec.PreviousKeys = append(spec.PreviousKeys, &specs.ClusterServiceAccountStatusSpec_PreviousKey{
			PublicKeyId: spec.PublicKeyId,
			ReplacedAt:  timestamppb.New(issued),
		})
	}

	spec.PublicKeyId = keyID
	spec.KeyIssued = timestamppb.New(issued)
}

// revokeUnusedKeys revokes all keys of the service account but the current one and the ones which were replaced recently.
//
// A replaced key is kept for a full rotation interval, so the workloads have time to pick up the current one. There can be
// several of them: a key is also replaced before its rotation, e.g., when the Secret is removed or the endpoint changes.
func (ctrl *clusterServiceAccountController) revokeUnusedKeys(ctx context.Context, r controller.ReaderWriter, input *omni.ClusterServiceAccount, status *omni.ClusterServiceAccountStatus) error {
	spec := status.TypedSpec().Value

	spec.PreviousKeys = slices.DeleteFunc(spec.PreviousKeys, func(key *specs.ClusterServiceAccountStatusSpec_PreviousKey) bool {
		return !ctrl.now().Before(key.ReplacedAt.AsTime().Add(KeyRotationInterval))
	})

	keep := make([]resource.ID, 0, len(spec.PreviousKeys)+1)
	keep = append(keep, spec.PublicKeyId)

	for _, key := range spec.PreviousKeys {
		keep = append(keep, key.PublicKeyId)
	}

	// a key which still has finalizers is destroyed by one of the next reconciles
	if _, err := destroyOwned(ctx, r, input, func(res *authres.PublicKey) bool {
		return !slices.Contains(keep, res.Metadata().ID())
	}); err != nil {
		return fmt.Errorf("failed to revoke the old keys of the service account %q: %w", input.Metadata().ID(), err)
	}

	return nil
}

// currentKeyValid reports whether the workload can keep using the key in the Secret.
func (ctrl *clusterServiceAccountController) currentKeyValid(ctx context.Context, r controller.Reader, secret *corev1.Secret,
	input *omni.ClusterServiceAccount, status *omni.ClusterServiceAccountStatus,
) (bool, error) {
	keyID := status.TypedSpec().Value.PublicKeyId

	if secret == nil || keyID == "" || !ctrl.now().Before(status.TypedSpec().Value.KeyIssued.AsTime().Add(KeyRotationInterval)) {
		return false, nil
	}

	publicKey, err := safe.ReaderGetByID[*authres.PublicKey](ctx, uncached.Reader(r), keyID)
	if err != nil {
		if state.IsNotFoundError(err) {
			return false, nil
		}

		return false, err
	}

	if publicKey.Metadata().Phase() != resource.PhaseRunning {
		return false, nil
	}

	// a Secret owned by another ServiceAccount resource is about to be removed by Kubernetes
	if uid := input.TypedSpec().Value.Uid; uid != "" && !slices.ContainsFunc(secret.OwnerReferences, func(owner metav1.OwnerReference) bool {
		return string(owner.UID) == uid
	}) {
		return false, nil
	}

	secretConfig, err := incluster.Parse(secret.Data[incluster.ServiceAccountConfigKey])
	if err != nil {
		return false, nil //nolint:nilerr // the config is broken, it is replaced
	}

	// the private key is not stored in Omni: a Secret with the outdated config, e.g., after the endpoint changed,
	// gets a new key with the new config
	return secret.Annotations[PublicKeyIDAnnotation] == keyID && secretConfig.Endpoint == ctrl.endpoint && secretConfig.InsecureSkipTLSVerify == ctrl.insecure, nil
}

// reject removes the service account which is not allowed, and reports why on the ServiceAccount resource.
//
// The service account is removed first, so that it doesn't depend on the access to the cluster.
func (ctrl *clusterServiceAccountController) reject(ctx context.Context, r controller.ReaderWriter, clusterID string, input *omni.ClusterServiceAccount,
	status *omni.ClusterServiceAccountStatus, message string, logger *zap.Logger,
) error {
	spec := input.TypedSpec().Value

	// if it is not done yet, the controller is notified when the finalizers are gone
	if _, err := ctrl.destroyServiceAccount(ctx, r, input); err != nil {
		return err
	}

	client, err := ctrl.getClient(ctx, r, clusterID)
	if err != nil {
		return err
	}

	if err = deleteSecret(ctx, client, spec.Namespace, spec.Name); err != nil {
		return err
	}

	if status.TypedSpec().Value.Error != message {
		logger.Info("the cluster service account is rejected", zap.String("id", input.Metadata().ID()), zap.String("reason", message))

		if err = setStatusMessage(ctx, client, spec.Namespace, spec.Name, message); err != nil {
			return err
		}
	}

	status.TypedSpec().Value.ServiceAccount = ""
	status.TypedSpec().Value.PublicKeyId = ""
	status.TypedSpec().Value.PreviousKeys = nil
	status.TypedSpec().Value.KeyIssued = nil
	status.TypedSpec().Value.Error = message

	return nil
}

// mapByName maps the Identity and RoleBinding resources to the ClusterServiceAccounts which use their IDs.
func mapByName(ctx context.Context, _ *zap.Logger, r controller.QRuntime, ptr controller.ReducedResourceMetadata) ([]resource.Pointer, error) {
	if !strings.HasPrefix(ptr.ID(), serviceAccountNamePrefix) {
		return nil, nil
	}

	serviceAccounts, err := safe.ReaderListAll[*omni.ClusterServiceAccount](ctx, r)
	if err != nil {
		return nil, err
	}

	var pointers []resource.Pointer

	for serviceAccount := range serviceAccounts.All() {
		name := ServiceAccountName(serviceAccount.Metadata().ID())

		if ptr.ID() == access.ParseServiceAccountFromName(name).FullID() || strings.HasPrefix(ptr.ID(), roleBindingID(name, "")) {
			pointers = append(pointers, serviceAccount.Metadata())
		}
	}

	return pointers, nil
}

// findCollision returns the existing resource which has the ID of a resource of the service account, but was not created for it.
//
// It must run before anything is created: removing the resources created for a rejected service account
// triggers the controller again, so it would create and remove them in a loop.
func findCollision(ctx context.Context, r controller.Reader, input *omni.ClusterServiceAccount, name string) (resource.Pointer, error) {
	roles := input.TypedSpec().Value.Roles

	pointers := make([]resource.Pointer, 0, len(roles)+1)
	pointers = append(pointers, authres.NewIdentity(access.ParseServiceAccountFromName(name).FullID()).Metadata())

	for _, roleName := range roles {
		pointers = append(pointers, authres.NewRoleBinding(roleBindingID(name, roleName)).Metadata())
	}

	for _, pointer := range pointers {
		res, err := uncached.Reader(r).Get(ctx, pointer)
		if err != nil {
			if state.IsNotFoundError(err) {
				continue
			}

			return nil, err
		}

		if !isOwned(res, input) {
			return pointer, nil
		}
	}

	return nil, nil //nolint:nilnil
}

func roleBindingID(name, roleName string) resource.ID {
	return name + "-" + roleName
}

// ensureServiceAccount creates the service account with the roles bound to the cluster.
//
// The role of the account itself is None, the roles come from the role bindings.
func (ctrl *clusterServiceAccountController) ensureServiceAccount(ctx context.Context, r controller.ReaderWriter, input *omni.ClusterServiceAccount,
	clusterID, name string,
) (*authres.Identity, error) {
	identityID := access.ParseServiceAccountFromName(name).FullID()

	identity, err := modifyOwned(ctx, r, input, authres.NewIdentity(identityID), func(res *authres.Identity) {
		if res.TypedSpec().Value.UserId == "" {
			res.TypedSpec().Value.UserId = uuid.NewString()
		}

		res.Metadata().Labels().Set(authres.LabelIdentityUserID, res.TypedSpec().Value.UserId)
		res.Metadata().Labels().Set(authres.LabelIdentityTypeServiceAccount, "")
	})
	if err != nil {
		return nil, err
	}

	if _, err = modifyOwned(ctx, r, input, authres.NewUser(identity.TypedSpec().Value.UserId), func(res *authres.User) {
		res.TypedSpec().Value.Role = string(role.None)
	}); err != nil {
		return nil, err
	}

	// it has no owner, as it is updated when the account is used, and it is removed with the Identity
	if err = r.Create(ctx, authres.NewIdentityLastActive(identityID), controller.WithCreateNoOwner()); err != nil && !state.IsConflictError(err) {
		return nil, fmt.Errorf("failed to create the last activity of %q: %w", identityID, err)
	}

	wantedBindings := make([]resource.ID, 0, len(input.TypedSpec().Value.Roles))

	for _, roleName := range input.TypedSpec().Value.Roles {
		id := roleBindingID(name, roleName)
		wantedBindings = append(wantedBindings, id)

		if _, err = modifyOwned(ctx, r, input, authres.NewRoleBinding(id), func(res *authres.RoleBinding) {
			res.TypedSpec().Value = &specs.RoleBindingSpec{
				Role: roleName,
				Subjects: []*specs.RoleBindingSpec_Subject{
					{ServiceAccount: authz.ExactPattern(name)},
				},
				Scope: &specs.RoleBindingSpec_Scope{
					Clusters: []string{authz.ExactPattern(clusterID)},
				},
			}
		}); err != nil {
			return nil, err
		}
	}

	_, err = destroyOwned[*authres.RoleBinding](ctx, r, input, func(res *authres.RoleBinding) bool {
		return !slices.Contains(wantedBindings, res.Metadata().ID())
	})

	return identity, err
}

// modifyOwned creates or updates the resource of the service account.
//
// The resources which were not created for this ClusterServiceAccount are never taken over, it returns an error for them.
// They are reported by findCollision, so here it can only be a resource created after that check.
func modifyOwned[T generic.ResourceWithRD](ctx context.Context, r controller.Writer, input *omni.ClusterServiceAccount, res T, update func(T)) (T, error) {
	result, err := safe.WriterModifyWithResult(ctx, r, res, func(res T) error {
		if exists := !res.Metadata().Version().Equal(resource.VersionUndefined); exists && !isOwned(res, input) {
			return errors.New("it is not managed by this service account")
		}

		res.Metadata().Labels().Set(omni.LabelClusterServiceAccount, input.Metadata().ID())
		update(res)

		return nil
	})
	if err != nil {
		return result, fmt.Errorf("failed to update %s %q: %w", res.Metadata().Type(), res.Metadata().ID(), err)
	}

	return result, nil
}

// isOwned reports whether the resource was created by the controller for the ClusterServiceAccount.
func isOwned(res resource.Resource, input *omni.ClusterServiceAccount) bool {
	label, _ := res.Metadata().Labels().Get(omni.LabelClusterServiceAccount)

	return res.Metadata().Owner() == ControllerName && label == input.Metadata().ID()
}

// destroyOwned removes the matching resources of the service account, it returns false if some of them still have finalizers.
func destroyOwned[T generic.ResourceWithRD](ctx context.Context, r controller.ReaderWriter, input *omni.ClusterServiceAccount, match func(T) bool) (bool, error) {
	// a resource which was just created must not be missed: it would never be removed
	list, err := safe.ReaderListAll[T](ctx, uncached.Reader(r), state.WithLabelQuery(resource.LabelEqual(omni.LabelClusterServiceAccount, input.Metadata().ID())))
	if err != nil {
		return false, err
	}

	var pointers []resource.Pointer

	for res := range list.All() {
		if isOwned(res, input) && match(res) {
			pointers = append(pointers, res.Metadata())
		}
	}

	return helpers.TeardownAndDestroyAll(ctx, r, slices.Values(pointers))
}

// destroyServiceAccount removes the service account, it returns false if it is not completely gone yet.
func (ctrl *clusterServiceAccountController) destroyServiceAccount(ctx context.Context, r controller.ReaderWriter, input *omni.ClusterServiceAccount) (bool, error) {
	return destroyAllOwned(ctx, r, input, false)
}

// finishTeardown removes the resources of the service account which are being torn down.
//
// The service account can't be created again until the old one is gone, so the reconcile is skipped until then:
// the controller is notified when the finalizers are gone.
func (ctrl *clusterServiceAccountController) finishTeardown(ctx context.Context, r controller.ReaderWriter, input *omni.ClusterServiceAccount) error {
	done, err := destroyAllOwned(ctx, r, input, true)
	if err != nil {
		return err
	}

	if !done {
		return xerrors.NewTaggedf[qtransform.SkipReconcileTag]("the service account of %q is still being destroyed", input.Metadata().ID())
	}

	return nil
}

func destroyAllOwned(ctx context.Context, r controller.ReaderWriter, input *omni.ClusterServiceAccount, onlyTearingDown bool) (bool, error) {
	match := func(res resource.Resource) bool {
		return !onlyTearingDown || res.Metadata().Phase() == resource.PhaseTearingDown
	}

	bindingsDone, err := destroyOwned(ctx, r, input, func(res *authres.RoleBinding) bool { return match(res) })
	if err != nil {
		return false, err
	}

	keysDone, err := destroyOwned(ctx, r, input, func(res *authres.PublicKey) bool { return match(res) })
	if err != nil {
		return false, err
	}

	// a revoked key doesn't block a running service account, the new keys have other IDs
	keysDone = keysDone || onlyTearingDown

	identityDone, err := destroyOwned(ctx, r, input, func(res *authres.Identity) bool { return match(res) })
	if err != nil {
		return false, err
	}

	userDone, err := destroyOwned(ctx, r, input, func(res *authres.User) bool { return match(res) })
	if err != nil {
		return false, err
	}

	return bindingsDone && keysDone && identityDone && userDone, nil
}

// rotateKey generates a new key, writes the private key to the Secret, and makes it the current one.
//
// If the write fails, the new key is not revoked here: after a timeout the Secret may have been written anyway.
// The next try either adopts the key or revokes it.
//
// Omni keeps only the public key.
func (ctrl *clusterServiceAccountController) rotateKey(ctx context.Context, r controller.ReaderWriter, client ClusterClient, input *omni.ClusterServiceAccount,
	status *omni.ClusterServiceAccountStatus, identity *authres.Identity, name string, logger *zap.Logger,
) error {
	spec := input.TypedSpec().Value
	identityID := identity.Metadata().ID()

	key, err := pgp.GenerateKey(name, "cluster service account", identityID, KeyLifetime)
	if err != nil {
		return fmt.Errorf("failed to generate the key of the service account %q: %w", name, err)
	}

	armoredPublicKey, err := key.ArmorPublic()
	if err != nil {
		return err
	}

	publicKey, err := access.ValidatePGPPublicKey([]byte(armoredPublicKey), pgp.WithMaxAllowedLifetime(KeyLifetime))
	if err != nil {
		return err
	}

	if _, err = modifyOwned(ctx, r, input, authres.NewPublicKey(publicKey.ID), func(res *authres.PublicKey) {
		res.Metadata().Labels().Set(authres.LabelPublicKeyUserID, identity.TypedSpec().Value.UserId)
		res.TypedSpec().Value.PublicKey = publicKey.Data
		res.TypedSpec().Value.Expiration = timestamppb.New(publicKey.Expiration)
		res.TypedSpec().Value.Confirmed = true //nolint:staticcheck
		res.TypedSpec().Value.Identity = &specs.Identity{Email: identityID}
	}); err != nil {
		return err
	}

	// the service account key has the private key in it, the workload signs its requests to Omni with it
	serviceAccountKey, err := serviceaccount.Encode(name, key)
	if err != nil {
		return err
	}

	// a single omniconfig, the same way the Secret of a Talos service account has a single talosconfig
	omniconfig, err := incluster.Config{
		Endpoint:              ctrl.endpoint,
		ServiceAccountKey:     serviceAccountKey,
		InsecureSkipTLSVerify: ctrl.insecure,
	}.Marshal()
	if err != nil {
		return err
	}

	data := map[string][]byte{
		incluster.ServiceAccountConfigKey: omniconfig,
	}

	if err = writeSecret(ctx, client, spec.Namespace, secretOwner{name: spec.Name, uid: spec.Uid}, publicKey.ID, data); err != nil {
		return err
	}

	setCurrentKey(status, publicKey.ID, ctrl.now())

	logger.Info("issued a new key for the cluster service account", zap.String("id", input.Metadata().ID()), zap.String("service_account", name))

	return ctrl.revokeUnusedKeys(ctx, r, input, status)
}

func (ctrl *clusterServiceAccountController) finalizerRemoval(ctx context.Context, r controller.ReaderWriter, logger *zap.Logger, input *omni.ClusterServiceAccount) error {
	done, err := ctrl.destroyServiceAccount(ctx, r, input)
	if err != nil {
		return err
	}

	if !done {
		return xerrors.NewTaggedf[qtransform.SkipReconcileTag]("the service account of %q is still being destroyed", input.Metadata().ID())
	}

	// the Secret is owned by the ServiceAccount resource, and is removed with it, but the resource may stay
	// when the access is turned off for the whole cluster
	clusterID, _ := input.Metadata().Labels().Get(omni.LabelCluster)

	client, err := ctrl.getClient(ctx, r, clusterID)
	if err == nil {
		err = deleteSecret(ctx, client, input.TypedSpec().Value.Namespace, input.TypedSpec().Value.Name)
	}

	if err != nil {
		logger.Info("failed to remove the secret of the cluster service account", zap.String("id", input.Metadata().ID()), zap.Error(err))
	}

	return nil
}
