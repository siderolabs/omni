#!/usr/bin/env bash

# Copyright (c) 2026 Sidero Labs, Inc.
#
# Use of this software is governed by the Business Source License
# included in the LICENSE file.

# Runs the integration tests which need an infra provider creating real machines.
#
# The machines are VMs of a single node Proxmox VE, which runs in a container. The setup follows
# the integration test of https://github.com/siderolabs/omni-infra-provider-proxmox.

set -eoux pipefail

# Load common functions and variables.
source ./hack/test/common.sh

PROXMOX_IMAGE=ghcr.io/longqt-sea/proxmox-ve
PROXMOX_PROVIDER_IMAGE=ghcr.io/siderolabs/omni-infra-provider-proxmox:latest
PROXMOX_CONTAINER_NAME=omni-proxmox
PROXMOX_PROVIDER_CONTAINER_NAME=omni-proxmox-provider
PROXMOX_NETWORK=omni-proxmox
PROXMOX_NODE=pve-1
PROXMOX_PASSWORD=testonly
PROXMOX_IP=10.0.98.1
export PROXMOX_GATEWAY=10.0.98.99

# Overrides the omni-node-autoscaler image Omni deploys by default.
export NODE_AUTOSCALER_IMAGE="${NODE_AUTOSCALER_IMAGE:-}"

# The service account keys stay outside of the directories uploaded as CI artifacts.
KEYS_DIR=$(mktemp -d)
export KEYS_DIR

OMNI_PID=0

function proxmox_cleanup() {
  docker logs "${PROXMOX_PROVIDER_CONTAINER_NAME}" &>"${TEST_OUTPUTS_DIR}/proxmox-provider.log" || true
  docker exec "${PROXMOX_CONTAINER_NAME}" journalctl --no-pager &>"${TEST_OUTPUTS_DIR}/proxmox.log" || true

  docker rm -f "${PROXMOX_PROVIDER_CONTAINER_NAME}" || true
  docker rm -f -v "${PROXMOX_CONTAINER_NAME}" || true
  docker network rm "${PROXMOX_NETWORK}" || true
}

function cleanup() {
  proxmox_cleanup

  if [[ $OMNI_PID -ne 0 ]]; then
    kill "$OMNI_PID" || true
    wait "$OMNI_PID" || true
  fi

  rm -rf "${KEYS_DIR}"

  common_cleanup
  vault_cleanup
  dex_cleanup
}

trap cleanup EXIT SIGINT

# wait_for retries the command every 2 seconds until it succeeds.
function wait_for() { # args: timeout in seconds, command...
  local deadline=$((SECONDS + $1))

  shift

  until "$@" &>/dev/null; do
    if [[ $SECONDS -gt $deadline ]]; then
      echo "Error: timed out waiting for: $*" >&2

      return 1
    fi

    sleep 2
  done
}

function pve() {
  docker exec "${PROXMOX_CONTAINER_NAME}" "$@"
}

function prepare_proxmox() {
  # The MTU matches the network of the CI runners: larger WireGuard packets of the VMs would be dropped.
  docker network create "${PROXMOX_NETWORK}" \
    --subnet 10.0.98.0/24 \
    --gateway "${PROXMOX_GATEWAY}" \
    --opt com.docker.network.driver.mtu=1450

  docker run -it -d \
    --name "${PROXMOX_CONTAINER_NAME}" \
    --hostname "${PROXMOX_NODE}" \
    --network "${PROXMOX_NETWORK}" \
    --ip "${PROXMOX_IP}" \
    --cgroupns private \
    --device-cgroup-rule "a *:* rwm" \
    --cap-add ALL \
    --security-opt seccomp=unconfined \
    --security-opt apparmor=unconfined \
    --security-opt systempaths=unconfined \
    -v /usr/lib/modules:/usr/lib/modules:ro \
    -v /sys/kernel/security:/sys/kernel/security \
    -v /dev/vfio:/dev/vfio \
    -e PASSWORD="${PROXMOX_PASSWORD}" \
    "${PROXMOX_IMAGE}"

  wait_for 300 pve pvesh get /version

  # The CI runners disable io_uring, which Proxmox uses for the drives by default, so the VMs would not start.
  local drive_pm=/usr/share/perl5/PVE/QemuServer/Drive.pm

  pve grep -q '^sub storage_allows_io_uring_default {$' "${drive_pm}"
  pve sed -i 's/^sub storage_allows_io_uring_default {$/&\n    return;/' "${drive_pm}"
  pve systemctl restart pvedaemon pveproxy

  wait_for 300 pve pvesh get /version

  # The local storage doesn't allow VM disks by default.
  pve pvesm set local --content iso,vztmpl,backup,images,snippets,rootdir

  # Bridge the VMs onto the docker network instead of the NAT network of the image.
  pve pvesh delete "/nodes/${PROXMOX_NODE}/network/vmbr1" || true
  pve rm -f /etc/dnsmasq.d/vmbr1.conf
  pve pvesh set "/nodes/${PROXMOX_NODE}/network/vmbr2" \
    --type bridge \
    --bridge_ports eth0 \
    --cidr "${PROXMOX_IP}/24" \
    --gateway "${PROXMOX_GATEWAY}" \
    --mtu 1450
  pve pvesh set "/nodes/${PROXMOX_NODE}/network"

  # The API restarts while the address moves to the bridge.
  sleep 3
  wait_for 300 curl -ksf "https://${PROXMOX_IP}:8006/"

  docker exec -i "${PROXMOX_CONTAINER_NAME}" tee /etc/dnsmasq.d/vmbr2.conf <<DNSMASQ
interface=vmbr2

dhcp-range=set:vmbr2,10.0.98.10,10.0.98.89,255.255.255.0,12h
dhcp-option=tag:vmbr2,3,${PROXMOX_GATEWAY}
dhcp-option=tag:vmbr2,26,1450
DNSMASQ
  pve systemctl restart dnsmasq
}

