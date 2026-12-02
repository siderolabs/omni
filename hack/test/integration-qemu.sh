#!/usr/bin/env bash

# Copyright (c) 2026 Sidero Labs, Inc.
#
# Use of this software is governed by the Business Source License
# included in the LICENSE file.

set -eoux pipefail

# Load common functions and variables.
source ./hack/test/common.sh


QEMU_TALOS_VERSION="${TALOS_VERSION}"
WITH_QEMU_TALOS_VERSION_OVERRIDE="${WITH_QEMU_TALOS_VERSION_OVERRIDE:-false}"
WITH_FACTORY_MIGRATION="${WITH_FACTORY_MIGRATION:-false}"
WITH_TALOS_VERSION_FLOOR="${WITH_TALOS_VERSION_FLOOR:-false}"
BELOW_FLOOR_TALOS_VERSION="${BELOW_FLOOR_TALOS_VERSION:-1.5.6}"
WITH_QEMU_MIN_TALOS_VERSION="${WITH_QEMU_MIN_TALOS_VERSION:-false}"
if [[ "${WITH_QEMU_TALOS_VERSION_OVERRIDE}" == "true" ]]; then
  QEMU_TALOS_VERSION="${STABLE_TALOS_VERSION}"
fi
if [[ "${WITH_QEMU_MIN_TALOS_VERSION}" == "true" ]]; then
  QEMU_TALOS_VERSION="${MIN_TALOS_VERSION}"
fi

ENABLE_SECUREBOOT="${ENABLE_SECUREBOOT:-false}"

# Machine Counts: 10 machines in total
TOTAL_MACHINES=10

PARTIAL_CONFIG_MACHINES=2  # 2 machines: siderolink via partial config, UKI, no secure boot
EMBEDDED_CONFIG_MACHINES=2 # 2 machines: config (siderolink docs + user docs) embedded in the image, UKI, no secure boot
NON_UKI_MACHINES=2         # 2 machines: siderolink via kernel args, non-UKI, no secure boot

KERNEL_ARGS_MACHINES=4 # 4 machines: siderolink via kernel args, UKI, no secure boot
SECURE_BOOT_MACHINES=0 # 0 machines: secure boot, UKI, siderolink via kernel args

BELOW_FLOOR_MACHINES=0 # machines running a Talos version below the Talos version floor, non-UKI, siderolink via kernel args

if [[ "${ENABLE_SECUREBOOT}" == "true" ]]; then
  KERNEL_ARGS_MACHINES=2 # 2 machine: siderolink via kernel args, UKI, no secure boot
  SECURE_BOOT_MACHINES=2 # 2 machines: siderolink via kernel args, UKI, secure boot
fi

if [[ "${WITH_TALOS_VERSION_FLOOR}" == "true" ]]; then
  TOTAL_MACHINES=4
  PARTIAL_CONFIG_MACHINES=2
  EMBEDDED_CONFIG_MACHINES=0
  NON_UKI_MACHINES=0
  KERNEL_ARGS_MACHINES=0
  SECURE_BOOT_MACHINES=0
  BELOW_FLOOR_MACHINES=2

  # Talos below 1.6 does not support the secure join tokens
  export OMNI_JOIN_TOKENS_MODE=legacyAllowed
fi

# the version contract bump test needs 2 machines, the embedded config needs Talos 1.12,
# and in CI the SideroLink address 172.20.0.1 exists only on the partial config network
if [[ "${WITH_QEMU_MIN_TALOS_VERSION}" == "true" ]]; then
  TOTAL_MACHINES=2
  PARTIAL_CONFIG_MACHINES=2
  EMBEDDED_CONFIG_MACHINES=0
  NON_UKI_MACHINES=0
  KERNEL_ARGS_MACHINES=0
  SECURE_BOOT_MACHINES=0
fi

if [[ $((PARTIAL_CONFIG_MACHINES + EMBEDDED_CONFIG_MACHINES + NON_UKI_MACHINES + KERNEL_ARGS_MACHINES + SECURE_BOOT_MACHINES + BELOW_FLOOR_MACHINES)) -ne $TOTAL_MACHINES ]]; then
  echo "Error: unexpected total machine count, exiting" >&2
  exit 1
