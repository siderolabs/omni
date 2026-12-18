// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.

package auditlog

import (
	"github.com/cosi-project/runtime/pkg/resource"

	"github.com/siderolabs/omni/client/api/omni/specs"
	"github.com/siderolabs/omni/client/pkg/access/role"
)

const (
	// Auth0 is auth0 confirmation type.
	Auth0 = "auth0"
	// SAML is SAML confirmation type.
	SAML = "saml"
)

// Data contains the audit data.
type Data struct {
	NewUser             *NewUser             `json:"new_user,omitempty"`
	Machine             *Machine             `json:"machine,omitempty"`
	MachineLabels       *MachineLabels       `json:"machine_labels,omitempty"`
	AccessPolicy        *AccessPolicy        `json:"access_policy,omitempty"`
	Cluster             *Cluster             `json:"cluster,omitempty"`
	MachineSet          *MachineSet          `json:"machine_set,omitempty"`
	MachineSetNode      *MachineSetNode      `json:"machine_set_node,omitempty"`
	ConfigPatch         *ConfigPatch         `json:"config_patch,omitempty"`
	MachineConfigDiff   *MachineConfigDiff   `json:"machine_config_diff,omitempty"`
	TalosAccess         *TalosAccess         `json:"talos_access,omitempty"`
	K8SAccess           *K8SAccess           `json:"k8s_access,omitempty"`
	AuditLogAccess      *AuditLogAccess      `json:"audit_log_access,omitempty"`
	KubeconfigIssuance  *KubeconfigIssuance  `json:"kubeconfig_issuance,omitempty"`
	TalosconfigIssuance *TalosconfigIssuance `json:"talosconfig_issuance,omitempty"`
	OIDCAuthentication  *OIDCAuthentication  `json:"oidc_authentication,omitempty"`
	MigrationError      *MigrationError      `json:"migration_error,omitempty"`
	EulaAcceptance      *EulaAcceptance      `json:"eula_acceptance,omitempty"`
	Session             Session              `json:"session"`
}

// MigrationError contains information about migration errors.
type MigrationError struct {
	RawData string `json:"raw_data,omitempty"`
	Error   string `json:"error,omitempty"`
}

// Session contains information about the current session.
type Session struct {
	UserAgent           string    `json:"user_agent,omitempty"`
	ClientAddress       string    `json:"client_address,omitempty"`
	UserID              string    `json:"user_id,omitempty"`
	Role                role.Role `json:"role,omitempty"`
	Email               string    `json:"email,omitempty"`
	Fingerprint         string    `json:"fingerprint,omitempty"`
	ConfirmationType    string    `json:"confirmation_type,omitempty"`
	PublicKeyExpiration int64     `json:"public_key_expiration,omitempty"`
}

// NewUser contains information about the new user.
type NewUser struct {
	Role             role.Role `json:"role,omitempty"`
	UserID           string    `json:"id,omitempty"`
	Email            string    `json:"email,omitempty"`
	IsServiceAccount bool      `json:"is_service_account,omitempty"`
}

// Machine contains information about the machine.
type Machine struct {
	Labels            map[string]string `json:"labels,omitempty"`
	Annotations       map[string]string `json:"annotations,omitempty"`
	ID                string            `json:"id,omitempty"`
	ManagementAddress string            `json:"management_address,omitempty"`
	IsConnected       bool              `json:"is_connected,omitempty"`
}

// MachineLabels contains information about the machine labels.
type MachineLabels struct {
	Labels      map[string]string `json:"labels,omitempty"`
	Annotations map[string]string `json:"annotations,omitempty"`
	ID          string            `json:"id,omitempty"`
}

// AccessPolicy contains information about the access policy.
type AccessPolicy struct {
	ID            resource.ID                                `json:"id,omitempty"`
	ClusterGroups map[string]*specs.AccessPolicyClusterGroup `json:"cluster_groups,omitempty"`
	UserGroups    map[string]*specs.AccessPolicyUserGroup    `json:"user_groups,omitempty"`
	Rules         []*specs.AccessPolicyRule                  `json:"rules,omitempty"`
	Tests         []*specs.AccessPolicyTest                  `json:"tests,omitempty"`
}

// Cluster struct contains information about the cluster.
type Cluster struct {
	ID                  string                      `json:"id,omitempty"`
	Labels              map[string]string           `json:"labels,omitempty"`
	Annotations         map[string]string           `json:"annotations,omitempty"`
	BackupConfiguration *specs.EtcdBackupConf       `json:"backup_configuration,omitempty"`
	Features            *specs.ClusterSpec_Features `json:"features,omitempty"`
	SecretsOptions      *specs.SecretsOptions       `json:"secrets_options,omitempty"`
	KubernetesVersion   string                      `json:"kubernetes_version,omitempty"`
	TalosVersion        string                      `json:"talos_version,omitempty"`
}

// MachineSet struct contains information about the machine set.
type MachineSet struct {
	Labels               map[string]string                          `json:"labels,omitempty"`
	Annotations          map[string]string                          `json:"annotations,omitempty"`
	MachineAllocation    *specs.MachineSetSpec_MachineAllocation    `json:"machine_allocation,omitempty"`
	BootstrapSpec        *specs.MachineSetSpec_BootstrapSpec        `json:"bootstrap_spec,omitempty"`
	UpdateStrategyConfig *specs.MachineSetSpec_UpdateStrategyConfig `json:"update_strategy_config,omitempty"`
	DeleteStrategyConfig *specs.MachineSetSpec_UpdateStrategyConfig `json:"delete_strategy_config,omitempty"`
	ID                   string                                     `json:"id,omitempty"`
	UpdateStrategy       string                                     `json:"update_strategy,omitempty"`
	DeleteStrategy       string                                     `json:"delete_strategy,omitempty"`
	ClusterID            string                                     `json:"cluster_id,omitempty"`
}

