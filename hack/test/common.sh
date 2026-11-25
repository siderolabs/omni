#!/usr/bin/env bash

# Copyright (c) 2026 Sidero Labs, Inc.
#
# Use of this software is governed by the Business Source License
# included in the LICENSE file.

set -eoux pipefail

export OMNI_DOMAIN="ci.test"
export OMNI_HOST="omni.${OMNI_DOMAIN}"

# Omni is served from "https://${OMNI_HOST}:8099"
# Exposed services through workload proxying follow the pattern: "https://sngmph-omni.proxy-us.${OMNI_DOMAIN}:8099/"
# The TLS key and cert, hack/certs/localhost-key.pem and hack/certs/localhost.pem contain the SANs:
# - ${OMNI_DOMAIN}
# - ${OMNI_HOST}
# - *.proxy-us.${OMNI_DOMAIN}
#
# Write "${OMNI_HOST}" to /etc/hosts to avoid problems with the name resolution.
echo "127.0.0.1 ${OMNI_HOST}" | tee -a /etc/hosts
echo "127.0.0.1 ${OMNI_DOMAIN}" | tee -a /etc/hosts

# Settings.

# Pick the previous stable Omni release the upgrade tests start from, based on the branch.
# E.g. when cutting:
# - v1.8.1 on release-1.8 -> start from v1.8.0  (latest patch of the same line)
# - v1.7.4 on release-1.7 -> start from v1.7.3  (its own line, not the newer v1.8.0)
# - a dev build on main   -> start from v1.8.0  (latest stable overall)
# Otherwise an older release branch grabs a newer minor and the upgrade becomes a downgrade.
# CI checks out a detached HEAD, so the branch comes from the environment.
TARGET_BRANCH="${GITHUB_BASE_REF:-${GITHUB_REF_NAME:-$(git rev-parse --abbrev-ref HEAD)}}"
STABLE_OMNI_TAGS=$(git tag -l --sort=-version:refname "v*" | grep -E '^v[0-9]+\.[0-9]+\.[0-9]+$')
if [[ "${TARGET_BRANCH}" =~ ^release-([0-9]+)\.([0-9]+)$ ]]; then
    LATEST_STABLE_OMNI=$(awk -F'[v.]' -v major="${BASH_REMATCH[1]}" -v minor="${BASH_REMATCH[2]}" \
        '($2 < major) || ($2 == major && $3 <= minor) { print; exit }' <<<"${STABLE_OMNI_TAGS}")
else
    LATEST_STABLE_OMNI=$(head -n 1 <<<"${STABLE_OMNI_TAGS}")
fi

export TALOS_VERSION=1.14.8
export KUBERNETES_VERSION=1.37.4
# To use in:
# - Omni upgrade tests, to prevent Talos changes interfering with Omni changes
# - Talos minor upgrade tests
export STABLE_TALOS_VERSION=1.13.13
# The latest patch of the MinTalosVersion of Omni, for the version contract bump tests.
export MIN_TALOS_VERSION=1.10.9
export ANOTHER_OMNI_VERSION="${ANOTHER_OMNI_VERSION:-$LATEST_STABLE_OMNI}"
export ANOTHER_KUBERNETES_VERSION=1.36.8

export INTEGRATION_PREPARE_TEST_ARGS="${INTEGRATION_PREPARE_TEST_ARGS:-}"
export ARTIFACTS=_out
export JOIN_TOKEN=testonly
export TEST_OUTPUTS_DIR=${GITHUB_WORKSPACE:-/tmp}/integration-test
export SLEEP_AFTER_FAILURE=${SLEEP_AFTER_FAILURE:-0}
export CI="${CI}"
export BASE_URL="https://${OMNI_HOST}:8099/"
export VAULT_ADDR=http://127.0.0.1:8200
export VAULT_TOKEN=dev-o-token
export AUTH_PROVIDER="${AUTH_PROVIDER:-dex}"

case "${AUTH_PROVIDER}" in
auth0)
    export AUTH_USERNAME="${AUTH0_TEST_USERNAME}"
    export AUTH_PASSWORD="${AUTH0_TEST_PASSWORD}"
    export AUTH0_CLIENT_ID="${AUTH0_CLIENT_ID}"
    export AUTH0_DOMAIN="${AUTH0_DOMAIN}"
    export AUTH_PROVIDER_CONFIG="  auth0:
    enabled: true
    clientID: ${AUTH0_CLIENT_ID}
    domain: ${AUTH0_DOMAIN}"
    ;;

