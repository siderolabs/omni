// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package grpc

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/cosi-project/runtime/pkg/state"
	"github.com/golang-jwt/jwt/v5"
	"github.com/siderolabs/gen/xslices"
	"github.com/siderolabs/go-api-signature/pkg/pgp"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"
	"google.golang.org/protobuf/types/known/timestamppb"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"

	"github.com/siderolabs/omni/client/api/omni/management"
	"github.com/siderolabs/omni/client/api/omni/specs"
	pkgaccess "github.com/siderolabs/omni/client/pkg/access"
	authres "github.com/siderolabs/omni/client/pkg/omni/resources/auth"
	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	"github.com/siderolabs/omni/internal/backend/grpc/router"
	"github.com/siderolabs/omni/internal/backend/oidc/external"
	"github.com/siderolabs/omni/internal/backend/runtime/omni/audit/auditlog"
	"github.com/siderolabs/omni/internal/pkg/auth"
	"github.com/siderolabs/omni/internal/pkg/auth/actor"
	"github.com/siderolabs/omni/internal/pkg/auth/serviceaccount"
	"github.com/siderolabs/omni/internal/pkg/authz"
	"github.com/siderolabs/omni/internal/pkg/authz/grants"
)

func (s *managementServer) CreateServiceAccount(ctx context.Context, req *management.CreateServiceAccountRequest) (*management.CreateServiceAccountResponse, error) {
	// check that the caller can create service accounts
	if _, err := s.checkAccessControl(ctx, authz.Create); err != nil {
		return nil, err
	}

	id, err := serviceaccount.Create(ctx, s.omniState, req.Name, req.Role, []byte(req.ArmoredPgpPublicKey))
	if err != nil {
		if errors.Is(err, serviceaccount.ErrInvalid) {
			return nil, status.Error(codes.InvalidArgument, err.Error())
		}

		return nil, wrapError(err)
	}

	return &management.CreateServiceAccountResponse{PublicKeyId: id}, nil
}

// RenewServiceAccount registers a new public key to the service account, effectively renewing it.
func (s *managementServer) RenewServiceAccount(ctx context.Context, req *management.RenewServiceAccountRequest) (*management.RenewServiceAccountResponse, error) {
	// a new key allows signing in as the service account
	_, err := s.checkAccessControl(ctx, authz.Update)
	if err != nil {
		return nil, err
	}

	ctx = actor.MarkContextAsInternalActor(ctx)

	sa := pkgaccess.ParseServiceAccountFromName(req.Name)
	id := sa.FullID()

	identity, err := safe.StateGet[*authres.Identity](ctx, s.omniState, authres.NewIdentity(id).Metadata())
	if err != nil {
		if state.IsNotFoundError(err) {
			return nil, status.Errorf(codes.NotFound, "service account %q not found", req.Name)
		}

		return nil, err
	}

	if err = checkServiceAccountNotManaged(identity); err != nil {
		return nil, err
	}

	key, err := pkgaccess.ValidatePGPPublicKey(
		[]byte(req.GetArmoredPgpPublicKey()),
		pgp.WithMaxAllowedLifetime(auth.ServiceAccountMaxAllowedLifetime),
	)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}

	publicKeyResource := authres.NewPublicKey(key.ID)
	publicKeyResource.Metadata().Labels().Set(authres.LabelPublicKeyUserID, identity.TypedSpec().Value.UserId)

	publicKeyResource.TypedSpec().Value.PublicKey = key.Data
	publicKeyResource.TypedSpec().Value.Expiration = timestamppb.New(key.Expiration)
	publicKeyResource.TypedSpec().Value.Confirmed = true //nolint:staticcheck

	publicKeyResource.TypedSpec().Value.Identity = &specs.Identity{
		Email: id,
	}

	err = s.omniState.Create(ctx, publicKeyResource)
	if err != nil {
		return nil, err
	}

	return &management.RenewServiceAccountResponse{PublicKeyId: key.ID}, nil
}

