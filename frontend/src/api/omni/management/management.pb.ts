/* eslint-disable */
// @ts-nocheck
/*
* This file is a generated Typescript file for GRPC Gateway, DO NOT MODIFY
*/

import * as CommonCommon from "../../common/common.pb"
import * as fm from "../../fetch.pb"
import * as GoogleProtobufDuration from "../../google/protobuf/duration.pb"
import * as GoogleProtobufEmpty from "../../google/protobuf/empty.pb"
import * as GoogleProtobufTimestamp from "../../google/protobuf/timestamp.pb"

export enum SchematicBootloader {
  BOOT_AUTO = 0,
  BOOT_DUAL = 1,
  BOOT_SD = 2,
  BOOT_GRUB = 3,
}

export enum AuditLogEventType {
  AUDIT_LOG_EVENT_TYPE_UNSPECIFIED = 0,
  AUDIT_LOG_EVENT_TYPE_CREATE = 1,
  AUDIT_LOG_EVENT_TYPE_UPDATE = 2,
  AUDIT_LOG_EVENT_TYPE_UPDATE_WITH_CONFLICTS = 3,
  AUDIT_LOG_EVENT_TYPE_DESTROY = 4,
  AUDIT_LOG_EVENT_TYPE_TEARDOWN = 5,
  AUDIT_LOG_EVENT_TYPE_TALOS_ACCESS = 6,
  AUDIT_LOG_EVENT_TYPE_K8S_ACCESS = 7,
  AUDIT_LOG_EVENT_TYPE_AUDIT_LOG_ACCESS = 8,
  AUDIT_LOG_EVENT_TYPE_KUBECONFIG_ISSUANCE = 9,
  AUDIT_LOG_EVENT_TYPE_TALOSCONFIG_ISSUANCE = 10,
  AUDIT_LOG_EVENT_TYPE_OIDC_AUTHENTICATION = 11,
}

export enum AuditLogOrderByField {
  AUDIT_LOG_ORDER_BY_FIELD_UNSPECIFIED = 0,
  AUDIT_LOG_ORDER_BY_FIELD_DATE = 1,
  AUDIT_LOG_ORDER_BY_FIELD_EVENT_TYPE = 2,
  AUDIT_LOG_ORDER_BY_FIELD_RESOURCE_TYPE = 3,
  AUDIT_LOG_ORDER_BY_FIELD_RESOURCE_ID = 4,
  AUDIT_LOG_ORDER_BY_FIELD_CLUSTER_ID = 5,
  AUDIT_LOG_ORDER_BY_FIELD_ACTOR = 6,
  AUDIT_LOG_ORDER_BY_FIELD_CLIENT_IP = 7,
}

export enum AuditLogOrderByDir {
  AUDIT_LOG_ORDER_BY_DIR_UNSPECIFIED = 0,
  AUDIT_LOG_ORDER_BY_DIR_ASC = 1,
  AUDIT_LOG_ORDER_BY_DIR_DESC = 2,
}

export enum KubernetesSSAOptionsInventoryPolicy {
  MUST_MATCH = 0,
  ADOPT_IF_NO_INVENTORY = 1,
  ADOPT_ALL = 2,
}

export enum KubernetesSyncManifestResponseResponseType {
  UNKNOWN = 0,
  MANIFEST = 1,
  ROLLOUT = 2,
}

export enum CreateSchematicRequestSiderolinkGRPCTunnelMode {
  AUTO = 0,
  DISABLED = 1,
  ENABLED = 2,
}

export enum InstallationMediaURLRequestInstallationMediaKind {
  INSTALLATION_MEDIA_KIND_UNSET = 0,
  INSTALLATION_MEDIA_KIND_PXE = 1,
  INSTALLATION_MEDIA_KIND_ISO = 2,
  INSTALLATION_MEDIA_KIND_DISK = 3,
}

export enum MaintenanceLifecycleRequestOperation {
  OPERATION_UNSPECIFIED = 0,
  OPERATION_INSTALL = 1,
  OPERATION_UPGRADE = 2,
}

export type KubeconfigResponse = {
  kubeconfig?: Uint8Array
}

export type TalosconfigResponse = {
  talosconfig?: Uint8Array
}

export type OmniconfigResponse = {
  omniconfig?: Uint8Array
}