saml)
    export AUTH_USERNAME="test-user@siderolabs.com"
    export AUTH_PASSWORD="test-password-1234"
    export KEYCLOAK_URL="http://${OMNI_HOST}:8080"
    export KEYCLOAK_REALM="omni"
    export SAML_METADATA_URL="${KEYCLOAK_URL}/realms/${KEYCLOAK_REALM}/protocol/saml/descriptor"
    export AUTH_PROVIDER_CONFIG="  saml:
    enabled: true
    url: ${SAML_METADATA_URL}
    nameIDFormat: urn:oasis:names:tc:SAML:1.1:nameid-format:emailAddress
    labelRules:
      Role: role"
    ;;

*)
    export AUTH_USERNAME="test-user@siderolabs.com"
    export AUTH_PASSWORD="test-password-1234"
    # Use the omni hostname (resolving to 127.0.0.1 on the host) rather than 127.0.0.1,
    # so the e2e test container can reach Dex through its --add-host host-gateway mapping.
    export DEX_ISSUER="http://${OMNI_HOST}:5556/dex"
    export DEX_OIDC_CLIENT_ID="omni"
    export DEX_OIDC_CLIENT_SECRET="omni-oidc-secret"
    export AUTH_PROVIDER_CONFIG="  oidc:
    enabled: true
    clientID: ${DEX_OIDC_CLIENT_ID}
    clientSecret: ${DEX_OIDC_CLIENT_SECRET}
    providerURL: ${DEX_ISSUER}
    scopes:
      - openid
      - profile
      - email
    allowUnverifiedEmail: true"
    ;;
esac

export OMNI_CONFIG="${TEST_OUTPUTS_DIR}/config.yaml"
export MAX_USERS="${MAX_USERS:-0}"
export MAX_SERVICE_ACCOUNTS="${MAX_SERVICE_ACCOUNTS:-0}"
export MAX_REGISTERED_MACHINES="${MAX_REGISTERED_MACHINES:-0}"
export OMNI_JOIN_TOKENS_MODE="${OMNI_JOIN_TOKENS_MODE:-strict}"
export OMNI_DISCONNECT_TALOS_BELOW="${OMNI_DISCONNECT_TALOS_BELOW:-null}"
export REGISTRY_MIRROR_FLAGS=()
export REGISTRY_MIRROR_CONFIG=""
export REGISTRY_MIRRORS_BODY=""
export IMPORTED_CLUSTER_ARGS=()
export IMAGE_FACTORY_PUBLIC_URL="https://factory.talos.dev"
export WITH_IMAGE_FACTORY_ENTERPRISE="${WITH_IMAGE_FACTORY_ENTERPRISE:-false}"
export IMAGE_FACTORY_ENTERPRISE_ENV="${IMAGE_FACTORY_ENTERPRISE_ENV:-staging}" # staging or prod, selects the enterprise factory URL and its token
export OMNI_IMAGE_FACTORY_BASE_URL="${IMAGE_FACTORY_PUBLIC_URL}"
export FACTORY_API_URL="${OMNI_IMAGE_FACTORY_BASE_URL}"
export FACTORY_CURL_AUTH="${FACTORY_CURL_AUTH:-}"
# Basic-auth args for curl calls against the factory schematic API. Empty for the public factory, so it expands to nothing when unset.
FACTORY_CURL_ARGS=()

RUN_DIR=$(pwd)
export RUN_DIR

# Determine the local IP SideroLink API will listen on
LOCAL_IP=$(ip -o route get to 8.8.8.8 | sed -n 's/.*src \([0-9.]\+\).*/\1/p')
export LOCAL_IP

mkdir -p "$TEST_OUTPUTS_DIR"

export ENABLE_TALOS_PRERELEASE_VERSIONS=true
VAULT_DOCKER_IMAGE=hashicorp/vault:1.18
SEAWEEDFS_DOCKER_IMAGE=chrislusf/seaweedfs:4.47
export WIREGUARD_IP=$LOCAL_IP

if [[ "${CI:-false}" == "true" ]]; then
    WIREGUARD_IP=172.20.0.1
fi

export MACHINE_API_IP="${MACHINE_API_IP:-$LOCAL_IP}"

