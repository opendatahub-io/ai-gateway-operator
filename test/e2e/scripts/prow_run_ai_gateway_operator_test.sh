#!/bin/bash
# ai-gateway-operator Konflux group-test e2e orchestrator.
#
# Deploys the given operator image to the current cluster and runs the Go e2e
# suite (make test-e2e-run) against it.
#
# USAGE:
#   AI_GATEWAY_OPERATOR_IMAGE=quay.io/opendatahub/odh-ai-gateway-operator@sha256:... \
#     ./test/e2e/scripts/prow_run_ai_gateway_operator_test.sh
#
# ENV:
#   AI_GATEWAY_OPERATOR_IMAGE  (required) operator image to deploy
#   ARTIFACT_DIR               where logs are written (default: ./_artifacts)
#   KUBECONFIG                 target cluster

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
PROJECT_ROOT="$(cd "${SCRIPT_DIR}/../../.." && pwd)"
cd "${PROJECT_ROOT}"

ARTIFACT_DIR="${ARTIFACT_DIR:-${PROJECT_ROOT}/_artifacts}"
mkdir -p "${ARTIFACT_DIR}"

CR_RESOURCE="aigateways.components.platform.opendatahub.io"
PROBE_CR_NAME="default-aigateway"

if [[ -z "${AI_GATEWAY_OPERATOR_IMAGE:-}" ]]; then
  echo "ERROR: AI_GATEWAY_OPERATOR_IMAGE is not set" >&2
  exit 1
fi
echo "AI_GATEWAY_OPERATOR_IMAGE=${AI_GATEWAY_OPERATOR_IMAGE}"

# 1. Deploy the operator. resolve-image-ref.sh leaves digest-pinned refs unchanged.
make deploy IMG="${AI_GATEWAY_OPERATOR_IMAGE}"

# 2. Probe the deployed operator's build metadata.
#
# The e2e suite checks status.module.version and buildSource against the test
# binary's ldflags. That only matches when the operator and the tests are built
# in the same place. Here the operator image is built by Konflux and the tests
# are built in this pod, so read the real values from a throwaway CR and pass
# them to the test build.
#
# The CRD was just applied; wait for it and retry the apply to avoid racing API
# discovery ("no matches for kind").
kubectl wait --for=condition=Established "crd/${CR_RESOURCE}" --timeout=180s

probe_cr() {
  cat <<EOF
apiVersion: components.platform.opendatahub.io/v1alpha1
kind: AIGateway
metadata:
  name: ${PROBE_CR_NAME}
spec:
  aiGrid:
    managementState: Removed
  batchGateway:
    managementState: Removed
  modelsAsAService:
    managementState: Removed
EOF
}

applied=false
for _ in $(seq 1 12); do
  if probe_cr | kubectl apply -f - >/dev/null 2>>"${ARTIFACT_DIR}/probe.log"; then
    applied=true
    break
  fi
  sleep 10
done
if [[ "${applied}" != "true" ]]; then
  echo "ERROR: could not apply the version probe CR (see probe.log)" >&2
  cat "${ARTIFACT_DIR}/probe.log" >&2 || true
  exit 1
fi

probe_version=""
for _ in $(seq 1 60); do
  probe_version=$(kubectl get "${CR_RESOURCE}" "${PROBE_CR_NAME}" -o jsonpath='{.status.module.version}' 2>/dev/null || true)
  [[ -n "${probe_version}" ]] && break
  sleep 5
done
if [[ -z "${probe_version}" ]]; then
  echo "ERROR: could not read status.module.version from the version probe" >&2
  kubectl get "${CR_RESOURCE}" "${PROBE_CR_NAME}" -o yaml >&2 || true
  exit 1
fi

# buildSource format: <repo>@<branch>/<commit>. The branch may contain "/",
# the commit never does, so split on the last "@" and the last "/".
build_source=$(kubectl get "${CR_RESOURCE}" "${PROBE_CR_NAME}" -o jsonpath='{.status.module.buildSource}')
probe_repo="${build_source%@*}"
branch_and_commit="${build_source##*@}"
probe_branch="${branch_and_commit%/*}"
probe_commit="${branch_and_commit##*/}"
echo "Probed operator build metadata: version=${probe_version} repo=${probe_repo} branch=${probe_branch} commit=${probe_commit}"

kubectl delete "${CR_RESOURCE}" "${PROBE_CR_NAME}" --ignore-not-found --wait=true >/dev/null

# 3. Run the e2e suite with the probed metadata.
make test-e2e-run \
  VERSION="${probe_version}" \
  GIT_REPO="${probe_repo}" \
  GIT_BRANCH="${probe_branch}" \
  GIT_COMMIT="${probe_commit}" \
  2>&1 | tee "${ARTIFACT_DIR}/e2e-test-output.log"