export type MachineLogsRequest = {
  machine_id?: string
  follow?: boolean
  tail_lines?: number
}

export type ValidateConfigRequest = {
  config?: string
}

export type TalosconfigRequest = {
  raw?: boolean
  break_glass?: boolean
}

export type CreateServiceAccountRequest = {
  armored_pgp_public_key?: string
  use_user_role?: boolean
  role?: string
  name?: string
}

export type CreateServiceAccountResponse = {
  public_key_id?: string
}

export type RenewServiceAccountRequest = {
  name?: string
  armored_pgp_public_key?: string
}

export type RenewServiceAccountResponse = {
  public_key_id?: string
}

export type DestroyServiceAccountRequest = {
  name?: string
}

export type RevokeServiceAccountKeyRequest = {
  name?: string
  public_key_id?: string
}

export type ListServiceAccountsResponseServiceAccountPgpPublicKey = {
  id?: string
  armored?: string
  expiration?: GoogleProtobufTimestamp.Timestamp
  created?: GoogleProtobufTimestamp.Timestamp
  last_used?: GoogleProtobufTimestamp.Timestamp
}

export type ListServiceAccountsResponseServiceAccount = {
  name?: string
  pgp_public_keys?: ListServiceAccountsResponseServiceAccountPgpPublicKey[]
  role?: string
  last_active?: string
}

export type ListServiceAccountsResponse = {
  service_accounts?: ListServiceAccountsResponseServiceAccount[]
}

export type KubeconfigRequest = {
  service_account?: boolean
  service_account_ttl?: GoogleProtobufDuration.Duration
  service_account_user?: string
  service_account_groups?: string[]
  grant_type?: string
  break_glass?: boolean
  oidc_cache_base_dir?: string
  oidc_cache_isolation?: boolean
}

export type KubernetesUpgradePreChecksRequest = {
  new_version?: string
}

export type KubernetesUpgradePreChecksResponse = {
  ok?: boolean
  reason?: string
}

export type KubernetesSSAOptions = {
  inventory_policy?: KubernetesSSAOptionsInventoryPolicy
  reconcile_timeout?: GoogleProtobufDuration.Duration
  force_conflicts?: boolean
  no_prune?: boolean
}

export type KubernetesSyncManifestRequest = {
  dry_run?: boolean
  ssa?: KubernetesSSAOptions
}

export type KubernetesSyncManifestResponse = {
  response_type?: KubernetesSyncManifestResponseResponseType
  path?: string
  object?: Uint8Array
  diff?: string
  skipped?: boolean
}

export type CreateSchematicRequestOverlay = {
  image?: string
  name?: string
  options?: string
}

export type CreateSchematicRequest = {
  extensions?: string[]
  extra_kernel_args?: string[]
  meta_values?: {[key: number]: string}
  talos_version?: string
  media_id?: string
  siderolink_grpc_tunnel_mode?: CreateSchematicRequestSiderolinkGRPCTunnelMode
  join_token?: string
  overlay?: CreateSchematicRequestOverlay
  bootloader?: SchematicBootloader
  embedded_machine_config?: string
  image_factory_url?: string
}

export type CreateSchematicFromRawRequest = {
  raw_schematic?: Uint8Array
  talos_version?: string
}

export type CreateSchematicResponse = {
  schematic_id?: string
  pxe_url?: string
  grpc_tunnel_enabled?: boolean
  schematic_yml?: string
}

export type InstallationMediaURLRequest = {
  talos_version?: string
  schematic_id?: string
  standalone_url?: boolean
  installation_media_kind?: InstallationMediaURLRequestInstallationMediaKind
  platform?: string
  architecture?: string
  format?: string
  secure_boot?: boolean
  download_token_ttl?: GoogleProtobufDuration.Duration
}

export type InstallationMediaURLResponse = {
  url?: string
  headers?: {[key: string]: string}
  image_factory_host?: string
  storage_key?: string
  expires_at?: GoogleProtobufTimestamp.Timestamp
}

export type GetSupportBundleRequest = {
  cluster?: string
  encrypt?: boolean
  encryption_recipients?: string[]
  encryption_no_default_recipients?: boolean
}

export type GetSupportBundleResponseProgress = {
  source?: string
  error?: string
  state?: string
  total?: number
  value?: number
}

export type GetSupportBundleResponse = {
  progress?: GetSupportBundleResponseProgress
  bundle_data?: Uint8Array
  encryption_recipients?: string[]
}