# Prepare schematic with kernel args
function prepare_kernel_args_schematic() {
    set_factory_curl_args

    KERNEL_ARGS_SCHEMATIC=$(envsubst <hack/test/templates/kernel-args-schematic.yaml)

    curl "${FACTORY_CURL_ARGS[@]}" -X POST --data-binary "${KERNEL_ARGS_SCHEMATIC}" "${FACTORY_API_URL}/schematics" | jq -r '.id'
}

# Build registry mirror args.
function configure_registry_mirrors() {
    if [[ "${CI:-false}" == "true" ]]; then
        REGISTRY_MIRROR_FLAGS=()
        REGISTRY_MIRRORS_BODY="  mirrors:
"

        for registry in docker.io k8s.gcr.io quay.io gcr.io ghcr.io registry.k8s.io factory.talos.dev; do
            service="registry-${registry//./-}.ci.svc"
            addr=$(python3 -c "import socket; print(socket.gethostbyname('${service}'))")

            REGISTRY_MIRROR_FLAGS+=("--registry-mirror=${registry}=http://${addr}:5000")
            REGISTRY_MIRRORS_BODY+="    - ${registry}=http://${addr}:5000"
            REGISTRY_MIRRORS_BODY+=$'\n'
        done
    fi
}

function common_cleanup() {
    cd "${RUN_DIR}"
    rm -rf "${ARTIFACTS}/omni.db" "${ARTIFACTS}/etcd/"
    [[ -z "${OMNI_IMAGE_FACTORY_TOKEN_DIR:-}" ]] || rm -rf "${OMNI_IMAGE_FACTORY_TOKEN_DIR}"

    if [[ $PARTIAL_CONFIG_SERVER_PID -ne 0 ]]; then
        kill -9 "$PARTIAL_CONFIG_SERVER_PID" || true
    fi

    # In CI, SUDO_USER is set to be "worker", and these output directories are used in the subsequent job steps.
    chown -R "${SUDO_USER:-$(whoami)}" "${TEST_OUTPUTS_DIR}"
    chown -R "${SUDO_USER:-$(whoami)}" "${ARTIFACTS}"
}

function prepare_artifacts() {
    [[ -f "${ARTIFACTS}/talosctl" ]] || (crane export ghcr.io/siderolabs/talosctl:latest | tar x -C "${ARTIFACTS}")
    echo "talosctl version:"
    "${ARTIFACTS}/talosctl" version --client

    # Create omnictl downloads directory (required by the server) and copy the omnictl binaries in it.
    mkdir -p omnictl
    cp -p "${ARTIFACTS}"/omnictl-* omnictl/
}

VAULT_CONTAINER_NAME=vault-dev
function prepare_vault() {
    # Start Vault.
    docker run --rm -d --cap-add=IPC_LOCK -p 8200:8200 -e VAULT_DEV_ROOT_TOKEN_ID="${VAULT_TOKEN}" --name "${VAULT_CONTAINER_NAME}" "${VAULT_DOCKER_IMAGE}"

    local i
    for i in $(seq 1 30); do
        if curl -sf "${VAULT_ADDR}/v1/sys/health" >/dev/null; then
            break
        fi

        if [[ "$i" -eq 30 ]]; then
            echo "Error: Vault did not become ready in time" >&2
            docker logs "${VAULT_CONTAINER_NAME}" >&2 || true

            return 1
        fi

        sleep 1
    done

    # Load key into Vault.
    docker cp ./internal/backend/runtime/omni/testdata/pgp/old_key.private "${VAULT_CONTAINER_NAME}":/tmp/old_key.private
    docker exec -e VAULT_ADDR="${VAULT_ADDR}" -e VAULT_TOKEN="${VAULT_TOKEN}" "${VAULT_CONTAINER_NAME}" \
        vault kv put -mount=secret omni-private-key \
        private-key=@/tmp/old_key.private
}

function vault_cleanup() {
    docker rm -f "${VAULT_CONTAINER_NAME}" || true
}