func (s *managementServer) ListServiceAccounts(ctx context.Context, _ *emptypb.Empty) (*management.ListServiceAccountsResponse, error) {
	// check that the caller can read service accounts
	_, err := s.checkAccessControl(ctx, authz.Read)
	if err != nil {
		return nil, err
	}

	serviceAccountStatus, err := safe.StateListAll[*authres.ServiceAccountStatus](
		ctx,
		s.omniState,
	)
	if err != nil {
		return nil, err
	}

	identityStatuses, err := safe.StateListAll[*authres.IdentityStatus](ctx, s.omniState, state.WithLabelQuery(
		resource.LabelExists(authres.LabelIdentityTypeServiceAccount),
	))
	if err != nil {
		return nil, err
	}

	identityStatusByID := make(map[string]*authres.IdentityStatus, identityStatuses.Len())
	for is := range identityStatuses.All() {
		identityStatusByID[is.Metadata().ID()] = is
	}

	serviceAccounts := make([]*management.ListServiceAccountsResponse_ServiceAccount, 0, serviceAccountStatus.Len())

	for status := range serviceAccountStatus.All() {
		sa, isSa := pkgaccess.ParseServiceAccountFromFullID(status.Metadata().ID())
		if !isSa {
			return nil, fmt.Errorf("unexpected service account ID %q", status.Metadata().ID())
		}

		name := sa.NameWithPrefix()

		account := &management.ListServiceAccountsResponse_ServiceAccount{
			Name: name,
			PgpPublicKeys: xslices.Map(
				status.TypedSpec().Value.PublicKeys,
				func(key *specs.ServiceAccountStatusSpec_PgpPublicKey) *management.ListServiceAccountsResponse_ServiceAccount_PgpPublicKey {
					return &management.ListServiceAccountsResponse_ServiceAccount_PgpPublicKey{
						Id:         key.Id,
						Armored:    key.Armored,
						Expiration: key.Expiration,
						Created:    key.Created,
						LastUsed:   key.LastUsed,
					}
				},
			),
			Role: status.TypedSpec().Value.Role,
		}

		if is, ok := identityStatusByID[status.Metadata().ID()]; ok {
			account.LastActive = is.TypedSpec().Value.LastActive
		}

		serviceAccounts = append(serviceAccounts, account)
	}

	return &management.ListServiceAccountsResponse{
		ServiceAccounts: serviceAccounts,
	}, nil
}

func (s *managementServer) DestroyServiceAccount(ctx context.Context, req *management.DestroyServiceAccountRequest) (*emptypb.Empty, error) {
	// check that the caller can delete service accounts
	checkResult, err := s.checkAccessControl(ctx, authz.Destroy)
	if err != nil {
		return nil, err
	}

	sa := pkgaccess.ParseServiceAccountFromName(req.Name)
	if strings.EqualFold(checkResult.Identity, sa.FullID()) {
		return nil, status.Error(codes.InvalidArgument, "destroying your own service account is not allowed")
	}

	ctx = actor.MarkContextAsInternalActor(ctx)

	if err = s.checkServiceAccountCanChange(ctx, sa); err != nil {
		return nil, err
	}

	err = serviceaccount.Destroy(ctx, s.omniState, req.Name)
	if state.IsNotFoundError(err) {
		return nil, status.Errorf(codes.NotFound, "service account %q not found", req.Name)
	}

	return &emptypb.Empty{}, err
}