export type ReadAuditLogRequest = {
  start_time?: string
  end_time?: string
  order_by_field?: AuditLogOrderByField
  order_by_dir?: AuditLogOrderByDir
  search?: string
  event_type?: AuditLogEventType
  resource_type?: string
  resource_id?: string
  cluster_id?: string
  actor?: string
  follow?: boolean
  start_ts_ms?: string
  from_id?: string
  client_ip?: string
}

export type ReadAuditLogResponse = {
  audit_log?: Uint8Array
  id?: string
}

export type ValidateJsonSchemaRequest = {
  data?: string
  schema?: string
}

export type ValidateJsonSchemaResponseError = {
  errors?: ValidateJsonSchemaResponseError[]
  schema_path?: string
  data_path?: string
  cause?: string
}

export type ValidateJsonSchemaResponse = {
  errors?: ValidateJsonSchemaResponseError[]
}

export type MaintenanceUpgradeRequest = {
  machine_id?: string
  version?: string
}

export type MaintenanceUpgradeResponse = {
}

export type MaintenanceLifecycleRequest = {
  machine_id?: string
  operation?: MaintenanceLifecycleRequestOperation
  version?: string
  disk?: string
}

export type MaintenanceLifecycleResponse = {
  message?: string
}

export type GetMachineJoinConfigRequest = {
  use_grpc_tunnel?: boolean
  join_token?: string
  machine_labels?: {[key: string]: string}
}

export type GetMachineJoinConfigResponse = {
  kernel_args?: string[]
  config?: string
}

export type GenJoinTokenResponse = {
  token?: string
}

export type CreateJoinTokenRequest = {
  name?: string
  expiration_time?: GoogleProtobufTimestamp.Timestamp
}

export type CreateJoinTokenResponse = {
  id?: string
}

export type ResetNodeUniqueTokenRequest = {
  id?: string
}

export type ResetNodeUniqueTokenResponse = {
}

export type CreateUserRequest = {
  email?: string
  role?: string
}

export type CreateUserResponse = {
  user_id?: string
}

export type UpdateUserRequest = {
  email?: string
  role?: string
}

export type DestroyUserRequest = {
  email?: string
}

export type MachinePowerOffRequest = {
  machine_id?: string
}

export type MachinePowerOffResponse = {
}

export type MachinePowerOnRequest = {
  machine_id?: string
}

export type MachinePowerOnResponse = {
}

export type ListUsersResponseUser = {
  id?: string
  email?: string
  role?: string
  saml_labels?: {[key: string]: string}
  last_active?: string
}

export type ListUsersResponse = {
  users?: ListUsersResponseUser[]
}