DEX_CONTAINER_NAME=dex-dev
# Exported so it can be consumed by envsubst in the Helm suite's Dex manifest.
export DEX_DOCKER_IMAGE=ghcr.io/dexidp/dex:v2.41.1
function prepare_dex() {
    # Start Dex, the local OIDC provider used for browser-based auth in the suites.
    # It must be up before Omni starts, because Omni performs OIDC discovery against
    # DEX_ISSUER at startup.
    local dex_dir="${TEST_OUTPUTS_DIR}/dex"
    mkdir -p "${dex_dir}"

    # Restrict envsubst to our own variables so the bcrypt hash (which contains '$')
    # in the config is left untouched.
    envsubst '${DEX_ISSUER} ${DEX_OIDC_CLIENT_ID} ${DEX_OIDC_CLIENT_SECRET} ${BASE_URL} ${AUTH_USERNAME}' \
        <hack/test/templates/dex-config.yaml >"${dex_dir}/config.yaml"

    docker run --rm -d --network host \
        -v "${dex_dir}/config.yaml:/etc/dex/config.yaml:ro" \
        --name "${DEX_CONTAINER_NAME}" "${DEX_DOCKER_IMAGE}" \
        dex serve /etc/dex/config.yaml

    # Wait for the discovery endpoint to come up so Omni's startup discovery succeeds.
    local i
    for i in $(seq 1 30); do
        if curl -sf "${DEX_ISSUER}/.well-known/openid-configuration" >/dev/null; then
            break
        fi
        sleep 1
    done
}

function dex_cleanup() {
    docker rm -f "${DEX_CONTAINER_NAME}" || true
}

KEYCLOAK_CONTAINER_NAME=keycloak-dev
KEYCLOAK_DOCKER_IMAGE=quay.io/keycloak/keycloak:26.7.1
function prepare_keycloak() {
    # Start Keycloak, the local SAML IdP used for browser-based auth in the SAML suite.
    # It must be up before Omni starts, because Omni fetches the IdP metadata from
    # SAML_METADATA_URL while building its HTTP mux and refuses to start if that fails.
    local keycloak_dir="${TEST_OUTPUTS_DIR}/keycloak"
    mkdir -p "${keycloak_dir}"

    # Restrict envsubst to our own variables, as with the Dex config, so nothing else in
    # the realm gets expanded.
    envsubst '${BASE_URL} ${AUTH_USERNAME} ${AUTH_PASSWORD}' \
        <hack/test/templates/keycloak-realm.json >"${keycloak_dir}/omni-realm.json"

    # Publish a single port instead of joining the host network: Keycloak also binds a
    # management listener on 9000, which the S3 server already owns in these suites.
    docker run --rm -d -p 8080:8080 \
        -e KC_HOSTNAME="${KEYCLOAK_URL}" \
        -e KC_BOOTSTRAP_ADMIN_USERNAME=admin \
        -e KC_BOOTSTRAP_ADMIN_PASSWORD=admin \
        -v "${keycloak_dir}/omni-realm.json:/opt/keycloak/data/import/omni-realm.json:ro" \
        --name "${KEYCLOAK_CONTAINER_NAME}" "${KEYCLOAK_DOCKER_IMAGE}" \
        start-dev --import-realm

    # The realm descriptor only answers once the import has finished, and it is the exact
    # URL Omni fetches, so it beats the health endpoint as a readiness signal.
    local i
    for i in $(seq 1 90); do
        if curl -sf "${SAML_METADATA_URL}" >/dev/null; then
            break
        fi

        if [[ "$i" -eq 90 ]]; then
            echo "Error: Keycloak did not become ready in time" >&2
            docker logs "${KEYCLOAK_CONTAINER_NAME}" >&2 || true

            return 1
        fi

        sleep 1
    done
}

function keycloak_cleanup() {
    # SAML failures are hard to diagnose from the Omni side alone, so keep the IdP logs.
    docker logs "${KEYCLOAK_CONTAINER_NAME}" &>"${TEST_OUTPUTS_DIR}/keycloak.log" || true
    docker rm -f "${KEYCLOAK_CONTAINER_NAME}" || true
}

S3_CONTAINER_NAME=seaweedfs-dev
S3_BUCKET=mybucket