// RevokeServiceAccountKey destroys a single public key of the service account, leaving its other keys intact.
func (s *managementServer) RevokeServiceAccountKey(ctx context.Context, req *management.RevokeServiceAccountKeyRequest) (*emptypb.Empty, error) {
	// check that the caller can update service accounts
	checkResult, err := s.checkAccessControl(ctx, authz.Update)
	if err != nil {
		return nil, err
	}

	sa := pkgaccess.ParseServiceAccountFromName(req.Name)
	if strings.EqualFold(checkResult.Identity, sa.FullID()) {
		return nil, status.Error(codes.InvalidArgument, "revoking keys of your own service account is not allowed")
	}

	ctx = actor.MarkContextAsInternalActor(ctx)

	if err = s.checkServiceAccountCanChange(ctx, sa); err != nil {
		return nil, err
	}

	err = serviceaccount.RevokeKey(ctx, s.omniState, req.Name, req.PublicKeyId)
	if state.IsNotFoundError(err) {
		return nil, status.Errorf(codes.NotFound, "public key %q of service account %q not found", req.PublicKeyId, req.Name)
	}

	if errors.Is(err, serviceaccount.ErrLastKey) {
		return nil, status.Error(codes.FailedPrecondition, err.Error())
	}

	if err != nil {
		return nil, wrapError(err)
	}

	return &emptypb.Empty{}, nil
}

// checkServiceAccountCanChange returns an error if the service account exists and is managed by Omni.
func (s *managementServer) checkServiceAccountCanChange(ctx context.Context, sa pkgaccess.ServiceAccount) error {
	identity, err := safe.StateGetByID[*authres.Identity](ctx, s.omniState, sa.FullID())
	if err != nil {
		if state.IsNotFoundError(err) { // reported by the caller
			return nil
		}

		return err
	}

	return checkServiceAccountNotManaged(identity)
}

// checkServiceAccountNotManaged returns an error if the service account was created by Omni for a workload of a cluster:
// Omni manages its keys, and it exists as long as the ServiceAccount resource in the cluster does.
func checkServiceAccountNotManaged(identity *authres.Identity) error {
	id, ok := identity.Metadata().Labels().Get(omni.LabelClusterServiceAccount)
	if !ok || identity.Metadata().Owner() == "" {
		return nil
	}

	return status.Errorf(codes.FailedPrecondition,
		"the service account is managed by the omni.sidero.dev ServiceAccount resource %q (<cluster>/<namespace>/<name>), change or delete it in the cluster", id)
}

// serviceAccountKubeconfig issues a kubeconfig with a service account token in it, and sets the properties of the token in the issuance.
func (s *managementServer) serviceAccountKubeconfig(ctx context.Context, req *management.KubeconfigRequest, issuance *auditlog.KubeconfigIssuance) (*management.KubeconfigResponse, error) {
	cluster := router.ExtractContext(ctx).GetName()

	// Both checks use the same grants, so read them once.
	subject, err := grants.SubjectWithAllGrants(ctx, s.omniState)
	if err != nil {
		return nil, err
	}

	// This kubeconfig contains a token for the Kubernetes API of the cluster. Issuing it changes nothing in Omni,
	// but it requires update access to the cluster, so it is also refused on a suspended instance.
	if err = authz.CheckResourceGroup(subject, authz.Clusters, authz.Update, authz.Target{Cluster: cluster}); err != nil {
		return nil, err
	}

	// The token works on the Kubernetes API with the groups in the request, so the caller can ask only for groups it has itself.
	if err = authz.CheckKubernetesGroups(subject, cluster, req.GetServiceAccountGroups()); err != nil {
		return nil, err
	}

	if err = s.validateServiceAccountRequest(cluster, req); err != nil {
		return nil, err
	}

	// the token is for the Kubernetes API of the cluster, so there is nothing to issue it for without Kubernetes
	if err = s.ensureClusterRunsKubernetes(ctx, cluster); err != nil {
		return nil, err
	}

	clusterUUID, err := safe.StateGetByID[*omni.ClusterUUID](actor.MarkContextAsInternalActor(ctx), s.omniState, cluster)
	if err != nil {
		if state.IsNotFoundError(err) {
			return nil, status.Errorf(codes.NotFound, "UUID of cluster %q not found", cluster)
		}

		return nil, fmt.Errorf("failed to get cluster UUID: %w", err)
	}

	token, err := s.generateServiceAccountJWT(ctx, req, cluster, clusterUUID.TypedSpec().Value.GetUuid())
	if err != nil {
		return nil, err
	}

	kubeconfig, err := s.buildServiceAccountKubeconfig(cluster, req.GetServiceAccountUser(), token.token)
	if err != nil {
		return nil, err
	}

	// the key ID identifies the key to delete to revoke the token before it expires
	issuance.Expiration = token.expiration.UTC().Format(time.RFC3339)
	issuance.SigningKeyID = token.keyID

	return &management.KubeconfigResponse{
		Kubeconfig: kubeconfig,
	}, nil
}