# omnictl runs in a subshell, which keeps the key out of the trace.
function omnictl() (
  set +x

  OMNI_ENDPOINT="${BASE_URL}" \
    OMNI_SERVICE_ACCOUNT_KEY="$(<"${KEYS_DIR}/automation")" \
    SSL_CERT_DIR=hack/certs:/etc/ssl/certs \
    "${ARTIFACTS}/omnictl-linux-amd64" "$@"
)

function start_omni() {
  "${ARTIFACTS}/omni-linux-amd64" \
    --config-path "${OMNI_CONFIG}" \
    --config-path "${OMNI_CONFIG}.proxmox" \
    >"${TEST_OUTPUTS_DIR}/omni-proxmox.log" 2>&1 &
  OMNI_PID=$!

  wait_for 300 test -s "${KEYS_DIR}/automation"

  # The tests pick the extensions right away, Omni loads them from the image factory after the start.
  wait_for 300 omnictl get talosextensions "${TALOS_VERSION}"
}

function start_proxmox_provider() {
  omnictl infraprovider create proxmox | grep '^OMNI_SERVICE_ACCOUNT_KEY=' >"${KEYS_DIR}/proxmox.env"

  cat >"${KEYS_DIR}/proxmox.yaml" <<PROVIDER
proxmox:
  url: https://${PROXMOX_IP}:8006/api2/json
  username: root
  password: ${PROXMOX_PASSWORD}
  realm: pam
  insecureSkipVerify: true
PROVIDER

  docker pull "${PROXMOX_PROVIDER_IMAGE}"
  docker create --name "${PROXMOX_PROVIDER_CONTAINER_NAME}" \
    --network host \
    --env-file "${KEYS_DIR}/proxmox.env" \
    "${PROXMOX_PROVIDER_IMAGE}" \
    --omni-api-endpoint https://127.0.0.1:8099 \
    --config-file /proxmox.yaml \
    --insecure-skip-verify
  docker cp "${KEYS_DIR}/proxmox.yaml" "${PROXMOX_PROVIDER_CONTAINER_NAME}:/proxmox.yaml"
  docker start "${PROXMOX_PROVIDER_CONTAINER_NAME}"
}

# Download required artifacts.
prepare_artifacts

# Build registry mirror args.
configure_registry_mirrors

# Start Vault.
prepare_vault

# Start Dex (local OIDC provider) before Omni, which discovers it at startup.
prepare_dex

# Start Proxmox before Omni, which listens on the gateway of its network.
prepare_proxmox

# Prepare omni config.
prepare_omni_config
envsubst <hack/test/templates/omni-config-proxmox.yaml >"${OMNI_CONFIG}.proxmox"

start_omni
start_proxmox_provider

set +x # keep the key out of the trace

# shellcheck disable=SC2086 # the test args are meant to be split
OMNI_SERVICE_ACCOUNT_KEY="$(<"${KEYS_DIR}/automation")" \
  SSL_CERT_DIR=hack/certs:/etc/ssl/certs \
  "${ARTIFACTS}/integration-test-linux-amd64" \
  --omni.endpoint="${BASE_URL}" \
  --omni.talos-version="${TALOS_VERSION}" \
  --omni.kubernetes-version="${KUBERNETES_VERSION}" \
  --omni.omnictl-path="${ARTIFACTS}/omnictl-linux-amd64" \
  --omni.infra-provider=proxmox \
  --omni.provider-data='{disk_size: 10, cores: 2, memory: 4096, sockets: 1, network_bridge: vmbr2, storage_selector: "name == \"local\""}' \
  --omni.scale-timeout=20m \
  --omni.output-dir="${TEST_OUTPUTS_DIR}" \
  --omni.sleep-after-failure="${SLEEP_AFTER_FAILURE}" \
  --test.timeout=90m \
  --test.failfast \
  --test.v \
  ${INTEGRATION_TEST_ARGS:-}