# prepare_s3 starts the S3 server the etcd backup tests run against, and creates their bucket.
#
# SeaweedFS serves S3 on 8333, published here on 9000, which is the endpoint the tests are
# configured with.
function prepare_s3() {
    # args: access_key, secret_key
    declare -A args
    for arg in "$@"; do
        key="${arg%%=*}"
        val="${arg#*=}"
        args["$key"]="$val"
    done

    local access_key="${args[access_key]}"
    local secret_key="${args[secret_key]}"
    local s3_dir="${TEST_OUTPUTS_DIR}/seaweedfs"

    mkdir -p "${s3_dir}/data"

    # SeaweedFS takes its S3 credentials from a config file. Without one it serves anonymously,
    # so the tests would pass regardless of what they authenticate with.
    cat >"${s3_dir}/s3.json" <<EOF
{
  "identities": [
    {
      "name": "test",
      "credentials": [{"accessKey": "${access_key}", "secretKey": "${secret_key}"}],
      "actions": ["Admin", "Read", "Write", "List", "Tagging"]
    }
  ]
}
EOF

    docker run --rm -d -p 9000:8333 \
        -v "${s3_dir}/data:/data" -v "${s3_dir}/s3.json:/etc/seaweedfs/s3.json:ro" \
        --name "${S3_CONTAINER_NAME}" "${SEAWEEDFS_DOCKER_IMAGE}" \
        server -dir=/data -s3 -s3.port=8333 -s3.config=/etc/seaweedfs/s3.json

    # Wait for the S3 endpoint to answer before creating the bucket. It replies 403 to an
    # unauthenticated request, so any status code means it is serving.
    local i code
    for i in $(seq 1 60); do
        code="$(curl -s -o /dev/null -w '%{http_code}' "http://127.0.0.1:9000" || true)"

        if [[ -n "$code" && "$code" != "000" ]]; then
            break
        fi

        if [[ "$i" -eq 60 ]]; then
            echo "Error: the S3 server did not become ready in time" >&2
            docker logs "${S3_CONTAINER_NAME}" >&2 || true

            return 1
        fi

        sleep 1
    done

    # Creating a bucket that is already there succeeds, so this stays correct when the data
    # directory survives a rerun.
    #
    # weed shell waits for the master rather than failing fast, which covers the master lagging
    # the S3 port, but means a master that never answers would hang here: bound it instead.
    if ! timeout 60 docker exec -i "${S3_CONTAINER_NAME}" \
        weed shell -master=localhost:9333 <<<"s3.bucket.create -name ${S3_BUCKET}"; then
        echo "Error: failed to create the ${S3_BUCKET} bucket" >&2
        docker logs "${S3_CONTAINER_NAME}" >&2 || true

        return 1
    fi
}

function s3_cleanup() {
    docker rm -f "${S3_CONTAINER_NAME}" || true
}

function prepare_omni_config() { # args: output path (default: OMNI_CONFIG)
    local output="${1:-${OMNI_CONFIG}}"

    # The config.yaml is uploaded as a CI artifact, so the factory token stays in a file outside the uploaded directories.
    local registries_body=""

    registries_body+="  factories:"$'\n'
    registries_body+="    primary:"$'\n'
    registries_body+="      url: ${OMNI_IMAGE_FACTORY_BASE_URL}"$'\n'

    if [[ -n "${OMNI_IMAGE_FACTORY_TOKEN_FILE:-}" ]]; then
        registries_body+="      tokenFile: ${OMNI_IMAGE_FACTORY_TOKEN_FILE}"$'\n'
        registries_body+="      machineTokenTTL: 8h"$'\n' # short-lived machine tokens, so that the test runs do not fill the factory's token limit
    fi

    if [[ -n "${OMNI_IMAGE_FACTORY_SECONDARY_URL:-}" ]]; then
        registries_body+="    secondary:"$'\n'
        registries_body+="      url: ${OMNI_IMAGE_FACTORY_SECONDARY_URL}"$'\n'

        if [[ -n "${OMNI_IMAGE_FACTORY_SECONDARY_TOKEN_FILE:-}" ]]; then
            registries_body+="      tokenFile: ${OMNI_IMAGE_FACTORY_SECONDARY_TOKEN_FILE}"$'\n'
            registries_body+="      machineTokenTTL: 8h"$'\n'
        fi
    fi

    registries_body+="${REGISTRY_MIRRORS_BODY}"

    if [[ -n "${registries_body}" ]]; then
        REGISTRY_MIRROR_CONFIG="registries:"$'\n'"${registries_body}"
    else
        REGISTRY_MIRROR_CONFIG=""
    fi

    export REGISTRY_MIRROR_CONFIG

    envsubst <hack/test/templates/omni-config.yaml >"${output}"
}