fi

function cleanup() {
  # Copy the machine and related logs from ~/.talos/clusters to the test outputs dir.
  mkdir -p "${TEST_OUTPUTS_DIR}/clusters/"
  (cd ~/.talos/clusters && find . -name "*.log" -print0 | xargs -0 cp -p --parents -t "${TEST_OUTPUTS_DIR}/clusters") || true

  common_cleanup
  vault_cleanup
  s3_cleanup
  dex_cleanup
}

trap cleanup EXIT SIGINT

# Download required artifacts.
prepare_artifacts

# Select the public or enterprise image factory based on WITH_IMAGE_FACTORY_ENTERPRISE.
configure_image_factory

# Build registry mirror args.
configure_registry_mirrors

# Start Vault.
prepare_vault

# Start the S3 server.
prepare_s3 access_key="access" secret_key="secret123"

# Start Dex (local OIDC provider) before Omni, which discovers it at startup.
prepare_dex

# Set the registration limit to the total number of machines so that the registration limit is actively enforced during the test.
export MAX_REGISTERED_MACHINES="${TOTAL_MACHINES}"

# Advertise the machine API on the stable WireGuard IP to keep schematic IDs constant across runs.
# That IP is only routable when the QEMU machines bring up its bridge, so without them (e.g. the import job) fall back to the reachable local IP.
if [[ "${CREATE_QEMU_MACHINES:-true}" == "true" ]]; then
  export MACHINE_API_IP="${WIREGUARD_IP}"
fi

# Prepare omni config.
prepare_omni_config

PARTIAL_CONFIG_SCHEMATIC_ID=$(prepare_partial_config)
EMBEDDED_CONFIG_SCHEMATIC_ID=$(prepare_embedded_config)
KERNEL_ARGS_SCHEMATIC_ID=$(prepare_kernel_args_schematic)

# Create machines.
if [[ "${CREATE_QEMU_MACHINES:-true}" == "true" ]]; then
  create_machines name=test-partial-config count="${PARTIAL_CONFIG_MACHINES}" cidr=172.20.0.0/24 secure_boot=false uki=true use_partial_config=true talos_version="${QEMU_TALOS_VERSION}" \
    kernel_args_schematic_id="${KERNEL_ARGS_SCHEMATIC_ID}" partial_config_schematic_id="${PARTIAL_CONFIG_SCHEMATIC_ID}"
  # embedded-config machines boot from a schematic with the config baked in, so they reuse the partial-config path with the embedded schematic.
  create_machines name=test-embedded-config count="${EMBEDDED_CONFIG_MACHINES}" cidr=172.24.0.0/24 secure_boot=false uki=true use_partial_config=true talos_version="${QEMU_TALOS_VERSION}" \
    kernel_args_schematic_id="${KERNEL_ARGS_SCHEMATIC_ID}" partial_config_schematic_id="${EMBEDDED_CONFIG_SCHEMATIC_ID}"
  create_machines name=test-kernel-args count="${KERNEL_ARGS_MACHINES}" cidr=172.21.0.0/24 secure_boot=false uki=true use_partial_config=false talos_version="${QEMU_TALOS_VERSION}" \
    kernel_args_schematic_id="${KERNEL_ARGS_SCHEMATIC_ID}" partial_config_schematic_id="${PARTIAL_CONFIG_SCHEMATIC_ID}"
  create_machines name=test-secure-boot count="${SECURE_BOOT_MACHINES}" cidr=172.22.0.0/24 secure_boot=true uki=true use_partial_config=false talos_version="${QEMU_TALOS_VERSION}" \
    kernel_args_schematic_id="${KERNEL_ARGS_SCHEMATIC_ID}" partial_config_schematic_id="${PARTIAL_CONFIG_SCHEMATIC_ID}"
  create_machines name=test-non-uki count="${NON_UKI_MACHINES}" cidr=172.23.0.0/24 secure_boot=false uki=false use_partial_config=false talos_version="${QEMU_TALOS_VERSION}" \
    kernel_args_schematic_id="${KERNEL_ARGS_SCHEMATIC_ID}" partial_config_schematic_id="${PARTIAL_CONFIG_SCHEMATIC_ID}"

  create_machines name=test-below-floor count="${BELOW_FLOOR_MACHINES}" cidr=172.25.0.0/24 secure_boot=false uki=false use_partial_config=false talos_version="${BELOW_FLOOR_TALOS_VERSION}" \
    kernel_args_schematic_id="${KERNEL_ARGS_SCHEMATIC_ID}" partial_config_schematic_id="${PARTIAL_CONFIG_SCHEMATIC_ID}"
