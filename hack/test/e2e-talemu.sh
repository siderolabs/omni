#!/usr/bin/env bash

# Copyright (c) 2026 Sidero Labs, Inc.
#
# Use of this software is governed by the Business Source License
# included in the LICENSE file.

set -eoux pipefail

# Load common functions and variables.
source ./hack/test/common.sh

TALEMU_INFRA_PROVIDER_IMAGE=docker.io/ouzklcn/talemu-infra-provider:101225001
TALEMU_CONTAINER_NAME=talemu

function cleanup() {
  docker stop "${TALEMU_CONTAINER_NAME}" || true
  docker logs "${TALEMU_CONTAINER_NAME}" &>"${TEST_OUTPUTS_DIR}/${TALEMU_CONTAINER_NAME}.log" || true
  docker rm -f "${TALEMU_CONTAINER_NAME}" || true

  common_cleanup
  vault_cleanup
  s3_cleanup
  dex_cleanup
}

trap cleanup EXIT SIGINT

# Download required artifacts.
prepare_artifacts

# Select the public or enterprise image factory based on WITH_IMAGE_FACTORY_ENTERPRISE.
# Must run before prepare_omni_config, which renders the resulting factory URL and token into the config.
configure_image_factory

# Build registry mirror args.
configure_registry_mirrors

# Start Vault.
prepare_vault

# Start the S3 server.
prepare_s3 access_key="access" secret_key="secret123"

# Start Dex (local OIDC provider) before Omni, which discovers it at startup.
prepare_dex

export MAX_USERS=5
export MAX_SERVICE_ACCOUNTS=5

prepare_omni_config

# An infra provider needs no factory credentials, but talemu stands in for Talos: it reads schematics to report
# the extensions and kernel args a real machine would, and an enterprise factory only answers that to a full
# credential. Hand it the same token Omni holds, the way the local dev setup does.
#
# Read rather than echo into a variable, so the token stays out of the xtrace output. The file has no trailing
# newline, so read reports EOF after assigning the token; the length check is what actually validates it, and
# it traces as a number rather than the value.
TALEMU_ENV_ARGS=()
if [[ -n "${OMNI_IMAGE_FACTORY_TOKEN_FILE:-}" ]]; then
  IFS= read -r TALEMU_IMAGE_FACTORY_TOKEN <"${OMNI_IMAGE_FACTORY_TOKEN_FILE}" || true
  [[ ${#TALEMU_IMAGE_FACTORY_TOKEN} -gt 0 ]] || {
    echo "Error: ${OMNI_IMAGE_FACTORY_TOKEN_FILE} is empty" >&2
    exit 1
  }
  export TALEMU_IMAGE_FACTORY_TOKEN
  TALEMU_ENV_ARGS+=(-e TALEMU_IMAGE_FACTORY_TOKEN)
fi

docker pull "${TALEMU_INFRA_PROVIDER_IMAGE}"
docker run --name "${TALEMU_CONTAINER_NAME}" \
  --network host --cap-add=NET_ADMIN \
  -it -d \
  "${TALEMU_ENV_ARGS[@]}" \
  "${TALEMU_INFRA_PROVIDER_IMAGE}" \
  --create-service-account \
  --omni-api-endpoint="https://${LOCAL_IP}:8099"

SIDEROLINK_DEV_JOIN_TOKEN="${JOIN_TOKEN}" \
  OMNI_DEV_ECDSA_SERVICE_ACCOUNT_KEY=true \
  nice -n 10 "${ARTIFACTS}"/omni-linux-amd64 --config-path "${OMNI_CONFIG}" \
  --etcd-embedded-unsafe-fsync=true \
  --etcd-backup-s3 \
  "${REGISTRY_MIRROR_FLAGS[@]}" >"${TEST_OUTPUTS_DIR}/omni-e2e.log" 2>&1 &

# Run the e2e test.
# the e2e tests are in a submodule and need to be executed in a container with playwright dependencies
#
# Keep this container off the host network. Machine provisioning adds and removes host
# network interfaces, and Chromium aborts every in-flight request (including the resource
# watch streams feeding the UI) with ERR_NETWORK_CHANGED when it sees an interface change
# in its own network namespace, so on the host network the UI tests randomly flake.
#
# The enterprise run executes the same specs, minus the ones tagged @community-factory, and plus the
# ones tagged @enterprise-factory. See frontend/playwright.config.ts.
PLAYWRIGHT_PROJECT="talemu"
if [[ "${WITH_IMAGE_FACTORY_ENTERPRISE}" == "true" ]]; then
  PLAYWRIGHT_PROJECT="talemu-enterprise"
fi

cd frontend/
docker buildx build --load . -t e2etest
docker run --rm \
  -e CI="$CI" \
  -e AUTH_PASSWORD="$AUTH_PASSWORD" \
  -e AUTH_USERNAME="$AUTH_USERNAME" \
  -e BASE_URL="$BASE_URL" \
  -e PROJECT="${PLAYWRIGHT_PROJECT}" \
  -v "${TEST_OUTPUTS_DIR}/e2e/playwright-report:/tmp/test/playwright-report" \
  --add-host="${OMNI_HOST}:host-gateway" \
  e2etest

# No cleanup here, as it runs in the CI as a container in a pod.