// MachineSetNode struct contains information about the machine set node.
type MachineSetNode struct {
	Labels      map[string]string `json:"labels,omitempty"`
	Annotations map[string]string `json:"annotations,omitempty"`
	ID          string            `json:"id,omitempty"`
	ClusterID   string            `json:"cluster_id,omitempty"`
}

// ConfigPatch struct contains information about the config patch.
type ConfigPatch struct {
	Labels      map[string]string `json:"labels,omitempty"`
	Annotations map[string]string `json:"annotations,omitempty"`
	ID          string            `json:"id,omitempty"`
	Data        string            `json:"data,omitempty"`
	ClusterID   string            `json:"cluster_id,omitempty"`
}

// MachineConfigDiff struct contains information about the machine configuration diff.
type MachineConfigDiff struct {
	FromInstallImage *InstallImage `json:"from_install_image,omitempty"`
	ToInstallImage   *InstallImage `json:"to_install_image,omitempty"`
	ID               resource.ID   `json:"id,omitempty"`
	Diff             string        `json:"diff,omitempty"`
	ClusterID        string        `json:"cluster_id,omitempty"`
}

// InstallImage contains the install image information of a machine.
type InstallImage struct {
	TalosVersion     string `json:"talos_version,omitempty"`
	SchematicID      string `json:"schematic_id,omitempty"`
	ImageFactoryHost string `json:"image_factory_host,omitempty"`
}

// EulaAcceptance contains information about the EULA acceptance.
type EulaAcceptance struct {
	Name  string `json:"name,omitempty"`
	Email string `json:"email,omitempty"`
}

// TalosAccess struct contains information about the access to the Talos node.
type TalosAccess struct {
	FullMethodName string `json:"full_method_name,omitempty"`
	ClusterName    string `json:"cluster_name,omitempty"`
	MachineIP      string `json:"machine_ip,omitempty"`
	Denied         bool   `json:"denied,omitempty"`
}

// AuditLogAccess struct contains information about the access to the audit log itself.
type AuditLogAccess struct {
	Start        string `json:"start,omitempty"`
	End          string `json:"end,omitempty"`
	Search       string `json:"search,omitempty"`
	EventType    string `json:"event_type,omitempty"`
	ResourceType string `json:"resource_type,omitempty"`
	ResourceID   string `json:"resource_id,omitempty"`
	ClusterID    string `json:"cluster_id,omitempty"`
	Actor        string `json:"actor,omitempty"`
	ClientIP     string `json:"client_ip,omitempty"`
	FromID       int64  `json:"from_id,omitempty"`
	Follow       bool   `json:"follow,omitempty"`
}

// Kinds of kubeconfig recorded in [KubeconfigIssuance].
const (
	KubeconfigTypeOIDC           = "oidc"
	KubeconfigTypeServiceAccount = "service_account"
	KubeconfigTypeBreakGlass     = "break_glass"
)

// KubeconfigIssuance struct contains information about a kubeconfig issued for a cluster.
type KubeconfigIssuance struct {
	ClusterName string `json:"cluster_name,omitempty"`
	Type        string `json:"type,omitempty"`
	Expiration  string `json:"expiration,omitempty"`
	// SigningKeyID is the ID (kid) of the key which signed the service account token.
	SigningKeyID         string   `json:"signing_key_id,omitempty"`
	ServiceAccountUser   string   `json:"service_account_user,omitempty"`
	ServiceAccountGroups []string `json:"service_account_groups,omitempty"`
	// Denied is set when the request was refused, so no kubeconfig was issued.
	Denied bool `json:"denied,omitempty"`
}

// Kinds of talosconfig recorded in [TalosconfigIssuance].
const (
	// TalosconfigTypeOmni is the regular talosconfig, which goes through the Omni Talos API proxy and carries no credentials.
	TalosconfigTypeOmni       = "omni"
	TalosconfigTypeBreakGlass = "break_glass"
)

// TalosconfigIssuance struct contains information about a talosconfig issued for a cluster, or for the whole instance
// when the cluster name is empty.
type TalosconfigIssuance struct {
	ClusterName string `json:"cluster_name,omitempty"`
	Type        string `json:"type,omitempty"`
	// Denied is set when the request was refused, so no talosconfig was issued.
	Denied bool `json:"denied,omitempty"`
}

// Flows of an OIDC login recorded in [OIDCAuthentication].
const (
	// OIDCFlowRedirect is the login which ends with a redirect to the client.
	OIDCFlowRedirect = "redirect"
	// OIDCFlowKeyCode is the login which ends with a code the user types into the client.
	OIDCFlowKeyCode = "key_code"
)

// OIDCAuthentication struct contains information about an OIDC login to a cluster which a user approved.
type OIDCAuthentication struct {
	ClusterName string `json:"cluster_name,omitempty"`
	Flow        string `json:"flow,omitempty"`
	// Denied is set when the request was refused, so the login was not approved.
	Denied bool `json:"denied,omitempty"`
}

// K8SAccess struct contains information about the access to the Kubernetes cluster.
type K8SAccess struct {
	FullMethodName string `json:"full_method_name,omitempty"`
	Command        string `json:"command,omitempty"`
	Session        string `json:"kube_session,omitempty"`
	ClusterName    string `json:"cluster_name,omitempty"`
	ClusterUUID    string `json:"cluster_uuid,omitempty"`
}