PARTIAL_CONFIG_SERVER_PID=0
function prepare_partial_config() {
    export PARTIAL_CONFIG_PORT=12345

    local partial_config_dir="${ARTIFACTS}/partial-config"
    mkdir -p "${partial_config_dir}"
    envsubst <hack/test/templates/partial-machine-config.yaml >"${partial_config_dir}/config.yaml"

    # Start a simple HTTP server to serve the partial config
    python3 -m http.server "$PARTIAL_CONFIG_PORT" --bind "0.0.0.0" --directory "$partial_config_dir" >/dev/null 2>&1 &
    PARTIAL_CONFIG_SERVER_PID=$! # capture the PID to kill it in cleanup

    set_factory_curl_args

    local schematic
    schematic=$(envsubst <hack/test/templates/partial-config-schematic.yaml)

    curl "${FACTORY_CURL_ARGS[@]}" -X POST --data-binary "${schematic}" "${FACTORY_API_URL}/schematics" | jq -r '.id'
}

function prepare_talos_image() {
    set_factory_curl_args

    local schematic
    schematic=$(cat hack/test/templates/talos-image-schematic.yaml)

    curl "${FACTORY_CURL_ARGS[@]}" -X POST --data-binary "${schematic}" "${FACTORY_API_URL}/schematics" | jq -r '.id'
}

# Prepare a schematic whose image carries the machine config baked in via embeddedMachineConfiguration.
# Machines booted from it arrive at Omni already carrying user documents on top of the SideroLink connection docs, so
# there is nothing to serve over HTTP.
function prepare_embedded_config() {
    set_factory_curl_args

    local schematic
    schematic=$(envsubst <hack/test/templates/embedded-config-schematic.yaml)

    curl "${FACTORY_CURL_ARGS[@]}" -X POST --data-binary "${schematic}" "${FACTORY_API_URL}/schematics" | jq -r '.id'
}

function generate_non_masquerade_cidrs() {
    local exclude="$1"
    local found=false
    local result=()

    for i in {20..29}; do
        cidr="172.$i.0.0/24"
        if [[ "$cidr" == "$exclude" ]]; then
            found=true
            continue
        fi
        result+=("$cidr")
    done

    if [[ $found == false ]]; then
        echo "Error: '$exclude' is not in the 172.20.0.0/24..172.29.0.0/24 range" >&2
        return 1
    fi

    (
        IFS=,
        echo "${result[*]}"
    )
}

function create_machines() {
    # args: name, count, cidr, secure_boot (true/false), uki (true/false), use_partial_config (true/false), talos_version, kernel_args_schematic_id, partial_config_schematic_id,
    # iso_path (an ISO to boot instead of the one downloaded for the schematic, without secure boot)
    declare -A args
    for arg in "$@"; do
        key="${arg%%=*}"
        val="${arg#*=}"
        args["$key"]="$val"
    done

    local name="${args[name]}"
    local count="${args[count]}"
    local cidr="${args[cidr]}"
    local secure_boot="${args[secure_boot]}"
    local uki="${args[uki]}"
    local use_partial_config="${args[use_partial_config]}"
    local talos_version="${args[talos_version]}"
    local kernel_args_schematic_id="${args[kernel_args_schematic_id]}"
    local partial_config_schematic_id="${args[partial_config_schematic_id]}"
    local iso_path="${args[iso_path]:-}"

    local schematic_id="${kernel_args_schematic_id}"
    if [[ "${use_partial_config}" == "true" ]]; then
        schematic_id="${partial_config_schematic_id}"
    fi

    if [[ "${secure_boot}" == "true" && "${uki}" == "false" ]]; then
        echo "Error: secure_boot cannot be true when uki is false, as it always uses UKI" >&2
        return 1
    fi

    if [[ "${count}" -le 0 ]]; then
        return
    fi

    local non_masquerade_cidrs
    non_masquerade_cidrs=$(generate_non_masquerade_cidrs "${cidr}")

    local cluster_create_args=(
        "--provisioner=qemu"
        "--name=${name}"
        "--controlplanes=${count}"
        "--workers=0"
        "--mtu=1430"
        "--memory=3072"
        "--memory-workers=3072"
        "--cpus=3"
        "--cpus-workers=3"
        "--with-uuid-hostnames"
        "--cidr=${cidr}"
        "--no-masquerade-cidrs=${non_masquerade_cidrs}"
        "--skip-injecting-config"
        "--skip-injecting-extra-cmdline"
        "--wait=false"
    )

    if [[ "${uki}" == "false" ]]; then
        cluster_create_args+=("--with-uefi=false")
    fi

    if [[ "${secure_boot}" == "true" ]]; then
        cluster_create_args+=(
            "--with-tpm2"
            "--disk-encryption-key-types=tpm"
            "--iso-path=$(download_factory_image "${schematic_id}" "${talos_version}" metal-amd64-secureboot.iso)"
        )
    elif [[ -n "${iso_path}" ]]; then
        cluster_create_args+=("--iso-path=${iso_path}")
    else
        cluster_create_args+=("--iso-path=$(download_factory_image "${schematic_id}" "${talos_version}" metal-amd64.iso)")
    fi

    "${ARTIFACTS}/talosctl" cluster create dev \
        "${cluster_create_args[@]}"
}