fi

# Create a Talos cluster to be imported.
if [[ "${CREATE_TALOS_CLUSTER:-false}" == "true" ]]; then
  # the stable Talos version might not support the latest Kubernetes version
  create_talos_cluster name=test-cluster-import cp_count=3 wk_count=1 cidr=172.28.0.0/24 talos_version="${STABLE_TALOS_VERSION}" \
    kubernetes_version="${ANOTHER_KUBERNETES_VERSION}" skip_kubeconfig=true allow_scheduling_on_control_planes=false
  upgrade_talos_cluster name=test-cluster-import talos_version="${TALOS_VERSION}"
fi

if [[ -n "$ANOTHER_OMNI_VERSION" && -n "$INTEGRATION_PREPARE_TEST_ARGS" ]]; then
  docker run \
    --cap-add=NET_ADMIN \
    --device=/dev/net/tun \
    -v "$(pwd)/hack/certs:/hack/certs" \
    -v "$(pwd)/${ARTIFACTS}:/_out/" \
    -v "${TEST_OUTPUTS_DIR}:/outputs/" \
    -v "${OMNI_CONFIG}:/config.yaml" \
    -v "$(pwd)/omnictl/:/omnictl/" \
    -v "$(pwd)/internal/backend/runtime/omni/testdata/pgp/:/internal/backend/runtime/omni/testdata/pgp/" \
    -e SIDEROLINK_DEV_JOIN_TOKEN="${JOIN_TOKEN}" \
    -e SSL_CERT_DIR=hack/certs:/etc/ssl/certs \
    --network host \
    --add-host="${OMNI_HOST}:127.0.0.1" \
    --add-host="${OMNI_DOMAIN}:127.0.0.1" \
    "ghcr.io/siderolabs/omni-integration-test:${ANOTHER_OMNI_VERSION}" \
    --omni.talos-version="${TALOS_VERSION}" \
    --omni.stable-talos-version="${STABLE_TALOS_VERSION}" \
    --omni.kubernetes-version="${KUBERNETES_VERSION}" \
    --omni.another-kubernetes-version="${ANOTHER_KUBERNETES_VERSION}" \
    --omni.omnictl-path=/_out/omnictl-linux-amd64 \
    --omni.expected-machines="${TOTAL_MACHINES}" \
    --omni.embedded \
    --omni.config-path=/config.yaml \
    --omni.output-dir=/outputs \
    --omni.log-output=/outputs/omni-upgrade-prepare.log \
    --omni.sleep-after-failure="${SLEEP_AFTER_FAILURE}" \
    --omni.ignore-unknown-fields \
    --test.failfast \
    --test.v \
    ${INTEGRATION_PREPARE_TEST_ARGS:-}
fi