func (s *managementServer) validateServiceAccountRequest(cluster string, req *management.KubeconfigRequest) error {
	if cluster == "" {
		return status.Error(codes.InvalidArgument, "cluster name is not in context")
	}

	if req.GetServiceAccountUser() == "" {
		return status.Error(codes.InvalidArgument, "service account user name is not set")
	}

	if req.GetServiceAccountTtl() == nil {
		return status.Error(codes.InvalidArgument, "service account ttl is not set")
	}

	ttl := req.GetServiceAccountTtl().AsDuration()

	if ttl <= 0 {
		return status.Error(codes.InvalidArgument, "service account ttl is must be positive")
	}

	if ttl > external.ServiceAccountTokenLifetime {
		return status.Errorf(codes.InvalidArgument, "service account ttl is too long (max allowed: %s)", external.ServiceAccountTokenLifetime)
	}

	return nil
}

// serviceAccountJWT is a wrapper around a signed service account token.
// Extra fields are stored for audit logging.
type serviceAccountJWT struct {
	expiration time.Time
	token      string
	keyID      string
}

func (s *managementServer) generateServiceAccountJWT(ctx context.Context, req *management.KubeconfigRequest, clusterName, clusterUUID string) (serviceAccountJWT, error) {
	signingKey, err := s.jwtSigningKeyProvider.SigningKey(ctx)
	if err != nil {
		return serviceAccountJWT{}, err
	}

	signingMethod := jwt.GetSigningMethod(string(signingKey.SignatureAlgorithm()))

	now := time.Now()
	// the token carries the expiration in seconds
	expiration := now.Add(req.GetServiceAccountTtl().AsDuration()).Truncate(time.Second)

	groups := req.GetServiceAccountGroups()
	if len(groups) == 0 {
		// The proxy requires at least one group. Kubernetes already adds system:authenticated to every non-anonymous impersonated user.
		groups = []string{authz.AuthenticatedKubernetesGroup}
	}

	token := jwt.NewWithClaims(signingMethod, jwt.MapClaims{
		"iat":          now.Unix(),
		"iss":          fmt.Sprintf("omni-%s-service-account-issuer", s.cfg.Account.GetName()),
		"exp":          expiration.Unix(),
		"sub":          req.GetServiceAccountUser(),
		"groups":       groups,
		"cluster":      clusterName,
		"cluster_uuid": clusterUUID,
	})

	token.Header["kid"] = signingKey.ID()

	signedToken, err := token.SignedString(signingKey.Key())
	if err != nil {
		return serviceAccountJWT{}, err
	}

	return serviceAccountJWT{
		token:      signedToken,
		expiration: expiration,
		keyID:      signingKey.ID(),
	}, nil
}

func (s *managementServer) buildServiceAccountKubeconfig(cluster, user, token string) ([]byte, error) {
	clusterName := s.cfg.Account.GetName() + "-" + cluster + "-" + user
	contextName := clusterName

	conf := clientcmdapi.Config{
		APIVersion:     "v1",
		Kind:           "Config",
		CurrentContext: contextName,
		Clusters: map[string]*clientcmdapi.Cluster{
			clusterName: {
				Server: s.cfg.Services.KubernetesProxy.URL(),
			},
		},
		Contexts: map[string]*clientcmdapi.Context{
			contextName: {
				Cluster:   clusterName,
				Namespace: "default",
				AuthInfo:  clusterName,
			},
		},
		AuthInfos: map[string]*clientcmdapi.AuthInfo{
			clusterName: {
				Token: token,
			},
		},
	}

	return clientcmd.Write(conf)
}