function version_at_least() {
    local version="${1#v}"
    local want_major="$2"
    local want_minor="$3"
    local major minor

    IFS='.' read -r major minor _ <<<"${version}"

    ((major > want_major || (major == want_major && minor >= want_minor)))
}

function create_talos_cluster { # args: name, cp_count, wk_count, cidr, talos_version, kubernetes_version, skip_kubeconfig (true/false), allow_scheduling_on_control_planes (true/false)
    declare -A args
    for arg in "$@"; do
        key="${arg%%=*}"
        val="${arg#*=}"
        args["$key"]="$val"
    done

    local name="${args[name]}"
    local cp_count="${args[cp_count]}"
    local wk_count="${args[wk_count]:-0}"
    local cidr="${args[cidr]}"
    local talos_version="${args[talos_version]}"
    local kubernetes_version="${args[kubernetes_version]:-${KUBERNETES_VERSION}}"
    local skip_kubeconfig="${args[skip_kubeconfig]:-false}"
    local allow_scheduling_on_control_planes="${args[allow_scheduling_on_control_planes]:-false}"

    local non_masquerade_cidrs
    non_masquerade_cidrs=$(generate_non_masquerade_cidrs "${cidr}")

    local schematic_id
    schematic_id=$(prepare_talos_image)

    local cluster_create_args=(
        "--provisioner=qemu"
        "--name=${name}"
        "--controlplanes=${cp_count}"
        "--workers=${wk_count}"
        "--mtu=1430"
        "--memory=3072"
        "--memory-workers=3072"
        "--cpus=3"
        "--cpus-workers=3"
        "--with-uuid-hostnames"
        "--cidr=${cidr}"
        "--no-masquerade-cidrs=${non_masquerade_cidrs}"
        "--talosconfig=${TEST_OUTPUTS_DIR}/${name}/talosconfig"
        "--skip-kubeconfig=${skip_kubeconfig}"
        "--skip-injecting-extra-cmdline"
        "--with-apply-config"
        "--with-bootloader"
        "--kubernetes-version=${kubernetes_version}"
        "--talos-version=${talos_version}"
        "--install-image=factory.talos.dev/metal-installer/${schematic_id}:v${talos_version}"
        "--iso-path=https://factory.talos.dev/image/${schematic_id}/v${talos_version}/metal-amd64.iso"
    )

    if [[ "${allow_scheduling_on_control_planes}" == "true" ]]; then
        if version_at_least "${talos_version}" 1 14; then
            # shellcheck disable=SC2016
            cluster_create_args+=('--config-patch-control-plane={"apiVersion":"v1alpha1","kind":"KubeNodeConfig","taints":{"node-role.kubernetes.io/control-plane":{"$patch":"delete"}}}')
        else
            cluster_create_args+=('--config-patch-control-plane={"cluster":{"allowSchedulingOnControlPlanes":true}}')
        fi
    fi

    "${ARTIFACTS}/talosctl" cluster create dev \
        "${cluster_create_args[@]}" \
        "${REGISTRY_MIRROR_FLAGS[@]}"

    IMPORTED_CLUSTER_ARGS+=("--talos.config-path=${TEST_OUTPUTS_DIR}/${name}/talosconfig")
    IMPORTED_CLUSTER_ARGS+=("--talos.cluster-state-path=${HOME}/.talos/clusters/${name}/state.yaml")
}