export class ManagementService {
  static Kubeconfig(req: KubeconfigRequest, ...options: fm.fetchOption[]): Promise<KubeconfigResponse> {
    return fm.fetchReq<KubeconfigRequest, KubeconfigResponse>("POST", `/management.ManagementService/Kubeconfig`, req, ...options)
  }
  static Talosconfig(req: TalosconfigRequest, ...options: fm.fetchOption[]): Promise<TalosconfigResponse> {
    return fm.fetchReq<TalosconfigRequest, TalosconfigResponse>("POST", `/management.ManagementService/Talosconfig`, req, ...options)
  }
  static Omniconfig(req: GoogleProtobufEmpty.Empty, ...options: fm.fetchOption[]): Promise<OmniconfigResponse> {
    return fm.fetchReq<GoogleProtobufEmpty.Empty, OmniconfigResponse>("POST", `/management.ManagementService/Omniconfig`, req, ...options)
  }
  static MachineLogs(req: MachineLogsRequest, entityNotifier: fm.NotifyStreamEntityArrival<CommonCommon.Data>, ...options: fm.fetchOption[]): Promise<void> {
    return fm.fetchStreamingRequest<MachineLogsRequest, CommonCommon.Data>("POST", `/management.ManagementService/MachineLogs`, req, entityNotifier, ...options)
  }
  static ValidateConfig(req: ValidateConfigRequest, ...options: fm.fetchOption[]): Promise<GoogleProtobufEmpty.Empty> {
    return fm.fetchReq<ValidateConfigRequest, GoogleProtobufEmpty.Empty>("POST", `/management.ManagementService/ValidateConfig`, req, ...options)
  }
  static ValidateJSONSchema(req: ValidateJsonSchemaRequest, ...options: fm.fetchOption[]): Promise<ValidateJsonSchemaResponse> {
    return fm.fetchReq<ValidateJsonSchemaRequest, ValidateJsonSchemaResponse>("POST", `/management.ManagementService/ValidateJSONSchema`, req, ...options)
  }
  static CreateServiceAccount(req: CreateServiceAccountRequest, ...options: fm.fetchOption[]): Promise<CreateServiceAccountResponse> {
    return fm.fetchReq<CreateServiceAccountRequest, CreateServiceAccountResponse>("POST", `/management.ManagementService/CreateServiceAccount`, req, ...options)
  }
  static RenewServiceAccount(req: RenewServiceAccountRequest, ...options: fm.fetchOption[]): Promise<RenewServiceAccountResponse> {
    return fm.fetchReq<RenewServiceAccountRequest, RenewServiceAccountResponse>("POST", `/management.ManagementService/RenewServiceAccount`, req, ...options)
  }
  static ListServiceAccounts(req: GoogleProtobufEmpty.Empty, ...options: fm.fetchOption[]): Promise<ListServiceAccountsResponse> {
    return fm.fetchReq<GoogleProtobufEmpty.Empty, ListServiceAccountsResponse>("POST", `/management.ManagementService/ListServiceAccounts`, req, ...options)
  }
  static DestroyServiceAccount(req: DestroyServiceAccountRequest, ...options: fm.fetchOption[]): Promise<GoogleProtobufEmpty.Empty> {
    return fm.fetchReq<DestroyServiceAccountRequest, GoogleProtobufEmpty.Empty>("POST", `/management.ManagementService/DestroyServiceAccount`, req, ...options)
  }
  static RevokeServiceAccountKey(req: RevokeServiceAccountKeyRequest, ...options: fm.fetchOption[]): Promise<GoogleProtobufEmpty.Empty> {
    return fm.fetchReq<RevokeServiceAccountKeyRequest, GoogleProtobufEmpty.Empty>("POST", `/management.ManagementService/RevokeServiceAccountKey`, req, ...options)
  }
  static KubernetesUpgradePreChecks(req: KubernetesUpgradePreChecksRequest, ...options: fm.fetchOption[]): Promise<KubernetesUpgradePreChecksResponse> {
    return fm.fetchReq<KubernetesUpgradePreChecksRequest, KubernetesUpgradePreChecksResponse>("POST", `/management.ManagementService/KubernetesUpgradePreChecks`, req, ...options)
  }
  static KubernetesSyncManifests(req: KubernetesSyncManifestRequest, entityNotifier: fm.NotifyStreamEntityArrival<KubernetesSyncManifestResponse>, ...options: fm.fetchOption[]): Promise<void> {
    return fm.fetchStreamingRequest<KubernetesSyncManifestRequest, KubernetesSyncManifestResponse>("POST", `/management.ManagementService/KubernetesSyncManifests`, req, entityNotifier, ...options)
  }
  static CreateSchematic(req: CreateSchematicRequest, ...options: fm.fetchOption[]): Promise<CreateSchematicResponse> {
    return fm.fetchReq<CreateSchematicRequest, CreateSchematicResponse>("POST", `/management.ManagementService/CreateSchematic`, req, ...options)
  }
  static CreateSchematicFromRaw(req: CreateSchematicFromRawRequest, ...options: fm.fetchOption[]): Promise<CreateSchematicResponse> {
    return fm.fetchReq<CreateSchematicFromRawRequest, CreateSchematicResponse>("POST", `/management.ManagementService/CreateSchematicFromRaw`, req, ...options)
  }
  static GetInstallationMediaURL(req: InstallationMediaURLRequest, ...options: fm.fetchOption[]): Promise<InstallationMediaURLResponse> {
    return fm.fetchReq<InstallationMediaURLRequest, InstallationMediaURLResponse>("POST", `/management.ManagementService/GetInstallationMediaURL`, req, ...options)
  }
  static GetSupportBundle(req: GetSupportBundleRequest, entityNotifier: fm.NotifyStreamEntityArrival<GetSupportBundleResponse>, ...options: fm.fetchOption[]): Promise<void> {
    return fm.fetchStreamingRequest<GetSupportBundleRequest, GetSupportBundleResponse>("POST", `/management.ManagementService/GetSupportBundle`, req, entityNotifier, ...options)
  }
  static ReadAuditLog(req: ReadAuditLogRequest, entityNotifier: fm.NotifyStreamEntityArrival<ReadAuditLogResponse>, ...options: fm.fetchOption[]): Promise<void> {
    return fm.fetchStreamingRequest<ReadAuditLogRequest, ReadAuditLogResponse>("POST", `/management.ManagementService/ReadAuditLog`, req, entityNotifier, ...options)
  }
  static MaintenanceUpgrade(req: MaintenanceUpgradeRequest, ...options: fm.fetchOption[]): Promise<MaintenanceUpgradeResponse> {
    return fm.fetchReq<MaintenanceUpgradeRequest, MaintenanceUpgradeResponse>("POST", `/management.ManagementService/MaintenanceUpgrade`, req, ...options)
  }
  static MaintenanceLifecycle(req: MaintenanceLifecycleRequest, entityNotifier: fm.NotifyStreamEntityArrival<MaintenanceLifecycleResponse>, ...options: fm.fetchOption[]): Promise<void> {
    return fm.fetchStreamingRequest<MaintenanceLifecycleRequest, MaintenanceLifecycleResponse>("POST", `/management.ManagementService/MaintenanceLifecycle`, req, entityNotifier, ...options)
  }
  static GetMachineJoinConfig(req: GetMachineJoinConfigRequest, ...options: fm.fetchOption[]): Promise<GetMachineJoinConfigResponse> {
    return fm.fetchReq<GetMachineJoinConfigRequest, GetMachineJoinConfigResponse>("POST", `/management.ManagementService/GetMachineJoinConfig`, req, ...options)
  }
  static CreateJoinToken(req: CreateJoinTokenRequest, ...options: fm.fetchOption[]): Promise<CreateJoinTokenResponse> {
    return fm.fetchReq<CreateJoinTokenRequest, CreateJoinTokenResponse>("POST", `/management.ManagementService/CreateJoinToken`, req, ...options)
  }
  static ResetNodeUniqueToken(req: ResetNodeUniqueTokenRequest, ...options: fm.fetchOption[]): Promise<ResetNodeUniqueTokenResponse> {
    return fm.fetchReq<ResetNodeUniqueTokenRequest, ResetNodeUniqueTokenResponse>("POST", `/management.ManagementService/ResetNodeUniqueToken`, req, ...options)
  }
  static CreateUser(req: CreateUserRequest, ...options: fm.fetchOption[]): Promise<CreateUserResponse> {
    return fm.fetchReq<CreateUserRequest, CreateUserResponse>("POST", `/management.ManagementService/CreateUser`, req, ...options)
  }
  static ListUsers(req: GoogleProtobufEmpty.Empty, ...options: fm.fetchOption[]): Promise<ListUsersResponse> {
    return fm.fetchReq<GoogleProtobufEmpty.Empty, ListUsersResponse>("POST", `/management.ManagementService/ListUsers`, req, ...options)
  }
  static UpdateUser(req: UpdateUserRequest, ...options: fm.fetchOption[]): Promise<GoogleProtobufEmpty.Empty> {
    return fm.fetchReq<UpdateUserRequest, GoogleProtobufEmpty.Empty>("POST", `/management.ManagementService/UpdateUser`, req, ...options)
  }
  static DestroyUser(req: DestroyUserRequest, ...options: fm.fetchOption[]): Promise<GoogleProtobufEmpty.Empty> {
    return fm.fetchReq<DestroyUserRequest, GoogleProtobufEmpty.Empty>("POST", `/management.ManagementService/DestroyUser`, req, ...options)
  }
  static MachinePowerOff(req: MachinePowerOffRequest, ...options: fm.fetchOption[]): Promise<MachinePowerOffResponse> {
    return fm.fetchReq<MachinePowerOffRequest, MachinePowerOffResponse>("POST", `/management.ManagementService/MachinePowerOff`, req, ...options)
  }
  static MachinePowerOn(req: MachinePowerOnRequest, ...options: fm.fetchOption[]): Promise<MachinePowerOnResponse> {
    return fm.fetchReq<MachinePowerOnRequest, MachinePowerOnResponse>("POST", `/management.ManagementService/MachinePowerOn`, req, ...options)
  }
}