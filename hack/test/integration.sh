#!/usr/bin/env bash

# Copyright (c) 2026 Sidero Labs, Inc.
#
# Use of this software is governed by the Business Source License
# included in the LICENSE file.

set -eoux pipefail

TEST_CLASS="${TEST_CLASS:-none}"

echo "Checking test class: $TEST_CLASS"

case "$TEST_CLASS" in
"integration-talemu")
  echo "Starting Integration Tests with talemu..."
  ./hack/test/integration-talemu.sh
  ;;

"integration-qemu")
  echo "Starting Integration Tests with QEMU..."
  ./hack/test/integration-qemu.sh
  ;;

"integration-proxmox")
  echo "Starting Integration Tests with Proxmox..."
  ./hack/test/integration-proxmox.sh
  ;;

"e2e-qemu")
  echo "Starting End-to-End Tests with QEMU..."
  ./hack/test/e2e-qemu.sh
  ;;

"e2e-talemu")
  echo "Starting End-to-End Tests with talemu..."
  ./hack/test/e2e-talemu.sh
  ;;

"e2e-talemu-enterprise")
  echo "Starting End-to-End Tests with talemu against the enterprise image factory..."
  WITH_IMAGE_FACTORY_ENTERPRISE=true ./hack/test/e2e-talemu.sh
  ;;

"e2e-auth0")
  echo "Starting End-to-End Tests with the Auth0 login path..."
  ./hack/test/e2e-auth0.sh
  ;;

"e2e-saml")
  echo "Starting End-to-End Tests with the SAML login path..."
  ./hack/test/e2e-saml.sh
  ;;

"e2e-helm")
  echo "Starting End-to-End Tests for Helm chart..."
  ./hack/test/e2e-helm.sh
  ;;

*)
  # The catch-all (default) case if nothing matches
  echo "Error: Unknown TEST_CLASS '$TEST_CLASS'. Please use integration-talemu, integration-qemu, integration-proxmox, e2e-qemu, e2e-talemu, e2e-talemu-enterprise, e2e-auth0, e2e-saml or e2e-helm."
  exit 1
  ;;
esac