function upgrade_talos_cluster { # args: name, talos_version
    declare -A args
    for arg in "$@"; do
        key="${arg%%=*}"
        val="${arg#*=}"
        args["$key"]="$val"
    done

    local name="${args[name]}"
    local talos_version="${args[talos_version]}"

    local schematic_id
    schematic_id=$(prepare_talos_image)

    local cluster_show
    cluster_show=$("${ARTIFACTS}/talosctl" cluster show --provisioner=qemu --name="${name}")

    # control planes first, one node at a time, to keep the etcd quorum
    local node_ips
    node_ips=$(awk '$2 == "controlplane" { print $3 } $2 == "worker" { workers = workers $3 "\n" } END { printf "%s", workers }' <<<"${cluster_show}")

    if [[ -z "${node_ips}" ]]; then
        echo "no nodes found for the Talos cluster ${name}"

        return 1
    fi

    local nodes
    mapfile -t nodes <<<"${node_ips}"

    for node in "${nodes[@]}"; do
        "${ARTIFACTS}/talosctl" upgrade \
            --talosconfig="${TEST_OUTPUTS_DIR}/${name}/talosconfig" \
            --nodes="${node}" \
            --image="factory.talos.dev/metal-installer/${schematic_id}:v${talos_version}" \
            --wait
    done
}

function set_factory_curl_args() {
    FACTORY_CURL_ARGS=()
    if [[ -n "${FACTORY_CURL_AUTH:-}" ]]; then
        FACTORY_CURL_ARGS=(-u "${FACTORY_CURL_AUTH}")
    fi
}

# Downloads an image from the factory once and prints its path, so that the factory credentials stay out of the
# URLs given to talosctl, which names its cache files after them.
function download_factory_image() { # args: schematic_id, talos_version, file_name
    local path="${ARTIFACTS}/images/$1-v$2-$3"

    if [[ ! -f "${path}" ]]; then
        mkdir -p "${ARTIFACTS}/images"
        set_factory_curl_args
        curl -fsSL "${FACTORY_CURL_ARGS[@]}" -o "${path}.tmp" "${FACTORY_API_URL}/image/$1/v$2/$3" || return 1
        mv "${path}.tmp" "${path}"
    fi

    echo "${path}"
}

# resolve_enterprise_image_factory picks the enterprise factory by IMAGE_FACTORY_ENTERPRISE_ENV and writes its token to a file.
# It switches nothing to that factory, the callers decide what uses it.
function resolve_enterprise_image_factory() {
    case "${IMAGE_FACTORY_ENTERPRISE_ENV}" in
    staging) export IMAGE_FACTORY_ENTERPRISE_URL="https://factory-enterprise.staging.talos.dev" ;;
    prod) export IMAGE_FACTORY_ENTERPRISE_URL="https://factory.siderolabs.com" ;;
    *)
        echo "unknown image factory enterprise environment: ${IMAGE_FACTORY_ENTERPRISE_ENV}" >&2
        return 1
        ;;
    esac

    local token_var="IMAGE_FACTORY_ENTERPRISE_${IMAGE_FACTORY_ENTERPRISE_ENV^^}_TOKEN"
    IMAGE_FACTORY_ENTERPRISE_TOKEN="${!token_var:?${token_var} must be set for the enterprise image factory}"

    # Omni reads the token from a file and watches its directory, so the file gets a directory of its own, outside the
    # directories uploaded as CI artifacts.
    OMNI_IMAGE_FACTORY_TOKEN_DIR=$(mktemp -d)
    export OMNI_IMAGE_FACTORY_TOKEN_DIR
    export IMAGE_FACTORY_ENTERPRISE_TOKEN_FILE="${OMNI_IMAGE_FACTORY_TOKEN_DIR}/token"
    printf '%s' "${IMAGE_FACTORY_ENTERPRISE_TOKEN}" >"${IMAGE_FACTORY_ENTERPRISE_TOKEN_FILE}"
}

# configure_image_factory switches Omni, the media and the schematics of the tests to the enterprise factory.
function configure_image_factory() {
    if [[ "${WITH_IMAGE_FACTORY_ENTERPRISE}" != "true" ]]; then
        return
    fi

    resolve_enterprise_image_factory

    export OMNI_IMAGE_FACTORY_BASE_URL="${IMAGE_FACTORY_ENTERPRISE_URL}"
    export OMNI_IMAGE_FACTORY_TOKEN_FILE="${IMAGE_FACTORY_ENTERPRISE_TOKEN_FILE}"

    # The factory accepts the token as the basic auth password, the username is ignored.
    export FACTORY_API_URL="${OMNI_IMAGE_FACTORY_BASE_URL}"
    export FACTORY_CURL_AUTH="token:${IMAGE_FACTORY_ENTERPRISE_TOKEN}"
}

# No cleanup here, as it runs in the CI as a container in a pod.