# run_integration_test runs the integration test binary against an embedded Omni started from the given config.
function run_integration_test() { # args: omni_config, name, test args...
  local omni_config="$1"
  local name="$2"

  shift 2

  SIDEROLINK_DEV_JOIN_TOKEN="${JOIN_TOKEN}" \
    OMNI_DEV_ECDSA_SERVICE_ACCOUNT_KEY=true \
    SSL_CERT_DIR=hack/certs:/etc/ssl/certs \
    "${ARTIFACTS}/integration-test-linux-amd64" \
    --omni.talos-version="${TALOS_VERSION}" \
    --omni.stable-talos-version="${STABLE_TALOS_VERSION}" \
    --omni.min-talos-version="${MIN_TALOS_VERSION}" \
    --omni.kubernetes-version="${KUBERNETES_VERSION}" \
    --omni.another-kubernetes-version="${ANOTHER_KUBERNETES_VERSION}" \
    --omni.omnictl-path="${ARTIFACTS}/omnictl-linux-amd64" \
    --omni.expected-machines="${TOTAL_MACHINES}" \
    --omni.embedded \
    --omni.config-path="${omni_config}" \
    --omni.output-dir="${TEST_OUTPUTS_DIR}" \
    --omni.log-output="${TEST_OUTPUTS_DIR}/omni-${name}.log" \
    --omni.sleep-after-failure="${SLEEP_AFTER_FAILURE}" \
    --test.failfast \
    --test.coverprofile="${ARTIFACTS}/coverage-integration.txt" \
    --test.v \
    "${IMPORTED_CLUSTER_ARGS[@]}" \
    "$@"
}

if [[ "${WITH_TALOS_VERSION_FLOOR}" == "true" ]]; then
  # The machines below the floor join first, then Omni restarts with --siderolink-disconnect-talos-below and drops them.
  run_integration_test "${OMNI_CONFIG}" talos-version-floor-prepare --test.run "TestIntegration/Suites/TalosVersionFloorPrepare$"

  export OMNI_DISCONNECT_TALOS_BELOW=1.6.0

  prepare_omni_config "${OMNI_CONFIG}.floor"
  run_integration_test "${OMNI_CONFIG}.floor" talos-version-floor-verify --test.run "TestIntegration/Suites/TalosVersionFloorVerify$"
elif [[ "${WITH_FACTORY_MIGRATION}" == "true" ]]; then
  # The machines boot from the public factory and Omni starts with it. The enterprise factory comes in with a restart,
  # as it does for a running instance, and the last restart goes back to the public one. The runs share the coverage
  # profile, so it holds the last run only.
  resolve_enterprise_image_factory

  run_integration_test "${OMNI_CONFIG}" factory-migration-prepare --test.run "TestIntegration/Suites/(CleanState|FactoryMigrationPrepare)$"

  export OMNI_IMAGE_FACTORY_SECONDARY_URL="${OMNI_IMAGE_FACTORY_BASE_URL}"
  export OMNI_IMAGE_FACTORY_BASE_URL="${IMAGE_FACTORY_ENTERPRISE_URL}"
  export OMNI_IMAGE_FACTORY_TOKEN_FILE="${IMAGE_FACTORY_ENTERPRISE_TOKEN_FILE}"

  prepare_omni_config "${OMNI_CONFIG}.enterprise"
  run_integration_test "${OMNI_CONFIG}.enterprise" factory-migration-verify --test.run "TestIntegration/Suites/FactoryMigrationVerify$"

  export OMNI_IMAGE_FACTORY_BASE_URL="${OMNI_IMAGE_FACTORY_SECONDARY_URL}"
  export OMNI_IMAGE_FACTORY_SECONDARY_URL="${IMAGE_FACTORY_ENTERPRISE_URL}"
  export OMNI_IMAGE_FACTORY_SECONDARY_TOKEN_FILE="${IMAGE_FACTORY_ENTERPRISE_TOKEN_FILE}"
  unset OMNI_IMAGE_FACTORY_TOKEN_FILE

  prepare_omni_config "${OMNI_CONFIG}.rollback"
  run_integration_test "${OMNI_CONFIG}.rollback" factory-migration-rollback --test.run "TestIntegration/Suites/FactoryMigrationRollback$"
else
  # shellcheck disable=SC2086 # the test args are meant to be split
  run_integration_test "${OMNI_CONFIG}" integration ${INTEGRATION_TEST_ARGS:-}
fi

# No cleanup here, as it runs in the CI as a container in a pod.
